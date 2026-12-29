package api

import (
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/UNITRONIX/OpenTokenizer/internal/config"
	"github.com/UNITRONIX/OpenTokenizer/internal/store"
)

func wantsCSV(r *http.Request) bool {
	return strings.EqualFold(r.URL.Query().Get("format"), "csv")
}

func writeCSV(w http.ResponseWriter, filename string, header []string, rows [][]string) {
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	w.WriteHeader(http.StatusOK)
	cw := csv.NewWriter(w)
	_ = cw.Write(header)
	_ = cw.WriteAll(rows)
	cw.Flush()
}

func parseWindowTime(raw string, now time.Time, allowDuration bool) (time.Time, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, nil
	}
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return t.UTC(), nil
	}
	if t, err := time.Parse("2006-01-02", raw); err == nil {
		return t.UTC(), nil
	}
	if allowDuration {
		if d, err := time.ParseDuration(raw); err == nil && d >= 0 {
			return now.Add(-d), nil
		}
	}
	return time.Time{}, fmt.Errorf("invalid time %q: use RFC3339, YYYY-MM-DD or (for since) a duration such as 24h", raw)
}

func parseUsageFilter(r *http.Request, accountID int64) (store.UsageFilter, error) {
	now := time.Now().UTC()
	f := store.UsageFilter{AccountID: accountID}
	q := r.URL.Query()
	if raw := q.Get("since"); raw != "" {
		t, err := parseWindowTime(raw, now, true)
		if err != nil {
			return f, err
		}
		f.Since = t
	}
	if raw := q.Get("until"); raw != "" {
		t, err := parseWindowTime(raw, now, false)
		if err != nil {
			return f, err
		}
		f.Until = t
	}
	switch q.Get("by") {
	case "", "model":
	case "day":
		f.ByDay = true
	default:
		return f, errors.New(`by must be "model" or "day"`)
	}
	return f, nil
}

type usageReportRowResponse struct {
	AccountID        int64  `json:"account_id,omitempty"`
	ModelID          string `json:"model_id"`
	Provider         string `json:"provider"`
	Day              string `json:"day,omitempty"`
	Requests         int64  `json:"requests"`
	Errors           int64  `json:"errors"`
	PromptTokens     int64  `json:"prompt_tokens"`
	CompletionTokens int64  `json:"completion_tokens"`
	ThinkingTokens   int64  `json:"thinking_tokens"`
	ToolCalls        int64  `json:"tool_calls"`
	Cost             string `json:"cost"`
	CostMicros       int64  `json:"cost_micros"`
}

func usageRowsJSON(rows []store.UsageReportRow) []usageReportRowResponse {
	out := make([]usageReportRowResponse, 0, len(rows))
	for _, r := range rows {
		out = append(out, usageReportRowResponse{
			AccountID:        r.AccountID,
			ModelID:          r.ModelID,
			Provider:         r.Provider,
			Day:              r.Day,
			Requests:         r.Requests,
			Errors:           r.Errors,
			PromptTokens:     r.PromptTokens,
			CompletionTokens: r.CompletionTokens,
			ThinkingTokens:   r.ThinkingTokens,
			ToolCalls:        r.ToolCalls,
			Cost:             config.Price(r.CostMicros).String(),
			CostMicros:       r.CostMicros,
		})
	}
	return out
}

