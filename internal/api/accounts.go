package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/UNITRONIX/OpenTokenizer/internal/auth"
	"github.com/UNITRONIX/OpenTokenizer/internal/config"
	"github.com/UNITRONIX/OpenTokenizer/internal/store"
)

var emailPattern = regexp.MustCompile(`^[^\s@]+@[^\s@]+\.[^\s@]+$`)

func normalizeEmail(email string) string {
	return strings.ToLower(strings.TrimSpace(email))
}

func validEmail(email string) bool {
	return len(email) <= 254 && emailPattern.MatchString(email)
}

func formatAPITime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func decodeJSONBody(w http.ResponseWriter, r *http.Request, v any) bool {
	body := http.MaxBytesReader(w, r.Body, maxRequestBodyBytes)
	if err := json.NewDecoder(body).Decode(v); err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "invalid_body",
			"invalid JSON body: "+err.Error())
		return false
	}
	return true
}

func parseIDParam(r *http.Request, name string) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue(name), 10, 64)
	if err != nil || id <= 0 {
		return 0, false
	}
	return id, true
}

func (s *Server) sessionTTL() time.Duration {
	if s.cfg.Accounts.SessionTTL.Duration > 0 {
		return s.cfg.Accounts.SessionTTL.Duration
	}
	return config.DefaultSessionTTL
}

func (s *Server) bcryptCost() int {
	c := s.cfg.Accounts.BcryptCost
	if c < 4 || c > 31 {
		return config.DefaultBcryptCost
	}
	return c
}

func (s *Server) requireSession(next sessionHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		token := bearerToken(r.Header.Get("Authorization"))
		if token == "" {
			discardBody(r)
			w.Header().Set("WWW-Authenticate", "Bearer")
			writeAPIError(w, http.StatusUnauthorized, "invalid_request_error", "invalid_session",
				"missing session token: send Authorization: Bearer <session token>")
			return
		}
		sess, err := s.store.LookupSession(r.Context(), auth.Hash(token))
		if err != nil {
			s.logger.Error("lookup session failed", "err", err)
			discardBody(r)
			writeAPIError(w, http.StatusInternalServerError, "server_error", "internal_error",
				"could not verify the session")
			return
		}
		if sess == nil {
			discardBody(r)
			w.Header().Set("WWW-Authenticate", "Bearer")
			writeAPIError(w, http.StatusUnauthorized, "invalid_request_error", "invalid_session",
				"invalid or expired session")
			return
		}
		acct, err := s.store.GetAccount(r.Context(), sess.AccountID)
		if err != nil {
			if errors.Is(err, store.ErrAccountNotFound) {
				discardBody(r)
				writeAPIError(w, http.StatusUnauthorized, "invalid_request_error", "invalid_session",
					"the account for this session no longer exists")
				return
			}
			s.logger.Error("load session account failed", "err", err)
			discardBody(r)
			writeAPIError(w, http.StatusInternalServerError, "server_error", "internal_error",
				"could not load the account")
			return
		}
		if acct.Status != "active" {
			discardBody(r)
			writeAPIError(w, http.StatusForbidden, "permission_error", "account_disabled",
				"this account is disabled")
			return
		}
		next(w, r, sess, acct)
	}
}

