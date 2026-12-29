package billing

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"time"

	"github.com/UNITRONIX/OpenTokenizer/internal/auth"
	"github.com/UNITRONIX/OpenTokenizer/internal/config"
	"github.com/UNITRONIX/OpenTokenizer/internal/store"
)

const (
	MethodFree        = "free"
	MethodCredits     = "credits"
	MethodPayPerToken = "pay_per_token" // #nosec G101 -- billing method name, not a credential
)

var (
	// ErrInsufficientCredits means the account's prepaid balance is exhausted.
	ErrInsufficientCredits = errors.New("insufficient credits")
	// ErrQuotaExceeded means the active subscription's period allowance is used up.
	ErrQuotaExceeded = errors.New("subscription quota exceeded")
	// ErrCreditLimitExceeded means postpaid usage would exceed the configured
	// billing.limits.max_unpaid_balance.
	ErrCreditLimitExceeded = errors.New("unpaid balance limit exceeded")
)

var methodOrder = []string{MethodFree, MethodCredits, MethodPayPerToken}

type Engine struct {
	cfg    *config.Config
	store  *store.Store
	logger *slog.Logger
}

func New(cfg *config.Config, st *store.Store, logger *slog.Logger) *Engine {
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	return &Engine{cfg: cfg, store: st, logger: logger}
}

// Tariff holds per-million-token prices in micro-units of the billing unit.
type Tariff struct {
	Prompt     config.Price
	Completion config.Price
	Thinking   config.Price
}

func (t Tariff) IsZero() bool {
	return t.Prompt == 0 && t.Completion == 0 && t.Thinking == 0
}

// MethodInfo describes an available billing method for API listings.
type MethodInfo struct {
	Name        string `json:"name"`
	Title       string `json:"title"`
	Description string `json:"description"`
	SelfService bool   `json:"self_service"`
	Enabled     bool   `json:"enabled"`
}

func (e *Engine) Unit() config.BillingUnit {
	if e == nil || e.cfg == nil {
		return config.BillingUnit{Singular: config.DefaultBillingUnitSingular, Plural: "Credits"}
	}
	u := e.cfg.Billing.Unit
	if u.Singular == "" {
		u.Singular = config.DefaultBillingUnitSingular
	}
	if u.Plural == "" {
		u.Plural = u.Singular + "s"
	}
	return u
}

// Methods returns the configured billing methods in a stable order. When
// publicOnly is true only enabled methods selectable at registration are
// returned.
func (e *Engine) Methods(publicOnly bool) []MethodInfo {
	out := make([]MethodInfo, 0, len(methodOrder))
	for _, name := range methodOrder {
		if e.cfg == nil {
			continue
		}
		m, ok := e.cfg.Billing.Methods[name]
		if !ok {
			continue
		}
		info := MethodInfo{
			Name:        name,
			Title:       m.Title,
			Description: m.Description,
			SelfService: m.IsSelfService(),
			Enabled:     m.IsEnabled(),
		}
		if publicOnly && (!info.Enabled || !info.SelfService) {
			continue
		}
		out = append(out, info)
	}
	return out
}

// MethodEnabled reports whether the method exists and is enabled in config.
func (e *Engine) MethodEnabled(name string) bool {
	if e.cfg == nil {
		return name == MethodFree
	}
	m, ok := e.cfg.Billing.Methods[name]
	return ok && m.IsEnabled()
}

// MethodSelectableAtRegistration reports whether a client may choose the
// method during self-registration.
func (e *Engine) MethodSelectableAtRegistration(name string) bool {
	if e.cfg == nil || !e.cfg.Billing.Registration.AllowMethodChoice {
		return false
	}
	m, ok := e.cfg.Billing.Methods[name]
	return ok && m.IsEnabled() && m.IsSelfService()
}

// DefaultMethod returns the configured default billing method.
func (e *Engine) DefaultMethod() string {
	if e == nil || e.cfg == nil || e.cfg.Billing.DefaultMethod == "" {
		return MethodFree
	}
	return e.cfg.Billing.DefaultMethod
}

