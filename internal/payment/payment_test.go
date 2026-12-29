package payment

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/UNITRONIX/OpenTokenizer/internal/billing"
	"github.com/UNITRONIX/OpenTokenizer/internal/config"
	"github.com/UNITRONIX/OpenTokenizer/internal/store"
)

func boolPtr(v bool) *bool { return &v }

func pricePtr(t *testing.T, s string) *config.Price {
	t.Helper()
	p, err := config.ParsePrice(s)
	if err != nil {
		t.Fatal(err)
	}
	return &p
}

func TestSignatureRoundTripAndFailures(t *testing.T) {
	secret := "whsec_test"
	now := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	body := []byte(`{"id":"evt-1","type":"payment.paid"}`)
	header := SignatureHeaderValue(secret, now, body)
	if err := VerifySignature(secret, header, body, now, DefaultSignatureTolerance); err != nil {
		t.Fatalf("valid signature rejected: %v", err)
	}
	if err := VerifySignature(secret, header, body, now.Add(time.Minute), DefaultSignatureTolerance); err != nil {
		t.Errorf("signature within tolerance rejected: %v", err)
	}
	if err := VerifySignature("other", header, body, now, DefaultSignatureTolerance); !errors.Is(err, ErrInvalidSignature) {
		t.Errorf("wrong secret err = %v", err)
	}
	if err := VerifySignature(secret, header, []byte(`{"id":"evt-2"}`), now, DefaultSignatureTolerance); !errors.Is(err, ErrInvalidSignature) {
		t.Errorf("tampered body err = %v", err)
	}
	if err := VerifySignature(secret, header, body, now.Add(10*time.Minute), DefaultSignatureTolerance); !errors.Is(err, ErrInvalidSignature) {
		t.Errorf("expired timestamp err = %v", err)
	}
	for _, bad := range []string{"", "v1=abc", "t=123", "t=notanumber,v1=abc", "garbage"} {
		if err := VerifySignature(secret, bad, body, now, DefaultSignatureTolerance); !errors.Is(err, ErrInvalidSignature) {
			t.Errorf("malformed header %q err = %v", bad, err)
		}
	}
	if err := VerifySignature("", header, body, now, DefaultSignatureTolerance); !errors.Is(err, ErrInvalidSignature) {
		t.Errorf("empty secret err = %v", err)
	}
}

type fakePlugin struct {
	srv      *httptest.Server
	mu       sync.Mutex
	lastReq  CheckoutRequest
	failNext bool
	calls    int
}

func newFakePlugin(t *testing.T) *fakePlugin {
	t.Helper()
	fp := &fakePlugin{}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/health", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer plugin-key" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	})
	mux.HandleFunc("POST /v1/checkouts", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer plugin-key" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		var req CheckoutRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, `{"error":{"message":"bad json"}}`, http.StatusBadRequest)
			return
		}
		fp.mu.Lock()
		fp.lastReq = req
		fp.calls++
		fail := fp.failNext
		fp.mu.Unlock()
		if fail {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":{"message":"provider down"}}`))
			return
		}
		_ = json.NewEncoder(w).Encode(CheckoutResponse{
			CheckoutURL: "https://pay.example.com/checkout/" + req.IdempotencyKey,
			ProviderRef: "ref-" + req.IdempotencyKey,
		})
	})
	fp.srv = httptest.NewServer(mux)
	t.Cleanup(fp.srv.Close)
	return fp
}

