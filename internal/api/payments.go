package api

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/UNITRONIX/OpenTokenizer/internal/payment"
	"github.com/UNITRONIX/OpenTokenizer/internal/store"
)

type paymentProviderResponse struct {
	Name           string `json:"name"`
	Title          string `json:"title"`
	Currency       string `json:"currency,omitempty"`
	CreditsPerUnit string `json:"credits_per_unit,omitempty"`
}

func (s *Server) handlePaymentProviders(w http.ResponseWriter, r *http.Request) {
	providers := s.payments.Providers()
	data := make([]paymentProviderResponse, 0, len(providers))
	for _, p := range providers {
		item := paymentProviderResponse{Name: p.Name, Title: p.Title, Currency: p.Currency}
		if p.CreditRate != nil {
			item.CreditsPerUnit = p.CreditRate.String()
		}
		data = append(data, item)
	}
	enabled := s.cfg.Payments.Enabled
	writeJSON(w, http.StatusOK, map[string]any{
		"object":           "list",
		"payments_enabled": enabled,
		"providers":        data,
	})
}

func (s *Server) handlePaymentWebhook(w http.ResponseWriter, r *http.Request) {
	providerName := r.PathValue("provider")
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "invalid_body", "could not read the webhook body")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), customModelWriteTimeout)
	defer cancel()
	res, err := s.payments.HandleWebhook(ctx, providerName, r.Header.Get(payment.SignatureHeader), body, time.Now().UTC())
	if err != nil {
		switch {
		case errors.Is(err, payment.ErrProviderNotFound), errors.Is(err, payment.ErrPaymentsDisabled):
			writeAPIError(w, http.StatusNotFound, "invalid_request_error", "payment_provider_not_found",
				"payment provider is unknown or disabled")
		case errors.Is(err, payment.ErrInvalidSignature):
			writeAPIError(w, http.StatusUnauthorized, "invalid_request_error", "invalid_signature",
				"webhook signature verification failed")
		case errors.Is(err, payment.ErrInvalidEvent):
			writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "invalid_payment_event", err.Error())
		default:
			s.logger.Error("payment webhook processing failed", "provider", providerName, "err", err)
			writeAPIError(w, http.StatusInternalServerError, "server_error", "payment_processing_failed",
				"could not apply the payment event")
		}
		return
	}
	resp := map[string]any{
		"status":  res.Status,
		"applied": res.Applied,
	}
	if res.OrderID > 0 {
		resp["order_id"] = res.OrderID
	}
	if res.Message != "" {
		resp["message"] = res.Message
	}
	writeJSON(w, http.StatusOK, resp)
}

type checkoutRequest struct {
	Provider    string            `json:"provider"`
	Kind        string            `json:"kind"`
	AmountCents int64             `json:"amount_cents"`
	Currency    string            `json:"currency"`
	Credits     string            `json:"credits"`
	PlanID      int64             `json:"plan_id"`
	PlanSlug    string            `json:"plan_slug"`
	SuccessURL  string            `json:"success_url"`
	CancelURL   string            `json:"cancel_url"`
	Metadata    map[string]string `json:"metadata"`
}

func (s *Server) handleAccountCheckout(w http.ResponseWriter, r *http.Request, _ *store.Session, acct *store.Account) {
	var req checkoutRequest
	if !decodeJSONBody(w, r, &req) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), customModelWriteTimeout)
	defer cancel()
	order, checkoutURL, err := s.payments.CreateOrderCheckout(ctx, acct, payment.CheckoutInput{
		Provider:    req.Provider,
		Kind:        req.Kind,
		AmountCents: req.AmountCents,
		Currency:    req.Currency,
		Credits:     req.Credits,
		PlanID:      req.PlanID,
		PlanSlug:    req.PlanSlug,
		SuccessURL:  req.SuccessURL,
		CancelURL:   req.CancelURL,
		Metadata:    req.Metadata,
	})
	if err != nil {
		s.writePaymentError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"order":        orderJSON(&order),
		"checkout_url": checkoutURL,
	})
}