// writeStoreError maps store sentinel errors to API responses.
func (s *Server) writeStoreError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, store.ErrEmailExists):
		writeAPIError(w, http.StatusConflict, "invalid_request_error", "email_exists",
			"an account with this e-mail address already exists")
	case errors.Is(err, store.ErrAccountNotFound):
		writeAPIError(w, http.StatusNotFound, "invalid_request_error", "account_not_found",
			"account not found")
	case errors.Is(err, store.ErrGroupNotFound):
		writeAPIError(w, http.StatusNotFound, "invalid_request_error", "group_not_found",
			"account group not found")
	case errors.Is(err, store.ErrGroupNameExists):
		writeAPIError(w, http.StatusConflict, "invalid_request_error", "group_name_exists",
			"an account group with this name already exists")
	case errors.Is(err, store.ErrPlanNotFound):
		writeAPIError(w, http.StatusNotFound, "invalid_request_error", "plan_not_found",
			"plan not found")
	case errors.Is(err, store.ErrPlanSlugExists):
		writeAPIError(w, http.StatusConflict, "invalid_request_error", "plan_slug_exists",
			"a plan with this slug already exists")
	case errors.Is(err, store.ErrPlanInUse):
		writeAPIError(w, http.StatusConflict, "invalid_request_error", "plan_in_use",
			"the plan has subscriptions; archive it instead or remove the subscriptions first")
	case errors.Is(err, store.ErrSubscriptionNotFound):
		writeAPIError(w, http.StatusNotFound, "invalid_request_error", "subscription_not_found",
			"subscription not found")
	case errors.Is(err, store.ErrSubscriptionExists):
		writeAPIError(w, http.StatusConflict, "invalid_request_error", "subscription_exists",
			"the account already has an active subscription")
	case errors.Is(err, store.ErrInvoiceExists):
		writeAPIError(w, http.StatusConflict, "invalid_request_error", "invoice_exists",
			"an invoice for this account and period already exists")
	case errors.Is(err, store.ErrInvoiceNotFound):
		writeAPIError(w, http.StatusNotFound, "invalid_request_error", "invoice_not_found",
			"invoice not found")
	case errors.Is(err, store.ErrOrderNotFound):
		writeAPIError(w, http.StatusNotFound, "invalid_request_error", "order_not_found",
			"order not found")
	case errors.Is(err, store.ErrInvalidOrderStatus):
		writeAPIError(w, http.StatusConflict, "invalid_request_error", "invalid_order_status",
			"order status transition is not allowed; only pending orders can change")
	default:
		s.logger.Error("store operation failed", "err", err)
		writeAPIError(w, http.StatusInternalServerError, "server_error", "internal_error",
			"internal storage error")
	}
}

type accountResponse struct {
	ID            int64  `json:"id"`
	Email         string `json:"email"`
	DisplayName   string `json:"display_name"`
	Status        string `json:"status"`
	GroupID       *int64 `json:"group_id,omitempty"`
	CreatedAt     string `json:"created_at"`
	UpdatedAt     string `json:"updated_at"`
	Balance       string `json:"balance"`
	BalanceMicros int64  `json:"balance_micros"`
}

func accountJSON(a *store.Account) accountResponse {
	resp := accountResponse{
		ID:            a.ID,
		Email:         a.Email,
		DisplayName:   a.DisplayName,
		Status:        a.Status,
		CreatedAt:     formatAPITime(a.CreatedAt),
		UpdatedAt:     formatAPITime(a.UpdatedAt),
		Balance:       config.Price(a.BalanceMicros).String(),
		BalanceMicros: a.BalanceMicros,
	}
	if a.GroupID > 0 {
		id := a.GroupID
		resp.GroupID = &id
	}
	return resp
}

type ledgerEntryResponse struct {
	ID               int64  `json:"id"`
	AccountID        int64  `json:"account_id,omitempty"`
	TS               string `json:"ts"`
	Kind             string `json:"kind"`
	Amount           string `json:"amount"`
	AmountMicros     int64  `json:"amount_micros"`
	Cost             string `json:"cost"`
	CostMicros       int64  `json:"cost_micros"`
	Balance          string `json:"balance"`
	BalanceMicros    int64  `json:"balance_micros"`
	UsageEventID     int64  `json:"usage_event_id,omitempty"`
	ModelID          string `json:"model_id,omitempty"`
	PromptTokens     int    `json:"prompt_tokens,omitempty"`
	CompletionTokens int    `json:"completion_tokens,omitempty"`
	ThinkingTokens   int    `json:"thinking_tokens,omitempty"`
	Note             string `json:"note,omitempty"`
	CreatedBy        string `json:"created_by,omitempty"`
}

