package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/UNITRONIX/OpenTokenizer/internal/config"
	"github.com/UNITRONIX/OpenTokenizer/internal/payment"
)

type apiFakePlugin struct {
	srv   *httptest.Server
	mu    sync.Mutex
	last  payment.CheckoutRequest
	auth  string
	calls int
}

func newAPIFakePlugin(t *testing.T) *apiFakePlugin {
	t.Helper()
	p := &apiFakePlugin{}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/health", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	})
	mux.HandleFunc("POST /v1/checkouts", func(w http.ResponseWriter, r *http.Request) {
		var req payment.CheckoutRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, `{"error":{"message":"bad json"}}`, http.StatusBadRequest)
			return
		}
		p.mu.Lock()
		p.last = req
		p.auth = r.Header.Get("Authorization")
		p.calls++
		p.mu.Unlock()
		_ = json.NewEncoder(w).Encode(payment.CheckoutResponse{
			CheckoutURL: fmt.Sprintf("https://pay.example.com/c/%d", req.OrderID),
			ProviderRef: fmt.Sprintf("ref-%d", req.OrderID),
		})
	})
	p.srv = httptest.NewServer(mux)
	t.Cleanup(p.srv.Close)
	return p
}

func paymentTestConfig(pluginURL string) config.PaymentsConfig {
	return config.PaymentsConfig{
		Enabled:   true,
		PublicURL: "https://api.example.com",
		Providers: []config.PaymentProviderConfig{{
			Name:          "stub",
			Title:         "Stub Pay",
			Type:          "external",
			URL:           pluginURL,
			APIKey:        "plugin-secret-key",
			WebhookSecret: "whsec_test",
			Currency:      "PLN",
			CreditRate:    testPriceMust("1"),
			Enabled:       testBoolPtr(true),
		}},
	}
}