func (s *Server) writePaymentError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, payment.ErrPaymentsDisabled):
		writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "payments_disabled",
			"payments are not enabled on this server")
	case errors.Is(err, payment.ErrProviderNotFound):
		writeAPIError(w, http.StatusNotFound, "invalid_request_error", "payment_provider_not_found",
			"payment provider is unknown or disabled")
	case errors.Is(err, payment.ErrInvalidRequest):
		writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "invalid_request", err.Error())
	case errors.Is(err, payment.ErrPluginFailure):
		s.logger.Error("payment plugin checkout failed", "err", err)
		writeAPIError(w, http.StatusBadGateway, "server_error", "payment_provider_error",
			"the payment provider could not start the checkout")
	case errors.Is(err, store.ErrPlanNotFound), errors.Is(err, store.ErrOrderNotFound),
		errors.Is(err, store.ErrAccountNotFound), errors.Is(err, store.ErrInvalidOrderStatus):
		s.writeStoreError(w, err)
	default:
		s.writeStoreError(w, err)
	}
}

func (s *Server) handleAccountOrder(w http.ResponseWriter, r *http.Request, _ *store.Session, acct *store.Account) {
	id, ok := parseIDParam(r, "id")
	if !ok {
		writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "invalid_request", "invalid order id")
		return
	}
	order, err := s.store.GetOrder(r.Context(), id)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	if order.AccountID != acct.ID {
		writeAPIError(w, http.StatusNotFound, "invalid_request_error", "order_not_found", "order not found")
		return
	}
	writeJSON(w, http.StatusOK, orderJSON(order))
}

type adminCheckoutRequest struct {
	Provider   string `json:"provider"`
	SuccessURL string `json:"success_url"`
	CancelURL  string `json:"cancel_url"`
}

func (s *Server) handleAdminOrderCheckout(w http.ResponseWriter, r *http.Request, _ *store.APIKey) {
	id, ok := parseIDParam(r, "id")
	if !ok {
		writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "invalid_request", "invalid order id")
		return
	}
	var req adminCheckoutRequest
	if r.ContentLength != 0 {
		if !decodeJSONBody(w, r, &req) {
			return
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), customModelWriteTimeout)
	defer cancel()
	order, checkoutURL, err := s.payments.CreateCheckoutForOrder(ctx, id, req.Provider, req.SuccessURL, req.CancelURL)
	if err != nil {
		s.writePaymentError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"order":        orderJSON(&order),
		"checkout_url": checkoutURL,
	})
}

type paymentEventResponse struct {
	ID       int64  `json:"id"`
	Provider string `json:"provider"`
	EventID  string `json:"event_id"`
	OrderID  int64  `json:"order_id"`
	Type     string `json:"type"`
	Status   string `json:"status"`
	Message  string `json:"message,omitempty"`
	Payload  string `json:"payload,omitempty"`
	TS       string `json:"ts"`
}

func (s *Server) handleListPaymentEvents(w http.ResponseWriter, r *http.Request, _ *store.APIKey) {
	var orderID int64
	if raw := r.URL.Query().Get("order_id"); raw != "" {
		v, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || v < 0 {
			writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "invalid_request", "invalid order_id")
			return
		}
		orderID = v
	}
	limit := 100
	if raw := r.URL.Query().Get("limit"); raw != "" {
		if v, err := strconv.Atoi(raw); err == nil && v > 0 {
			limit = v
		}
	}
	events, err := s.store.ListPaymentEvents(r.Context(), orderID, limit)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	data := make([]paymentEventResponse, 0, len(events))
	for _, ev := range events {
		data = append(data, paymentEventResponse{
			ID:       ev.ID,
			Provider: ev.Provider,
			EventID:  ev.EventID,
			OrderID:  ev.OrderID,
			Type:     ev.Type,
			Status:   ev.Status,
			Message:  ev.Message,
			Payload:  ev.Payload,
			TS:       formatAPITime(ev.TS),
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"object": "list", "data": data})
}

func (s *Server) handlePaymentHealth(w http.ResponseWriter, r *http.Request, _ *store.APIKey) {
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	statuses := s.payments.Health(ctx)
	status := "ok"
	for _, st := range statuses {
		if st != "ok" {
			status = "degraded"
			break
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":           status,
		"payments_enabled": s.cfg.Payments.Enabled,
		"providers":        statuses,
	})
}