func ledgerJSON(e store.LedgerEntry) ledgerEntryResponse {
	return ledgerEntryResponse{
		ID:               e.ID,
		AccountID:        e.AccountID,
		TS:               formatAPITime(e.TS),
		Kind:             e.Kind,
		Amount:           config.Price(e.AmountMicros).String(),
		AmountMicros:     e.AmountMicros,
		Cost:             config.Price(e.CostMicros).String(),
		CostMicros:       e.CostMicros,
		Balance:          config.Price(e.BalanceAfterMicros).String(),
		BalanceMicros:    e.BalanceAfterMicros,
		UsageEventID:     e.UsageEventID,
		ModelID:          e.ModelID,
		PromptTokens:     e.PromptTokens,
		CompletionTokens: e.CompletionTokens,
		ThinkingTokens:   e.ThinkingTokens,
		Note:             e.Note,
		CreatedBy:        e.CreatedBy,
	}
}

func ledgerListJSON(entries []store.LedgerEntry) []ledgerEntryResponse {
	out := make([]ledgerEntryResponse, 0, len(entries))
	for _, e := range entries {
		out = append(out, ledgerJSON(e))
	}
	return out
}

type keyResponse struct {
	ID        int64    `json:"id"`
	Name      string   `json:"name"`
	Prefix    string   `json:"prefix"`
	Scopes    []string `json:"scopes"`
	AccountID *int64   `json:"account_id,omitempty"`
	CreatedAt string   `json:"created_at"`
	RevokedAt *string  `json:"revoked_at,omitempty"`
}

func keyJSON(k store.APIKey) keyResponse {
	resp := keyResponse{
		ID:        k.ID,
		Name:      k.Name,
		Prefix:    k.Prefix,
		Scopes:    k.Scopes,
		CreatedAt: formatAPITime(k.CreatedAt),
	}
	if k.AccountID > 0 {
		id := k.AccountID
		resp.AccountID = &id
	}
	if k.RevokedAt != nil {
		t := formatAPITime(*k.RevokedAt)
		resp.RevokedAt = &t
	}
	return resp
}

type keyCreatedResponse struct {
	keyResponse
	Key string `json:"key"`
}

type subscriptionStatusResponse struct {
	ID                     int64   `json:"id"`
	PlanID                 int64   `json:"plan_id"`
	PlanSlug               string  `json:"plan_slug"`
	PlanName               string  `json:"plan_name"`
	Status                 string  `json:"status"`
	Basis                  string  `json:"basis"`
	Period                 string  `json:"period"`
	Overage                string  `json:"overage"`
	CurrentPeriodStart     string  `json:"current_period_start"`
	CurrentPeriodEnd       string  `json:"current_period_end"`
	AutoRenew              bool    `json:"auto_renew"`
	TokensUsed             *int64  `json:"tokens_used,omitempty"`
	TokenQuota             *int64  `json:"token_quota,omitempty"`
	TokensRemaining        *int64  `json:"tokens_remaining,omitempty"`
	CreditsUsed            *string `json:"credits_used,omitempty"`
	CreditsUsedMicros      *int64  `json:"credits_used_micros,omitempty"`
	CreditsAllowance       *string `json:"credits_allowance,omitempty"`
	CreditsAllowanceMicros *int64  `json:"credits_allowance_micros,omitempty"`
	CreditsRemaining       *string `json:"credits_remaining,omitempty"`
	CreditsRemainingMicros *int64  `json:"credits_remaining_micros,omitempty"`
}

