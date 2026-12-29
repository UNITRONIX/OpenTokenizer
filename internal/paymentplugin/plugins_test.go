package paymentplugin

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/UNITRONIX/OpenTokenizer/internal/payment"
)

func pluginPostJSON(t *testing.T, url string, body any, headers map[string]string) (int, []byte) {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, data
}

func TestStripePluginCheckoutAndWebhook(t *testing.T) {
	var (
		mu       sync.Mutex
		lastForm url.Values
		lastAuth string
		lastIdem string
	)
	stripeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/checkout/sessions" {
			http.NotFound(w, r)
			return
		}
		if err := r.ParseForm(); err != nil {
			t.Errorf("parse stripe form: %v", err)
		}
		mu.Lock()
		lastForm = r.PostForm
		lastAuth = r.Header.Get("Authorization")
		lastIdem = r.Header.Get("Idempotency-Key")
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":  "cs_test_1",
			"url": "https://checkout.stripe.com/c/pay/cs_test_1",
		})
	}))
	defer stripeSrv.Close()

	var (
		coreMu     sync.Mutex
		coreCalls  int
		coreBody   []byte
		coreHeader string
		coreStatus = http.StatusOK
	)
	coreSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		coreMu.Lock()
		coreCalls++
		coreBody = body
		coreHeader = r.Header.Get(payment.SignatureHeader)
		status := coreStatus
		coreMu.Unlock()
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"status":"processed"}`))
	}))
	defer coreSrv.Close()

	plugin := httptest.NewServer(NewStripeHandler(StripeConfig{
		SecretKey:         "sk_test_123",
		WebhookSecret:     "whsec_stripe",
		CoreWebhookSecret: "core_secret",
		CoreWebhookURL:    coreSrv.URL + "/v1/tokenizer/payments/webhook/stripe",
		APIBase:           stripeSrv.URL,
		HTTPClient:        stripeSrv.Client(),
	}))
	defer plugin.Close()

	// Health.
	resp, err := http.Get(plugin.URL + "/v1/health")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("health = %v, %v", resp, err)
	}
	resp.Body.Close()

	// One-off top-up checkout.
	status, data := pluginPostJSON(t, plugin.URL+"/v1/checkouts", payment.CheckoutRequest{
		OrderID: 7, Kind: "topup", AccountID: 1, AmountCents: 1200, Currency: "PLN",
		Description: "Top up 2 Credits", CustomerEmail: "u@example.com",
		SuccessURL: "https://shop/ok", CancelURL: "https://shop/no",
		Metadata:       map[string]string{"order_id": "7", "credits_micros": "2000000", "cart": "x"},
		WebhookURL:     coreSrv.URL + "/v1/tokenizer/payments/webhook/stripe",
		IdempotencyKey: "order-7",
	}, nil)
	if status != http.StatusOK {
		t.Fatalf("stripe checkout = %d %s", status, data)
	}
	var out payment.CheckoutResponse
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatal(err)
	}
	if out.CheckoutURL != "https://checkout.stripe.com/c/pay/cs_test_1" || out.ProviderRef != "cs_test_1" {
		t.Fatalf("stripe checkout response = %+v", out)
	}
	mu.Lock()
	form := lastForm
	auth := lastAuth
	idem := lastIdem
	mu.Unlock()
	if auth != "Bearer sk_test_123" || idem != "order-7" {
		t.Errorf("stripe headers auth=%q idem=%q", auth, idem)
	}
	if form.Get("mode") != "payment" || form.Get("success_url") != "https://shop/ok" || form.Get("cancel_url") != "https://shop/no" ||
		form.Get("client_reference_id") != "7" || form.Get("customer_email") != "u@example.com" ||
		form.Get("metadata[order_id]") != "7" || form.Get("metadata[credits_micros]") != "2000000" ||
		form.Get("metadata[cart]") != "x" || form.Get("metadata[webhook_url]") == "" ||
		form.Get("line_items[0][price_data][unit_amount]") != "1200" ||
		form.Get("line_items[0][price_data][currency]") != "pln" ||
		form.Get("line_items[0][price_data][product_data][name]") != "Top up 2 Credits" {
		t.Errorf("stripe form = %v", form)
	}

	// Subscription checkout with an explicit Stripe price id.
	status, data = pluginPostJSON(t, plugin.URL+"/v1/checkouts", payment.CheckoutRequest{
		OrderID: 8, Kind: "subscription", AccountID: 1, AmountCents: 1999, Currency: "PLN",
		SuccessURL: "https://shop/ok", CancelURL: "https://shop/no",
		Metadata: map[string]string{"order_id": "8", "price_id": "price_abc"},
	}, nil)
	if status != http.StatusOK {
		t.Fatalf("stripe subscription checkout = %d %s", status, data)
	}
	mu.Lock()
	form = lastForm
	mu.Unlock()
	if form.Get("mode") != "subscription" || form.Get("line_items[0][price]") != "price_abc" ||
		form.Get("line_items[0][price_data][unit_amount]") != "" {
		t.Errorf("stripe subscription form = %v", form)
	}

	// Missing required URLs are rejected locally.
	status, _ = pluginPostJSON(t, plugin.URL+"/v1/checkouts", payment.CheckoutRequest{
		OrderID: 9, Kind: "topup", AmountCents: 100,
	}, nil)
	if status != http.StatusBadRequest {
		t.Errorf("missing urls status = %d, want 400", status)
	}

	// Stripe webhook -> normalized signed event to the core.
	stripeEvent := map[string]any{
		"id":   "evt_stripe_1",
		"type": "checkout.session.completed",
		"data": map[string]any{"object": map[string]any{
			"id":           "cs_test_1",
			"metadata":     map[string]string{"order_id": "7", "credits_micros": "2000000", "webhook_url": coreSrv.URL + "/v1/tokenizer/payments/webhook/stripe"},
			"amount_total": 1200,
			"currency":     "pln",
		}},
	}
	evBody, _ := json.Marshal(stripeEvent)
	now := time.Now()
	req, _ := http.NewRequest(http.MethodPost, plugin.URL+"/v1/webhooks/stripe", bytes.NewReader(evBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Stripe-Signature", payment.SignatureHeaderValue("whsec_stripe", now, evBody))
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	data, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("stripe webhook = %d %s", resp.StatusCode, data)
	}
	coreMu.Lock()
	calls := coreCalls
	body := coreBody
	header := coreHeader
	coreMu.Unlock()
	if calls != 1 {
		t.Fatalf("core calls = %d, want 1", calls)
	}
	if err := payment.VerifySignature("core_secret", header, body, time.Now(), payment.DefaultSignatureTolerance); err != nil {
		t.Errorf("core signature invalid: %v", err)
	}
	var normalized payment.NormalizedEvent
	if err := json.Unmarshal(body, &normalized); err != nil {
		t.Fatal(err)
	}
	if normalized.ID != "evt_stripe_1" || normalized.Type != payment.EventPaymentPaid ||
		normalized.OrderID != 7 || normalized.Provider != "stripe" || normalized.ProviderRef != "cs_test_1" ||
		normalized.AmountCents != 1200 || normalized.Currency != "PLN" {
		t.Errorf("normalized event = %+v", normalized)
	}

	// Invalid Stripe signature is rejected and never forwarded.
	req, _ = http.NewRequest(http.MethodPost, plugin.URL+"/v1/webhooks/stripe", bytes.NewReader(evBody))
	req.Header.Set("Stripe-Signature", "t=1,v1=deadbeef")
	resp, _ = http.DefaultClient.Do(req)
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("bad stripe signature status = %d, want 401", resp.StatusCode)
	}
	coreMu.Lock()
	if coreCalls != 1 {
		t.Errorf("bad signature must not forward, calls = %d", coreCalls)
	}
	coreMu.Unlock()

	// Expired checkout session maps to payment.expired.
	expired := map[string]any{
		"id":   "evt_stripe_expired",
		"type": "checkout.session.expired",
		"data": map[string]any{"object": map[string]any{
			"id":       "cs_test_1",
			"metadata": map[string]string{"order_id": "7"},
		}},
	}
	expBody, _ := json.Marshal(expired)
	req, _ = http.NewRequest(http.MethodPost, plugin.URL+"/v1/webhooks/stripe", bytes.NewReader(expBody))
	req.Header.Set("Stripe-Signature", payment.SignatureHeaderValue("whsec_stripe", now, expBody))
	resp, _ = http.DefaultClient.Do(req)
	resp.Body.Close()
	coreMu.Lock()
	body = coreBody
	coreMu.Unlock()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expired webhook status = %d", resp.StatusCode)
	}
	if err := json.Unmarshal(body, &normalized); err != nil || normalized.Type != payment.EventPaymentExpired {
		t.Errorf("expired normalized = %+v (%v)", normalized, err)
	}

	// When the core fails, the plugin answers 502 so Stripe retries.
	coreMu.Lock()
	coreStatus = http.StatusInternalServerError
	coreMu.Unlock()
	req, _ = http.NewRequest(http.MethodPost, plugin.URL+"/v1/webhooks/stripe", bytes.NewReader(evBody))
	req.Header.Set("Stripe-Signature", payment.SignatureHeaderValue("whsec_stripe", now, evBody))
	resp, _ = http.DefaultClient.Do(req)
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadGateway {
		t.Errorf("core failure status = %d, want 502", resp.StatusCode)
	}

	// Unrelated event types are acknowledged and ignored.
	other, _ := json.Marshal(map[string]any{"id": "evt_other", "type": "customer.created"})
	req, _ = http.NewRequest(http.MethodPost, plugin.URL+"/v1/webhooks/stripe", bytes.NewReader(other))
	req.Header.Set("Stripe-Signature", payment.SignatureHeaderValue("whsec_stripe", now, other))
	resp, _ = http.DefaultClient.Do(req)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("ignored event status = %d", resp.StatusCode)
	}
}

func TestP24PluginCheckoutAndWebhook(t *testing.T) {
	var (
		mu          sync.Mutex
		registerReq map[string]any
		verifyReq   map[string]any
		verifyOK    = true
		lastSession string
	)
	p24Srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		if !ok || user != "123" || pass != "api-key" {
			http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
			return
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, `{"error":"bad json"}`, http.StatusBadRequest)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		switch r.URL.Path {
		case "/api/v1/transaction/register":
			registerReq = body
			lastSession, _ = body["sessionId"].(string)
			// The plugin must sign the register payload with the documented scheme.
			wantSign := p24SignRegister(lastSession, 123, int64(body["amount"].(float64)), "PLN", "crc-key")
			if body["sign"] != wantSign {
				t.Errorf("register sign mismatch: got %v want %s", body["sign"], wantSign)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"token": "tok_abc"}})
		case "/api/v1/transaction/verify":
			verifyReq = body
			if !verifyOK {
				_ = json.NewEncoder(w).Encode(map[string]any{"data": false})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": true})
		default:
			http.NotFound(w, r)
		}
	}))
	defer p24Srv.Close()

	var (
		coreMu     sync.Mutex
		coreCalls  int
		coreBody   []byte
		coreHeader string
	)
	coreSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		coreMu.Lock()
		coreCalls++
		coreBody = body
		coreHeader = r.Header.Get(payment.SignatureHeader)
		coreMu.Unlock()
		_, _ = w.Write([]byte(`{"status":"processed"}`))
	}))
	defer coreSrv.Close()

	plugin := httptest.NewServer(NewP24Handler(P24Config{
		MerchantID:        123,
		PosID:             123,
		APIKey:            "api-key",
		CRC:               "crc-key",
		CoreWebhookSecret: "core_secret",
		CoreWebhookURL:    coreSrv.URL + "/v1/tokenizer/payments/webhook/p24",
		PublicURL:         "https://pay-plugin.example",
		APIBase:           p24Srv.URL,
		HTTPClient:        p24Srv.Client(),
	}))
	defer plugin.Close()

	status, data := pluginPostJSON(t, plugin.URL+"/v1/checkouts", payment.CheckoutRequest{
		OrderID: 9, Kind: "topup", AccountID: 1, AmountCents: 2500, Currency: "pln",
		Description: "Top up 5 Credits", CustomerEmail: "u@example.com",
		SuccessURL: "https://shop/ok",
	}, nil)
	if status != http.StatusOK {
		t.Fatalf("p24 checkout = %d %s", status, data)
	}
	var out payment.CheckoutResponse
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatal(err)
	}
	if out.ProviderRef != "tok_abc" || !strings.HasSuffix(out.CheckoutURL, "/trnRequest/tok_abc") {
		t.Fatalf("p24 checkout response = %+v", out)
	}
	mu.Lock()
	reg := registerReq
	sessionID := lastSession
	mu.Unlock()
	if reg["merchantId"].(float64) != 123 || reg["posId"].(float64) != 123 ||
		reg["amount"].(float64) != 2500 || reg["currency"] != "PLN" ||
		reg["urlReturn"] != "https://shop/ok" || reg["urlStatus"] != "https://pay-plugin.example/v1/webhooks/p24" ||
		reg["email"] != "u@example.com" || reg["sessionId"] != sessionID || !strings.HasPrefix(sessionID, "ot-9-") {
		t.Errorf("p24 register request = %v", reg)
	}

	// P24 notification with a valid signature is verified and forwarded.
	form := url.Values{}
	form.Set("merchantId", "123")
	form.Set("posId", "123")
	form.Set("sessionId", sessionID)
	form.Set("amount", "2500")
	form.Set("currency", "PLN")
	form.Set("orderId", "555")
	form.Set("sign", p24SignNotify(123, 123, sessionID, 2500, "PLN", "crc-key"))
	resp, err := http.PostForm(plugin.URL+"/v1/webhooks/p24", form)
	if err != nil {
		t.Fatal(err)
	}
	data, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("p24 webhook = %d %s", resp.StatusCode, data)
	}
	mu.Lock()
	verify := verifyReq
	mu.Unlock()
	if verify["sessionId"] != sessionID || verify["orderId"].(float64) != 555 || verify["amount"].(float64) != 2500 {
		t.Errorf("p24 verify request = %v", verify)
	}
	coreMu.Lock()
	calls := coreCalls
	body := coreBody
	header := coreHeader
	coreMu.Unlock()
	if calls != 1 {
		t.Fatalf("core calls = %d, want 1", calls)
	}
	if err := payment.VerifySignature("core_secret", header, body, time.Now(), payment.DefaultSignatureTolerance); err != nil {
		t.Errorf("core signature invalid: %v", err)
	}
	var normalized payment.NormalizedEvent
	if err := json.Unmarshal(body, &normalized); err != nil {
		t.Fatal(err)
	}
	if normalized.Type != payment.EventPaymentPaid || normalized.OrderID != 9 || normalized.Provider != "p24" ||
		normalized.ProviderRef != "555" || normalized.AmountCents != 2500 || normalized.Currency != "PLN" ||
		normalized.ID != "p24-"+sessionID+"-555" {
		t.Errorf("normalized event = %+v", normalized)
	}

	// A bad P24 signature is rejected.
	badForm := url.Values{}
	badForm.Set("merchantId", "123")
	badForm.Set("posId", "123")
	badForm.Set("sessionId", sessionID)
	badForm.Set("amount", "2500")
	badForm.Set("currency", "PLN")
	badForm.Set("orderId", "555")
	badForm.Set("sign", "deadbeef")
	resp, err = http.PostForm(plugin.URL+"/v1/webhooks/p24", badForm)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("bad p24 sign status = %d, want 400", resp.StatusCode)
	}

	// When P24 verification fails, nothing is forwarded and P24 gets 502.
	mu.Lock()
	verifyOK = false
	mu.Unlock()
	resp, err = http.PostForm(plugin.URL+"/v1/webhooks/p24", form)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadGateway {
		t.Errorf("verify failure status = %d, want 502", resp.StatusCode)
	}
	coreMu.Lock()
	if coreCalls != 1 {
		t.Errorf("core calls after failed verify = %d, want 1", coreCalls)
	}
	coreMu.Unlock()
}
