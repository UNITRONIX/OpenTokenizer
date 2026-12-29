package payment

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/UNITRONIX/OpenTokenizer/internal/billing"
	"github.com/UNITRONIX/OpenTokenizer/internal/config"
	"github.com/UNITRONIX/OpenTokenizer/internal/store"
)

// Service orchestrates payment checkouts and normalized webhook events.
type Service struct {
	cfg     *config.Config
	store   *store.Store
	billing *billing.Engine
	logger  *slog.Logger
	client  *http.Client
}

func NewService(cfg *config.Config, st *store.Store, engine *billing.Engine, logger *slog.Logger) *Service {
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	return &Service{
		cfg:     cfg,
		store:   st,
		billing: engine,
		logger:  logger,
		client:  &http.Client{Timeout: defaultPluginTimeout},
	}
}

// Providers returns the enabled payment provider configurations.
func (s *Service) Providers() []config.PaymentProviderConfig {
	if s == nil || s.cfg == nil || !s.cfg.Payments.Enabled {
		return nil
	}
	out := make([]config.PaymentProviderConfig, 0, len(s.cfg.Payments.Providers))
	for _, p := range s.cfg.Payments.Providers {
		if p.IsEnabled() {
			out = append(out, p)
		}
	}
	return out
}

func (s *Service) provider(name string) (*config.PaymentProviderConfig, *ProviderClient, error) {
	if s == nil || s.cfg == nil || !s.cfg.Payments.Enabled {
		return nil, nil, ErrPaymentsDisabled
	}
	for i := range s.cfg.Payments.Providers {
		p := &s.cfg.Payments.Providers[i]
		if p.Name == name {
			if !p.IsEnabled() {
				return nil, nil, ErrProviderNotFound
			}
			return p, NewProviderClient(*p, s.client), nil
		}
	}
	return nil, nil, ErrProviderNotFound
}

// CheckoutInput describes a checkout initiated by an account.
type CheckoutInput struct {
	Provider    string
	Kind        string
	AmountCents int64
	Currency    string
	Credits     string
	PlanID      int64
	PlanSlug    string
	SuccessURL  string
	CancelURL   string
	Metadata    map[string]string
}

type orderMeta struct {
	CreditsMicros int64             `json:"credits_micros,omitempty"`
	PlanSlug      string            `json:"plan_slug,omitempty"`
	AutoRenew     *bool             `json:"auto_renew,omitempty"`
	CustomerEmail string            `json:"customer_email,omitempty"`
	Request       map[string]string `json:"request,omitempty"`
}

func decodeOrderMeta(raw string) (orderMeta, error) {
	var m orderMeta
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "{}" {
		return m, nil
	}
	if err := json.Unmarshal([]byte(trimmed), &m); err != nil {
		return m, fmt.Errorf("invalid order metadata: %w", err)
	}
	return m, nil
}