func testPaymentEnv(t *testing.T, pluginURL string) (*Service, *store.Store, *billing.Engine, *config.Config) {
	t.Helper()
	cfg := &config.Config{
		Server:  config.ServerConfig{RequestTimeout: config.Duration{Duration: 30 * time.Second}},
		Storage: config.StorageConfig{Driver: "sqlite", Path: filepath.Join(t.TempDir(), "test.db")},
		Billing: config.BillingConfig{
			Unit:          config.BillingUnit{Singular: "Credit", Plural: "Credits"},
			DefaultMethod: "free",
			Methods: map[string]config.MethodConfig{
				"free":          {Enabled: boolPtr(true), SelfService: boolPtr(true), Title: "Free"},
				"credits":       {Enabled: boolPtr(true), Title: "Credits"},
				"pay_per_token": {Enabled: boolPtr(true), Title: "Pay per token"},
			},
			DefaultPrices: config.PriceConfig{Prompt: pricePtr(t, "1"), Completion: pricePtr(t, "2")},
			CreditLots:    config.CreditLotsConfig{Expiry: config.Duration{Duration: 24 * time.Hour}},
		},
		Payments: config.PaymentsConfig{
			Enabled:   true,
			PublicURL: "https://api.example.com",
			Providers: []config.PaymentProviderConfig{{
				Name:          "stub",
				Title:         "Stub Pay",
				Type:          "external",
				URL:           pluginURL,
				APIKey:        "plugin-key",
				WebhookSecret: "whsec_test",
				Currency:      "PLN",
				CreditRate:    pricePtr(t, "1"),
				Enabled:       boolPtr(true),
			}},
		},
	}
	st, err := store.Open(cfg.Storage)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	engine := billing.New(cfg, st, nil)
	return NewService(cfg, st, engine, nil), st, engine, cfg
}

