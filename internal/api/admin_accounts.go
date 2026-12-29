package api

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/UNITRONIX/OpenTokenizer/internal/auth"
	"github.com/UNITRONIX/OpenTokenizer/internal/config"
	"github.com/UNITRONIX/OpenTokenizer/internal/store"
)

// --- account groups ---

type groupResponse struct {
	ID           int64                   `json:"id"`
	Name         string                  `json:"name"`
	Description  string                  `json:"description,omitempty"`
	Billing      *config.BillingOverride `json:"billing,omitempty"`
	AccountCount int64                   `json:"account_count"`
	CreatedAt    string                  `json:"created_at"`
	UpdatedAt    string                  `json:"updated_at"`
}

func groupJSON(g *store.AccountGroup) groupResponse {
	resp := groupResponse{
		ID:           g.ID,
		Name:         g.Name,
		Description:  g.Description,
		AccountCount: g.AccountCount,
		CreatedAt:    formatAPITime(g.CreatedAt),
		UpdatedAt:    formatAPITime(g.UpdatedAt),
	}
	if ov, err := parseOverrideJSON(g.Spec); err == nil {
		resp.Billing = ov
	}
	return resp
}

type groupRequest struct {
	Name        string                  `json:"name"`
	Description string                  `json:"description"`
	Billing     *config.BillingOverride `json:"billing"`
}

type groupPatchRequest struct {
	Name        *string                 `json:"name"`
	Description *string                 `json:"description"`
	Billing     *config.BillingOverride `json:"billing"`
}

func (s *Server) handleListGroups(w http.ResponseWriter, r *http.Request, _ *store.APIKey) {
	groups, err := s.store.ListAccountGroups(r.Context())
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	data := make([]groupResponse, 0, len(groups))
	for i := range groups {
		data = append(data, groupJSON(&groups[i]))
	}
	writeJSON(w, http.StatusOK, map[string]any{"object": "list", "data": data})
}

func (s *Server) handleGetGroup(w http.ResponseWriter, r *http.Request, _ *store.APIKey) {
	id, ok := parseIDParam(r, "id")
	if !ok {
		writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "invalid_request", "invalid group id")
		return
	}
	g, err := s.store.GetAccountGroup(r.Context(), id)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, groupJSON(g))
}

func (s *Server) handleCreateGroup(w http.ResponseWriter, r *http.Request, _ *store.APIKey) {
	var req groupRequest
	if !decodeJSONBody(w, r, &req) {
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "invalid_request", "name is required")
		return
	}
	if err := s.validateOverride(req.Billing); err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "billing_method_not_allowed", err.Error())
		return
	}
	spec, err := encodeOverride(req.Billing)
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "server_error", "internal_error", "could not encode the billing settings")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), customModelWriteTimeout)
	defer cancel()
	g, err := s.store.CreateAccountGroup(ctx, name, strings.TrimSpace(req.Description), spec)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, groupJSON(&g))
}

func (s *Server) handleUpdateGroup(w http.ResponseWriter, r *http.Request, _ *store.APIKey) {
	id, ok := parseIDParam(r, "id")
	if !ok {
		writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "invalid_request", "invalid group id")
		return
	}
	var req groupPatchRequest
	if !decodeJSONBody(w, r, &req) {
		return
	}
	var name *string
	if req.Name != nil {
		trimmed := strings.TrimSpace(*req.Name)
		if trimmed == "" {
			writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "invalid_request", "name must not be empty")
			return
		}
		name = &trimmed
	}
	var spec *string
	if req.Billing != nil {
		if err := s.validateOverride(req.Billing); err != nil {
			writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "billing_method_not_allowed", err.Error())
			return
		}
		encoded, err := encodeOverride(req.Billing)
		if err != nil {
			writeAPIError(w, http.StatusInternalServerError, "server_error", "internal_error", "could not encode the billing settings")
			return
		}
		spec = &encoded
	}
	ctx, cancel := context.WithTimeout(r.Context(), customModelWriteTimeout)
	defer cancel()
	updated, err := s.store.UpdateAccountGroup(ctx, id, name, req.Description, spec)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	if !updated {
		writeAPIError(w, http.StatusNotFound, "invalid_request_error", "group_not_found", "account group not found")
		return
	}
	g, err := s.store.GetAccountGroup(ctx, id)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, groupJSON(g))
}