func (s *Server) usageReportResponse(w http.ResponseWriter, r *http.Request, filter store.UsageFilter) {
	rows, err := s.store.UsageReport(r.Context(), filter)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	if wantsCSV(r) {
		out := make([][]string, 0, len(rows))
		for _, row := range rows {
			record := []string{
				row.Day, strconv.FormatInt(row.AccountID, 10), row.ModelID, row.Provider,
				strconv.FormatInt(row.Requests, 10), strconv.FormatInt(row.Errors, 10),
				strconv.FormatInt(row.PromptTokens, 10), strconv.FormatInt(row.CompletionTokens, 10),
				strconv.FormatInt(row.ThinkingTokens, 10), strconv.FormatInt(row.ToolCalls, 10),
				config.Price(row.CostMicros).String(), strconv.FormatInt(row.CostMicros, 10),
			}
			if !filter.ByDay {
				record = record[1:]
			}
			out = append(out, record)
		}
		header := []string{"day", "account_id", "model_id", "provider", "requests", "errors",
			"prompt_tokens", "completion_tokens", "thinking_tokens", "tool_calls", "cost", "cost_micros"}
		if !filter.ByDay {
			header = header[1:]
		}
		writeCSV(w, "usage-report.csv", header, out)
		return
	}
	var totals struct {
		Requests         int64  `json:"requests"`
		Errors           int64  `json:"errors"`
		PromptTokens     int64  `json:"prompt_tokens"`
		CompletionTokens int64  `json:"completion_tokens"`
		ThinkingTokens   int64  `json:"thinking_tokens"`
		ToolCalls        int64  `json:"tool_calls"`
		Cost             string `json:"cost"`
		CostMicros       int64  `json:"cost_micros"`
	}
	for _, row := range rows {
		totals.Requests += row.Requests
		totals.Errors += row.Errors
		totals.PromptTokens += row.PromptTokens
		totals.CompletionTokens += row.CompletionTokens
		totals.ThinkingTokens += row.ThinkingTokens
		totals.ToolCalls += row.ToolCalls
		totals.CostMicros += row.CostMicros
	}
	totals.Cost = config.Price(totals.CostMicros).String()
	by := "model"
	if filter.ByDay {
		by = "day"
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"object": "list",
		"unit":   s.billing.Unit(),
		"by":     by,
		"data":   usageRowsJSON(rows),
		"totals": totals,
	})
}

func writeLedgerCSV(w http.ResponseWriter, entries []store.LedgerEntry) {
	rows := make([][]string, 0, len(entries))
	for _, e := range entries {
		rows = append(rows, []string{
			strconv.FormatInt(e.ID, 10), formatAPITime(e.TS), e.Kind,
			config.Price(e.AmountMicros).String(), strconv.FormatInt(e.AmountMicros, 10),
			config.Price(e.CostMicros).String(), strconv.FormatInt(e.CostMicros, 10),
			config.Price(e.BalanceAfterMicros).String(), strconv.FormatInt(e.BalanceAfterMicros, 10),
			e.ModelID, strconv.Itoa(e.PromptTokens), strconv.Itoa(e.CompletionTokens),
			strconv.Itoa(e.ThinkingTokens), e.Note, e.CreatedBy,
		})
	}
	writeCSV(w, "billing-history.csv",
		[]string{"id", "ts", "kind", "amount", "amount_micros", "cost", "cost_micros",
			"balance", "balance_micros", "model_id", "prompt_tokens", "completion_tokens",
			"thinking_tokens", "note", "created_by"}, rows)
}

func (s *Server) handleAccountUsage(w http.ResponseWriter, r *http.Request, _ *store.Session, acct *store.Account) {
	filter, err := parseUsageFilter(r, acct.ID)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "invalid_request", err.Error())
		return
	}
	s.usageReportResponse(w, r, filter)
}

func (s *Server) handleAdminAccountUsage(w http.ResponseWriter, r *http.Request, _ *store.APIKey) {
	id, ok := parseIDParam(r, "id")
	if !ok {
		writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "invalid_request", "invalid account id")
		return
	}
	if _, err := s.store.GetAccount(r.Context(), id); err != nil {
		s.writeStoreError(w, err)
		return
	}
	filter, err := parseUsageFilter(r, id)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "invalid_request", err.Error())
		return
	}
	s.usageReportResponse(w, r, filter)
}

