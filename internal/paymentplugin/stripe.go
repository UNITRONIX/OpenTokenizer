package paymentplugin

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/UNITRONIX/OpenTokenizer/internal/payment"
)

const defaultStripeAPIBase = "https://api.stripe.com"

// StripeConfig configures the reference Stripe payment plugin.
type StripeConfig struct {
	SecretKey         string // Stripe API secret key (sk_...)
	WebhookSecret     string // Stripe webhook signing secret (whsec_...)
	CoreWebhookSecret string // shared secret used to sign normalized events to the core
	CoreWebhookURL    string // default core webhook URL (metadata.webhook_url wins)
	APIBase           string // default https://api.stripe.com
	HTTPClient        *http.Client
}

type stripePlugin struct {
	cfg StripeConfig
}

// NewStripeHandler returns the HTTP handler of the reference Stripe plugin.
// Endpoints: GET /v1/health, POST /v1/checkouts, POST /v1/webhooks/stripe.
func NewStripeHandler(cfg StripeConfig) http.Handler {
	if cfg.APIBase == "" {
		cfg.APIBase = defaultStripeAPIBase
	}
	if cfg.HTTPClient == nil {
		cfg.HTTPClient = &http.Client{Timeout: 20 * time.Second}
	}
	p := &stripePlugin{cfg: cfg}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/health", p.handleHealth)
	mux.HandleFunc("POST /v1/checkouts", p.handleCheckout)
	mux.HandleFunc("POST /v1/webhooks/stripe", p.handleWebhook)
	return mux
}

func (p *stripePlugin) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "provider": "stripe"})
}

func (p *stripePlugin) handleCheckout(w http.ResponseWriter, r *http.Request) {
	if strings.TrimSpace(p.cfg.SecretKey) == "" {
		writeErr(w, http.StatusInternalServerError, "stripe secret key is not configured")
		return
	}
	var req payment.CheckoutRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, maxPluginBody)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
		return
	}
	if req.OrderID <= 0 || req.AmountCents <= 0 {
		writeErr(w, http.StatusBadRequest, "order_id and amount_cents are required")
		return
	}
	if strings.TrimSpace(req.SuccessURL) == "" || strings.TrimSpace(req.CancelURL) == "" {
		writeErr(w, http.StatusBadRequest, "success_url and cancel_url are required")
		return
	}
	currency := strings.ToLower(strings.TrimSpace(req.Currency))
	if currency == "" {
		currency = "pln"
	}
	form := url.Values{}
	form.Set("success_url", req.SuccessURL)
	form.Set("cancel_url", req.CancelURL)
	form.Set("client_reference_id", strconv.FormatInt(req.OrderID, 10))
	if req.CustomerEmail != "" {
		form.Set("customer_email", req.CustomerEmail)
	}
	meta := map[string]string{
		"order_id":   strconv.FormatInt(req.OrderID, 10),
		"account_id": strconv.FormatInt(req.AccountID, 10),
		"kind":       req.Kind,
	}
	if req.WebhookURL != "" {
		meta["webhook_url"] = req.WebhookURL
	}
	if req.PlanSlug != "" {
		meta["plan_slug"] = req.PlanSlug
	}
	for k, v := range req.Metadata {
		if k == "" || k == "price_id" {
			continue
		}
		if _, reserved := meta[k]; !reserved {
			meta[k] = v
		}
	}
	for k, v := range meta {
		form.Set("metadata["+k+"]", v)
	}
	priceID := strings.TrimSpace(req.Metadata["price_id"])
	if req.Kind == "subscription" && priceID != "" {
		form.Set("mode", "subscription")
		form.Set("line_items[0][price]", priceID)
		form.Set("line_items[0][quantity]", "1")
	} else {
		form.Set("mode", "payment")
		form.Set("line_items[0][quantity]", "1")
		form.Set("line_items[0][price_data][currency]", currency)
		form.Set("line_items[0][price_data][unit_amount]", strconv.FormatInt(req.AmountCents, 10))
		name := strings.TrimSpace(req.Description)
		if name == "" {
			name = fmt.Sprintf("Order #%d", req.OrderID)
		}
		form.Set("line_items[0][price_data][product_data][name]", name)
	}

	httpReq, err := http.NewRequestWithContext(r.Context(), http.MethodPost,
		strings.TrimRight(p.cfg.APIBase, "/")+"/v1/checkout/sessions", strings.NewReader(form.Encode()))
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	httpReq.Header.Set("Authorization", "Bearer "+p.cfg.SecretKey)
	httpReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if req.IdempotencyKey != "" {
		httpReq.Header.Set("Idempotency-Key", req.IdempotencyKey)
	}
	resp, err := p.cfg.HTTPClient.Do(httpReq)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "stripe request failed: "+err.Error())
		return
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, maxPluginBody))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		writeErr(w, http.StatusBadGateway, "stripe answered "+strconv.Itoa(resp.StatusCode)+": "+stripeErrorMessage(data))
		return
	}
	var session struct {
		ID  string `json:"id"`
		URL string `json:"url"`
	}
	if err := json.Unmarshal(data, &session); err != nil || session.URL == "" {
		writeErr(w, http.StatusBadGateway, "unexpected stripe checkout session response")
		return
	}
	writeJSON(w, http.StatusOK, payment.CheckoutResponse{CheckoutURL: session.URL, ProviderRef: session.ID})
}