func (s *Server) handleDeleteGroup(w http.ResponseWriter, r *http.Request, _ *store.APIKey) {
	id, ok := parseIDParam(r, "id")
	if !ok {
		writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "invalid_request", "invalid group id")
		return
	}
	deleted, err := s.store.DeleteAccountGroup(r.Context(), id)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	if !deleted {
		writeAPIError(w, http.StatusNotFound, "invalid_request_error", "group_not_found", "account group not found")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// --- accounts (admin) ---

func (s *Server) adminAccountDetail(ctx context.Context, acct *store.Account) (map[string]any, error) {
	group, err := s.accountGroup(ctx, acct)
	if err != nil {
		return nil, err
	}
	settings, err := s.billing.Effective(acct, group)
	if err != nil {
		return nil, err
	}
	sub, err := s.currentSubscriptionStatus(ctx, acct.ID)
	if err != nil {
		return nil, err
	}
	overrides, _ := parseOverrideJSON(acct.BillingSpec)
	resp := map[string]any{
		"account":           accountJSON(acct),
		"billing_overrides": overrides,
		"effective_billing": map[string]any{
			"method":                 settings.Method,
			"allow_negative_balance": settings.AllowNegativeBalance,
			"unit":                   s.billing.Unit(),
			"subscription":           sub,
		},
	}
	if group != nil {
		resp["group"] = groupJSON(group)
	}
	return resp, nil
}

func (s *Server) handleListAccounts(w http.ResponseWriter, r *http.Request, _ *store.APIKey) {
	accounts, err := s.store.ListAccounts(r.Context())
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	data := make([]accountResponse, 0, len(accounts))
	for i := range accounts {
		data = append(data, accountJSON(&accounts[i]))
	}
	writeJSON(w, http.StatusOK, map[string]any{"object": "list", "data": data})
}

func (s *Server) handleGetAccount(w http.ResponseWriter, r *http.Request, _ *store.APIKey) {
	id, ok := parseIDParam(r, "id")
	if !ok {
		writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "invalid_request", "invalid account id")
		return
	}
	acct, err := s.store.GetAccount(r.Context(), id)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	detail, err := s.adminAccountDetail(r.Context(), acct)
	if err != nil {
		s.logger.Error("build account detail failed", "err", err)
		writeAPIError(w, http.StatusInternalServerError, "server_error", "internal_error", "could not load the account")
		return
	}
	writeJSON(w, http.StatusOK, detail)
}

type adminAccountCreateRequest struct {
	Email       string                  `json:"email"`
	Password    string                  `json:"password"`
	DisplayName string                  `json:"display_name"`
	GroupID     int64                   `json:"group_id"`
	Billing     *config.BillingOverride `json:"billing"`
}

func (s *Server) handleCreateAccount(w http.ResponseWriter, r *http.Request, _ *store.APIKey) {
	var req adminAccountCreateRequest
	if !decodeJSONBody(w, r, &req) {
		return
	}
	email := normalizeEmail(req.Email)
	if !validEmail(email) {
		writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "invalid_email", "a valid e-mail address is required")
		return
	}
	var passwordHash string
	if req.Password != "" {
		if err := auth.ValidatePassword(req.Password); err != nil {
			writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "weak_password", err.Error())
			return
		}
		hash, err := auth.HashPassword(req.Password, s.bcryptCost())
		if err != nil {
			s.logger.Error("hash password failed", "err", err)
			writeAPIError(w, http.StatusInternalServerError, "server_error", "internal_error", "could not create the account")
			return
		}
		passwordHash = hash
	}
	if err := s.validateOverride(req.Billing); err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "billing_method_not_allowed", err.Error())
		return
	}
	spec, err := encodeOverride(req.Billing)
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "server_error", "internal_error", "could not encode the billing settings")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), customModelWriteTimeout)
	defer cancel()
	if req.GroupID > 0 {
		if _, err := s.store.GetAccountGroup(ctx, req.GroupID); err != nil {
			s.writeStoreError(w, err)
			return
		}
	}
	acct, err := s.store.CreateAccount(ctx, email, passwordHash, strings.TrimSpace(req.DisplayName), spec)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	if req.GroupID > 0 {
		if _, err := s.store.SetAccountGroup(ctx, acct.ID, req.GroupID); err != nil {
			s.writeStoreError(w, err)
			return
		}
	}
	fresh, err := s.store.GetAccount(ctx, acct.ID)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	detail, err := s.adminAccountDetail(ctx, fresh)
	if err != nil {
		s.logger.Error("build account detail failed", "err", err)
		writeAPIError(w, http.StatusInternalServerError, "server_error", "internal_error", "could not load the account")
		return
	}
	writeJSON(w, http.StatusCreated, detail)
}