func (s *Server) handleAdminUsage(w http.ResponseWriter, r *http.Request, _ *store.APIKey) {
	var accountID int64
	if raw := r.URL.Query().Get("account_id"); raw != "" {
		v, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || v < 0 {
			writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "invalid_request", "invalid account_id")
			return
		}
		accountID = v
	}
	filter, err := parseUsageFilter(r, accountID)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "invalid_request", err.Error())
		return
	}
	s.usageReportResponse(w, r, filter)
}

// --- credit lots ---

type creditLotResponse struct {
	ID              int64  `json:"id"`
	AccountID       int64  `json:"account_id"`
	Amount          string `json:"amount"`
	AmountMicros    int64  `json:"amount_micros"`
	Remaining       string `json:"remaining"`
	RemainingMicros int64  `json:"remaining_micros"`
	ExpiresAt       string `json:"expires_at,omitempty"`
	Expired         bool   `json:"expired"`
	Note            string `json:"note,omitempty"`
	CreatedAt       string `json:"created_at"`
}

func creditLotJSON(l store.CreditLot, now time.Time) creditLotResponse {
	resp := creditLotResponse{
		ID:              l.ID,
		AccountID:       l.AccountID,
		Amount:          config.Price(l.AmountMicros).String(),
		AmountMicros:    l.AmountMicros,
		Remaining:       config.Price(l.RemainingMicros).String(),
		RemainingMicros: l.RemainingMicros,
		Note:            l.Note,
		CreatedAt:       formatAPITime(l.CreatedAt),
	}
	if l.ExpiresAt != nil {
		resp.ExpiresAt = formatAPITime(*l.ExpiresAt)
		resp.Expired = !l.ExpiresAt.After(now)
	}
	return resp
}

func (s *Server) handleAccountCreditLots(w http.ResponseWriter, r *http.Request, _ *store.Session, acct *store.Account) {
	lots, err := s.store.ListCreditLots(r.Context(), acct.ID)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	now := time.Now().UTC()
	data := make([]creditLotResponse, 0, len(lots))
	for _, l := range lots {
		data = append(data, creditLotJSON(l, now))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"object": "list",
		"unit":   s.billing.Unit(),
		"data":   data,
	})
}

func (s *Server) handleAdminCreditLots(w http.ResponseWriter, r *http.Request, _ *store.APIKey) {
	id, ok := parseIDParam(r, "id")
	if !ok {
		writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "invalid_request", "invalid account id")
		return
	}
	if _, err := s.store.GetAccount(r.Context(), id); err != nil {
		s.writeStoreError(w, err)
		return
	}
	lots, err := s.store.ListCreditLots(r.Context(), id)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	now := time.Now().UTC()
	data := make([]creditLotResponse, 0, len(lots))
	for _, l := range lots {
		data = append(data, creditLotJSON(l, now))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"object": "list",
		"unit":   s.billing.Unit(),
		"data":   data,
	})
}

// --- invoices ---

type invoiceLineResponse struct {
	Description  string `json:"description"`
	ModelID      string `json:"model_id,omitempty"`
	Quantity     int64  `json:"quantity,omitempty"`
	Unit         string `json:"unit,omitempty"`
	Amount       string `json:"amount"`
	AmountMicros int64  `json:"amount_micros"`
}

type invoiceResponse struct {
	ID          int64                 `json:"id"`
	AccountID   int64                 `json:"account_id"`
	Number      string                `json:"number"`
	PeriodStart string                `json:"period_start"`
	PeriodEnd   string                `json:"period_end"`
	Currency    string                `json:"currency,omitempty"`
	Total       string                `json:"total"`
	TotalMicros int64                 `json:"total_micros"`
	Lines       []invoiceLineResponse `json:"lines"`
	Status      string                `json:"status"`
	CreatedAt   string                `json:"created_at"`
}