// AllowMethodChoice reports the billing.registration.allow_method_choice flag.
func (e *Engine) AllowMethodChoice() bool {
	return e != nil && e.cfg != nil && e.cfg.Billing.Registration.AllowMethodChoice
}

// Settings are the effective billing parameters of an account.
type Settings struct {
	Method               string
	AllowNegativeBalance bool
	Group                *store.AccountGroup
	Account              *store.Account
}

func parseOverride(raw string) (config.BillingOverride, error) {
	if strings.TrimSpace(raw) == "" || strings.TrimSpace(raw) == "{}" {
		return config.BillingOverride{}, nil
	}
	var o config.BillingOverride
	if err := json.Unmarshal([]byte(raw), &o); err != nil {
		return o, fmt.Errorf("invalid billing spec: %w", err)
	}
	return o, nil
}

// Effective resolves the account's billing settings using the precedence
// global config -> group -> account.
func (e *Engine) Effective(acct *store.Account, group *store.AccountGroup) (Settings, error) {
	s := Settings{
		Method:  e.DefaultMethod(),
		Group:   group,
		Account: acct,
	}
	if e.cfg != nil {
		if m, ok := e.cfg.Billing.Methods[MethodCredits]; ok {
			s.AllowNegativeBalance = m.NegativeAllowed()
		}
	}
	apply := func(raw string) error {
		o, err := parseOverride(raw)
		if err != nil {
			return err
		}
		if o.BillingMethod != nil && *o.BillingMethod != "" {
			s.Method = *o.BillingMethod
		}
		if o.AllowNegativeBalance != nil {
			s.AllowNegativeBalance = *o.AllowNegativeBalance
		}
		return nil
	}
	if group != nil {
		if err := apply(group.Spec); err != nil {
			return s, err
		}
	}
	if acct != nil {
		if err := apply(acct.BillingSpec); err != nil {
			return s, err
		}
	}
	if e.cfg != nil {
		if _, ok := e.cfg.Billing.Methods[s.Method]; !ok {
			s.Method = e.DefaultMethod()
		}
	} else if s.Method != MethodFree && s.Method != MethodCredits && s.Method != MethodPayPerToken {
		s.Method = MethodFree
	}
	return s, nil
}

// ResolveTariff computes the effective per-million-token prices for a model:
// global default_prices and models[].pricing first, then group and account
// overrides (account wins over group; within a layer model-specific prices win
// over generic ones). An unset thinking price falls back to completion.
func (e *Engine) ResolveTariff(model config.ModelConfig, acct *store.Account, group *store.AccountGroup) (Tariff, error) {
	var (
		t           Tariff
		thinkingSet bool
	)
	if e.cfg != nil {
		if e.cfg.Billing.DefaultPrices.Prompt != nil {
			t.Prompt = *e.cfg.Billing.DefaultPrices.Prompt
		}
		if e.cfg.Billing.DefaultPrices.Completion != nil {
			t.Completion = *e.cfg.Billing.DefaultPrices.Completion
		}
		if e.cfg.Billing.DefaultPrices.Thinking != nil {
			t.Thinking = *e.cfg.Billing.DefaultPrices.Thinking
			thinkingSet = true
		}
	}
	if model.Pricing != nil {
		if model.Pricing.Prompt != nil {
			t.Prompt = *model.Pricing.Prompt
		}
		if model.Pricing.Completion != nil {
			t.Completion = *model.Pricing.Completion
		}
		if model.Pricing.Thinking != nil {
			t.Thinking = *model.Pricing.Thinking
			thinkingSet = true
		}
	}
	applyLayer := func(raw string) error {
		o, err := parseOverride(raw)
		if err != nil {
			return err
		}
		if o.Pricing == nil {
			return nil
		}
		p := o.Pricing
		if p.Prompt != nil {
			t.Prompt = *p.Prompt
		}
		if p.Completion != nil {
			t.Completion = *p.Completion
		}
		if p.Thinking != nil {
			t.Thinking = *p.Thinking
			thinkingSet = true
		}
		if m, ok := p.Models[model.ID]; ok {
			if m.Prompt != nil {
				t.Prompt = *m.Prompt
			}
			if m.Completion != nil {
				t.Completion = *m.Completion
			}
			if m.Thinking != nil {
				t.Thinking = *m.Thinking
				thinkingSet = true
			}
		}
		return nil
	}
	if group != nil {
		if err := applyLayer(group.Spec); err != nil {
			return t, err
		}
	}
	if acct != nil {
		if err := applyLayer(acct.BillingSpec); err != nil {
			return t, err
		}
	}
	if !thinkingSet {
		t.Thinking = t.Completion
	}
	return t, nil
}