type adminAccountPatchRequest struct {
	DisplayName *string                 `json:"display_name"`
	Status      *string                 `json:"status"`
	Password    *string                 `json:"password"`
	GroupID     *int64                  `json:"group_id"`
	Billing     *config.BillingOverride `json:"billing"`
}

func (s *Server) handleUpdateAccount(w http.ResponseWriter, r *http.Request, _ *store.APIKey) {
	id, ok := parseIDParam(r, "id")
	if !ok {
		writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "invalid_request", "invalid account id")
		return
	}
	var req adminAccountPatchRequest
	if !decodeJSONBody(w, r, &req) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), customModelWriteTimeout)
	defer cancel()
	if _, err := s.store.GetAccount(ctx, id); err != nil {
		s.writeStoreError(w, err)
		return
	}

	var (
		displayName  *string
		status       *string
		passwordHash *string
		billingSpec  *string
	)
	if req.DisplayName != nil {
		v := strings.TrimSpace(*req.DisplayName)
		displayName = &v
	}
	if req.Status != nil {
		if *req.Status != "active" && *req.Status != "disabled" {
			writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "invalid_request",
				"status must be \"active\" or \"disabled\"")
			return
		}
		status = req.Status
	}
	if req.Password != nil && *req.Password != "" {
		if err := auth.ValidatePassword(*req.Password); err != nil {
			writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "weak_password", err.Error())
			return
		}
		hash, err := auth.HashPassword(*req.Password, s.bcryptCost())
		if err != nil {
			s.logger.Error("hash password failed", "err", err)
			writeAPIError(w, http.StatusInternalServerError, "server_error", "internal_error", "could not update the account")
			return
		}
		passwordHash = &hash
	}
	if req.Billing != nil {
		if err := s.validateOverride(req.Billing); err != nil {
			writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "billing_method_not_allowed", err.Error())
			return
		}
		encoded, err := encodeOverride(req.Billing)
		if err != nil {
			writeAPIError(w, http.StatusInternalServerError, "server_error", "internal_error", "could not encode the billing settings")
			return
		}
		billingSpec = &encoded
	}
	if req.GroupID != nil && *req.GroupID > 0 {
		if _, err := s.store.GetAccountGroup(ctx, *req.GroupID); err != nil {
			s.writeStoreError(w, err)
			return
		}
	}

	if displayName != nil || status != nil || passwordHash != nil || billingSpec != nil {
		updated, err := s.store.UpdateAccount(ctx, id, displayName, status, passwordHash, billingSpec)
		if err != nil {
			s.writeStoreError(w, err)
			return
		}
		if !updated {
			writeAPIError(w, http.StatusNotFound, "invalid_request_error", "account_not_found", "account not found")
			return
		}
	}
	if req.GroupID != nil {
		updated, err := s.store.SetAccountGroup(ctx, id, *req.GroupID)
		if err != nil {
			s.writeStoreError(w, err)
			return
		}
		if !updated {
			writeAPIError(w, http.StatusNotFound, "invalid_request_error", "account_not_found", "account not found")
			return
		}
	}
	if status != nil && *status == "disabled" {
		if _, err := s.store.RevokeAccountSessions(ctx, id); err != nil {
			s.logger.Error("revoke account sessions failed", "err", err)
		}
	}

	fresh, err := s.store.GetAccount(ctx, id)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	detail, err := s.adminAccountDetail(ctx, fresh)
	if err != nil {
		s.logger.Error("build account detail failed", "err", err)
		writeAPIError(w, http.StatusInternalServerError, "server_error", "internal_error", "could not load the account")
		return
	}
	writeJSON(w, http.StatusOK, detail)
}

// --- credits / ledger / keys (admin) ---

type creditsAdjustRequest struct {
	Kind      string `json:"kind"`
	Amount    string `json:"amount"`
	Note      string `json:"note"`
	ExpiresAt string `json:"expires_at"`
	ExpiresIn string `json:"expires_in"`
}