func invoiceJSON(inv *store.Invoice) invoiceResponse {
	resp := invoiceResponse{
		ID:          inv.ID,
		AccountID:   inv.AccountID,
		Number:      inv.Number,
		PeriodStart: formatAPITime(inv.PeriodStart),
		PeriodEnd:   formatAPITime(inv.PeriodEnd),
		Currency:    inv.Currency,
		Total:       config.Price(inv.TotalMicros).String(),
		TotalMicros: inv.TotalMicros,
		Lines:       make([]invoiceLineResponse, 0, len(inv.Lines)),
		Status:      inv.Status,
		CreatedAt:   formatAPITime(inv.CreatedAt),
	}
	for _, l := range inv.Lines {
		resp.Lines = append(resp.Lines, invoiceLineResponse{
			Description:  l.Description,
			ModelID:      l.ModelID,
			Quantity:     l.Quantity,
			Unit:         l.Unit,
			Amount:       config.Price(l.AmountMicros).String(),
			AmountMicros: l.AmountMicros,
		})
	}
	return resp
}

func writeInvoiceCSV(w http.ResponseWriter, inv *store.Invoice) {
	rows := make([][]string, 0, len(inv.Lines))
	for _, l := range inv.Lines {
		rows = append(rows, []string{
			l.Description, l.ModelID, strconv.FormatInt(l.Quantity, 10), l.Unit,
			config.Price(l.AmountMicros).String(), strconv.FormatInt(l.AmountMicros, 10),
		})
	}
	writeCSV(w, inv.Number+".csv",
		[]string{"description", "model_id", "quantity", "unit", "amount", "amount_micros"}, rows)
}

func writeInvoiceListCSV(w http.ResponseWriter, invoices []store.Invoice) {
	rows := make([][]string, 0, len(invoices))
	for _, inv := range invoices {
		rows = append(rows, []string{
			strconv.FormatInt(inv.ID, 10), strconv.FormatInt(inv.AccountID, 10), inv.Number,
			formatAPITime(inv.PeriodStart), formatAPITime(inv.PeriodEnd), inv.Status,
			config.Price(inv.TotalMicros).String(), strconv.FormatInt(inv.TotalMicros, 10),
			formatAPITime(inv.CreatedAt),
		})
	}
	writeCSV(w, "invoices.csv",
		[]string{"id", "account_id", "number", "period_start", "period_end", "status", "total", "total_micros", "created_at"}, rows)
}

func (s *Server) handleAccountInvoices(w http.ResponseWriter, r *http.Request, _ *store.Session, acct *store.Account) {
	invoices, err := s.store.ListInvoices(r.Context(), acct.ID)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	if wantsCSV(r) {
		writeInvoiceListCSV(w, invoices)
		return
	}
	data := make([]invoiceResponse, 0, len(invoices))
	for i := range invoices {
		data = append(data, invoiceJSON(&invoices[i]))
	}
	writeJSON(w, http.StatusOK, map[string]any{"object": "list", "unit": s.billing.Unit(), "data": data})
}

func (s *Server) handleAccountInvoice(w http.ResponseWriter, r *http.Request, _ *store.Session, acct *store.Account) {
	id, ok := parseIDParam(r, "id")
	if !ok {
		writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "invalid_request", "invalid invoice id")
		return
	}
	inv, err := s.store.GetInvoice(r.Context(), id)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	if inv.AccountID != acct.ID {
		writeAPIError(w, http.StatusNotFound, "invalid_request_error", "invoice_not_found", "invoice not found")
		return
	}
	if wantsCSV(r) {
		writeInvoiceCSV(w, inv)
		return
	}
	writeJSON(w, http.StatusOK, invoiceJSON(inv))
}

type invoiceCreateRequest struct {
	AccountID   int64  `json:"account_id"`
	Period      string `json:"period"`
	PeriodStart string `json:"period_start"`
	PeriodEnd   string `json:"period_end"`
}

