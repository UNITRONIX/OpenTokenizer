package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/UNITRONIX/OpenTokenizer/internal/auth"
	"github.com/UNITRONIX/OpenTokenizer/internal/billing"
	"github.com/UNITRONIX/OpenTokenizer/internal/catalog"
	"github.com/UNITRONIX/OpenTokenizer/internal/config"
	"github.com/UNITRONIX/OpenTokenizer/internal/mcp"
	"github.com/UNITRONIX/OpenTokenizer/internal/payment"
	"github.com/UNITRONIX/OpenTokenizer/internal/provider"
	"github.com/UNITRONIX/OpenTokenizer/internal/store"
)

const (
	statusAvailable   = "available"
	statusUnavailable = "unavailable"
	healthCacheTTL    = 10 * time.Second
	healthTimeout     = 2 * time.Second
)

type Server struct {
	cfg       *config.Config
	cat       *catalog.Catalog
	providers map[string]provider.Provider
	mcp       *mcp.Manager
	store     *store.Store
	billing   *billing.Engine
	payments  *payment.Service
	logger    *slog.Logger
	mux       *http.ServeMux
	startedAt time.Time

	healthMu    sync.Mutex
	healthCache map[string]healthEntry
}

// StartBillingWorker runs the configured background billing maintenance
// (subscription renewal/expiry, credit lot expiry and alerts). The returned
// stop function is safe to call multiple times.
func (s *Server) StartBillingWorker(ctx context.Context) func() {
	return s.billing.StartWorker(ctx)
}

type healthEntry struct {
	status string
	at     time.Time
}

type authedHandler func(w http.ResponseWriter, r *http.Request, key *store.APIKey)

type sessionHandler func(w http.ResponseWriter, r *http.Request, sess *store.Session, acct *store.Account)