func parseSignedAmount(raw string) (int64, error) {
	s := strings.TrimSpace(raw)
	neg := strings.HasPrefix(s, "-")
	if neg {
		s = strings.TrimPrefix(s, "-")
	}
	p, err := config.ParsePrice(s)
	if err != nil {
		return 0, err
	}
	v := int64(p)
	if neg {
		v = -v
	}
	return v, nil
}

func (s *Server) handleAdjustCredits(w http.ResponseWriter, r *http.Request, _ *store.APIKey) {
	id, ok := parseIDParam(r, "id")
	if !ok {
		writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "invalid_request", "invalid account id")
		return
	}
	var req creditsAdjustRequest
	if !decodeJSONBody(w, r, &req) {
		return
	}
	amount, err := parseSignedAmount(req.Amount)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "invalid_amount", err.Error())
		return
	}
	switch req.Kind {
	case "topup", "refund":
		if amount <= 0 {
			writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "invalid_amount",
				"amount must be greater than 0 for "+req.Kind)
			return
		}
	case "adjustment":
		if amount == 0 {
			writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "invalid_amount",
				"amount must not be 0")
			return
		}
	default:
		writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "invalid_request",
			"kind must be \"topup\", \"adjustment\" or \"refund\"")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), customModelWriteTimeout)
	defer cancel()
	if _, err := s.store.GetAccount(ctx, id); err != nil {
		s.writeStoreError(w, err)
		return
	}
	var entry store.LedgerEntry
	if req.Kind == "topup" {
		now := time.Now().UTC()
		expiresAt := s.billing.ResolveTopupExpiry(now)
		if raw := strings.TrimSpace(req.ExpiresAt); raw != "" {
			t, err := time.Parse(time.RFC3339, raw)
			if err != nil {
				writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "invalid_request",
					"expires_at must be an RFC3339 timestamp")
				return
			}
			if !t.After(now) {
				writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "invalid_request",
					"expires_at must be in the future")
				return
			}
			expiresAt = &t
		} else if raw := strings.TrimSpace(req.ExpiresIn); raw != "" {
			d, err := time.ParseDuration(raw)
			if err != nil || d <= 0 {
				writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "invalid_request",
					"expires_in must be a positive duration such as 720h")
				return
			}
			t := now.Add(d)
			expiresAt = &t
		}
		entry, err = s.billing.TopupWithExpiry(ctx, id, amount, expiresAt, strings.TrimSpace(req.Note), "admin")
		if err != nil {
			s.writeStoreError(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, map[string]any{
			"entry":          ledgerJSON(entry),
			"balance":        config.Price(entry.BalanceAfterMicros).String(),
			"balance_micros": entry.BalanceAfterMicros,
			"expires_at":     formatAPITimePtr(expiresAt),
		})
		return
	}
	entry, err = s.store.AdjustCredits(ctx, id, amount, req.Kind, strings.TrimSpace(req.Note), "admin")
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"entry":          ledgerJSON(entry),
		"balance":        config.Price(entry.BalanceAfterMicros).String(),
		"balance_micros": entry.BalanceAfterMicros,
	})
}

func formatAPITimePtr(t *time.Time) string {
	if t == nil {
		return ""
	}
	return formatAPITime(*t)
}

func (s *Server) handleAdminLedger(w http.ResponseWriter, r *http.Request, _ *store.APIKey) {
	id, ok := parseIDParam(r, "id")
	if !ok {
		writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "invalid_request", "invalid account id")
		return
	}
	if _, err := s.store.GetAccount(r.Context(), id); err != nil {
		s.writeStoreError(w, err)
		return
	}
	limit, before := parseLedgerQuery(r)
	entries, err := s.store.ListLedger(r.Context(), id, limit, before)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	if wantsCSV(r) {
		writeLedgerCSV(w, entries)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"object": "list",
		"unit":   s.billing.Unit(),
		"data":   ledgerListJSON(entries),
	})
}