func (s *Server) handleCreateInvoice(w http.ResponseWriter, r *http.Request, _ *store.APIKey) {
	var req invoiceCreateRequest
	if !decodeJSONBody(w, r, &req) {
		return
	}
	if req.AccountID <= 0 {
		writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "invalid_request", "account_id is required")
		return
	}
	var start, end time.Time
	if p := strings.TrimSpace(req.Period); p != "" {
		t, err := time.Parse("2006-01", p)
		if err != nil {
			writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "invalid_request",
				`period must use the YYYY-MM format`)
			return
		}
		start = t.UTC()
		end = start.AddDate(0, 1, 0)
	} else {
		var err error
		if start, err = parseWindowTime(req.PeriodStart, time.Now().UTC(), false); err != nil || start.IsZero() {
			if err == nil {
				err = errors.New("period_start is required")
			}
			writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "invalid_request", err.Error())
			return
		}
		if end, err = parseWindowTime(req.PeriodEnd, time.Now().UTC(), false); err != nil || end.IsZero() {
			if err == nil {
				err = errors.New("period_end is required")
			}
			writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "invalid_request", err.Error())
			return
		}
	}
	if !end.After(start) {
		writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "invalid_request",
			"period end must be after period start")
		return
	}
	inv, err := s.billing.BuildInvoice(r.Context(), req.AccountID, start, end)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, invoiceJSON(&inv))
}

func (s *Server) listInvoicesResponse(w http.ResponseWriter, r *http.Request, accountID int64) {
	invoices, err := s.store.ListInvoices(r.Context(), accountID)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	if wantsCSV(r) {
		writeInvoiceListCSV(w, invoices)
		return
	}
	data := make([]invoiceResponse, 0, len(invoices))
	for i := range invoices {
		data = append(data, invoiceJSON(&invoices[i]))
	}
	writeJSON(w, http.StatusOK, map[string]any{"object": "list", "unit": s.billing.Unit(), "data": data})
}

func (s *Server) handleListInvoices(w http.ResponseWriter, r *http.Request, _ *store.APIKey) {
	var accountID int64
	if raw := r.URL.Query().Get("account_id"); raw != "" {
		v, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || v < 0 {
			writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "invalid_request", "invalid account_id")
			return
		}
		accountID = v
	}
	s.listInvoicesResponse(w, r, accountID)
}

func (s *Server) handleGetInvoice(w http.ResponseWriter, r *http.Request, _ *store.APIKey) {
	id, ok := parseIDParam(r, "id")
	if !ok {
		writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "invalid_request", "invalid invoice id")
		return
	}
	inv, err := s.store.GetInvoice(r.Context(), id)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	if wantsCSV(r) {
		writeInvoiceCSV(w, inv)
		return
	}
	writeJSON(w, http.StatusOK, invoiceJSON(inv))
}

// --- orders (payment-intent groundwork for M6) ---

type orderResponse struct {
	ID          int64  `json:"id"`
	AccountID   int64  `json:"account_id"`
	Kind        string `json:"kind"`
	PlanID      *int64 `json:"plan_id,omitempty"`
	AmountCents int64  `json:"amount_cents"`
	Currency    string `json:"currency,omitempty"`
	Status      string `json:"status"`
	Provider    string `json:"provider,omitempty"`
	ProviderRef string `json:"provider_ref,omitempty"`
	Metadata    any    `json:"metadata,omitempty"`
	CreatedAt   string `json:"created_at"`
	UpdatedAt   string `json:"updated_at"`
	CompletedAt string `json:"completed_at,omitempty"`
}

func metadataValue(raw string) any {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "{}" {
		return nil
	}
	var v any
	if err := json.Unmarshal([]byte(trimmed), &v); err == nil {
		return v
	}
	return trimmed
}

func orderJSON(o *store.Order) orderResponse {
	resp := orderResponse{
		ID:          o.ID,
		AccountID:   o.AccountID,
		Kind:        o.Kind,
		AmountCents: o.AmountCents,
		Currency:    o.Currency,
		Status:      o.Status,
		Provider:    o.Provider,
		ProviderRef: o.ProviderRef,
		Metadata:    metadataValue(o.Metadata),
		CreatedAt:   formatAPITime(o.CreatedAt),
		UpdatedAt:   formatAPITime(o.UpdatedAt),
	}
	if o.PlanID > 0 {
		id := o.PlanID
		resp.PlanID = &id
	}
	if o.CompletedAt != nil {
		resp.CompletedAt = formatAPITime(*o.CompletedAt)
	}
	return resp
}