func TestProvidersAndCheckoutValidation(t *testing.T) {
	fp := newFakePlugin(t)
	svc, st, _, cfg := testPaymentEnv(t, fp.srv.URL)
	ctx := context.Background()
	acct, _ := st.CreateAccount(ctx, "buyer@example.com", "h", "Buyer", `{"billing_method":"credits"}`)

	providers := svc.Providers()
	if len(providers) != 1 || providers[0].Name != "stub" || providers[0].Title != "Stub Pay" {
		t.Fatalf("providers = %+v", providers)
	}

	// Top-up checkout computes credits from the provider rate (1000 cents * 1 unit / 100 = 10 units).
	order, url, err := svc.CreateOrderCheckout(ctx, &acct, CheckoutInput{
		Provider: "stub", Kind: "topup", AmountCents: 1000,
		SuccessURL: "https://shop/ok", CancelURL: "https://shop/no",
		Metadata: map[string]string{"cart": "abc"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if order.Status != "pending" || order.Provider != "stub" || order.AmountCents != 1000 || order.Currency != "PLN" {
		t.Fatalf("order = %+v", order)
	}
	if !strings.Contains(order.Metadata, `"credits_micros":10000000`) {
		t.Errorf("order metadata = %s", order.Metadata)
	}
	if url != "https://pay.example.com/checkout/order-"+strconv.FormatInt(order.ID, 10) {
		t.Errorf("checkout url = %q", url)
	}
	fp.mu.Lock()
	got := fp.lastReq
	fp.mu.Unlock()
	if got.OrderID != order.ID || got.AccountID != acct.ID || got.AmountCents != 1000 || got.Currency != "PLN" ||
		got.Kind != "topup" || got.CustomerEmail != "buyer@example.com" ||
		got.WebhookURL != "https://api.example.com/v1/tokenizer/payments/webhook/stub" ||
		got.IdempotencyKey != "order-"+strconv.FormatInt(order.ID, 10) ||
		got.Metadata["order_id"] != strconv.FormatInt(order.ID, 10) || got.Metadata["credits_micros"] != "10000000" ||
		got.Metadata["cart"] != "abc" || got.Metadata["provider"] != "stub" ||
		!strings.Contains(got.Description, "10 Credits") {
		t.Errorf("plugin checkout request = %+v", got)
	}

	// Explicit credits override the rate.
	order2, _, err := svc.CreateOrderCheckout(ctx, &acct, CheckoutInput{
		Provider: "stub", Kind: "topup", AmountCents: 500, Credits: "2.5", Currency: "EUR",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(order2.Metadata, `"credits_micros":2500000`) || order2.Currency != "EUR" {
		t.Errorf("explicit credits order = %+v", order2)
	}

	// Subscription checkout defaults amount and currency from the plan.
	plan, err := st.CreatePlan(ctx, store.Plan{
		Slug: "pro", Name: "Pro", Period: "monthly", Basis: "tokens", TokenQuota: 1000, PriceCents: 1999, Currency: "PLN",
	})
	if err != nil {
		t.Fatal(err)
	}
	subOrder, _, err := svc.CreateOrderCheckout(ctx, &acct, CheckoutInput{Provider: "stub", Kind: "subscription", PlanSlug: "pro"})
	if err != nil {
		t.Fatal(err)
	}
	if subOrder.PlanID != plan.ID || subOrder.AmountCents != 1999 || subOrder.Currency != "PLN" ||
		!strings.Contains(subOrder.Metadata, `"plan_slug":"pro"`) {
		t.Errorf("subscription order = %+v", subOrder)
	}

	// Validation errors.
	_, _, err = svc.CreateOrderCheckout(ctx, &acct, CheckoutInput{Provider: "missing", Kind: "topup", AmountCents: 100})
	if !errors.Is(err, ErrProviderNotFound) {
		t.Errorf("unknown provider err = %v", err)
	}
	_, _, err = svc.CreateOrderCheckout(ctx, &acct, CheckoutInput{Provider: "stub", Kind: "topup", AmountCents: 0})
	if !errors.Is(err, ErrInvalidRequest) {
		t.Errorf("zero amount err = %v", err)
	}
	_, _, err = svc.CreateOrderCheckout(ctx, &acct, CheckoutInput{Provider: "stub", Kind: "topup", AmountCents: 100, Credits: "abc"})
	if !errors.Is(err, ErrInvalidRequest) {
		t.Errorf("bad credits err = %v", err)
	}
	_, _, err = svc.CreateOrderCheckout(ctx, &acct, CheckoutInput{Provider: "stub", Kind: "magic", AmountCents: 100})
	if !errors.Is(err, ErrInvalidRequest) {
		t.Errorf("bad kind err = %v", err)
	}
	_, _, err = svc.CreateOrderCheckout(ctx, &acct, CheckoutInput{Provider: "stub", Kind: "subscription", PlanSlug: "nope"})
	if !errors.Is(err, store.ErrPlanNotFound) {
		t.Errorf("missing plan err = %v", err)
	}
	// A provider without a rate requires explicit credits.
	cfg.Payments.Providers[0].CreditRate = nil
	_, _, err = svc.CreateOrderCheckout(ctx, &acct, CheckoutInput{Provider: "stub", Kind: "topup", AmountCents: 100})
	if !errors.Is(err, ErrInvalidRequest) {
		t.Errorf("missing credits without rate err = %v", err)
	}
	cfg.Payments.Providers[0].CreditRate = pricePtr(t, "1")

	// Plugin failure wraps ErrPluginFailure and marks the order failed.
	fp.mu.Lock()
	fp.failNext = true
	fp.mu.Unlock()
	_, _, err = svc.CreateOrderCheckout(ctx, &acct, CheckoutInput{Provider: "stub", Kind: "topup", AmountCents: 100})
	if !errors.Is(err, ErrPluginFailure) {
		t.Fatalf("plugin failure err = %v", err)
	}
	orders, err := st.ListOrders(ctx, acct.ID, "failed")
	if err != nil || len(orders) != 1 {
		t.Errorf("failed orders = %+v, %v", orders, err)
	}
	fp.mu.Lock()
	fp.failNext = false
	fp.mu.Unlock()

	// Existing pending order checkout (admin/CLI flow).
	existing, err := st.CreateOrder(ctx, store.Order{
		AccountID: acct.ID, Kind: "topup", Provider: "stub", AmountCents: 200, Currency: "PLN",
		Metadata: `{"credits_micros":2000000}`,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, url, err = svc.CreateCheckoutForOrder(ctx, existing.ID, "", "https://shop/ok", "")
	if err != nil || url == "" {
		t.Fatalf("CreateCheckoutForOrder = %q, %v", url, err)
	}
	// A non-pending order cannot be checked out again.
	_, _, err = svc.CreateCheckoutForOrder(ctx, orders[0].ID, "stub", "", "")
	if !errors.Is(err, ErrInvalidRequest) {
		t.Errorf("non-pending checkout err = %v", err)
	}

	// Disabled payments.
	cfg.Payments.Enabled = false
	if got := svc.Providers(); len(got) != 0 {
		t.Errorf("providers while disabled = %+v", got)
	}
	_, _, err = svc.CreateOrderCheckout(ctx, &acct, CheckoutInput{Provider: "stub", Kind: "topup", AmountCents: 100})
	if !errors.Is(err, ErrPaymentsDisabled) {
		t.Errorf("disabled payments err = %v", err)
	}
}

func signedEventBody(t *testing.T, ev NormalizedEvent, secret string, ts time.Time) ([]byte, string) {
	t.Helper()
	body, err := json.Marshal(ev)
	if err != nil {
		t.Fatal(err)
	}
	return body, SignatureHeaderValue(secret, ts, body)
}

func TestWebhookTopupFulfillmentAndIdempotency(t *testing.T) {
	fp := newFakePlugin(t)
	svc, st, _, _ := testPaymentEnv(t, fp.srv.URL)
	ctx := context.Background()
	acct, _ := st.CreateAccount(ctx, "topup@example.com", "h", "", `{"billing_method":"credits"}`)
	order, _, err := svc.CreateOrderCheckout(ctx, &acct, CheckoutInput{Provider: "stub", Kind: "topup", AmountCents: 1000})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	ev := NormalizedEvent{
		ID: "evt-1", Type: EventPaymentPaid, OrderID: order.ID, ProviderRef: "pay-1",
		AmountCents: 1000, Currency: "PLN",
	}
	body, header := signedEventBody(t, ev, "whsec_test", now)

	// Bad signatures are rejected.
	if _, err := svc.HandleWebhook(ctx, "stub", "t=1,v1=deadbeef", body, now); !errors.Is(err, ErrInvalidSignature) {
		t.Errorf("bad signature err = %v", err)
	}
	if _, err := svc.HandleWebhook(ctx, "nope", header, body, now); !errors.Is(err, ErrProviderNotFound) {
		t.Errorf("unknown provider err = %v", err)
	}

	res, err := svc.HandleWebhook(ctx, "stub", header, body, now)
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != store.PaymentStatusProcessed || !res.Applied || res.OrderID != order.ID {
		t.Fatalf("webhook result = %+v", res)
	}
	bal, _ := st.CreditBalance(ctx, acct.ID)
	if bal != 10_000_000 {
		t.Fatalf("balance = %d, want 10000000", bal)
	}
	lots, _ := st.ListCreditLots(ctx, acct.ID)
	if len(lots) != 1 || lots[0].AmountMicros != 10_000_000 || lots[0].ExpiresAt == nil ||
		!lots[0].ExpiresAt.Equal(now.Truncate(time.Second).Add(24*time.Hour)) {
		t.Errorf("credit lot = %+v", lots)
	}
	paidOrder, _ := st.GetOrder(ctx, order.ID)
	if paidOrder.Status != "paid" || paidOrder.ProviderRef != "pay-1" || paidOrder.CompletedAt == nil {
		t.Errorf("paid order = %+v", paidOrder)
	}

	// Duplicate delivery is idempotent (no second top-up).
	res, err = svc.HandleWebhook(ctx, "stub", header, body, now)
	if err != nil || res.Status != store.PaymentStatusDuplicate || res.Applied {
		t.Fatalf("duplicate webhook = %+v, %v", res, err)
	}
	if bal, _ := st.CreditBalance(ctx, acct.ID); bal != 10_000_000 {
		t.Errorf("balance after duplicate = %d", bal)
	}
	// A new event id for the already paid order is ignored.
	ev2 := ev
	ev2.ID = "evt-2"
	body2, header2 := signedEventBody(t, ev2, "whsec_test", now)
	res, err = svc.HandleWebhook(ctx, "stub", header2, body2, now)
	if err != nil || res.Status != store.PaymentStatusIgnored || res.Applied {
		t.Fatalf("second paid event = %+v, %v", res, err)
	}
	if bal, _ := st.CreditBalance(ctx, acct.ID); bal != 10_000_000 {
		t.Errorf("balance after ignored event = %d", bal)
	}

	// Events for unknown orders are recorded as ignored.
	missing := NormalizedEvent{ID: "evt-missing", Type: EventPaymentPaid, OrderID: 999999}
	bodyM, headerM := signedEventBody(t, missing, "whsec_test", now)
	res, err = svc.HandleWebhook(ctx, "stub", headerM, bodyM, now)
	if err != nil || res.Status != store.PaymentStatusIgnored {
		t.Fatalf("missing order event = %+v, %v", res, err)
	}

	// Failed event marks a pending order failed without crediting.
	order2, _, err := svc.CreateOrderCheckout(ctx, &acct, CheckoutInput{Provider: "stub", Kind: "topup", AmountCents: 500})
	if err != nil {
		t.Fatal(err)
	}
	fail := NormalizedEvent{ID: "evt-fail", Type: EventPaymentFailed, OrderID: order2.ID}
	bodyF, headerF := signedEventBody(t, fail, "whsec_test", now)
	res, err = svc.HandleWebhook(ctx, "stub", headerF, bodyF, now)
	if err != nil || res.Status != store.PaymentStatusProcessed || !res.Applied {
		t.Fatalf("failed event = %+v, %v", res, err)
	}
	got2, _ := st.GetOrder(ctx, order2.ID)
	if got2.Status != "failed" {
		t.Errorf("order2 status = %q", got2.Status)
	}
	if bal, _ := st.CreditBalance(ctx, acct.ID); bal != 10_000_000 {
		t.Errorf("balance after failed event = %d", bal)
	}

	// Unsupported event types and invalid events.
	other := NormalizedEvent{ID: "evt-other", Type: "payment.refunded", OrderID: order.ID}
	bodyO, headerO := signedEventBody(t, other, "whsec_test", now)
	if res, err := svc.HandleWebhook(ctx, "stub", headerO, bodyO, now); err != nil || res.Status != store.PaymentStatusIgnored {
		t.Errorf("unsupported event = %+v, %v", res, err)
	}
	badBody := []byte(`{bad`)
	if _, err := svc.HandleWebhook(ctx, "stub", SignatureHeaderValue("whsec_test", now, badBody), badBody, now); !errors.Is(err, ErrInvalidEvent) {
		t.Errorf("invalid JSON err = %v", err)
	}
	badEvent := NormalizedEvent{ID: "", Type: EventPaymentPaid, OrderID: order.ID}
	bodyB, headerB := signedEventBody(t, badEvent, "whsec_test", now)
	if _, err := svc.HandleWebhook(ctx, "stub", headerB, bodyB, now); !errors.Is(err, ErrInvalidEvent) {
		t.Errorf("empty id err = %v", err)
	}

	// A top-up order without credits_micros metadata cannot be fulfilled.
	manual, err := st.CreateOrder(ctx, store.Order{
		AccountID: acct.ID, Kind: "topup", Provider: "stub", AmountCents: 100, Currency: "PLN", Metadata: "{}",
	})
	if err != nil {
		t.Fatal(err)
	}
	evM := NormalizedEvent{ID: "evt-manual", Type: EventPaymentPaid, OrderID: manual.ID}
	bodyMM, headerMM := signedEventBody(t, evM, "whsec_test", now)
	if _, err := svc.HandleWebhook(ctx, "stub", headerMM, bodyMM, now); err == nil {
		t.Errorf("expected error for topup order without credits")
	}
	if got, _ := st.GetOrder(ctx, manual.ID); got.Status != "pending" {
		t.Errorf("manual order must stay pending after failed fulfillment, got %q", got.Status)
	}
}

func TestWebhookSubscriptionActivationAndRenewal(t *testing.T) {
	fp := newFakePlugin(t)
	svc, st, _, _ := testPaymentEnv(t, fp.srv.URL)
	ctx := context.Background()
	acct, _ := st.CreateAccount(ctx, "sub@example.com", "h", "", `{"billing_method":"credits"}`)
	if _, err := st.CreatePlan(ctx, store.Plan{
		Slug: "pro", Name: "Pro", Period: "monthly", Basis: "tokens", TokenQuota: 1000, PriceCents: 1999, Currency: "PLN",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreatePlan(ctx, store.Plan{
		Slug: "basic", Name: "Basic", Period: "monthly", Basis: "tokens", TokenQuota: 100, PriceCents: 499, Currency: "PLN",
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()

	// First paid subscription order activates a new subscription.
	order, _, err := svc.CreateOrderCheckout(ctx, &acct, CheckoutInput{Provider: "stub", Kind: "subscription", PlanSlug: "pro"})
	if err != nil {
		t.Fatal(err)
	}
	paid := NormalizedEvent{ID: "evt-sub-1", Type: EventPaymentPaid, OrderID: order.ID, ProviderRef: "pay-sub-1"}
	body, header := signedEventBody(t, paid, "whsec_test", now)
	res, err := svc.HandleWebhook(ctx, "stub", header, body, now)
	if err != nil || res.Status != store.PaymentStatusProcessed || !res.Applied {
		t.Fatalf("activate webhook = %+v, %v", res, err)
	}
	sub, err := st.GetActiveSubscription(ctx, acct.ID)
	if err != nil || sub == nil {
		t.Fatalf("active subscription = %+v, %v", sub, err)
	}
	firstEnd := sub.CurrentPeriodEnd
	plan, _ := st.GetPlanBySlug(ctx, "pro")
	if sub.PlanID != plan.ID || !sub.AutoRenew {
		t.Errorf("subscription = %+v", sub)
	}
	if !firstEnd.Equal(store.AddPeriod("monthly", sub.CurrentPeriodStart)) {
		t.Errorf("period end = %v, start = %v", firstEnd, sub.CurrentPeriodStart)
	}

	// A second paid order for the same plan renews (extends) the period.
	order2, _, err := svc.CreateOrderCheckout(ctx, &acct, CheckoutInput{Provider: "stub", Kind: "subscription", PlanSlug: "pro"})
	if err != nil {
		t.Fatal(err)
	}
	renew := NormalizedEvent{ID: "evt-sub-2", Type: EventPaymentPaid, OrderID: order2.ID, ProviderRef: "pay-sub-2"}
	body2, header2 := signedEventBody(t, renew, "whsec_test", now)
	res, err = svc.HandleWebhook(ctx, "stub", header2, body2, now)
	if err != nil || !res.Applied || res.Message != "subscription renewed" {
		t.Fatalf("renew webhook = %+v, %v", res, err)
	}
	sub, _ = st.GetActiveSubscription(ctx, acct.ID)
	if !sub.CurrentPeriodEnd.Equal(store.AddPeriod("monthly", firstEnd)) {
		t.Errorf("renewed period end = %v, want %v", sub.CurrentPeriodEnd, store.AddPeriod("monthly", firstEnd))
	}

	// Paying for a different plan cancels the old subscription and activates the new one.
	order3, _, err := svc.CreateOrderCheckout(ctx, &acct, CheckoutInput{Provider: "stub", Kind: "subscription", PlanSlug: "basic"})
	if err != nil {
		t.Fatal(err)
	}
	sw := NormalizedEvent{ID: "evt-sub-3", Type: EventPaymentPaid, OrderID: order3.ID, ProviderRef: "pay-sub-3"}
	body3, header3 := signedEventBody(t, sw, "whsec_test", now)
	res, err = svc.HandleWebhook(ctx, "stub", header3, body3, now)
	if err != nil || !res.Applied || res.Message != "subscription activated" {
		t.Fatalf("switch webhook = %+v, %v", res, err)
	}
	basic, _ := st.GetPlanBySlug(ctx, "basic")
	active, _ := st.GetActiveSubscription(ctx, acct.ID)
	if active == nil || active.PlanID != basic.ID {
		t.Fatalf("active after switch = %+v", active)
	}
	allSubs, _ := st.ListSubscriptions(ctx, acct.ID, "")
	if len(allSubs) != 2 {
		t.Errorf("subscriptions = %+v, want old canceled + new active", allSubs)
	}
}
