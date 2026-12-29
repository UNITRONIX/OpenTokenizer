package paymentplugin

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/UNITRONIX/OpenTokenizer/internal/payment"
)

const defaultP24APIBase = "https://secure.przelewy24.pl"

// P24Config configures the reference Przelewy24 (P24) payment plugin. P24
// transactions are one-off; a subscription is paid period by period using a
// new subscription order for every renewal checkout.
type P24Config struct {
	MerchantID        int64
	PosID             int64 // defaults to MerchantID
	APIKey            string
	CRC               string // defaults to APIKey
	CoreWebhookSecret string
	CoreWebhookURL    string
	PublicURL         string // plugin base URL used for the P24 urlStatus callback
	APIBase           string // default https://secure.przelewy24.pl
	HTTPClient        *http.Client
}

type p24Session struct {
	orderID    int64
	webhookURL string
	amount     int64
	currency   string
}

type p24Plugin struct {
	cfg      P24Config
	mu       sync.Mutex
	sessions map[string]p24Session
}

// NewP24Handler returns the HTTP handler of the reference P24 plugin.
// Endpoints: GET /v1/health, POST /v1/checkouts, POST /v1/webhooks/p24.
func NewP24Handler(cfg P24Config) http.Handler {
	if cfg.APIBase == "" {
		cfg.APIBase = defaultP24APIBase
	}
	if cfg.PosID == 0 {
		cfg.PosID = cfg.MerchantID
	}
	if cfg.CRC == "" {
		cfg.CRC = cfg.APIKey
	}
	if cfg.HTTPClient == nil {
		cfg.HTTPClient = &http.Client{Timeout: 20 * time.Second}
	}
	p := &p24Plugin{cfg: cfg, sessions: map[string]p24Session{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/health", p.handleHealth)
	mux.HandleFunc("POST /v1/checkouts", p.handleCheckout)
	mux.HandleFunc("POST /v1/webhooks/p24", p.handleWebhook)
	return mux
}

func (p *p24Plugin) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "provider": "p24"})
}

// p24SignRegister computes sha384 of the register/verify JSON payload
// {"sessionId","merchantId","amount","currency","crc"} as defined by P24.
func p24SignRegister(sessionID string, merchantID, amount int64, currency, crc string) string {
	payload := fmt.Sprintf(`{"sessionId":"%s","merchantId":%d,"amount":%d,"currency":"%s","crc":"%s"}`,
		sessionID, merchantID, amount, currency, crc)
	sum := sha512.Sum384([]byte(payload))
	return hex.EncodeToString(sum[:])
}

// p24SignNotify computes sha384 of the notification/verify payload
// {"merchantId","posId","sessionId","amount","currency","crc"}.
func p24SignNotify(posID, merchantID int64, sessionID string, amount int64, currency, crc string) string {
	payload := fmt.Sprintf(`{"merchantId":%d,"posId":%d,"sessionId":"%s","amount":%d,"currency":"%s","crc":"%s"}`,
		merchantID, posID, sessionID, amount, currency, crc)
	sum := sha512.Sum384([]byte(payload))
	return hex.EncodeToString(sum[:])
}

func (p *p24Plugin) handleCheckout(w http.ResponseWriter, r *http.Request) {
	if p.cfg.MerchantID == 0 || strings.TrimSpace(p.cfg.APIKey) == "" {
		writeErr(w, http.StatusInternalServerError, "p24 merchant credentials are not configured")
		return
	}
	if strings.TrimSpace(p.cfg.PublicURL) == "" {
		writeErr(w, http.StatusInternalServerError, "p24 plugin public URL is not configured")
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
	if strings.TrimSpace(req.SuccessURL) == "" {
		writeErr(w, http.StatusBadRequest, "success_url is required")
		return
	}
	currency := strings.ToUpper(strings.TrimSpace(req.Currency))
	if currency == "" {
		currency = "PLN"
	}
	email := strings.TrimSpace(req.CustomerEmail)
	if email == "" {
		email = "noreply@example.com"
	}
	description := strings.TrimSpace(req.Description)
	if description == "" {
		description = fmt.Sprintf("Order #%d", req.OrderID)
	}
	sessionID := fmt.Sprintf("ot-%d-%d", req.OrderID, time.Now().UnixNano())
	urlStatus := strings.TrimRight(p.cfg.PublicURL, "/") + "/v1/webhooks/p24"
	sign := p24SignRegister(sessionID, p.cfg.MerchantID, req.AmountCents, currency, p.cfg.CRC)

	payload := map[string]any{
		"merchantId":  p.cfg.MerchantID,
		"posId":       p.cfg.PosID,
		"sessionId":   sessionID,
		"amount":      req.AmountCents,
		"currency":    currency,
		"description": description,
		"email":       email,
		"country":     "PL",
		"language":    "pl",
		"urlReturn":   req.SuccessURL,
		"urlStatus":   urlStatus,
		"sign":        sign,
	}
	raw, _ := json.Marshal(payload)
	httpReq, err := http.NewRequestWithContext(r.Context(), http.MethodPost,
		strings.TrimRight(p.cfg.APIBase, "/")+"/api/v1/transaction/register", bytes.NewReader(raw))
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.SetBasicAuth(strconv.FormatInt(p.cfg.PosID, 10), p.cfg.APIKey)
	resp, err := p.cfg.HTTPClient.Do(httpReq)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "p24 request failed: "+err.Error())
		return
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, maxPluginBody))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		writeErr(w, http.StatusBadGateway, "p24 answered "+strconv.Itoa(resp.StatusCode)+": "+p24ErrorMessage(data))
		return
	}
	var register struct {
		Data struct {
			Token string `json:"token"`
		} `json:"data"`
		Token string `json:"token"`
	}
	if err := json.Unmarshal(data, &register); err != nil {
		writeErr(w, http.StatusBadGateway, "unexpected p24 register response")
		return
	}
	token := register.Data.Token
	if token == "" {
		token = register.Token
	}
	if token == "" {
		writeErr(w, http.StatusBadGateway, "p24 register response has no token")
		return
	}
	webhookURL := req.WebhookURL
	if webhookURL == "" {
		webhookURL = p.cfg.CoreWebhookURL
	}
	p.mu.Lock()
	p.sessions[sessionID] = p24Session{
		orderID:    req.OrderID,
		webhookURL: webhookURL,
		amount:     req.AmountCents,
		currency:   currency,
	}
	p.mu.Unlock()
	checkoutURL := strings.TrimRight(p.cfg.APIBase, "/") + "/trnRequest/" + token
	writeJSON(w, http.StatusOK, payment.CheckoutResponse{CheckoutURL: checkoutURL, ProviderRef: token})
}