func (s *Server) handleAdminAccountKeys(w http.ResponseWriter, r *http.Request, _ *store.APIKey) {
	id, ok := parseIDParam(r, "id")
	if !ok {
		writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "invalid_request", "invalid account id")
		return
	}
	if _, err := s.store.GetAccount(r.Context(), id); err != nil {
		s.writeStoreError(w, err)
		return
	}
	keys, err := s.store.ListKeys(r.Context())
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	data := make([]keyResponse, 0)
	for _, k := range keys {
		if k.AccountID == id {
			data = append(data, keyJSON(k))
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"object": "list", "data": data})
}

type adminKeyCreateRequest struct {
	Name   string   `json:"name"`
	Scopes []string `json:"scopes"`
}

func (s *Server) handleAdminCreateAccountKey(w http.ResponseWriter, r *http.Request, _ *store.APIKey) {
	id, ok := parseIDParam(r, "id")
	if !ok {
		writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "invalid_request", "invalid account id")
		return
	}
	var req adminKeyCreateRequest
	if !decodeJSONBody(w, r, &req) {
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "invalid_request", "name is required")
		return
	}
	scopes := req.Scopes
	if len(scopes) == 0 {
		scopes = []string{auth.ScopeChat, auth.ScopeModelsRead}
	}
	parsed, err := auth.ParseScopes(strings.Join(scopes, ","))
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "invalid_request", err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), customModelWriteTimeout)
	defer cancel()
	if _, err := s.store.GetAccount(ctx, id); err != nil {
		s.writeStoreError(w, err)
		return
	}
	plain, prefix, hash, err := auth.GenerateKey()
	if err != nil {
		s.logger.Error("generate key failed", "err", err)
		writeAPIError(w, http.StatusInternalServerError, "server_error", "internal_error", "could not create the API key")
		return
	}
	k, err := s.store.CreateKey(ctx, name, prefix, hash, parsed, id)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, keyCreatedResponse{keyResponse: keyJSON(k), Key: plain})
}

// --- plans (stored in the database) ---

type planResponse struct {
	ID                    int64  `json:"id"`
	Slug                  string `json:"slug"`
	Name                  string `json:"name"`
	Description           string `json:"description,omitempty"`
	Status                string `json:"status"`
	Period                string `json:"period"`
	Basis                 string `json:"basis"`
	Overage               string `json:"overage"`
	TokenQuota            int64  `json:"token_quota,omitempty"`
	CreditAllowance       string `json:"credit_allowance,omitempty"`
	CreditAllowanceMicros int64  `json:"credit_allowance_micros,omitempty"`
	PriceCents            int64  `json:"price_cents,omitempty"`
	Currency              string `json:"currency,omitempty"`
	CreatedAt             string `json:"created_at,omitempty"`
	UpdatedAt             string `json:"updated_at,omitempty"`
}

func planJSON(p *store.Plan) planResponse {
	resp := planResponse{
		ID:                    p.ID,
		Slug:                  p.Slug,
		Name:                  p.Name,
		Description:           p.Description,
		Status:                p.Status,
		Period:                p.Period,
		Basis:                 p.Basis,
		Overage:               p.Overage,
		TokenQuota:            p.TokenQuota,
		CreditAllowanceMicros: p.CreditAllowanceMicros,
		PriceCents:            p.PriceCents,
		Currency:              p.Currency,
		CreatedAt:             formatAPITime(p.CreatedAt),
		UpdatedAt:             formatAPITime(p.UpdatedAt),
	}
	if p.CreditAllowanceMicros > 0 {
		resp.CreditAllowance = config.Price(p.CreditAllowanceMicros).String()
	}
	return resp
}

func validatePlan(p *store.Plan) error {
	if strings.TrimSpace(p.Slug) == "" {
		return errors.New("slug is required")
	}
	if strings.TrimSpace(p.Name) == "" {
		return errors.New("name is required")
	}
	switch p.Status {
	case "active", "archived":
	default:
		return errors.New("status must be \"active\" or \"archived\"")
	}
	switch p.Period {
	case "monthly", "yearly":
	default:
		return errors.New("period must be \"monthly\" or \"yearly\"")
	}
	switch p.Basis {
	case "tokens":
		if p.TokenQuota <= 0 {
			return errors.New("token_quota must be greater than 0 for tokens plans")
		}
	case "credits":
		if p.CreditAllowanceMicros <= 0 {
			return errors.New("credit_allowance must be greater than 0 for credits plans")
		}
	default:
		return errors.New("basis must be \"tokens\" or \"credits\"")
	}
	switch p.Overage {
	case "block", "fallback":
	default:
		return errors.New("overage must be \"block\" or \"fallback\"")
	}
	if p.PriceCents < 0 {
		return errors.New("price_cents must not be negative")
	}
	return nil
}