func (s *Server) buildSubscriptionStatus(ctx context.Context, sub *store.Subscription, plan *store.Plan) (*subscriptionStatusResponse, error) {
	out := &subscriptionStatusResponse{
		ID:                 sub.ID,
		PlanID:             sub.PlanID,
		PlanSlug:           plan.Slug,
		PlanName:           plan.Name,
		Status:             sub.Status,
		Basis:              plan.Basis,
		Period:             plan.Period,
		Overage:            plan.Overage,
		CurrentPeriodStart: formatAPITime(sub.CurrentPeriodStart),
		CurrentPeriodEnd:   formatAPITime(sub.CurrentPeriodEnd),
		AutoRenew:          sub.AutoRenew,
	}
	if sub.Status != "active" {
		return out, nil
	}
	tokens, cost, err := s.store.PeriodUsage(ctx, sub.AccountID, sub.CurrentPeriodStart, sub.CurrentPeriodEnd)
	if err != nil {
		return nil, err
	}
	if plan.Basis == "credits" {
		used := cost
		limit := plan.CreditAllowanceMicros
		remaining := limit - used
		if remaining < 0 {
			remaining = 0
		}
		usedStr := config.Price(used).String()
		limitStr := config.Price(limit).String()
		remainingStr := config.Price(remaining).String()
		out.CreditsUsed = &usedStr
		out.CreditsUsedMicros = &used
		out.CreditsAllowance = &limitStr
		out.CreditsAllowanceMicros = &limit
		out.CreditsRemaining = &remainingStr
		out.CreditsRemainingMicros = &remaining
	} else {
		used := tokens
		limit := plan.TokenQuota
		remaining := limit - used
		if remaining < 0 {
			remaining = 0
		}
		out.TokensUsed = &used
		out.TokenQuota = &limit
		out.TokensRemaining = &remaining
	}
	return out, nil
}

// currentSubscriptionStatus returns the active subscription status of an
// account after lazy renewal/expiry, or nil when there is none.
func (s *Server) currentSubscriptionStatus(ctx context.Context, accountID int64) (*subscriptionStatusResponse, error) {
	sub, err := s.store.GetActiveSubscription(ctx, accountID)
	if err != nil || sub == nil {
		return nil, err
	}
	refreshed, err := s.store.RefreshSubscription(ctx, sub.ID, time.Now().UTC())
	if err != nil {
		return nil, err
	}
	if refreshed.Status != "active" {
		return nil, nil
	}
	plan, err := s.store.GetPlan(ctx, refreshed.PlanID)
	if err != nil {
		if errors.Is(err, store.ErrPlanNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return s.buildSubscriptionStatus(ctx, refreshed, plan)
}

func (s *Server) accountGroup(ctx context.Context, acct *store.Account) (*store.AccountGroup, error) {
	if acct.GroupID <= 0 {
		return nil, nil
	}
	g, err := s.store.GetAccountGroup(ctx, acct.GroupID)
	if errors.Is(err, store.ErrGroupNotFound) {
		return nil, nil
	}
	return g, err
}

func parseOverrideJSON(raw string) (*config.BillingOverride, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "{}" {
		return nil, nil
	}
	var o config.BillingOverride
	if err := json.Unmarshal([]byte(trimmed), &o); err != nil {
		return nil, fmt.Errorf("invalid stored billing override: %w", err)
	}
	return &o, nil
}

func encodeOverride(o *config.BillingOverride) (string, error) {
	if o == nil {
		return "{}", nil
	}
	data, err := json.Marshal(o)
	if err != nil {
		return "", err
	}
	return string(data), nil
}

func (s *Server) validateOverride(o *config.BillingOverride) error {
	if o == nil {
		return nil
	}
	if o.BillingMethod != nil && *o.BillingMethod != "" {
		if !s.billing.MethodEnabled(*o.BillingMethod) {
			return fmt.Errorf("billing method %q is not enabled", *o.BillingMethod)
		}
	}
	return nil
}

func (s *Server) issueSession(ctx context.Context, acct *store.Account) (string, time.Time, error) {
	plain, _, hash, err := auth.GenerateSessionToken()
	if err != nil {
		return "", time.Time{}, err
	}
	expires := time.Now().UTC().Add(s.sessionTTL())
	if _, err := s.store.CreateSession(ctx, acct.ID, hash, expires); err != nil {
		return "", time.Time{}, err
	}
	return plain, expires, nil
}

// --- public billing/auth endpoints ---

func (s *Server) handleBillingMethods(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"object":              "list",
		"default_method":      s.billing.DefaultMethod(),
		"allow_method_choice": s.billing.AllowMethodChoice(),
		"unit":                s.billing.Unit(),
		"methods":             s.billing.Methods(true),
	})
}