// ComputeCost returns the request cost in micro-units. Each component is
// rounded half-up once.
func ComputeCost(t Tariff, promptTokens, completionTokens, thinkingTokens int) int64 {
	return componentCost(int64(promptTokens), int64(t.Prompt)) +
		componentCost(int64(completionTokens), int64(t.Completion)) +
		componentCost(int64(thinkingTokens), int64(t.Thinking))
}

func componentCost(tokens, priceMicrosPerMillion int64) int64 {
	if tokens <= 0 || priceMicrosPerMillion <= 0 {
		return 0
	}
	q := tokens / 1_000_000
	r := tokens % 1_000_000
	return q*priceMicrosPerMillion + (r*priceMicrosPerMillion+500_000)/1_000_000
}

// Billable reports whether usage on this key is subject to billing: the key
// must belong to an account and must not carry the admin scope.
func Billable(key *store.APIKey) bool {
	return key != nil && key.AccountID != 0 && !auth.HasScope(key.Scopes, auth.ScopeAdmin)
}

func (e *Engine) loadAccountGroup(ctx context.Context, accountID int64) (*store.Account, *store.AccountGroup, error) {
	acct, err := e.store.GetAccount(ctx, accountID)
	if err != nil {
		return nil, nil, err
	}
	var group *store.AccountGroup
	if acct.GroupID > 0 {
		g, err := e.store.GetAccountGroup(ctx, acct.GroupID)
		if err != nil && !errors.Is(err, store.ErrGroupNotFound) {
			return nil, nil, err
		}
		group = g
	}
	return acct, group, nil
}

// activePlan resolves the account's active subscription, applies lazy renewal
// or expiry and returns the corresponding plan. Both are nil when no active
// subscription exists.
func (e *Engine) activePlan(ctx context.Context, accountID int64, now time.Time) (*store.Subscription, *store.Plan, error) {
	sub, err := e.store.GetActiveSubscription(ctx, accountID)
	if err != nil || sub == nil {
		return nil, nil, err
	}
	refreshed, err := e.store.RefreshSubscription(ctx, sub.ID, now)
	if err != nil {
		return nil, nil, err
	}
	if refreshed.Status != "active" {
		return nil, nil, nil
	}
	plan, err := e.store.GetPlan(ctx, refreshed.PlanID)
	if err != nil {
		if errors.Is(err, store.ErrPlanNotFound) {
			return nil, nil, nil
		}
		return nil, nil, err
	}
	return refreshed, plan, nil
}

func planUsage(plan *store.Plan, tokens, costMicros int64) (used, limit int64) {
	if plan.Basis == "credits" {
		return costMicros, plan.CreditAllowanceMicros
	}
	return tokens, plan.TokenQuota
}

// Estimate is the pre-request cost estimate derived from the request inputs.
// CompletionTokens covers both visible and thinking output.
type Estimate struct {
	PromptTokens     int
	CompletionTokens int
}

// EstimateCost prices a request estimate with the given tariff. Completion
// tokens cover all output, so the more expensive of the completion and
// thinking prices is used as a worst-case output price.
func EstimateCost(t Tariff, est Estimate) int64 {
	prompt := est.PromptTokens
	if prompt < 0 {
		prompt = 0
	}
	completion := est.CompletionTokens
	if completion < 0 {
		completion = 0
	}
	outPrice := t.Completion
	if t.Thinking > outPrice {
		outPrice = t.Thinking
	}
	return componentCost(int64(prompt), int64(t.Prompt)) + componentCost(int64(completion), int64(outPrice))
}