func p24ErrorMessage(data []byte) string {
	var envelope struct {
		Error   string `json:"error"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(data, &envelope); err == nil {
		if envelope.Message != "" {
			return envelope.Message
		}
		if envelope.Error != "" {
			return envelope.Error
		}
	}
	msg := strings.TrimSpace(string(data))
	if len(msg) > 300 {
		msg = msg[:300]
	}
	return msg
}

func (p *p24Plugin) handleWebhook(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid form body")
		return
	}
	merchantID, _ := strconv.ParseInt(r.PostForm.Get("merchantId"), 10, 64)
	posID, _ := strconv.ParseInt(r.PostForm.Get("posId"), 10, 64)
	amount, _ := strconv.ParseInt(r.PostForm.Get("amount"), 10, 64)
	p24OrderID, _ := strconv.ParseInt(r.PostForm.Get("orderId"), 10, 64)
	sessionID := strings.TrimSpace(r.PostForm.Get("sessionId"))
	currency := strings.ToUpper(strings.TrimSpace(r.PostForm.Get("currency")))
	gotSign := strings.ToLower(strings.TrimSpace(r.PostForm.Get("sign")))
	if merchantID != p.cfg.MerchantID || posID != p.cfg.PosID || sessionID == "" {
		writeErr(w, http.StatusBadRequest, "unexpected merchant or session")
		return
	}
	expected := p24SignNotify(posID, merchantID, sessionID, amount, currency, p.cfg.CRC)
	if !hmac.Equal([]byte(expected), []byte(gotSign)) {
		writeErr(w, http.StatusBadRequest, "invalid p24 signature")
		return
	}
	if err := p.verifyTransaction(r.Context(), p24OrderID, sessionID, amount, currency); err != nil {
		writeErr(w, http.StatusBadGateway, "p24 verification failed: "+err.Error())
		return
	}
	p.mu.Lock()
	sess := p.sessions[sessionID]
	p.mu.Unlock()
	orderID := sess.orderID
	webhookURL := sess.webhookURL
	if orderID == 0 {
		orderID = parseP24SessionOrderID(sessionID)
	}
	if webhookURL == "" {
		webhookURL = p.cfg.CoreWebhookURL
	}
	if orderID == 0 {
		writeJSON(w, http.StatusOK, map[string]any{"status": "OK", "ignored": "unknown session"})
		return
	}
	ev := payment.NormalizedEvent{
		ID:          "p24-" + sessionID + "-" + strconv.FormatInt(p24OrderID, 10),
		Type:        payment.EventPaymentPaid,
		OrderID:     orderID,
		Provider:    "p24",
		ProviderRef: strconv.FormatInt(p24OrderID, 10),
		AmountCents: amount,
		Currency:    currency,
		CreatedAt:   time.Now().UTC().Format(time.RFC3339),
	}
	if err := ForwardNormalized(r.Context(), p.cfg.HTTPClient, webhookURL, p.cfg.CoreWebhookSecret, ev); err != nil {
		writeErr(w, http.StatusBadGateway, "could not deliver event to core: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "OK"})
}

func (p *p24Plugin) verifyTransaction(ctx context.Context, p24OrderID int64, sessionID string, amount int64, currency string) error {
	sign := p24SignNotify(p.cfg.PosID, p.cfg.MerchantID, sessionID, amount, currency, p.cfg.CRC)
	body := map[string]any{
		"merchantId": p.cfg.MerchantID,
		"posId":      p.cfg.PosID,
		"sessionId":  sessionID,
		"amount":     amount,
		"currency":   currency,
		"orderId":    p24OrderID,
		"sign":       sign,
	}
	raw, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		strings.TrimRight(p.cfg.APIBase, "/")+"/api/v1/transaction/verify", bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.SetBasicAuth(strconv.FormatInt(p.cfg.PosID, 10), p.cfg.APIKey)
	resp, err := p.cfg.HTTPClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, maxPluginBody))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("status %d: %s", resp.StatusCode, p24ErrorMessage(data))
	}
	var out struct {
		Data bool `json:"data"`
	}
	if err := json.Unmarshal(data, &out); err == nil && !out.Data {
		return fmt.Errorf("p24 verify returned false")
	}
	return nil
}

func parseP24SessionOrderID(sessionID string) int64 {
	// Session ids created by this plugin look like "ot-<orderID>-<unixnano>".
	parts := strings.Split(sessionID, "-")
	if len(parts) < 3 || parts[0] != "ot" {
		return 0
	}
	id, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil || id <= 0 {
		return 0
	}
	return id
}