type registerRequest struct {
	Email         string  `json:"email"`
	Password      string  `json:"password"`
	DisplayName   string  `json:"display_name"`
	BillingMethod *string `json:"billing_method"`
}

func (s *Server) handleRegister(w http.ResponseWriter, r *http.Request) {
	if !s.cfg.Accounts.RegistrationEnabled {
		discardBody(r)
		writeAPIError(w, http.StatusForbidden, "permission_error", "registration_disabled",
			"self-registration is disabled on this server")
		return
	}
	var req registerRequest
	if !decodeJSONBody(w, r, &req) {
		return
	}
	email := normalizeEmail(req.Email)
	if !validEmail(email) {
		writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "invalid_email",
			"a valid e-mail address is required")
		return
	}
	if err := auth.ValidatePassword(req.Password); err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "weak_password", err.Error())
		return
	}

	spec := "{}"
	if req.BillingMethod != nil && *req.BillingMethod != "" {
		method := strings.TrimSpace(*req.BillingMethod)
		if !s.billing.MethodSelectableAtRegistration(method) {
			writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "billing_method_not_allowed",
				fmt.Sprintf("billing method %q cannot be selected at registration", method))
			return
		}
		encoded, err := encodeOverride(&config.BillingOverride{BillingMethod: &method})
		if err != nil {
			writeAPIError(w, http.StatusInternalServerError, "server_error", "internal_error",
				"could not encode the billing settings")
			return
		}
		spec = encoded
	}

	hash, err := auth.HashPassword(req.Password, s.bcryptCost())
	if err != nil {
		s.logger.Error("hash password failed", "err", err)
		writeAPIError(w, http.StatusInternalServerError, "server_error", "internal_error",
			"could not create the account")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), customModelWriteTimeout)
	defer cancel()
	acct, err := s.store.CreateAccount(ctx, email, hash, strings.TrimSpace(req.DisplayName), spec)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	plain, expires, err := s.issueSession(ctx, &acct)
	if err != nil {
		s.logger.Error("create session failed", "err", err)
		writeAPIError(w, http.StatusInternalServerError, "server_error", "internal_error",
			"could not create a login session")
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"account":    accountJSON(&acct),
		"token":      plain,
		"expires_at": formatAPITime(expires),
	})
}