// Reservation is an in-flight credit reservation that must be released once
// the request has been recorded.
type Reservation struct {
	id     int64
	engine *Engine
}

// Release frees the reservation. Safe to call on a nil reservation and more
// than once.
func (r *Reservation) Release() {
	if r == nil || r.id <= 0 || r.engine == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := r.engine.store.ReleaseReservation(ctx, r.id); err != nil {
		r.engine.logger.Warn("release credit reservation failed", "reservation_id", r.id, "err", err)
	}
	r.id = 0
}

func (e *Engine) reservationTTL() time.Duration {
	ttl := config.DefaultReservationTTL
	if e.cfg != nil && e.cfg.Server.RequestTimeout.Duration > 0 {
		ttl = e.cfg.Server.RequestTimeout.Duration + 30*time.Second
	}
	if ttl < time.Minute {
		ttl = time.Minute
	}
	return ttl
}

// Precheck validates a request before the provider is called, without a cost
// estimate or reservation.
func (e *Engine) Precheck(ctx context.Context, key *store.APIKey, model config.ModelConfig) error {
	_, err := e.check(ctx, key, model, Estimate{})
	return err
}

// PrecheckAndReserve validates a request using the supplied cost estimate and,
// when billing can produce a charge, reserves the estimated amount so
// concurrent requests cannot overspend the balance. The returned reservation
// must be released by the caller (nil is valid for free usage).
func (e *Engine) PrecheckAndReserve(ctx context.Context, key *store.APIKey, model config.ModelConfig, est Estimate) (*Reservation, error) {
	reserve, err := e.check(ctx, key, model, est)
	if err != nil {
		return nil, err
	}
	if reserve <= 0 || !Billable(key) {
		return nil, nil
	}
	id, err := e.store.ReserveCredits(ctx, key.AccountID, reserve, time.Now().UTC(), e.reservationTTL())
	if err != nil {
		return nil, err
	}
	if id == 0 {
		return nil, nil
	}
	return &Reservation{id: id, engine: e}, nil
}

// check returns the amount (in micros) to reserve for this request.
func (e *Engine) check(ctx context.Context, key *store.APIKey, model config.ModelConfig, est Estimate) (int64, error) {
	if e == nil || e.store == nil || !Billable(key) {
		return 0, nil
	}
	acct, group, err := e.loadAccountGroup(ctx, key.AccountID)
	if err != nil {
		return 0, err
	}

	now := time.Now().UTC()
	sub, plan, err := e.activePlan(ctx, acct.ID, now)
	if err != nil {
		return 0, err
	}
	if sub != nil && plan != nil {
		tokens, cost, err := e.store.PeriodUsage(ctx, acct.ID, sub.CurrentPeriodStart, sub.CurrentPeriodEnd)
		if err != nil {
			return 0, err
		}
		used, limit := planUsage(plan, tokens, cost)
		if used < limit {
			return 0, nil
		}
		if plan.Overage != "fallback" {
			return 0, ErrQuotaExceeded
		}
	}

	settings, err := e.Effective(acct, group)
	if err != nil {
		return 0, err
	}
	tariff, err := e.ResolveTariff(model, acct, group)
	if err != nil {
		return 0, err
	}
	estimated := EstimateCost(tariff, est)
	maxUnpaid := e.maxUnpaidMicros()

	switch settings.Method {
	case MethodCredits:
		balance, reserved, err := e.store.AvailableCredit(ctx, acct.ID, now)
		if err != nil {
			return 0, err
		}
		available := balance - reserved
		if !settings.AllowNegativeBalance {
			required := estimated
			if required <= 0 {
				// Without an estimate keep the legacy rule: a positive balance
				// is required when prices exist.
				if !tariff.IsZero() {
					required = 1
				}
			}
			if available < required {
				return 0, ErrInsufficientCredits
			}
		} else if maxUnpaid > 0 && available-estimated < -maxUnpaid {
			return 0, ErrCreditLimitExceeded
		}
		if estimated > 0 {
			return estimated, nil
		}
		return 0, nil
	case MethodPayPerToken:
		if maxUnpaid > 0 {
			balance, reserved, err := e.store.AvailableCredit(ctx, acct.ID, now)
			if err != nil {
				return 0, err
			}
			if balance-reserved-estimated < -maxUnpaid {
				return 0, ErrCreditLimitExceeded
			}
		}
		if estimated > 0 {
			return estimated, nil
		}
	}
	return 0, nil
}