func encodeOrderMeta(m orderMeta) (string, error) {
	raw, err := json.Marshal(m)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

func (s *Service) webhookURL(providerName string) string {
	if s.cfg == nil || strings.TrimSpace(s.cfg.Payments.PublicURL) == "" {
		return ""
	}
	return strings.TrimRight(s.cfg.Payments.PublicURL, "/") + "/v1/tokenizer/payments/webhook/" + providerName
}

// CreateOrderCheckout validates a top-up or subscription checkout request,
// creates a pending order and asks the selected payment plugin for a checkout
// URL. On plugin failure the order is marked failed.
func (s *Service) CreateOrderCheckout(ctx context.Context, account *store.Account, in CheckoutInput) (store.Order, string, error) {
	if account == nil {
		return store.Order{}, "", fmt.Errorf("%w: account is required", ErrInvalidRequest)
	}
	providerCfg, client, err := s.provider(strings.TrimSpace(in.Provider))
	if err != nil {
		return store.Order{}, "", err
	}
	order := store.Order{
		AccountID: account.ID,
		Kind:      strings.TrimSpace(in.Kind),
		Provider:  providerCfg.Name,
		Status:    "pending",
	}
	meta := orderMeta{Request: in.Metadata, CustomerEmail: account.Email}
	switch order.Kind {
	case "topup":
		if in.AmountCents <= 0 {
			return store.Order{}, "", fmt.Errorf("%w: amount_cents must be greater than 0", ErrInvalidRequest)
		}
		order.AmountCents = in.AmountCents
		order.Currency = strings.TrimSpace(in.Currency)
		if order.Currency == "" {
			order.Currency = strings.TrimSpace(providerCfg.Currency)
		}
		if order.Currency == "" {
			return store.Order{}, "", fmt.Errorf("%w: currency is required (set the provider currency or send currency)", ErrInvalidRequest)
		}
		if raw := strings.TrimSpace(in.Credits); raw != "" {
			p, err := config.ParsePrice(raw)
			if err != nil {
				return store.Order{}, "", fmt.Errorf("%w: credits: %v", ErrInvalidRequest, err)
			}
			meta.CreditsMicros = int64(p)
		} else if rate := providerCfg.CreditRateMicros(); rate > 0 {
			meta.CreditsMicros = (in.AmountCents*rate + 50) / 100
		} else {
			return store.Order{}, "", fmt.Errorf("%w: credits is required when the provider has no credits_per_unit rate", ErrInvalidRequest)
		}
		if meta.CreditsMicros <= 0 {
			return store.Order{}, "", fmt.Errorf("%w: credits amount must be greater than 0", ErrInvalidRequest)
		}
	case "subscription":
		var plan *store.Plan
		switch {
		case in.PlanID > 0:
			plan, err = s.store.GetPlan(ctx, in.PlanID)
		case strings.TrimSpace(in.PlanSlug) != "":
			plan, err = s.store.GetPlanBySlug(ctx, strings.TrimSpace(in.PlanSlug))
		default:
			return store.Order{}, "", fmt.Errorf("%w: plan_id or plan_slug is required for subscription checkouts", ErrInvalidRequest)
		}
		if err != nil {
			return store.Order{}, "", err
		}
		if plan.Status != "active" {
			return store.Order{}, "", fmt.Errorf("%w: plan %q is not active", ErrInvalidRequest, plan.Slug)
		}
		order.PlanID = plan.ID
		order.AmountCents = in.AmountCents
		if order.AmountCents == 0 {
			order.AmountCents = plan.PriceCents
		}
		if order.AmountCents <= 0 {
			return store.Order{}, "", fmt.Errorf("%w: amount_cents must be greater than 0", ErrInvalidRequest)
		}
		order.Currency = strings.TrimSpace(plan.Currency)
		if order.Currency == "" {
			order.Currency = strings.TrimSpace(providerCfg.Currency)
		}
		if order.Currency == "" {
			return store.Order{}, "", fmt.Errorf("%w: currency is required (set plan currency or provider currency)", ErrInvalidRequest)
		}
		meta.PlanSlug = plan.Slug
		autoRenew := true
		meta.AutoRenew = &autoRenew
	default:
		return store.Order{}, "", fmt.Errorf("%w: kind must be \"topup\" or \"subscription\"", ErrInvalidRequest)
	}
	encoded, err := encodeOrderMeta(meta)
	if err != nil {
		return store.Order{}, "", err
	}
	order.Metadata = encoded
	created, err := s.store.CreateOrder(ctx, order)
	if err != nil {
		return store.Order{}, "", err
	}
	checkoutURL, err := s.initiateCheckout(ctx, &created, account, providerCfg, client, in.SuccessURL, in.CancelURL)
	if err != nil {
		s.markOrderFailed(ctx, created.ID)
		return store.Order{}, "", err
	}
	return created, checkoutURL, nil
}

// CreateCheckoutForOrder requests a checkout URL for an existing pending
// order (admin/CLI flow).
func (s *Service) CreateCheckoutForOrder(ctx context.Context, orderID int64, providerName, successURL, cancelURL string) (store.Order, string, error) {
	order, err := s.store.GetOrder(ctx, orderID)
	if err != nil {
		return store.Order{}, "", err
	}
	if order.Status != "pending" {
		return store.Order{}, "", fmt.Errorf("%w: order is not pending (status %s)", ErrInvalidRequest, order.Status)
	}
	providerName = strings.TrimSpace(providerName)
	if providerName == "" {
		providerName = order.Provider
	}
	if providerName == "" {
		return store.Order{}, "", fmt.Errorf("%w: provider is required for orders without a provider", ErrInvalidRequest)
	}
	providerCfg, client, err := s.provider(providerName)
	if err != nil {
		return store.Order{}, "", err
	}
	account, err := s.store.GetAccount(ctx, order.AccountID)
	if err != nil {
		return store.Order{}, "", err
	}
	checkoutURL, err := s.initiateCheckout(ctx, order, account, providerCfg, client, successURL, cancelURL)
	if err != nil {
		s.markOrderFailed(ctx, order.ID)
		return store.Order{}, "", err
	}
	return *order, checkoutURL, nil
}

func (s *Service) markOrderFailed(ctx context.Context, orderID int64) {
	if _, err := s.store.UpdateOrder(ctx, orderID, "failed", "", ""); err != nil && !errors.Is(err, store.ErrInvalidOrderStatus) {
		s.logger.Error("mark order failed after checkout error", "order_id", orderID, "err", err)
	}
}

func (s *Service) initiateCheckout(ctx context.Context, order *store.Order, account *store.Account, providerCfg *config.PaymentProviderConfig, client *ProviderClient, successURL, cancelURL string) (string, error) {
	meta, err := decodeOrderMeta(order.Metadata)
	if err != nil {
		return "", err
	}
	description := fmt.Sprintf("Order #%d", order.ID)
	switch order.Kind {
	case "topup":
		if meta.CreditsMicros > 0 {
			unit := s.billing.Unit().Plural
			description = fmt.Sprintf("Top up %s %s (order #%d)", config.Price(meta.CreditsMicros).String(), unit, order.ID)
		}
	case "subscription":
		if meta.PlanSlug != "" {
			description = fmt.Sprintf("Subscription %s (order #%d)", meta.PlanSlug, order.ID)
		}
	}
	reqMeta := map[string]string{
		"order_id":       strconv.FormatInt(order.ID, 10),
		"account_id":     strconv.FormatInt(order.AccountID, 10),
		"kind":           order.Kind,
		"provider":       providerCfg.Name,
		"credits_micros": strconv.FormatInt(meta.CreditsMicros, 10),
		"plan_slug":      meta.PlanSlug,
	}
	for k, v := range meta.Request {
		if _, reserved := reqMeta[k]; !reserved {
			reqMeta[k] = v
		}
	}
	email := meta.CustomerEmail
	if email == "" && account != nil {
		email = account.Email
	}
	req := CheckoutRequest{
		OrderID:        order.ID,
		Kind:           order.Kind,
		AccountID:      order.AccountID,
		AmountCents:    order.AmountCents,
		Currency:       order.Currency,
		Description:    description,
		CustomerEmail:  email,
		PlanSlug:       meta.PlanSlug,
		SuccessURL:     successURL,
		CancelURL:      cancelURL,
		Metadata:       reqMeta,
		WebhookURL:     s.webhookURL(providerCfg.Name),
		IdempotencyKey: fmt.Sprintf("order-%d", order.ID),
	}
	resp, err := client.CreateCheckout(ctx, req)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrPluginFailure, err)
	}
	return resp.CheckoutURL, nil
}