func parseAllowance(raw *string) (int64, error) {
	if raw == nil || strings.TrimSpace(*raw) == "" {
		return 0, nil
	}
	p, err := config.ParsePrice(*raw)
	if err != nil {
		return 0, err
	}
	return int64(p), nil
}

type planRequest struct {
	Slug            string  `json:"slug"`
	Name            string  `json:"name"`
	Description     string  `json:"description"`
	Status          string  `json:"status"`
	Period          string  `json:"period"`
	Basis           string  `json:"basis"`
	Overage         string  `json:"overage"`
	TokenQuota      int64   `json:"token_quota"`
	CreditAllowance *string `json:"credit_allowance"`
	PriceCents      int64   `json:"price_cents"`
	Currency        string  `json:"currency"`
}

type planPatchRequest struct {
	Slug            *string `json:"slug"`
	Name            *string `json:"name"`
	Description     *string `json:"description"`
	Status          *string `json:"status"`
	Period          *string `json:"period"`
	Basis           *string `json:"basis"`
	Overage         *string `json:"overage"`
	TokenQuota      *int64  `json:"token_quota"`
	CreditAllowance *string `json:"credit_allowance"`
	PriceCents      *int64  `json:"price_cents"`
	Currency        *string `json:"currency"`
}

func (s *Server) hasAdminKey(r *http.Request) bool {
	if s.cfg.Auth.Mode == "open" {
		return true
	}
	token := bearerToken(r.Header.Get("Authorization"))
	if token == "" {
		return false
	}
	key, err := s.store.LookupKey(r.Context(), auth.Hash(token))
	if err != nil || key == nil {
		return false
	}
	if key.AccountID != 0 && key.AccountStatus != "active" {
		return false
	}
	return auth.HasScope(key.Scopes, auth.ScopeAdmin)
}

func (s *Server) handleListPlans(w http.ResponseWriter, r *http.Request) {
	includeArchived := false
	if raw := r.URL.Query().Get("include_archived"); raw != "" {
		if v, err := strconv.ParseBool(raw); err == nil && v {
			includeArchived = true
		}
	}
	if includeArchived && !s.hasAdminKey(r) {
		writeAPIError(w, http.StatusForbidden, "permission_error", "insufficient_scope",
			"listing archived plans requires an API key with the \"admin\" scope")
		return
	}
	plans, err := s.store.ListPlans(r.Context(), includeArchived)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	data := make([]planResponse, 0, len(plans))
	for i := range plans {
		data = append(data, planJSON(&plans[i]))
	}
	writeJSON(w, http.StatusOK, map[string]any{"object": "list", "data": data})
}

func (s *Server) handleGetPlan(w http.ResponseWriter, r *http.Request, _ *store.APIKey) {
	id, ok := parseIDParam(r, "id")
	if !ok {
		writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "invalid_request", "invalid plan id")
		return
	}
	p, err := s.store.GetPlan(r.Context(), id)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, planJSON(p))
}

func (s *Server) handleCreatePlan(w http.ResponseWriter, r *http.Request, _ *store.APIKey) {
	var req planRequest
	if !decodeJSONBody(w, r, &req) {
		return
	}
	allowance, err := parseAllowance(req.CreditAllowance)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "invalid_amount", err.Error())
		return
	}
	status := req.Status
	if status == "" {
		status = "active"
	}
	overage := req.Overage
	if overage == "" {
		overage = "block"
	}
	p := store.Plan{
		Slug:                  strings.TrimSpace(req.Slug),
		Name:                  strings.TrimSpace(req.Name),
		Description:           req.Description,
		Status:                status,
		Period:                req.Period,
		Basis:                 req.Basis,
		TokenQuota:            req.TokenQuota,
		CreditAllowanceMicros: allowance,
		Overage:               overage,
		PriceCents:            req.PriceCents,
		Currency:              strings.TrimSpace(req.Currency),
	}
	if err := validatePlan(&p); err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "invalid_plan", err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), customModelWriteTimeout)
	defer cancel()
	created, err := s.store.CreatePlan(ctx, p)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, planJSON(&created))
}