func New(cfg *config.Config, cat *catalog.Catalog, providers map[string]provider.Provider, mcpMgr *mcp.Manager, st *store.Store, logger *slog.Logger) *Server {
	billingEngine := billing.New(cfg, st, logger)
	s := &Server{
		cfg:         cfg,
		cat:         cat,
		providers:   providers,
		mcp:         mcpMgr,
		store:       st,
		billing:     billingEngine,
		payments:    payment.NewService(cfg, st, billingEngine, logger),
		logger:      logger,
		mux:         http.NewServeMux(),
		startedAt:   time.Now(),
		healthCache: map[string]healthEntry{},
	}
	s.mux.HandleFunc("GET /healthz", s.handleHealthz)
	s.mux.HandleFunc("GET /readyz", s.handleReadyz)
	s.mux.HandleFunc("GET /v1/tokenizer/payments/providers", s.handlePaymentProviders)
	s.mux.HandleFunc("POST /v1/tokenizer/payments/webhook/{provider}", s.handlePaymentWebhook)
	s.mux.HandleFunc("GET /v1/models", s.requireScope(auth.ScopeModelsRead, s.handleListModels))
	s.mux.HandleFunc("GET /v1/tokenizer/catalog", s.requireScope(auth.ScopeModelsRead, s.handleCatalog))
	s.mux.HandleFunc("GET /v1/tokenizer/catalog/{id}", s.requireScope(auth.ScopeModelsRead, s.handleCatalogModel))
	s.mux.HandleFunc("POST /v1/tokenizer/models", s.requireScope(auth.ScopeAdmin, s.handleCreateModel))
	s.mux.HandleFunc("PATCH /v1/tokenizer/models/{id}", s.requireScope(auth.ScopeAdmin, s.handleUpdateModel))
	s.mux.HandleFunc("DELETE /v1/tokenizer/models/{id}", s.requireScope(auth.ScopeAdmin, s.handleDeleteModel))
	// Public billing/auth endpoints.
	s.mux.HandleFunc("GET /v1/tokenizer/billing/methods", s.handleBillingMethods)
	s.mux.HandleFunc("GET /v1/tokenizer/plans", s.handleListPlans)
	s.mux.HandleFunc("POST /v1/tokenizer/auth/register", s.handleRegister)
	s.mux.HandleFunc("POST /v1/tokenizer/auth/login", s.handleLogin)
	// Account endpoints (login sessions).
	s.mux.HandleFunc("POST /v1/tokenizer/auth/logout", s.requireSession(s.handleLogout))
	s.mux.HandleFunc("GET /v1/tokenizer/account/me", s.requireSession(s.handleAccountMe))
	s.mux.HandleFunc("GET /v1/tokenizer/account/billing", s.requireSession(s.handleAccountBilling))
	s.mux.HandleFunc("GET /v1/tokenizer/account/ledger", s.requireSession(s.handleAccountLedger))
	s.mux.HandleFunc("GET /v1/tokenizer/account/keys", s.requireSession(s.handleAccountKeys))
	s.mux.HandleFunc("POST /v1/tokenizer/account/keys", s.requireSession(s.handleAccountCreateKey))
	s.mux.HandleFunc("DELETE /v1/tokenizer/account/keys/{id}", s.requireSession(s.handleAccountDeleteKey))
	// Admin endpoints (API keys with the admin scope).
	s.mux.HandleFunc("GET /v1/tokenizer/account-groups", s.requireScope(auth.ScopeAdmin, s.handleListGroups))
	s.mux.HandleFunc("POST /v1/tokenizer/account-groups", s.requireScope(auth.ScopeAdmin, s.handleCreateGroup))
	s.mux.HandleFunc("GET /v1/tokenizer/account-groups/{id}", s.requireScope(auth.ScopeAdmin, s.handleGetGroup))
	s.mux.HandleFunc("PATCH /v1/tokenizer/account-groups/{id}", s.requireScope(auth.ScopeAdmin, s.handleUpdateGroup))
	s.mux.HandleFunc("DELETE /v1/tokenizer/account-groups/{id}", s.requireScope(auth.ScopeAdmin, s.handleDeleteGroup))
	s.mux.HandleFunc("GET /v1/tokenizer/accounts", s.requireScope(auth.ScopeAdmin, s.handleListAccounts))
	s.mux.HandleFunc("POST /v1/tokenizer/accounts", s.requireScope(auth.ScopeAdmin, s.handleCreateAccount))
	s.mux.HandleFunc("GET /v1/tokenizer/accounts/{id}", s.requireScope(auth.ScopeAdmin, s.handleGetAccount))
	s.mux.HandleFunc("PATCH /v1/tokenizer/accounts/{id}", s.requireScope(auth.ScopeAdmin, s.handleUpdateAccount))
	s.mux.HandleFunc("POST /v1/tokenizer/accounts/{id}/credits", s.requireScope(auth.ScopeAdmin, s.handleAdjustCredits))
	s.mux.HandleFunc("GET /v1/tokenizer/accounts/{id}/ledger", s.requireScope(auth.ScopeAdmin, s.handleAdminLedger))
	s.mux.HandleFunc("GET /v1/tokenizer/accounts/{id}/keys", s.requireScope(auth.ScopeAdmin, s.handleAdminAccountKeys))
	s.mux.HandleFunc("POST /v1/tokenizer/accounts/{id}/keys", s.requireScope(auth.ScopeAdmin, s.handleAdminCreateAccountKey))
	s.mux.HandleFunc("POST /v1/tokenizer/plans", s.requireScope(auth.ScopeAdmin, s.handleCreatePlan))
	s.mux.HandleFunc("GET /v1/tokenizer/plans/{id}", s.requireScope(auth.ScopeAdmin, s.handleGetPlan))
	s.mux.HandleFunc("PATCH /v1/tokenizer/plans/{id}", s.requireScope(auth.ScopeAdmin, s.handleUpdatePlan))
	s.mux.HandleFunc("DELETE /v1/tokenizer/plans/{id}", s.requireScope(auth.ScopeAdmin, s.handleDeletePlan))
	s.mux.HandleFunc("GET /v1/tokenizer/subscriptions", s.requireScope(auth.ScopeAdmin, s.handleListSubscriptions))
	s.mux.HandleFunc("POST /v1/tokenizer/subscriptions", s.requireScope(auth.ScopeAdmin, s.handleCreateSubscription))
	s.mux.HandleFunc("GET /v1/tokenizer/subscriptions/{id}", s.requireScope(auth.ScopeAdmin, s.handleGetSubscription))
	s.mux.HandleFunc("PATCH /v1/tokenizer/subscriptions/{id}", s.requireScope(auth.ScopeAdmin, s.handleUpdateSubscription))
	s.mux.HandleFunc("DELETE /v1/tokenizer/subscriptions/{id}", s.requireScope(auth.ScopeAdmin, s.handleCancelSubscription))
	s.mux.HandleFunc("GET /v1/tokenizer/account/usage", s.requireSession(s.handleAccountUsage))
	s.mux.HandleFunc("GET /v1/tokenizer/account/invoices", s.requireSession(s.handleAccountInvoices))
	s.mux.HandleFunc("GET /v1/tokenizer/account/invoices/{id}", s.requireSession(s.handleAccountInvoice))
	s.mux.HandleFunc("GET /v1/tokenizer/account/orders", s.requireSession(s.handleAccountOrders))
	s.mux.HandleFunc("GET /v1/tokenizer/account/orders/{id}", s.requireSession(s.handleAccountOrder))
	s.mux.HandleFunc("POST /v1/tokenizer/account/checkout", s.requireSession(s.handleAccountCheckout))
	s.mux.HandleFunc("GET /v1/tokenizer/account/alerts", s.requireSession(s.handleAccountAlerts))
	s.mux.HandleFunc("GET /v1/tokenizer/account/credit-lots", s.requireSession(s.handleAccountCreditLots))
	s.mux.HandleFunc("GET /v1/tokenizer/usage", s.requireScope(auth.ScopeAdmin, s.handleAdminUsage))
	s.mux.HandleFunc("GET /v1/tokenizer/accounts/{id}/usage", s.requireScope(auth.ScopeAdmin, s.handleAdminAccountUsage))
	s.mux.HandleFunc("GET /v1/tokenizer/accounts/{id}/credit-lots", s.requireScope(auth.ScopeAdmin, s.handleAdminCreditLots))
	s.mux.HandleFunc("POST /v1/tokenizer/invoices", s.requireScope(auth.ScopeAdmin, s.handleCreateInvoice))
	s.mux.HandleFunc("GET /v1/tokenizer/invoices", s.requireScope(auth.ScopeAdmin, s.handleListInvoices))
	s.mux.HandleFunc("GET /v1/tokenizer/invoices/{id}", s.requireScope(auth.ScopeAdmin, s.handleGetInvoice))
	s.mux.HandleFunc("POST /v1/tokenizer/orders", s.requireScope(auth.ScopeAdmin, s.handleCreateOrder))
	s.mux.HandleFunc("GET /v1/tokenizer/orders", s.requireScope(auth.ScopeAdmin, s.handleListOrders))
	s.mux.HandleFunc("GET /v1/tokenizer/orders/{id}", s.requireScope(auth.ScopeAdmin, s.handleGetOrder))
	s.mux.HandleFunc("PATCH /v1/tokenizer/orders/{id}", s.requireScope(auth.ScopeAdmin, s.handleUpdateOrder))
	s.mux.HandleFunc("POST /v1/tokenizer/orders/{id}/checkout", s.requireScope(auth.ScopeAdmin, s.handleAdminOrderCheckout))
	s.mux.HandleFunc("GET /v1/tokenizer/payments/events", s.requireScope(auth.ScopeAdmin, s.handleListPaymentEvents))
	s.mux.HandleFunc("GET /v1/tokenizer/payments/health", s.requireScope(auth.ScopeAdmin, s.handlePaymentHealth))
	s.mux.HandleFunc("GET /v1/tokenizer/alerts", s.requireScope(auth.ScopeAdmin, s.handleAdminAlerts))
	s.mux.HandleFunc("POST /v1/tokenizer/billing/maintenance", s.requireScope(auth.ScopeAdmin, s.handleRunMaintenance))
	s.mux.HandleFunc("POST /v1/chat/completions", s.requireScope(auth.ScopeChat, s.handleChatCompletions))
	s.mux.HandleFunc("/", s.handleNotFound)
	return s
}