type orderCreateRequest struct {
	AccountID   int64          `json:"account_id"`
	Kind        string         `json:"kind"`
	PlanID      int64          `json:"plan_id"`
	PlanSlug    string         `json:"plan_slug"`
	AmountCents int64          `json:"amount_cents"`
	Currency    string         `json:"currency"`
	Provider    string         `json:"provider"`
	Metadata    map[string]any `json:"metadata"`
}

func (s *Server) handleCreateOrder(w http.ResponseWriter, r *http.Request, _ *store.APIKey) {
	var req orderCreateRequest
	if !decodeJSONBody(w, r, &req) {
		return
	}
	if req.AccountID <= 0 {
		writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "invalid_request", "account_id is required")
		return
	}
	ctx := r.Context()
	if _, err := s.store.GetAccount(ctx, req.AccountID); err != nil {
		s.writeStoreError(w, err)
		return
	}
	order := store.Order{
		AccountID:   req.AccountID,
		Kind:        strings.TrimSpace(req.Kind),
		AmountCents: req.AmountCents,
		Currency:    strings.TrimSpace(req.Currency),
		Provider:    strings.TrimSpace(req.Provider),
		Status:      "pending",
	}
	switch order.Kind {
	case "topup":
		if order.AmountCents <= 0 {
			writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "invalid_request",
				"amount_cents must be greater than 0 for top-up orders")
			return
		}
	case "subscription":
		var plan *store.Plan
		var err error
		if req.PlanID > 0 {
			plan, err = s.store.GetPlan(ctx, req.PlanID)
		} else if req.PlanSlug != "" {
			plan, err = s.store.GetPlanBySlug(ctx, strings.TrimSpace(req.PlanSlug))
		} else {
			writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "invalid_request",
				"plan_id or plan_slug is required for subscription orders")
			return
		}
		if err != nil {
			s.writeStoreError(w, err)
			return
		}
		if plan.Status != "active" {
			writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "plan_archived",
				"cannot create an order for an archived plan")
			return
		}
		order.PlanID = plan.ID
		if order.AmountCents == 0 {
			order.AmountCents = plan.PriceCents
		}
		if order.Currency == "" {
			order.Currency = plan.Currency
		}
	default:
		writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "invalid_request",
			`kind must be "topup" or "subscription"`)
		return
	}
	if len(req.Metadata) > 0 {
		raw, err := json.Marshal(req.Metadata)
		if err != nil {
			writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "invalid_request", "invalid metadata")
			return
		}
		order.Metadata = string(raw)
	}
	created, err := s.store.CreateOrder(ctx, order)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, orderJSON(&created))
}

func (s *Server) handleListOrders(w http.ResponseWriter, r *http.Request, _ *store.APIKey) {
	var accountID int64
	if raw := r.URL.Query().Get("account_id"); raw != "" {
		v, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || v < 0 {
			writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "invalid_request", "invalid account_id")
			return
		}
		accountID = v
	}
	status := r.URL.Query().Get("status")
	if status != "" && !store.ValidOrderStatus(status) {
		writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "invalid_request",
			"status must be pending, paid, failed, canceled or expired")
		return
	}
	s.listOrdersResponse(w, r, accountID, status)
}

func (s *Server) listOrdersResponse(w http.ResponseWriter, r *http.Request, accountID int64, status string) {
	orders, err := s.store.ListOrders(r.Context(), accountID, status)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	data := make([]orderResponse, 0, len(orders))
	for i := range orders {
		data = append(data, orderJSON(&orders[i]))
	}
	writeJSON(w, http.StatusOK, map[string]any{"object": "list", "data": data})
}