func (s *Server) handleUpdatePlan(w http.ResponseWriter, r *http.Request, _ *store.APIKey) {
	id, ok := parseIDParam(r, "id")
	if !ok {
		writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "invalid_request", "invalid plan id")
		return
	}
	var req planPatchRequest
	if !decodeJSONBody(w, r, &req) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), customModelWriteTimeout)
	defer cancel()
	existing, err := s.store.GetPlan(ctx, id)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	updated := *existing
	u := store.PlanUpdate{}
	if req.Slug != nil {
		v := strings.TrimSpace(*req.Slug)
		updated.Slug = v
		u.Slug = &v
	}
	if req.Name != nil {
		v := strings.TrimSpace(*req.Name)
		updated.Name = v
		u.Name = &v
	}
	if req.Description != nil {
		updated.Description = *req.Description
		u.Description = req.Description
	}
	if req.Status != nil {
		updated.Status = *req.Status
		u.Status = req.Status
	}
	if req.Period != nil {
		updated.Period = *req.Period
		u.Period = req.Period
	}
	if req.Basis != nil {
		updated.Basis = *req.Basis
		u.Basis = req.Basis
	}
	if req.Overage != nil {
		updated.Overage = *req.Overage
		u.Overage = req.Overage
	}
	if req.TokenQuota != nil {
		updated.TokenQuota = *req.TokenQuota
		u.TokenQuota = req.TokenQuota
	}
	if req.CreditAllowance != nil {
		allowance, err := parseAllowance(req.CreditAllowance)
		if err != nil {
			writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "invalid_amount", err.Error())
			return
		}
		updated.CreditAllowanceMicros = allowance
		u.CreditAllowanceMicros = &allowance
	}
	if req.PriceCents != nil {
		updated.PriceCents = *req.PriceCents
		u.PriceCents = req.PriceCents
	}
	if req.Currency != nil {
		v := strings.TrimSpace(*req.Currency)
		updated.Currency = v
		u.Currency = &v
	}
	if err := validatePlan(&updated); err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "invalid_plan", err.Error())
		return
	}
	changed, err := s.store.UpdatePlan(ctx, id, u)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	if !changed {
		writeAPIError(w, http.StatusNotFound, "invalid_request_error", "plan_not_found", "plan not found")
		return
	}
	fresh, err := s.store.GetPlan(ctx, id)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, planJSON(fresh))
}

func (s *Server) handleDeletePlan(w http.ResponseWriter, r *http.Request, _ *store.APIKey) {
	id, ok := parseIDParam(r, "id")
	if !ok {
		writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "invalid_request", "invalid plan id")
		return
	}
	deleted, err := s.store.DeletePlan(r.Context(), id)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	if !deleted {
		writeAPIError(w, http.StatusNotFound, "invalid_request_error", "plan_not_found", "plan not found")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// --- subscriptions (admin) ---

type subscriptionCreateRequest struct {
	AccountID int64 `json:"account_id"`
	PlanID    int64 `json:"plan_id"`
	AutoRenew *bool `json:"auto_renew"`
}

type subscriptionPatchRequest struct {
	PlanID    *int64 `json:"plan_id"`
	AutoRenew *bool  `json:"auto_renew"`
}

func (s *Server) handleListSubscriptions(w http.ResponseWriter, r *http.Request, _ *store.APIKey) {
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
	switch status {
	case "", "active", "canceled", "expired":
	default:
		writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "invalid_request",
			"status must be active, canceled or expired")
		return
	}
	subs, err := s.store.ListSubscriptions(r.Context(), accountID, status)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	data := make([]subscriptionStatusResponse, 0, len(subs))
	for i := range subs {
		sub := &subs[i]
		if sub.Status == "active" {
			refreshed, err := s.store.RefreshSubscription(r.Context(), sub.ID, time.Now().UTC())
			if err != nil {
				s.writeStoreError(w, err)
				return
			}
			sub = refreshed
		}
		plan, err := s.store.GetPlan(r.Context(), sub.PlanID)
		if err != nil {
			s.writeStoreError(w, err)
			return
		}
		resp, err := s.buildSubscriptionStatus(r.Context(), sub, plan)
		if err != nil {
			s.logger.Error("build subscription status failed", "err", err)
			writeAPIError(w, http.StatusInternalServerError, "server_error", "internal_error", "could not load subscription usage")
			return
		}
		data = append(data, *resp)
	}
	writeJSON(w, http.StatusOK, map[string]any{"object": "list", "data": data})
}