type loginRequest struct {
	Email    string `json:"email"`
	Password string `json:"password"`
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	var req loginRequest
	if !decodeJSONBody(w, r, &req) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), customModelWriteTimeout)
	defer cancel()
	acct, err := s.store.GetAccountByEmail(ctx, req.Email)
	if err != nil {
		s.logger.Error("login lookup failed", "err", err)
		writeAPIError(w, http.StatusInternalServerError, "server_error", "internal_error",
			"could not log in")
		return
	}
	if acct == nil || acct.PasswordHash == "" || !auth.CheckPassword(acct.PasswordHash, req.Password) {
		if acct == nil {
			auth.BurnPasswordCheck(req.Password)
		}
		writeAPIError(w, http.StatusUnauthorized, "invalid_request_error", "invalid_credentials",
			"invalid e-mail address or password")
		return
	}
	if acct.Status != "active" {
		writeAPIError(w, http.StatusForbidden, "permission_error", "account_disabled",
			"this account is disabled")
		return
	}
	plain, expires, err := s.issueSession(ctx, acct)
	if err != nil {
		s.logger.Error("create session failed", "err", err)
		writeAPIError(w, http.StatusInternalServerError, "server_error", "internal_error",
			"could not create a login session")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"account":    accountJSON(acct),
		"token":      plain,
		"expires_at": formatAPITime(expires),
	})
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request, sess *store.Session, _ *store.Account) {
	if _, err := s.store.RevokeSession(r.Context(), sess.TokenHash); err != nil {
		s.logger.Error("revoke session failed", "err", err)
		writeAPIError(w, http.StatusInternalServerError, "server_error", "internal_error",
			"could not log out")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// --- account endpoints (session) ---

func (s *Server) handleAccountMe(w http.ResponseWriter, r *http.Request, _ *store.Session, acct *store.Account) {
	ctx := r.Context()
	group, err := s.accountGroup(ctx, acct)
	if err != nil {
		s.logger.Error("load account group failed", "err", err)
		writeAPIError(w, http.StatusInternalServerError, "server_error", "internal_error", "could not load the account group")
		return
	}
	settings, err := s.billing.Effective(acct, group)
	if err != nil {
		s.logger.Error("resolve billing settings failed", "err", err)
		writeAPIError(w, http.StatusInternalServerError, "server_error", "internal_error", "could not resolve billing settings")
		return
	}
	sub, err := s.currentSubscriptionStatus(ctx, acct.ID)
	if err != nil {
		s.logger.Error("load subscription failed", "err", err)
		writeAPIError(w, http.StatusInternalServerError, "server_error", "internal_error", "could not load the subscription")
		return
	}
	keys, err := s.store.ListKeys(ctx)
	if err != nil {
		s.logger.Error("list keys failed", "err", err)
		writeAPIError(w, http.StatusInternalServerError, "server_error", "internal_error", "could not load the API keys")
		return
	}
	keyCount := 0
	for _, k := range keys {
		if k.AccountID == acct.ID && k.RevokedAt == nil {
			keyCount++
		}
	}
	var groupInfo any
	if group != nil {
		groupInfo = groupJSON(group)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"account": accountJSON(acct),
		"group":   groupInfo,
		"billing": map[string]any{
			"method":                 settings.Method,
			"allow_negative_balance": settings.AllowNegativeBalance,
			"unit":                   s.billing.Unit(),
			"balance":                config.Price(acct.BalanceMicros).String(),
			"balance_micros":         acct.BalanceMicros,
			"subscription":           sub,
		},
		"key_count": keyCount,
	})
}

type tariffResponse struct {
	ModelID    string `json:"model_id"`
	Prompt     string `json:"prompt"`
	Completion string `json:"completion"`
	Thinking   string `json:"thinking"`
}

func (s *Server) handleAccountBilling(w http.ResponseWriter, r *http.Request, _ *store.Session, acct *store.Account) {
	ctx := r.Context()
	group, err := s.accountGroup(ctx, acct)
	if err != nil {
		s.logger.Error("load account group failed", "err", err)
		writeAPIError(w, http.StatusInternalServerError, "server_error", "internal_error", "could not load the account group")
		return
	}
	settings, err := s.billing.Effective(acct, group)
	if err != nil {
		s.logger.Error("resolve billing settings failed", "err", err)
		writeAPIError(w, http.StatusInternalServerError, "server_error", "internal_error", "could not resolve billing settings")
		return
	}
	sub, err := s.currentSubscriptionStatus(ctx, acct.ID)
	if err != nil {
		s.logger.Error("load subscription failed", "err", err)
		writeAPIError(w, http.StatusInternalServerError, "server_error", "internal_error", "could not load the subscription")
		return
	}
	models := s.cat.List()
	tariffs := make([]tariffResponse, 0, len(models))
	for _, m := range models {
		t, err := s.billing.ResolveTariff(m, acct, group)
		if err != nil {
			s.logger.Error("resolve tariff failed", "model", m.ID, "err", err)
			writeAPIError(w, http.StatusInternalServerError, "server_error", "internal_error", "could not resolve model prices")
			return
		}
		tariffs = append(tariffs, tariffResponse{
			ModelID:    m.ID,
			Prompt:     t.Prompt.String(),
			Completion: t.Completion.String(),
			Thinking:   t.Thinking.String(),
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"method":                 settings.Method,
		"allow_negative_balance": settings.AllowNegativeBalance,
		"unit":                   s.billing.Unit(),
		"subscription":           sub,
		"tariffs":                tariffs,
	})
}

func parseLedgerQuery(r *http.Request) (limit int, before int64) {
	limit = 50
	if raw := r.URL.Query().Get("limit"); raw != "" {
		if v, err := strconv.Atoi(raw); err == nil && v > 0 {
			limit = v
		}
	}
	if raw := r.URL.Query().Get("before"); raw != "" {
		if v, err := strconv.ParseInt(raw, 10, 64); err == nil && v > 0 {
			before = v
		}
	}
	return limit, before
}

func (s *Server) handleAccountLedger(w http.ResponseWriter, r *http.Request, _ *store.Session, acct *store.Account) {
	limit, before := parseLedgerQuery(r)
	entries, err := s.store.ListLedger(r.Context(), acct.ID, limit, before)
	if err != nil {
		s.logger.Error("list ledger failed", "err", err)
		writeAPIError(w, http.StatusInternalServerError, "server_error", "internal_error", "could not load the ledger")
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

func (s *Server) handleAccountKeys(w http.ResponseWriter, r *http.Request, _ *store.Session, acct *store.Account) {
	keys, err := s.store.ListKeys(r.Context())
	if err != nil {
		s.logger.Error("list keys failed", "err", err)
		writeAPIError(w, http.StatusInternalServerError, "server_error", "internal_error", "could not load the API keys")
		return
	}
	data := make([]keyResponse, 0)
	for _, k := range keys {
		if k.AccountID == acct.ID {
			data = append(data, keyJSON(k))
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"object": "list", "data": data})
}

type accountKeyCreateRequest struct {
	Name string `json:"name"`
}

func (s *Server) handleAccountCreateKey(w http.ResponseWriter, r *http.Request, _ *store.Session, acct *store.Account) {
	var req accountKeyCreateRequest
	if !decodeJSONBody(w, r, &req) {
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "invalid_request", "name is required")
		return
	}
	plain, prefix, hash, err := auth.GenerateKey()
	if err != nil {
		s.logger.Error("generate key failed", "err", err)
		writeAPIError(w, http.StatusInternalServerError, "server_error", "internal_error", "could not create the API key")
		return
	}
	scopes := []string{auth.ScopeChat, auth.ScopeModelsRead}
	ctx, cancel := context.WithTimeout(r.Context(), customModelWriteTimeout)
	defer cancel()
	k, err := s.store.CreateKey(ctx, name, prefix, hash, scopes, acct.ID)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, keyCreatedResponse{keyResponse: keyJSON(k), Key: plain})
}

func (s *Server) handleAccountDeleteKey(w http.ResponseWriter, r *http.Request, _ *store.Session, acct *store.Account) {
	id, ok := parseIDParam(r, "id")
	if !ok {
		writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "invalid_request", "invalid key id")
		return
	}
	k, err := s.store.GetKey(r.Context(), id)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	if k == nil || k.AccountID != acct.ID {
		writeAPIError(w, http.StatusNotFound, "invalid_request_error", "key_not_found", "API key not found")
		return
	}
	revoked, err := s.store.RevokeKey(r.Context(), id)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	if !revoked {
		writeAPIError(w, http.StatusNotFound, "invalid_request_error", "key_not_found", "API key is already revoked")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