func (e *testEnv) doRaw(t *testing.T, method, path string, headers map[string]string, body []byte) (*http.Response, []byte) {
	t.Helper()
	req, err := http.NewRequest(method, e.api.URL+path, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp, data
}

func signedWebhook(t *testing.T, env *testEnv, provider string, ev payment.NormalizedEvent, secret string, ts time.Time) (*http.Response, []byte) {
	t.Helper()
	body, err := json.Marshal(ev)
	if err != nil {
		t.Fatal(err)
	}
	return env.doRaw(t, http.MethodPost, "/v1/tokenizer/payments/webhook/"+provider, map[string]string{
		"Content-Type":          "application/json",
		payment.SignatureHeader: payment.SignatureHeaderValue(secret, ts, body),
	}, body)
}

func TestM6PaymentsCheckoutWebhookAndFulfillment(t *testing.T) {
	plugin := newAPIFakePlugin(t)
	env, admin := newBillingEnv(t, func(cfg *config.Config) {
		cfg.Payments = paymentTestConfig(plugin.srv.URL)
	})

	// Public provider list exposes no secrets.
	resp, raw := env.do(t, http.MethodGet, "/v1/tokenizer/payments/providers", "", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("providers = %d %s", resp.StatusCode, raw)
	}
	var provList struct {
		Enabled   bool `json:"payments_enabled"`
		Providers []struct {
			Name           string `json:"name"`
			Title          string `json:"title"`
			Currency       string `json:"currency"`
			CreditsPerUnit string `json:"credits_per_unit"`
		} `json:"providers"`
	}
	decodeInto(t, raw, &provList)
	if !provList.Enabled || len(provList.Providers) != 1 || provList.Providers[0].Name != "stub" ||
		provList.Providers[0].Title != "Stub Pay" || provList.Providers[0].Currency != "PLN" ||
		provList.Providers[0].CreditsPerUnit != "1" {
		t.Fatalf("providers response = %s", raw)
	}
	for _, secret := range []string{"plugin-secret-key", "whsec_test", plugin.srv.URL} {
		if strings.Contains(string(raw), secret) {
			t.Errorf("providers response leaks %q: %s", secret, raw)
		}
	}

	credits := "credits"
	session, acct := env.registerAccount(t, "buyer@example.com", "secret-password", &credits)

	// Account checkout creates a pending order and returns a checkout URL.
	data := env.mustDo(t, http.MethodPost, "/v1/tokenizer/account/checkout", session, map[string]any{
		"provider": "stub", "kind": "topup", "amount_cents": 500,
		"success_url": "https://shop/ok", "cancel_url": "https://shop/no",
	}, http.StatusCreated)
	var checkout struct {
		Order       orderResponse `json:"order"`
		CheckoutURL string        `json:"checkout_url"`
	}
	decodeInto(t, data, &checkout)
	if checkout.Order.Status != "pending" || checkout.Order.Provider != "stub" ||
		checkout.Order.AmountCents != 500 || checkout.Order.Currency != "PLN" ||
		checkout.CheckoutURL != fmt.Sprintf("https://pay.example.com/c/%d", checkout.Order.ID) {
		t.Fatalf("checkout response = %s", data)
	}
	plugin.mu.Lock()
	sent := plugin.last
	auth := plugin.auth
	plugin.mu.Unlock()
	if auth != "Bearer plugin-secret-key" {
		t.Errorf("plugin auth = %q", auth)
	}
	if sent.OrderID != checkout.Order.ID || sent.Metadata["credits_micros"] != "5000000" ||
		sent.WebhookURL != "https://api.example.com/v1/tokenizer/payments/webhook/stub" ||
		sent.CustomerEmail != "buyer@example.com" || sent.SuccessURL != "https://shop/ok" {
		t.Errorf("plugin checkout request = %+v", sent)
	}

	// Checkout validation errors.
	resp, raw = env.do(t, http.MethodPost, "/v1/tokenizer/account/checkout", session, map[string]any{
		"provider": "missing", "kind": "topup", "amount_cents": 500,
	})
	if resp.StatusCode != http.StatusNotFound || decodeErrorBody(t, raw).Code != "payment_provider_not_found" {
		t.Fatalf("unknown provider checkout = %d %s", resp.StatusCode, raw)
	}
	resp, raw = env.do(t, http.MethodPost, "/v1/tokenizer/account/checkout", session, map[string]any{
		"provider": "stub", "kind": "magic", "amount_cents": 500,
	})
	if resp.StatusCode != http.StatusBadRequest || decodeErrorBody(t, raw).Code != "invalid_request" {
		t.Fatalf("invalid kind checkout = %d %s", resp.StatusCode, raw)
	}
	resp, _ = env.do(t, http.MethodPost, "/v1/tokenizer/account/checkout", "", map[string]any{
		"provider": "stub", "kind": "topup", "amount_cents": 500,
	})
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("checkout without session = %d, want 401", resp.StatusCode)
	}

	// Signed payment.paid webhook credits the account exactly once.
	now := time.Now().UTC()
	ev := payment.NormalizedEvent{
		ID: "evt-1", Type: payment.EventPaymentPaid, OrderID: checkout.Order.ID,
		ProviderRef: "pay-1", AmountCents: 500, Currency: "PLN",
	}
	resp, raw = signedWebhook(t, env, "stub", ev, "whsec_test", now)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("webhook = %d %s", resp.StatusCode, raw)
	}
	var hook struct {
		Status  string `json:"status"`
		Applied bool   `json:"applied"`
		OrderID int64  `json:"order_id"`
	}
	decodeInto(t, raw, &hook)
	if hook.Status != "processed" || !hook.Applied || hook.OrderID != checkout.Order.ID {
		t.Fatalf("webhook response = %s", raw)
	}
	me := env.accountMe(t, session)
	if me.Billing.BalanceMicros != 5_000_000 {
		t.Errorf("balance after payment = %d, want 5000000", me.Billing.BalanceMicros)
	}
	data = env.mustDo(t, http.MethodGet, fmt.Sprintf("/v1/tokenizer/account/orders/%d", checkout.Order.ID), session, nil, http.StatusOK)
	var order orderResponse
	decodeInto(t, data, &order)
	if order.Status != "paid" || order.ProviderRef != "pay-1" || order.CompletedAt == "" {
		t.Errorf("paid order = %s", data)
	}

	// Duplicate delivery is idempotent.
	resp, raw = signedWebhook(t, env, "stub", ev, "whsec_test", now)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"status":"duplicate"`) {
		t.Fatalf("duplicate webhook = %d %s", resp.StatusCode, raw)
	}
	if me := env.accountMe(t, session); me.Billing.BalanceMicros != 5_000_000 {
		t.Errorf("balance after duplicate = %d", me.Billing.BalanceMicros)
	}

	// Signature and payload errors.
	bodyEv, _ := json.Marshal(ev)
	resp, raw = env.doRaw(t, http.MethodPost, "/v1/tokenizer/payments/webhook/stub", map[string]string{
		payment.SignatureHeader: "t=1,v1=deadbeef",
	}, bodyEv)
	if resp.StatusCode != http.StatusUnauthorized || decodeErrorBody(t, raw).Code != "invalid_signature" {
		t.Fatalf("bad signature webhook = %d %s", resp.StatusCode, raw)
	}
	resp, raw = env.doRaw(t, http.MethodPost, "/v1/tokenizer/payments/webhook/stub", map[string]string{
		payment.SignatureHeader: payment.SignatureHeaderValue("whsec_test", now, []byte(`{bad`)),
	}, []byte(`{bad`))
	if resp.StatusCode != http.StatusBadRequest || decodeErrorBody(t, raw).Code != "invalid_payment_event" {
		t.Fatalf("bad event webhook = %d %s", resp.StatusCode, raw)
	}
	resp, raw = env.doRaw(t, http.MethodPost, "/v1/tokenizer/payments/webhook/nope", map[string]string{}, []byte(`{}`))
	if resp.StatusCode != http.StatusNotFound || decodeErrorBody(t, raw).Code != "payment_provider_not_found" {
		t.Fatalf("unknown provider webhook = %d %s", resp.StatusCode, raw)
	}
	// Unsupported event type is acknowledged as ignored.
	other := payment.NormalizedEvent{ID: "evt-other", Type: "payment.refunded", OrderID: checkout.Order.ID}
	resp, raw = signedWebhook(t, env, "stub", other, "whsec_test", now)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"status":"ignored"`) {
		t.Fatalf("unsupported event = %d %s", resp.StatusCode, raw)
	}

	// Another account cannot read the order.
	otherSession, _ := env.registerAccount(t, "other@example.com", "secret-password", nil)
	resp, _ = env.do(t, http.MethodGet, fmt.Sprintf("/v1/tokenizer/account/orders/%d", checkout.Order.ID), otherSession, nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("foreign order = %d, want 404", resp.StatusCode)
	}
	_ = acct

	// Subscription checkout + webhook activation.
	data = env.mustDo(t, http.MethodPost, "/v1/tokenizer/plans", admin, map[string]any{
		"slug": "pro", "name": "Pro", "period": "monthly", "basis": "tokens",
		"token_quota": 1000, "price_cents": 1999, "currency": "PLN",
	}, http.StatusCreated)
	data = env.mustDo(t, http.MethodPost, "/v1/tokenizer/account/checkout", session, map[string]any{
		"provider": "stub", "kind": "subscription", "plan_slug": "pro",
		"success_url": "https://shop/ok", "cancel_url": "https://shop/no",
	}, http.StatusCreated)
	decodeInto(t, data, &checkout)
	if checkout.Order.Kind != "subscription" || checkout.Order.AmountCents != 1999 {
		t.Fatalf("subscription checkout = %s", data)
	}
	subEv := payment.NormalizedEvent{ID: "evt-sub-1", Type: payment.EventPaymentPaid, OrderID: checkout.Order.ID}
	resp, raw = signedWebhook(t, env, "stub", subEv, "whsec_test", now)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"applied":true`) {
		t.Fatalf("subscription webhook = %d %s", resp.StatusCode, raw)
	}
	me = env.accountMe(t, session)
	if me.Billing.Subscription == nil || me.Billing.Subscription.PlanSlug != "pro" || me.Billing.Subscription.Status != "active" {
		t.Errorf("subscription after payment = %+v", me.Billing.Subscription)
	}

	// Admin checkout for an existing pending order, events, health.
	data = env.mustDo(t, http.MethodPost, "/v1/tokenizer/orders", admin, map[string]any{
		"account_id": acct.ID, "kind": "topup", "amount_cents": 200, "currency": "PLN",
		"metadata": map[string]any{"credits_micros": 2000000},
	}, http.StatusCreated)
	var manual orderResponse
	decodeInto(t, data, &manual)
	data = env.mustDo(t, http.MethodPost, fmt.Sprintf("/v1/tokenizer/orders/%d/checkout", manual.ID), admin,
		map[string]any{"provider": "stub", "success_url": "https://shop/ok"}, http.StatusOK)
	var adminCheckout struct {
		OrderID     int64  `json:"order"`
		CheckoutURL string `json:"checkout_url"`
	}
	var adminCheckoutRaw struct {
		CheckoutURL string `json:"checkout_url"`
	}
	decodeInto(t, data, &adminCheckoutRaw)
	if adminCheckoutRaw.CheckoutURL != fmt.Sprintf("https://pay.example.com/c/%d", manual.ID) {
		t.Errorf("admin checkout = %s", data)
	}
	_ = adminCheckout
	env.mustDo(t, http.MethodPatch, fmt.Sprintf("/v1/tokenizer/orders/%d", manual.ID), admin,
		map[string]any{"status": "canceled"}, http.StatusOK)
	resp, raw = env.do(t, http.MethodPost, fmt.Sprintf("/v1/tokenizer/orders/%d/checkout", manual.ID), admin,
		map[string]any{"provider": "stub"})
	if resp.StatusCode != http.StatusBadRequest || decodeErrorBody(t, raw).Code != "invalid_request" {
		t.Fatalf("checkout non-pending order = %d %s", resp.StatusCode, raw)
	}
	var events struct {
		Data []paymentEventResponse `json:"data"`
	}
	decodeInto(t, env.mustDo(t, http.MethodGet, "/v1/tokenizer/payments/events?order_id="+fmt.Sprint(checkout.Order.ID), admin, nil, http.StatusOK), &events)
	if len(events.Data) != 1 || events.Data[0].EventID != "evt-sub-1" || events.Data[0].Status != "processed" ||
		events.Data[0].Provider != "stub" || events.Data[0].Payload == "" {
		t.Errorf("payment events = %+v", events.Data)
	}
	resp, _ = env.do(t, http.MethodGet, "/v1/tokenizer/payments/events", env.token, nil)
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("non-admin events = %d, want 403", resp.StatusCode)
	}
	data = env.mustDo(t, http.MethodGet, "/v1/tokenizer/payments/health", admin, nil, http.StatusOK)
	if !strings.Contains(string(data), `"status":"ok"`) || !strings.Contains(string(data), `"stub":"ok"`) {
		t.Errorf("payments health = %s", data)
	}
}

func TestM6PaymentsDisabled(t *testing.T) {
	env, _ := newBillingEnv(t, nil)

	data := env.mustDo(t, http.MethodGet, "/v1/tokenizer/payments/providers", "", nil, http.StatusOK)
	if !strings.Contains(string(data), `"payments_enabled":false`) || !strings.Contains(string(data), `"providers":[]`) {
		t.Errorf("providers when disabled = %s", data)
	}
	env.registerAccount(t, "a@example.com", "secret-password", nil)
	session := loginToken(t, env, "a@example.com", "secret-password")
	resp, raw := env.do(t, http.MethodPost, "/v1/tokenizer/account/checkout", session, map[string]any{
		"provider": "stub", "kind": "topup", "amount_cents": 100,
	})
	if resp.StatusCode != http.StatusBadRequest || decodeErrorBody(t, raw).Code != "payments_disabled" {
		t.Fatalf("checkout while disabled = %d %s", resp.StatusCode, raw)
	}
	resp, raw = env.doRaw(t, http.MethodPost, "/v1/tokenizer/payments/webhook/stub", map[string]string{}, []byte(`{}`))
	if resp.StatusCode != http.StatusNotFound || decodeErrorBody(t, raw).Code != "payment_provider_not_found" {
		t.Fatalf("webhook while disabled = %d %s", resp.StatusCode, raw)
	}
}