func (s *Server) handleCreateSubscription(w http.ResponseWriter, r *http.Request, _ *store.APIKey) {
	var req subscriptionCreateRequest
	if !decodeJSONBody(w, r, &req) {
		return
	}
	if req.AccountID <= 0 || req.PlanID <= 0 {
		writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "invalid_request", "account_id and plan_id are required")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), customModelWriteTimeout)
	defer cancel()
	if _, err := s.store.GetAccount(ctx, req.AccountID); err != nil {
		s.writeStoreError(w, err)
		return
	}
	plan, err := s.store.GetPlan(ctx, req.PlanID)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	if plan.Status != "active" {
		writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "plan_archived", "cannot subscribe to an archived plan")
		return
	}
	autoRenew := true
	if req.AutoRenew != nil {
		autoRenew = *req.AutoRenew
	}
	start := time.Now().UTC()
	end := store.AddPeriod(plan.Period, start)
	sub, err := s.store.CreateSubscription(ctx, req.AccountID, plan.ID, autoRenew, start, end)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	resp, err := s.buildSubscriptionStatus(ctx, &sub, plan)
	if err != nil {
		s.logger.Error("build subscription status failed", "err", err)
		writeAPIError(w, http.StatusInternalServerError, "server_error", "internal_error", "could not load subscription usage")
		return
	}
	writeJSON(w, http.StatusCreated, resp)
}

func (s *Server) loadSubscriptionResponse(ctx context.Context, id int64) (*subscriptionStatusResponse, error) {
	sub, err := s.store.GetSubscription(ctx, id)
	if err != nil {
		return nil, err
	}
	if sub.Status == "active" {
		refreshed, err := s.store.RefreshSubscription(ctx, id, time.Now().UTC())
		if err != nil {
			return nil, err
		}
		sub = refreshed
	}
	plan, err := s.store.GetPlan(ctx, sub.PlanID)
	if err != nil {
		return nil, err
	}
	return s.buildSubscriptionStatus(ctx, sub, plan)
}

func (s *Server) handleGetSubscription(w http.ResponseWriter, r *http.Request, _ *store.APIKey) {
	id, ok := parseIDParam(r, "id")
	if !ok {
		writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "invalid_request", "invalid subscription id")
		return
	}
	resp, err := s.loadSubscriptionResponse(r.Context(), id)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleUpdateSubscription(w http.ResponseWriter, r *http.Request, _ *store.APIKey) {
	id, ok := parseIDParam(r, "id")
	if !ok {
		writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "invalid_request", "invalid subscription id")
		return
	}
	var req subscriptionPatchRequest
	if !decodeJSONBody(w, r, &req) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), customModelWriteTimeout)
	defer cancel()
	if _, err := s.store.GetSubscription(ctx, id); err != nil {
		s.writeStoreError(w, err)
		return
	}
	if req.PlanID != nil {
		if *req.PlanID <= 0 {
			writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "invalid_request", "invalid plan_id")
			return
		}
		plan, err := s.store.GetPlan(ctx, *req.PlanID)
		if err != nil {
			s.writeStoreError(w, err)
			return
		}
		if plan.Status != "active" {
			writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "plan_archived", "cannot switch to an archived plan")
			return
		}
	}
	changed, err := s.store.UpdateSubscription(ctx, id, req.PlanID, req.AutoRenew, nil)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	if !changed {
		writeAPIError(w, http.StatusNotFound, "invalid_request_error", "subscription_not_found", "subscription not found")
		return
	}
	resp, err := s.loadSubscriptionResponse(ctx, id)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleCancelSubscription(w http.ResponseWriter, r *http.Request, _ *store.APIKey) {
	id, ok := parseIDParam(r, "id")
	if !ok {
		writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "invalid_request", "invalid subscription id")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), customModelWriteTimeout)
	defer cancel()
	if _, err := s.store.GetSubscription(ctx, id); err != nil {
		s.writeStoreError(w, err)
		return
	}
	changed, err := s.store.CancelSubscription(ctx, id)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	if !changed {
		writeAPIError(w, http.StatusConflict, "invalid_request_error", "subscription_not_active", "subscription is not active")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