func stripeErrorMessage(data []byte) string {
	var envelope struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(data, &envelope); err == nil && envelope.Error.Message != "" {
		return envelope.Error.Message
	}
	msg := strings.TrimSpace(string(data))
	if len(msg) > 300 {
		msg = msg[:300]
	}
	return msg
}

type stripeEvent struct {
	ID   string `json:"id"`
	Type string `json:"type"`
	Data struct {
		Object struct {
			ID                string            `json:"id"`
			Metadata          map[string]string `json:"metadata"`
			ClientReferenceID string            `json:"client_reference_id"`
			AmountTotal       int64             `json:"amount_total"`
			Currency          string            `json:"currency"`
		} `json:"object"`
	} `json:"data"`
}

func (p *stripePlugin) handleWebhook(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxPluginBody))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "could not read body")
		return
	}
	if err := payment.VerifySignature(p.cfg.WebhookSecret, r.Header.Get("Stripe-Signature"), body, time.Now(), payment.DefaultSignatureTolerance); err != nil {
		writeErr(w, http.StatusUnauthorized, "invalid stripe signature")
		return
	}
	var ev stripeEvent
	if err := json.Unmarshal(body, &ev); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid stripe event JSON")
		return
	}
	var normalized string
	switch ev.Type {
	case "checkout.session.completed", "checkout.session.async_payment_succeeded", "invoice.paid":
		normalized = payment.EventPaymentPaid
	case "checkout.session.async_payment_failed", "invoice.payment_failed":
		normalized = payment.EventPaymentFailed
	case "checkout.session.expired":
		normalized = payment.EventPaymentExpired
	default:
		writeJSON(w, http.StatusOK, map[string]any{"status": "ignored"})
		return
	}
	obj := ev.Data.Object
	orderID := parseOrderID(obj.Metadata["order_id"])
	if orderID == 0 {
		orderID = parseOrderID(obj.ClientReferenceID)
	}
	if orderID == 0 {
		writeJSON(w, http.StatusOK, map[string]any{"status": "ignored", "reason": "no order_id"})
		return
	}
	webhookURL := obj.Metadata["webhook_url"]
	if webhookURL == "" {
		webhookURL = p.cfg.CoreWebhookURL
	}
	cur := strings.ToUpper(obj.Currency)
	out := payment.NormalizedEvent{
		ID:          ev.ID,
		Type:        normalized,
		OrderID:     orderID,
		Provider:    "stripe",
		ProviderRef: obj.ID,
		AmountCents: obj.AmountTotal,
		Currency:    cur,
		Metadata:    obj.Metadata,
		CreatedAt:   time.Now().UTC().Format(time.RFC3339),
	}
	if err := ForwardNormalized(r.Context(), p.cfg.HTTPClient, webhookURL, p.cfg.CoreWebhookSecret, out); err != nil {
		writeErr(w, http.StatusBadGateway, "could not deliver event to core: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "forwarded"})
}
