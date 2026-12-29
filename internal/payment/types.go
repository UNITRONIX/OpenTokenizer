package payment

import (
	"errors"
	"strconv"
)

var (
	ErrPaymentsDisabled = errors.New("payments are disabled")
	ErrProviderNotFound = errors.New("payment provider not found")
	ErrInvalidRequest   = errors.New("invalid payment request")
	ErrInvalidEvent     = errors.New("invalid payment event")
	ErrPluginFailure    = errors.New("payment plugin request failed")
)

const (
	EventPaymentPaid     = "payment.paid"
	EventPaymentFailed   = "payment.failed"
	EventPaymentCanceled = "payment.canceled"
	EventPaymentExpired  = "payment.expired"
)

func eventStatus(eventType string) (string, bool) {
	switch eventType {
	case EventPaymentFailed:
		return "failed", true
	case EventPaymentCanceled:
		return "canceled", true
	case EventPaymentExpired:
		return "expired", true
	}
	return "", false
}

// CheckoutRequest is the body OpenTokenizer sends to a payment plugin's
// POST {url}/v1/checkouts endpoint.
type CheckoutRequest struct {
	OrderID        int64             `json:"order_id"`
	Kind           string            `json:"kind"`
	AccountID      int64             `json:"account_id"`
	AmountCents    int64             `json:"amount_cents"`
	Currency       string            `json:"currency"`
	Description    string            `json:"description,omitempty"`
	CustomerEmail  string            `json:"customer_email,omitempty"`
	PlanSlug       string            `json:"plan_slug,omitempty"`
	SuccessURL     string            `json:"success_url,omitempty"`
	CancelURL      string            `json:"cancel_url,omitempty"`
	Metadata       map[string]string `json:"metadata,omitempty"`
	WebhookURL     string            `json:"webhook_url,omitempty"`
	IdempotencyKey string            `json:"idempotency_key,omitempty"`
}

// CheckoutResponse is the plugin's response for a checkout request.
type CheckoutResponse struct {
	CheckoutURL string `json:"checkout_url"`
	ProviderRef string `json:"provider_ref,omitempty"`
}

// NormalizedEvent is the provider-independent event a payment plugin delivers
// to POST /v1/tokenizer/payments/webhook/{provider}, signed with the shared
// webhook secret.
type NormalizedEvent struct {
	ID          string            `json:"id"`
	Type        string            `json:"type"`
	OrderID     int64             `json:"order_id"`
	Provider    string            `json:"provider,omitempty"`
	ProviderRef string            `json:"provider_ref,omitempty"`
	AmountCents int64             `json:"amount_cents,omitempty"`
	Currency    string            `json:"currency,omitempty"`
	Metadata    map[string]string `json:"metadata,omitempty"`
	CreatedAt   string            `json:"created_at,omitempty"`
}

// PluginError is returned when a payment plugin answers with a non-2xx status
// or an invalid body.
type PluginError struct {
	Status  int
	Message string
}

func (e *PluginError) Error() string {
	if e.Status > 0 {
		return "payment plugin error (status " + strconv.Itoa(e.Status) + "): " + e.Message
	}
	return "payment plugin error: " + e.Message
}