func (s *Server) Handler() http.Handler {
	return s.loggingMiddleware(s.mux)
}

// --- middleware ---

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(b)
}

func (w *statusWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *statusWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

func (s *Server) loggingMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		sw := &statusWriter{ResponseWriter: w}
		next.ServeHTTP(sw, r)
		status := sw.status
		if status == 0 {
			status = http.StatusOK
		}
		s.logger.Info("http request",
			"method", r.Method,
			"path", r.URL.Path,
			"status", status,
			"duration_ms", time.Since(start).Milliseconds(),
		)
	})
}

func (s *Server) requireScope(scope string, next authedHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.cfg.Auth.Mode == "open" {
			next(w, r, nil)
			return
		}
		token := bearerToken(r.Header.Get("Authorization"))
		if token == "" {
			discardBody(r)
			w.Header().Set("WWW-Authenticate", "Bearer")
			writeAPIError(w, http.StatusUnauthorized, "invalid_request_error", "missing_api_key",
				"missing API key: send Authorization: Bearer <key>")
			return
		}
		key, err := s.store.LookupKey(r.Context(), auth.Hash(token))
		if err != nil {
			s.logger.Error("lookup api key failed", "err", err)
			discardBody(r)
			writeAPIError(w, http.StatusInternalServerError, "server_error", "internal_error",
				"could not verify the API key")
			return
		}
		if key == nil {
			discardBody(r)
			w.Header().Set("WWW-Authenticate", "Bearer")
			writeAPIError(w, http.StatusUnauthorized, "invalid_request_error", "invalid_api_key",
				"invalid or revoked API key")
			return
		}
		if key.AccountID != 0 && key.AccountStatus != "active" {
			discardBody(r)
			writeAPIError(w, http.StatusForbidden, "permission_error", "account_disabled",
				"the account for this API key is disabled")
			return
		}
		if !auth.HasScope(key.Scopes, scope) {
			discardBody(r)
			writeAPIError(w, http.StatusForbidden, "permission_error", "insufficient_scope",
				fmt.Sprintf("this API key is missing the %q scope", scope))
			return
		}
		next(w, r, key)
	}
}