func (s *Server) handleAccountOrders(w http.ResponseWriter, r *http.Request, _ *store.Session, acct *store.Account) {
	status := r.URL.Query().Get("status")
	if status != "" && !store.ValidOrderStatus(status) {
		writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "invalid_request",
			"status must be pending, paid, failed, canceled or expired")
		return
	}
	s.listOrdersResponse(w, r, acct.ID, status)
}

func (s *Server) handleGetOrder(w http.ResponseWriter, r *http.Request, _ *store.APIKey) {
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
	writeJSON(w, http.StatusOK, orderJSON(order))
}

type orderPatchRequest struct {
	Status      string         `json:"status"`
	ProviderRef string         `json:"provider_ref"`
	Metadata    map[string]any `json:"metadata"`
}

func (s *Server) handleUpdateOrder(w http.ResponseWriter, r *http.Request, _ *store.APIKey) {
	id, ok := parseIDParam(r, "id")
	if !ok {
		writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "invalid_request", "invalid order id")
		return
	}
	var req orderPatchRequest
	if !decodeJSONBody(w, r, &req) {
		return
	}
	status := strings.TrimSpace(req.Status)
	if status != "" && (status == "pending" || !store.ValidOrderStatus(status)) {
		writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "invalid_request",
			"status must be one of paid, failed, canceled or expired")
		return
	}
	metadata := ""
	if req.Metadata != nil {
		raw, err := json.Marshal(req.Metadata)
		if err != nil {
			writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "invalid_request", "invalid metadata")
			return
		}
		metadata = string(raw)
	}
	updated, err := s.store.UpdateOrder(r.Context(), id, status, strings.TrimSpace(req.ProviderRef), metadata)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, orderJSON(&updated))
}

// --- billing alerts ---

type alertResponse struct {
	ID        int64  `json:"id"`
	AccountID int64  `json:"account_id"`
	Kind      string `json:"kind"`
	Message   string `json:"message"`
	PeriodKey string `json:"period_key,omitempty"`
	TS        string `json:"ts"`
}

func (s *Server) alertsResponse(w http.ResponseWriter, r *http.Request, accountID int64) {
	alerts, err := s.store.ListAlerts(r.Context(), accountID)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	data := make([]alertResponse, 0, len(alerts))
	for _, a := range alerts {
		data = append(data, alertResponse{
			ID:        a.ID,
			AccountID: a.AccountID,
			Kind:      a.Kind,
			Message:   a.Message,
			PeriodKey: a.PeriodKey,
			TS:        formatAPITime(a.TS),
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"object": "list", "data": data})
}

func (s *Server) handleAccountAlerts(w http.ResponseWriter, r *http.Request, _ *store.Session, acct *store.Account) {
	s.alertsResponse(w, r, acct.ID)
}

func (s *Server) handleAdminAlerts(w http.ResponseWriter, r *http.Request, _ *store.APIKey) {
	var accountID int64
	if raw := r.URL.Query().Get("account_id"); raw != "" {
		v, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || v < 0 {
			writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "invalid_request", "invalid account_id")
			return
		}
		accountID = v
	}
	s.alertsResponse(w, r, accountID)
}

func (s *Server) handleRunMaintenance(w http.ResponseWriter, r *http.Request, _ *store.APIKey) {
	rep, err := s.billing.RunMaintenance(r.Context(), time.Now().UTC())
	if err != nil {
		s.logger.Error("billing maintenance failed", "err", err)
		writeAPIError(w, http.StatusInternalServerError, "server_error", "maintenance_failed",
			"billing maintenance finished with errors: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"subscriptions_refreshed": rep.SubscriptionsRefreshed,
		"subscriptions_expired":   rep.SubscriptionsExpired,
		"lots_expired":            rep.LotsExpired,
		"expired_micros":          rep.ExpiredMicros,
		"expired":                 config.Price(rep.ExpiredMicros).String(),
		"alerts_created":          rep.AlertsCreated,
		"alerts_cleared":          rep.AlertsCleared,
	})
}
