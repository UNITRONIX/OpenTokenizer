package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/UNITRONIX/OpenTokenizer/internal/config"
)

func loginToken(t *testing.T, env *testEnv, email, password string) string {
	t.Helper()
	data := env.mustDo(t, http.MethodPost, "/v1/tokenizer/auth/login", "", map[string]any{
		"email": email, "password": password,
	}, http.StatusOK)
	var out struct {
		Token string `json:"token"`
	}
	decodeInto(t, data, &out)
	if out.Token == "" {
		t.Fatal("login returned no token")
	}
	return out.Token
}

func TestM5bTopupLotsUsageExports(t *testing.T) {
	env, admin := newBillingEnv(t, func(cfg *config.Config) {
		cfg.Billing.CreditLots.Expiry = config.Duration{Duration: 720 * time.Hour}
	})

	data := env.mustDo(t, http.MethodPost, "/v1/tokenizer/accounts", admin, map[string]any{
		"email": "lots@example.com", "password": "secret-password",
		"billing": map[string]any{"billing_method": "credits"},
	}, http.StatusCreated)
	var acct adminAccountDetailResp
	decodeInto(t, data, &acct)
	id := acct.Account.ID

	// Top-up with the configured expiry creates a lot and reports expires_at.
	data = env.mustDo(t, http.MethodPost, fmt.Sprintf("/v1/tokenizer/accounts/%d/credits", id), admin,
		map[string]any{"kind": "topup", "amount": "5", "note": "promo"}, http.StatusCreated)
	var topup struct {
		Balance       string `json:"balance"`
		BalanceMicros int64  `json:"balance_micros"`
		ExpiresAt     string `json:"expires_at"`
	}
	decodeInto(t, data, &topup)
	if topup.Balance != "5" || topup.ExpiresAt == "" {
		t.Fatalf("topup with configured expiry = %s", data)
	}
	if exp, err := time.Parse(time.RFC3339, topup.ExpiresAt); err != nil {
		t.Errorf("topup expires_at = %q: %v", topup.ExpiresAt, err)
	} else if d := time.Until(exp); d < 719*time.Hour || d > 721*time.Hour {
		t.Errorf("configured 720h expiry produced %v from now", d)
	}

	// Explicit expires_in overrides the configured expiry.
	data = env.mustDo(t, http.MethodPost, fmt.Sprintf("/v1/tokenizer/accounts/%d/credits", id), admin,
		map[string]any{"kind": "topup", "amount": "1", "expires_in": "2h"}, http.StatusCreated)
	var shortTopup struct {
		ExpiresAt string `json:"expires_at"`
	}
	decodeInto(t, data, &shortTopup)
	exp, err := time.Parse(time.RFC3339, shortTopup.ExpiresAt)
	if err != nil {
		t.Fatalf("expires_at = %q: %v", shortTopup.ExpiresAt, err)
	}
	if d := time.Until(exp); d < 90*time.Minute || d > 130*time.Minute {
		t.Errorf("expires_in 2h produced %v from now", d)
	}

	// Invalid expiry inputs are rejected.
	for _, body := range []map[string]any{
		{"kind": "topup", "amount": "1", "expires_in": "soon"},
		{"kind": "topup", "amount": "1", "expires_at": "2001-01-01T00:00:00Z"},
	} {
		resp, raw := env.do(t, http.MethodPost, fmt.Sprintf("/v1/tokenizer/accounts/%d/credits", id), admin, body)
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("bad expiry %v = %d %s", body, resp.StatusCode, raw)
		}
	}

	// Lots are visible through the admin and account APIs.
	var lots struct {
		Data []struct {
			AmountMicros    int64  `json:"amount_micros"`
			RemainingMicros int64  `json:"remaining_micros"`
			ExpiresAt       string `json:"expires_at"`
			Expired         bool   `json:"expired"`
		} `json:"data"`
	}
	decodeInto(t, env.mustDo(t, http.MethodGet, fmt.Sprintf("/v1/tokenizer/accounts/%d/credit-lots", id), admin, nil, http.StatusOK), &lots)
	if len(lots.Data) != 2 || lots.Data[0].AmountMicros != 5_000_000 || lots.Data[0].Expired {
		t.Fatalf("admin lots = %+v", lots.Data)
	}
	if lots.Data[0].ExpiresAt == "" || lots.Data[1].ExpiresAt == "" {
		t.Errorf("lots missing expires_at: %+v", lots.Data)
	}
	session := loginToken(t, env, "lots@example.com", "secret-password")
	decodeInto(t, env.mustDo(t, http.MethodGet, "/v1/tokenizer/account/credit-lots", session, nil, http.StatusOK), &lots)
	if len(lots.Data) != 2 {
		t.Errorf("account lots = %+v", lots.Data)
	}

	// Chat once so usage and ledger exist for exports.
	data = env.mustDo(t, http.MethodPost, fmt.Sprintf("/v1/tokenizer/accounts/%d/keys", id), admin,
		map[string]any{"name": "app"}, http.StatusCreated)
	var key keyCreatedResp
	decodeInto(t, data, &key)
	env.mustDo(t, http.MethodPost, "/v1/chat/completions", key.Key, chatBody("qwen3-30b", false), http.StatusOK)

	// Reservation must be released after the request completes.
	_, reserved, err := env.app.Store.AvailableCredit(context.Background(), id, time.Now().UTC())
	if err != nil || reserved != 0 {
		t.Errorf("reserved after chat = %d, %v; want 0", reserved, err)
	}

	// Ledger CSV export.
	resp, raw := env.do(t, http.MethodGet, "/v1/tokenizer/account/ledger?format=csv", session, nil)
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/csv") {
		t.Fatalf("ledger csv = %d %q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	if !strings.Contains(string(raw), "kind,amount,amount_micros") || !strings.Contains(string(raw), "usage_consume") {
		t.Errorf("ledger csv content = %s", raw)
	}
	resp, raw = env.do(t, http.MethodGet, fmt.Sprintf("/v1/tokenizer/accounts/%d/ledger?format=csv", id), admin, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), "usage_consume") {
		t.Errorf("admin ledger csv = %d %s", resp.StatusCode, raw)
	}

	// Usage report JSON and CSV.
	data = env.mustDo(t, http.MethodGet, "/v1/tokenizer/account/usage", session, nil, http.StatusOK)
	var report struct {
		By   string `json:"by"`
		Data []struct {
			ModelID          string `json:"model_id"`
			Requests         int64  `json:"requests"`
			PromptTokens     int64  `json:"prompt_tokens"`
			CompletionTokens int64  `json:"completion_tokens"`
			CostMicros       int64  `json:"cost_micros"`
		} `json:"data"`
		Totals struct {
			Requests   int64 `json:"requests"`
			CostMicros int64 `json:"cost_micros"`
		} `json:"totals"`
	}
	decodeInto(t, data, &report)
	if report.By != "model" || len(report.Data) != 1 || report.Totals.Requests != 1 || report.Totals.CostMicros != 25 {
		t.Fatalf("account usage report = %s", data)
	}
	if report.Data[0].ModelID != "qwen3-30b" || report.Data[0].PromptTokens != 11 || report.Data[0].CompletionTokens != 7 {
		t.Errorf("usage row = %+v", report.Data[0])
	}
	resp, raw = env.do(t, http.MethodGet, "/v1/tokenizer/usage?account_id="+fmt.Sprint(id)+"&by=day", admin, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"by":"day"`) {
		t.Fatalf("admin usage by day = %d %s", resp.StatusCode, raw)
	}
	resp, raw = env.do(t, http.MethodGet, "/v1/tokenizer/accounts/"+fmt.Sprint(id)+"/usage?format=csv", admin, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), "model_id,provider,requests") {
		t.Errorf("admin usage csv = %d %s", resp.StatusCode, raw)
	}
	// Bad filters.
	resp, _ = env.do(t, http.MethodGet, "/v1/tokenizer/account/usage?by=week", session, nil)
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("invalid by = %d, want 400", resp.StatusCode)
	}
	resp, _ = env.do(t, http.MethodGet, "/v1/tokenizer/usage", env.token, nil)
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("non-admin usage = %d, want 403", resp.StatusCode)
	}
}

func TestM5bStricterPrecheckAndUnpaidLimit(t *testing.T) {
	env, admin := newBillingEnv(t, func(cfg *config.Config) {
		limit := testPriceMust("0.0001") // 100 micros
		cfg.Billing.Limits.MaxUnpaidBalance = limit
	})

	// A credits account with a positive but too small balance is blocked
	// before the provider call (estimate: 8192 output tokens * 2 micros).
	data := env.mustDo(t, http.MethodPost, "/v1/tokenizer/accounts", admin, map[string]any{
		"email": "tiny@example.com", "password": "secret-password",
		"billing": map[string]any{"billing_method": "credits"},
	}, http.StatusCreated)
	var tiny adminAccountDetailResp
	decodeInto(t, data, &tiny)
	env.mustDo(t, http.MethodPost, fmt.Sprintf("/v1/tokenizer/accounts/%d/credits", tiny.Account.ID), admin,
		map[string]any{"kind": "topup", "amount": "0.001"}, http.StatusCreated)
	data = env.mustDo(t, http.MethodPost, fmt.Sprintf("/v1/tokenizer/accounts/%d/keys", tiny.Account.ID), admin,
		map[string]any{"name": "app"}, http.StatusCreated)
	var tinyKey keyCreatedResp
	decodeInto(t, data, &tinyKey)
	resp, raw := env.do(t, http.MethodPost, "/v1/chat/completions", tinyKey.Key, chatBody("qwen3-30b", false))
	if resp.StatusCode != http.StatusPaymentRequired || decodeErrorBody(t, raw).Code != "insufficient_credits" {
		t.Fatalf("tiny balance chat = %d %s", resp.StatusCode, raw)
	}
	if env.upstream.lastRequestBody() != nil {
		t.Error("provider must not be called when the estimate exceeds the balance")
	}
	// A request that explicitly caps output tokens at 10 fits the balance.
	small := chatBody("qwen3-30b", false)
	small["max_tokens"] = 10
	env.mustDo(t, http.MethodPost, "/v1/chat/completions", tinyKey.Key, small, http.StatusOK)

	// pay_per_token with an unpaid limit: a request larger than the limit is rejected.
	data = env.mustDo(t, http.MethodPost, "/v1/tokenizer/accounts", admin, map[string]any{
		"email": "pp@example.com", "password": "secret-password",
		"billing": map[string]any{"billing_method": "pay_per_token"},
	}, http.StatusCreated)
	var pp adminAccountDetailResp
	decodeInto(t, data, &pp)
	data = env.mustDo(t, http.MethodPost, fmt.Sprintf("/v1/tokenizer/accounts/%d/keys", pp.Account.ID), admin,
		map[string]any{"name": "app"}, http.StatusCreated)
	var ppKey keyCreatedResp
	decodeInto(t, data, &ppKey)
	resp, raw = env.do(t, http.MethodPost, "/v1/chat/completions", ppKey.Key, chatBody("qwen3-30b", false))
	if resp.StatusCode != http.StatusPaymentRequired || decodeErrorBody(t, raw).Code != "credit_limit_exceeded" {
		t.Fatalf("pay_per_token over limit = %d %s", resp.StatusCode, raw)
	}
	// The same account with a small output cap stays within the limit.
	env.mustDo(t, http.MethodPost, "/v1/chat/completions", ppKey.Key, small, http.StatusOK)
	bal, _ := env.app.Store.CreditBalance(context.Background(), pp.Account.ID)
	ledger := env.accountLedger(t, loginToken(t, env, "pp@example.com", "secret-password"))
	if len(ledger.Data) == 0 || ledger.Data[0].Kind != "usage_charge" {
		t.Errorf("pay_per_token ledger = %+v (balance %d)", ledger.Data, bal)
	}
}

func TestM5bInvoicesOrdersAndAlerts(t *testing.T) {
	low := testPriceMust("5")
	env, admin := newBillingEnv(t, func(cfg *config.Config) {
		cfg.Billing.Alerts = config.BillingAlertsConfig{
			Enabled:                  true,
			LowBalance:               low,
			SubscriptionUsagePercent: 80,
		}
	})

	data := env.mustDo(t, http.MethodPost, "/v1/tokenizer/accounts", admin, map[string]any{
		"email": "inv@example.com", "password": "secret-password",
		"billing": map[string]any{"billing_method": "credits"},
	}, http.StatusCreated)
	var acct adminAccountDetailResp
	decodeInto(t, data, &acct)
	id := acct.Account.ID
	env.mustDo(t, http.MethodPost, fmt.Sprintf("/v1/tokenizer/accounts/%d/credits", id), admin,
		map[string]any{"kind": "topup", "amount": "5"}, http.StatusCreated)
	data = env.mustDo(t, http.MethodPost, fmt.Sprintf("/v1/tokenizer/accounts/%d/keys", id), admin,
		map[string]any{"name": "app"}, http.StatusCreated)
	var key keyCreatedResp
	decodeInto(t, data, &key)
	env.mustDo(t, http.MethodPost, "/v1/chat/completions", key.Key, chatBody("qwen3-30b", false), http.StatusOK)
	session := loginToken(t, env, "inv@example.com", "secret-password")

	// Invoices: generate for the current month from usage and top-ups.
	period := time.Now().UTC().Format("2006-01")
	data = env.mustDo(t, http.MethodPost, "/v1/tokenizer/invoices", admin, map[string]any{
		"account_id": id, "period": period,
	}, http.StatusCreated)
	var inv invoiceResponse
	decodeInto(t, data, &inv)
	if inv.Number == "" || inv.TotalMicros != 25 || len(inv.Lines) != 2 || inv.Status != "issued" {
		t.Fatalf("created invoice = %s", data)
	}
	if inv.Lines[0].ModelID != "qwen3-30b" || inv.Lines[0].AmountMicros != 25 || inv.Lines[1].AmountMicros != 5_000_000 {
		t.Errorf("invoice lines = %+v", inv.Lines)
	}
	// Duplicate generation conflicts.
	resp, raw := env.do(t, http.MethodPost, "/v1/tokenizer/invoices", admin, map[string]any{
		"account_id": id, "period": period,
	})
	if resp.StatusCode != http.StatusConflict || decodeErrorBody(t, raw).Code != "invoice_exists" {
		t.Fatalf("duplicate invoice = %d %s", resp.StatusCode, raw)
	}
	// Validation errors.
	for _, body := range []map[string]any{
		{"account_id": id, "period": "2026/01"},
		{"account_id": id, "period_start": "2026-02-01", "period_end": "2026-01-01"},
		{"account_id": 999999, "period": period},
		{"period": period},
	} {
		resp, _ = env.do(t, http.MethodPost, "/v1/tokenizer/invoices", admin, body)
		if resp.StatusCode != http.StatusBadRequest && resp.StatusCode != http.StatusNotFound {
			t.Errorf("invalid invoice %v = %d", body, resp.StatusCode)
		}
	}
	// Account and admin listing + CSV export.
	data = env.mustDo(t, http.MethodGet, "/v1/tokenizer/account/invoices", session, nil, http.StatusOK)
	var invList struct {
		Data []invoiceResponse `json:"data"`
	}
	decodeInto(t, data, &invList)
	if len(invList.Data) != 1 || invList.Data[0].ID != inv.ID {
		t.Fatalf("account invoices = %s", data)
	}
	env.mustDo(t, http.MethodGet, fmt.Sprintf("/v1/tokenizer/account/invoices/%d", inv.ID), session, nil, http.StatusOK)
	resp, raw = env.do(t, http.MethodGet, fmt.Sprintf("/v1/tokenizer/account/invoices/%d?format=csv", inv.ID), session, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), "description,model_id,quantity,unit") {
		t.Errorf("invoice csv = %d %s", resp.StatusCode, raw)
	}
	resp, raw = env.do(t, http.MethodGet, "/v1/tokenizer/invoices?account_id="+fmt.Sprint(id)+"&format=csv", admin, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), inv.Number) {
		t.Errorf("invoice list csv = %d %s", resp.StatusCode, raw)
	}
	env.mustDo(t, http.MethodGet, fmt.Sprintf("/v1/tokenizer/invoices/%d", inv.ID), admin, nil, http.StatusOK)
	// Another account cannot read the invoice.
	otherSession, other := env.registerAccount(t, "other@example.com", "secret-password", nil)
	resp, _ = env.do(t, http.MethodGet, fmt.Sprintf("/v1/tokenizer/account/invoices/%d", inv.ID), otherSession, nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("foreign invoice = %d, want 404", resp.StatusCode)
	}

	// Orders: create a subscription checkout order, pay it, reject re-transition.
	data = env.mustDo(t, http.MethodPost, "/v1/tokenizer/plans", admin, map[string]any{
		"slug": "pro", "name": "Pro", "period": "monthly", "basis": "tokens", "token_quota": 1000,
		"price_cents": 1999, "currency": "PLN",
	}, http.StatusCreated)
	var plan struct {
		ID int64 `json:"id"`
	}
	decodeInto(t, data, &plan)
	data = env.mustDo(t, http.MethodPost, "/v1/tokenizer/orders", admin, map[string]any{
		"account_id": id, "kind": "subscription", "plan_slug": "pro", "provider": "stub",
		"metadata": map[string]any{"checkout": "c1"},
	}, http.StatusCreated)
	var order orderResponse
	decodeInto(t, data, &order)
	if order.Status != "pending" || order.PlanID == nil || *order.PlanID != plan.ID || order.AmountCents != 1999 || order.Currency != "PLN" {
		t.Fatalf("created order = %s", data)
	}
	data = env.mustDo(t, http.MethodPost, "/v1/tokenizer/orders", admin, map[string]any{
		"account_id": id, "kind": "topup", "amount_cents": 500, "currency": "PLN",
	}, http.StatusCreated)
	var topupOrder orderResponse
	decodeInto(t, data, &topupOrder)
	if topupOrder.Kind != "topup" || topupOrder.AmountCents != 500 {
		t.Fatalf("topup order = %s", data)
	}
	for _, body := range []map[string]any{
		{"account_id": id, "kind": "magic"},
		{"account_id": id, "kind": "topup"},
		{"account_id": 999999, "kind": "topup", "amount_cents": 100},
		{"account_id": id, "kind": "subscription"},
	} {
		resp, _ = env.do(t, http.MethodPost, "/v1/tokenizer/orders", admin, body)
		if resp.StatusCode != http.StatusBadRequest && resp.StatusCode != http.StatusNotFound {
			t.Errorf("invalid order %v = %d", body, resp.StatusCode)
		}
	}
	data = env.mustDo(t, http.MethodPatch, fmt.Sprintf("/v1/tokenizer/orders/%d", order.ID), admin, map[string]any{
		"status": "paid", "provider_ref": "pay-123",
	}, http.StatusOK)
	decodeInto(t, data, &order)
	if order.Status != "paid" || order.ProviderRef != "pay-123" || order.CompletedAt == "" {
		t.Fatalf("paid order = %s", data)
	}
	resp, raw = env.do(t, http.MethodPatch, fmt.Sprintf("/v1/tokenizer/orders/%d", order.ID), admin, map[string]any{
		"status": "canceled",
	})
	if resp.StatusCode != http.StatusConflict || decodeErrorBody(t, raw).Code != "invalid_order_status" {
		t.Fatalf("re-transition order = %d %s", resp.StatusCode, raw)
	}
	resp, _ = env.do(t, http.MethodPatch, fmt.Sprintf("/v1/tokenizer/orders/%d", order.ID), admin, map[string]any{
		"status": "weird",
	})
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("invalid status patch = %d, want 400", resp.StatusCode)
	}
	env.mustDo(t, http.MethodGet, fmt.Sprintf("/v1/tokenizer/orders/%d", order.ID), admin, nil, http.StatusOK)
	resp, _ = env.do(t, http.MethodGet, "/v1/tokenizer/orders/9999", admin, nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("missing order = %d, want 404", resp.StatusCode)
	}
	data = env.mustDo(t, http.MethodGet, "/v1/tokenizer/orders?account_id="+fmt.Sprint(id)+"&status=pending", admin, nil, http.StatusOK)
	var orderList struct {
		Data []orderResponse `json:"data"`
	}
	decodeInto(t, data, &orderList)
	if len(orderList.Data) != 1 || orderList.Data[0].ID != topupOrder.ID {
		t.Errorf("pending orders = %s", data)
	}
	data = env.mustDo(t, http.MethodGet, "/v1/tokenizer/account/orders", session, nil, http.StatusOK)
	decodeInto(t, data, &orderList)
	if len(orderList.Data) != 2 {
		t.Errorf("account orders = %s", data)
	}
	// Other account only sees its own orders.
	data = env.mustDo(t, http.MethodGet, "/v1/tokenizer/account/orders", otherSession, nil, http.StatusOK)
	decodeInto(t, data, &orderList)
	if len(orderList.Data) != 0 {
		t.Errorf("other account orders = %+v", orderList.Data)
	}
	_ = other

	// Maintenance creates the low-balance alert (balance 5 units minus usage <= 5).
	resp, raw = env.do(t, http.MethodPost, "/v1/tokenizer/billing/maintenance", env.token, nil)
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("non-admin maintenance = %d, want 403", resp.StatusCode)
	}
	data = env.mustDo(t, http.MethodPost, "/v1/tokenizer/billing/maintenance", admin, nil, http.StatusOK)
	var maint struct {
		AlertsCreated int    `json:"alerts_created"`
		AlertsCleared int    `json:"alerts_cleared"`
		Expired       string `json:"expired"`
	}
	decodeInto(t, data, &maint)
	if maint.AlertsCreated < 1 {
		t.Fatalf("maintenance = %s", data)
	}
	var alerts struct {
		Data []alertResponse `json:"data"`
	}
	decodeInto(t, env.mustDo(t, http.MethodGet, "/v1/tokenizer/alerts?account_id="+fmt.Sprint(id), admin, nil, http.StatusOK), &alerts)
	if len(alerts.Data) != 1 || alerts.Data[0].Kind != "low_balance" || alerts.Data[0].Message == "" {
		t.Fatalf("admin alerts = %+v", alerts.Data)
	}
	decodeInto(t, env.mustDo(t, http.MethodGet, "/v1/tokenizer/account/alerts", session, nil, http.StatusOK), &alerts)
	if len(alerts.Data) != 1 {
		t.Errorf("account alerts = %+v", alerts.Data)
	}
	// Topping up clears the alert on the next maintenance pass.
	env.mustDo(t, http.MethodPost, fmt.Sprintf("/v1/tokenizer/accounts/%d/credits", id), admin,
		map[string]any{"kind": "topup", "amount": "10"}, http.StatusCreated)
	data = env.mustDo(t, http.MethodPost, "/v1/tokenizer/billing/maintenance", admin, nil, http.StatusOK)
	decodeInto(t, data, &maint)
	if maint.AlertsCleared != 1 {
		t.Errorf("maintenance after topup = %s", data)
	}
	decodeInto(t, env.mustDo(t, http.MethodGet, "/v1/tokenizer/account/alerts", session, nil, http.StatusOK), &alerts)
	if len(alerts.Data) != 0 {
		t.Errorf("alerts after topup = %+v", alerts.Data)
	}
	// Metadata is returned as JSON on order show.
	data = env.mustDo(t, http.MethodGet, fmt.Sprintf("/v1/tokenizer/orders/%d", topupOrder.ID), admin, nil, http.StatusOK)
	var rawOrder map[string]any
	if err := json.Unmarshal(data, &rawOrder); err != nil {
		t.Fatal(err)
	}
	if rawOrder["kind"] != "topup" || rawOrder["status"] != "pending" {
		t.Errorf("order json = %s", data)
	}
}