// HandleWebhook verifies and applies a normalized payment event delivered by a
// payment plugin. It is idempotent: duplicate event ids and events for
// non-pending orders are recorded and ignored.
func (s *Service) HandleWebhook(ctx context.Context, providerName, signatureHeader string, body []byte, now time.Time) (store.PaymentResult, error) {
	providerCfg, _, err := s.provider(providerName)
	if err != nil {
		return store.PaymentResult{}, err
	}
	if err := VerifySignature(providerCfg.WebhookSecret, signatureHeader, body, now, DefaultSignatureTolerance); err != nil {
		return store.PaymentResult{}, err
	}
	var ev NormalizedEvent
	if err := json.Unmarshal(body, &ev); err != nil {
		return store.PaymentResult{}, fmt.Errorf("%w: invalid JSON: %v", ErrInvalidEvent, err)
	}
	if strings.TrimSpace(ev.ID) == "" || strings.TrimSpace(ev.Type) == "" {
		return store.PaymentResult{}, fmt.Errorf("%w: id and type are required", ErrInvalidEvent)
	}
	rec := store.PaymentEventRecord{
		Provider:    providerName,
		EventID:     ev.ID,
		OrderID:     ev.OrderID,
		Type:        ev.Type,
		ProviderRef: ev.ProviderRef,
		Payload:     string(body),
	}
	if ev.OrderID <= 0 {
		return s.store.RecordIgnoredPaymentEvent(ctx, rec, "order_id is missing")
	}
	order, err := s.store.GetOrder(ctx, ev.OrderID)
	if err != nil {
		if errors.Is(err, store.ErrOrderNotFound) {
			return s.store.RecordIgnoredPaymentEvent(ctx, rec, "order not found")
		}
		return store.PaymentResult{}, err
	}
	meta, err := decodeOrderMeta(order.Metadata)
	if err != nil {
		return store.PaymentResult{}, err
	}
	if order.Provider != "" && order.Provider != providerName {
		return s.store.RecordIgnoredPaymentEvent(ctx, rec, "event provider does not match order provider")
	}
	switch ev.Type {
	case EventPaymentPaid:
		switch order.Kind {
		case "topup":
			if meta.CreditsMicros <= 0 {
				return store.PaymentResult{}, errors.New("topup order has no credits_micros in its metadata")
			}
			expiresAt := s.billing.ResolveTopupExpiry(now)
			return s.store.ProcessTopupPaidEvent(ctx, rec, meta.CreditsMicros, expiresAt, "")
		case "subscription":
			autoRenew := true
			if meta.AutoRenew != nil {
				autoRenew = *meta.AutoRenew
			}
			return s.store.ProcessSubscriptionPaidEvent(ctx, rec, autoRenew)
		default:
			return s.store.RecordIgnoredPaymentEvent(ctx, rec, "unsupported order kind "+order.Kind)
		}
	case EventPaymentFailed, EventPaymentCanceled, EventPaymentExpired:
		status, _ := eventStatus(ev.Type)
		return s.store.ProcessPaymentStatusEvent(ctx, rec, status)
	default:
		return s.store.RecordIgnoredPaymentEvent(ctx, rec, "unsupported event type "+ev.Type)
	}
}

// Health checks all enabled payment plugins and returns per-provider errors.
func (s *Service) Health(ctx context.Context) map[string]string {
	out := map[string]string{}
	for _, p := range s.Providers() {
		client := NewProviderClient(p, s.client)
		checkCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		err := client.Health(checkCtx)
		cancel()
		if err != nil {
			out[p.Name] = err.Error()
		} else {
			out[p.Name] = "ok"
		}
	}
	return out
}