// discardBody drains a small request body before an early error response so
// the server can close the connection cleanly instead of resetting it while
// request bytes are still unread.
func discardBody(r *http.Request) {
	if r.Body == nil {
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(r.Body, 256<<10))
}

func bearerToken(header string) string {
	const prefix = "bearer "
	if len(header) < len(prefix) || !strings.EqualFold(header[:len(prefix)], prefix) {
		return ""
	}
	return strings.TrimSpace(header[len(prefix):])
}

// --- JSON helpers ---

type apiError struct {
	Message string  `json:"message"`
	Type    string  `json:"type"`
	Param   *string `json:"param"`
	Code    string  `json:"code"`
}

type apiErrorEnvelope struct {
	Error apiError `json:"error"`
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeAPIError(w http.ResponseWriter, status int, errType, code, message string) {
	writeJSON(w, status, apiErrorEnvelope{Error: apiError{
		Message: message,
		Type:    errType,
		Code:    code,
	}})
}

// --- health / readiness ---

func (s *Server) handleHealthz(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) handleReadyz(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()

	overall := true
	checks := map[string]any{}

	if err := s.store.Ping(ctx); err != nil {
		checks["database"] = "unavailable"
		overall = false
	} else {
		checks["database"] = "ok"
	}

	type providerResult struct {
		name string
		ok   bool
	}
	results := make(chan providerResult, len(s.providers))
	for name, p := range s.providers {
		go func(name string, p provider.Provider) {
			hctx, hcancel := context.WithTimeout(ctx, 3*time.Second)
			defer hcancel()
			results <- providerResult{name: name, ok: p.Health(hctx) == nil}
		}(name, p)
	}
	providers := make(map[string]string, len(s.providers))
	for range s.providers {
		res := <-results
		if res.ok {
			providers[res.name] = "ok"
		} else {
			providers[res.name] = "unavailable"
			overall = false
		}
	}
	checks["providers"] = providers

	if s.mcp != nil && !s.mcp.Empty() {
		mcpStatuses := s.mcp.Statuses(ctx)
		checks["mcp_servers"] = mcpStatuses
		for _, st := range mcpStatuses {
			if st != mcp.StatusAvailable {
				overall = false
			}
		}
	}

	status := "ok"
	code := http.StatusOK
	if !overall {
		status = "degraded"
		code = http.StatusServiceUnavailable
	}
	writeJSON(w, code, map[string]any{"status": status, "checks": checks})
}

// providerStatus returns the cached availability of a provider ("available"
// or "unavailable"), re-checking it at most every healthCacheTTL.
func (s *Server) providerStatus(name string) string {
	s.healthMu.Lock()
	entry, ok := s.healthCache[name]
	s.healthMu.Unlock()
	if ok && time.Since(entry.at) < healthCacheTTL {
		return entry.status
	}

	status := statusAvailable
	p := s.providers[name]
	if p == nil {
		status = statusUnavailable
	} else {
		ctx, cancel := context.WithTimeout(context.Background(), healthTimeout)
		if p.Health(ctx) != nil {
			status = statusUnavailable
		}
		cancel()
	}

	s.healthMu.Lock()
	s.healthCache[name] = healthEntry{status: status, at: time.Now()}
	s.healthMu.Unlock()
	return status
}

// --- catalog / models ---

type mcpSnapshot struct {
	statuses map[string]string
	tools    map[string][]catalog.MCPToolInfo
}

func (s *Server) mcpSnapshot(ctx context.Context) *mcpSnapshot {
	if s.mcp == nil || s.mcp.Empty() {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	snap := &mcpSnapshot{
		statuses: s.mcp.Statuses(ctx),
		tools:    map[string][]catalog.MCPToolInfo{},
	}
	allTools, err := s.mcp.Tools(ctx, s.mcp.Names())
	if err == nil {
		for _, t := range allTools {
			snap.tools[t.Server] = append(snap.tools[t.Server], catalog.MCPToolInfo{
				Name:        t.Name,
				Description: t.Description,
			})
		}
	}
	return snap
}

func (s *Server) catalogInfo(m config.ModelConfig, snap *mcpSnapshot) catalog.Info {
	info := catalog.InfoFor(m, s.providerStatus(m.Provider), s.cfg.SystemPrompt)
	if s.billing != nil {
		if tariff, err := s.billing.ResolveTariff(m, nil, nil); err == nil && !tariff.IsZero() {
			info.Pricing = &catalog.PricingInfo{
				Prompt:     tariff.Prompt.String(),
				Completion: tariff.Completion.String(),
				Thinking:   tariff.Thinking.String(),
			}
		}
	}
	if snap == nil || s.mcp == nil {
		return info
	}
	meta := make(map[string]mcp.Server)
	for _, srv := range s.mcp.Servers() {
		meta[srv.Name] = srv
	}
	for _, name := range m.MCPServerSelection(s.cfg.MCPServers) {
		srv, ok := meta[name]
		if !ok {
			continue
		}
		status := snap.statuses[name]
		if status == "" {
			status = mcp.StatusUnavailable
		}
		tools := snap.tools[name]
		if tools == nil {
			tools = []catalog.MCPToolInfo{}
		}
		info.MCPServers = append(info.MCPServers, catalog.MCPServerInfo{
			Name:        name,
			Description: srv.Description,
			Status:      status,
			Tools:       tools,
		})
	}
	return info
}

func (s *Server) handleCatalog(w http.ResponseWriter, r *http.Request, _ *store.APIKey) {
	models := s.cat.List()
	snap := s.mcpSnapshot(r.Context())
	data := make([]catalog.Info, 0, len(models))
	for _, m := range models {
		data = append(data, s.catalogInfo(m, snap))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"object":  "list",
		"source":  "local",
		"billing": s.billingCatalogInfo(),
		"data":    data,
	})
}

func (s *Server) billingCatalogInfo() map[string]any {
	return map[string]any{
		"unit":           s.billing.Unit(),
		"default_method": s.billing.DefaultMethod(),
		"methods":        s.billing.Methods(false),
	}
}

func (s *Server) handleCatalogModel(w http.ResponseWriter, r *http.Request, _ *store.APIKey) {
	id := r.PathValue("id")
	m, ok := s.cat.Get(id)
	if !ok {
		writeAPIError(w, http.StatusNotFound, "invalid_request_error", "model_not_found",
			fmt.Sprintf("model %q is not in the catalog", id))
		return
	}
	writeJSON(w, http.StatusOK, s.catalogInfo(m, s.mcpSnapshot(r.Context())))
}

func (s *Server) handleListModels(w http.ResponseWriter, r *http.Request, _ *store.APIKey) {
	models := s.cat.List()
	data := make([]map[string]any, 0, len(models))
	for _, m := range models {
		data = append(data, map[string]any{
			"id":       m.ID,
			"object":   "model",
			"created":  s.startedAt.Unix(),
			"owned_by": m.Provider,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"object": "list",
		"data":   data,
	})
}

func (s *Server) handleNotFound(w http.ResponseWriter, r *http.Request) {
	writeAPIError(w, http.StatusNotFound, "invalid_request_error", "not_found",
		fmt.Sprintf("unknown endpoint %s %s", r.Method, r.URL.Path))
}