func (e *Engine) maxUnpaidMicros() int64 {
	if e == nil || e.cfg == nil {
		return 0
	}
	return e.cfg.Billing.Limits.MaxUnpaidMicros()
}

// RecordUsage persists a usage event and its billing effect. For billable keys
// it computes the cost and either records plan usage, deducts credits or
// meters pay-per-token usage. Callers should log errors without failing a
// completed response.
func (e *Engine) RecordUsage(ctx context.Context, ev store.UsageEvent, model config.ModelConfig, billable bool) error {
	if e == nil || e.store == nil || !billable || ev.AccountID == 0 {
		if e == nil || e.store == nil {
			return nil
		}
		if err := e.store.RecordUsage(ctx, ev); err != nil {
			return err
		}
		return nil
	}
	acct, group, err := e.loadAccountGroup(ctx, ev.AccountID)
	if err != nil {
		if errors.Is(err, store.ErrAccountNotFound) {
			return e.store.RecordUsage(ctx, ev)
		}
		return err
	}
	tariff, err := e.ResolveTariff(model, acct, group)
	if err != nil {
		e.logger.Error("resolve tariff failed; recording usage without charge", "account_id", acct.ID, "err", err)
		return e.store.RecordUsage(ctx, ev)
	}
	cost := ComputeCost(tariff, ev.PromptTokens, ev.CompletionTokens, ev.ThinkingTokens)
	ev.CostMicros = cost

	charge := func(kind string, deduct bool, note string) *store.UsageCharge {
		return &store.UsageCharge{
			AccountID:        acct.ID,
			Kind:             kind,
			CostMicros:       cost,
			Deduct:           deduct,
			ModelID:          ev.ModelID,
			PromptTokens:     ev.PromptTokens,
			CompletionTokens: ev.CompletionTokens,
			ThinkingTokens:   ev.ThinkingTokens,
			Note:             note,
		}
	}

	now := time.Now().UTC()
	sub, plan, err := e.activePlan(ctx, acct.ID, now)
	if err != nil {
		return err
	}
	if sub != nil && plan != nil {
		tokens, periodCost, err := e.store.PeriodUsage(ctx, acct.ID, sub.CurrentPeriodStart, sub.CurrentPeriodEnd)
		if err != nil {
			return err
		}
		used, limit := planUsage(plan, tokens, periodCost)
		if used < limit {
			return e.store.RecordUsageAndCharge(ctx, ev, charge("plan_usage", false, plan.Slug))
		}
		if plan.Overage != "fallback" {
			// Precheck rejects these requests; record usage without a charge
			// when a race let one through.
			return e.store.RecordUsageAndCharge(ctx, ev, nil)
		}
	}

	settings, err := e.Effective(acct, group)
	if err != nil {
		e.logger.Error("resolve billing settings failed; recording usage without charge", "account_id", acct.ID, "err", err)
		return e.store.RecordUsage(ctx, ev)
	}
	switch settings.Method {
	case MethodCredits:
		if cost > 0 {
			return e.store.RecordUsageAndCharge(ctx, ev, charge("usage_consume", true, ""))
		}
	case MethodPayPerToken:
		if cost > 0 {
			return e.store.RecordUsageAndCharge(ctx, ev, charge("usage_charge", false, ""))
		}
	}
	return e.store.RecordUsageAndCharge(ctx, ev, nil)
}
