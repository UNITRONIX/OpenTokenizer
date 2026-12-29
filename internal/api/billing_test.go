package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/UNITRONIX/OpenTokenizer/internal/auth"
	"github.com/UNITRONIX/OpenTokenizer/internal/config"
)

func testBoolPtr(v bool) *bool { return &v }

func testPriceMust(s string) *config.Price {
	p, err := config.ParsePrice(s)
	if err != nil {
		panic(err)
	}
	return &p
}

func billingConfig() config.BillingConfig {
	return config.BillingConfig{
		Unit:          config.BillingUnit{Singular: "Credit", Plural: "Credits"},
		DefaultMethod: "free",
		Registration:  config.BillingRegistrationConfig{AllowMethodChoice: true},
		Methods: map[string]config.MethodConfig{
			"free":          {Enabled: testBoolPtr(true), SelfService: testBoolPtr(true), Title: "Free"},
			"credits":       {Enabled: testBoolPtr(true), SelfService: testBoolPtr(true), Title: "Credits"},
			"pay_per_token": {Enabled: testBoolPtr(true), SelfService: testBoolPtr(false), Title: "Pay per token"},
		},
		DefaultPrices: config.PriceConfig{
			Prompt:     testPriceMust("1"),
			Completion: testPriceMust("2"),
		},
	}
}

func newBillingEnv(t *testing.T, customize func(*config.Config)) (*testEnv, string) {
	t.Helper()
	env := newTestEnvWithConfig(t, "keys", func(cfg *config.Config) {
		cfg.Accounts = config.AccountsConfig{
			RegistrationEnabled: true,
			SessionTTL:          config.Duration{Duration: time.Hour},
			BcryptCost:          4,
		}
		cfg.Billing = billingConfig()
		if customize != nil {
			customize(cfg)
		}
	})
	admin := env.createKey(t, auth.ScopeAdmin)
	return env, admin
}

type accountResp struct {
	ID            int64  `json:"id"`
	Email         string `json:"email"`
	DisplayName   string `json:"display_name"`
	Status        string `json:"status"`
	Balance       string `json:"balance"`
	BalanceMicros int64  `json:"balance_micros"`
}

type subStatusResp struct {
	ID               int64   `json:"id"`
	PlanID           int64   `json:"plan_id"`
	PlanSlug         string  `json:"plan_slug"`
	PlanName         string  `json:"plan_name"`
	Status           string  `json:"status"`
	Basis            string  `json:"basis"`
	Overage          string  `json:"overage"`
	AutoRenew        bool    `json:"auto_renew"`
	TokensUsed       *int64  `json:"tokens_used"`
	TokenQuota       *int64  `json:"token_quota"`
	TokensRemaining  *int64  `json:"tokens_remaining"`
	CreditsUsed      *string `json:"credits_used"`
	CreditsRemaining *string `json:"credits_remaining"`
}

type meResp struct {
	Account accountResp `json:"account"`
	Billing struct {
		Method               string         `json:"method"`
		AllowNegativeBalance bool           `json:"allow_negative_balance"`
		Balance              string         `json:"balance"`
		BalanceMicros        int64          `json:"balance_micros"`
		Unit                 map[string]any `json:"unit"`
		Subscription         *subStatusResp `json:"subscription"`
	} `json:"billing"`
	KeyCount int `json:"key_count"`
}

type ledgerResp struct {
	Object string `json:"object"`
	Data   []struct {
		ID               int64  `json:"id"`
		Kind             string `json:"kind"`
		AmountMicros     int64  `json:"amount_micros"`
		CostMicros       int64  `json:"cost_micros"`
		BalanceMicros    int64  `json:"balance_micros"`
		PromptTokens     int    `json:"prompt_tokens"`
		CompletionTokens int    `json:"completion_tokens"`
		ThinkingTokens   int    `json:"thinking_tokens"`
		Note             string `json:"note"`
		UsageEventID     int64  `json:"usage_event_id"`
	} `json:"data"`
}

type keyCreatedResp struct {
	ID        int64    `json:"id"`
	Name      string   `json:"name"`
	Key       string   `json:"key"`
	Prefix    string   `json:"prefix"`
	AccountID *int64   `json:"account_id"`
	Scopes    []string `json:"scopes"`
}

type adminAccountDetailResp struct {
	Account          accountResp `json:"account"`
	BillingOverrides *struct {
		BillingMethod        *string `json:"billing_method"`
		AllowNegativeBalance *bool   `json:"allow_negative_balance"`
	} `json:"billing_overrides"`
	EffectiveBilling struct {
		Method               string         `json:"method"`
		AllowNegativeBalance bool           `json:"allow_negative_balance"`
		Subscription         *subStatusResp `json:"subscription"`
	} `json:"effective_billing"`
}

func decodeInto(t *testing.T, data []byte, v any) {
	t.Helper()
	if err := json.Unmarshal(data, v); err != nil {
		t.Fatalf("decode response: %v (%s)", err, data)
	}
}

func (e *testEnv) mustDo(t *testing.T, method, path, token string, body any, want int) []byte {
	t.Helper()
	resp, data := e.do(t, method, path, token, body)
	if resp.StatusCode != want {
		t.Fatalf("%s %s = %d, want %d: %s", method, path, resp.StatusCode, want, data)
	}
	return data
}

func (e *testEnv) registerAccount(t *testing.T, email, password string, method *string) (string, accountResp) {
	t.Helper()
	body := map[string]any{"email": email, "password": password}
	if method != nil {
		body["billing_method"] = *method
	}
	data := e.mustDo(t, http.MethodPost, "/v1/tokenizer/auth/register", "", body, http.StatusCreated)
	var out struct {
		Account accountResp `json:"account"`
		Token   string      `json:"token"`
	}
	decodeInto(t, data, &out)
	if out.Token == "" {
		t.Fatal("register returned no session token")
	}
	return out.Token, out.Account
}

func (e *testEnv) accountLedger(t *testing.T, token string) ledgerResp {
	t.Helper()
	data := e.mustDo(t, http.MethodGet, "/v1/tokenizer/account/ledger", token, nil, http.StatusOK)
	var out ledgerResp
	decodeInto(t, data, &out)
	return out
}

func (e *testEnv) accountMe(t *testing.T, token string) meResp {
	t.Helper()
	data := e.mustDo(t, http.MethodGet, "/v1/tokenizer/account/me", token, nil, http.StatusOK)
	var out meResp
	decodeInto(t, data, &out)
	return out
}

func chatBody(model string, stream bool) map[string]any {
	return map[string]any{
		"model":    model,
		"messages": []map[string]string{{"role": "user", "content": "hi"}},
		"stream":   stream,
	}
}

// Mock Ollama reports prompt_eval_count=11 and eval_count=7; with the test
// prices (prompt 1 unit/1M, completion 2 units/1M) one chat costs 25 micros.

func TestBillingMethodsAndPlans(t *testing.T) {
	env, admin := newBillingEnv(t, nil)

	data := env.mustDo(t, http.MethodGet, "/v1/tokenizer/billing/methods", "", nil, http.StatusOK)
	var methods struct {
		DefaultMethod     string `json:"default_method"`
		AllowMethodChoice bool   `json:"allow_method_choice"`
		Unit              struct {
			Singular string `json:"singular"`
			Plural   string `json:"plural"`
		} `json:"unit"`
		Methods []struct {
			Name string `json:"name"`
		} `json:"methods"`
	}
	decodeInto(t, data, &methods)
	if methods.DefaultMethod != "free" || !methods.AllowMethodChoice || methods.Unit.Singular != "Credit" || methods.Unit.Plural != "Credits" {
		t.Errorf("methods response = %+v", methods)
	}
	if len(methods.Methods) != 2 || methods.Methods[0].Name != "free" || methods.Methods[1].Name != "credits" {
		t.Errorf("public methods = %+v (pay_per_token is not self_service)", methods.Methods)
	}

	// Plans are created and updated through the admin API.
	planBody := map[string]any{
		"slug": "starter", "name": "Starter", "period": "monthly", "basis": "tokens",
		"token_quota": 100000, "overage": "block",
	}
	data = env.mustDo(t, http.MethodPost, "/v1/tokenizer/plans", admin, planBody, http.StatusCreated)
	var plan struct {
		ID     int64  `json:"id"`
		Slug   string `json:"slug"`
		Status string `json:"status"`
	}
	decodeInto(t, data, &plan)
	if plan.ID == 0 || plan.Slug != "starter" || plan.Status != "active" {
		t.Fatalf("created plan = %+v", plan)
	}
	// Duplicate slug is a conflict.
	resp, data := env.do(t, http.MethodPost, "/v1/tokenizer/plans", admin, planBody)
	if resp.StatusCode != http.StatusConflict || decodeErrorBody(t, data).Code != "plan_slug_exists" {
		t.Fatalf("duplicate plan = %d %s", resp.StatusCode, data)
	}
	// Credits plans require an allowance.
	resp, data = env.do(t, http.MethodPost, "/v1/tokenizer/plans", admin, map[string]any{
		"slug": "bad", "name": "Bad", "period": "monthly", "basis": "credits",
	})
	if resp.StatusCode != http.StatusBadRequest || decodeErrorBody(t, data).Code != "invalid_plan" {
		t.Fatalf("invalid plan = %d %s", resp.StatusCode, data)
	}
	// Non-admin cannot create plans.
	resp, _ = env.do(t, http.MethodPost, "/v1/tokenizer/plans", env.token, planBody)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("non-admin create plan = %d, want 403", resp.StatusCode)
	}

	// Archive a plan and check public vs admin listing.
	plan2 := map[string]any{
		"slug": "pro", "name": "Pro", "period": "monthly", "basis": "credits", "credit_allowance": "50",
	}
	data = env.mustDo(t, http.MethodPost, "/v1/tokenizer/plans", admin, plan2, http.StatusCreated)
	var planPro struct {
		ID                    int64  `json:"id"`
		CreditAllowance       string `json:"credit_allowance"`
		CreditAllowanceMicros int64  `json:"credit_allowance_micros"`
	}
	decodeInto(t, data, &planPro)
	if planPro.CreditAllowance != "50" || planPro.CreditAllowanceMicros != 50_000_000 {
		t.Fatalf("credits plan = %+v", planPro)
	}
	env.mustDo(t, http.MethodPatch, fmt.Sprintf("/v1/tokenizer/plans/%d", plan.ID), admin,
		map[string]any{"status": "archived"}, http.StatusOK)

	var list struct {
		Data []struct {
			Slug string `json:"slug"`
		} `json:"data"`
	}
	decodeInto(t, env.mustDo(t, http.MethodGet, "/v1/tokenizer/plans", "", nil, http.StatusOK), &list)
	if len(list.Data) != 1 || list.Data[0].Slug != "pro" {
		t.Errorf("public plans = %+v", list.Data)
	}
	resp, _ = env.do(t, http.MethodGet, "/v1/tokenizer/plans?include_archived=true", "", nil)
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("public include_archived = %d, want 403", resp.StatusCode)
	}
	decodeInto(t, env.mustDo(t, http.MethodGet, "/v1/tokenizer/plans?include_archived=true", admin, nil, http.StatusOK), &list)
	if len(list.Data) != 2 {
		t.Errorf("admin plans = %+v", list.Data)
	}
	// A plan with a subscription cannot be deleted.
	env.mustDo(t, http.MethodDelete, fmt.Sprintf("/v1/tokenizer/plans/%d", plan.ID), admin, nil, http.StatusNoContent)
	env.mustDo(t, http.MethodDelete, fmt.Sprintf("/v1/tokenizer/plans/%d", planPro.ID), admin, nil, http.StatusNoContent)
}

func TestRegistrationLoginAndAccountKeys(t *testing.T) {
	// Registration disabled by default.
	disabledEnv := newTestEnv(t, "keys")
	resp, data := disabledEnv.do(t, http.MethodPost, "/v1/tokenizer/auth/register", "", map[string]any{
		"email": "a@example.com", "password": "secret-password",
	})
	if resp.StatusCode != http.StatusForbidden || decodeErrorBody(t, data).Code != "registration_disabled" {
		t.Fatalf("registration disabled = %d %s", resp.StatusCode, data)
	}

	env, admin := newBillingEnv(t, nil)

	creditsMethod := "credits"
	session, acct := env.registerAccount(t, " User@Example.COM ", "secret-password", &creditsMethod)
	if acct.Email != "user@example.com" || acct.Status != "active" || acct.BalanceMicros != 0 {
		t.Fatalf("registered account = %+v", acct)
	}
	me := env.accountMe(t, session)
	if me.Billing.Method != "credits" || me.Billing.Unit["singular"] != "Credit" || me.KeyCount != 0 {
		t.Errorf("me = %+v", me)
	}

	// Duplicate e-mail.
	resp, data = env.do(t, http.MethodPost, "/v1/tokenizer/auth/register", "", map[string]any{
		"email": "user@example.com", "password": "other-password",
	})
	if resp.StatusCode != http.StatusConflict || decodeErrorBody(t, data).Code != "email_exists" {
		t.Fatalf("duplicate registration = %d %s", resp.StatusCode, data)
	}
	// Method not selectable at registration.
	payg := "pay_per_token"
	resp, data = env.do(t, http.MethodPost, "/v1/tokenizer/auth/register", "", map[string]any{
		"email": "p@example.com", "password": "secret-password", "billing_method": payg,
	})
	if resp.StatusCode != http.StatusBadRequest || decodeErrorBody(t, data).Code != "billing_method_not_allowed" {
		t.Fatalf("non-selectable method = %d %s", resp.StatusCode, data)
	}
	resp, data = env.do(t, http.MethodPost, "/v1/tokenizer/auth/register", "", map[string]any{
		"email": "weak@example.com", "password": "short",
	})
	if resp.StatusCode != http.StatusBadRequest || decodeErrorBody(t, data).Code != "weak_password" {
		t.Fatalf("weak password = %d %s", resp.StatusCode, data)
	}

	// Login errors and success.
	resp, data = env.do(t, http.MethodPost, "/v1/tokenizer/auth/login", "", map[string]any{
		"email": "user@example.com", "password": "wrong-password",
	})
	if resp.StatusCode != http.StatusUnauthorized || decodeErrorBody(t, data).Code != "invalid_credentials" {
		t.Fatalf("wrong password = %d %s", resp.StatusCode, data)
	}
	resp, data = env.do(t, http.MethodPost, "/v1/tokenizer/auth/login", "", map[string]any{
		"email": "nobody@example.com", "password": "secret-password",
	})
	if resp.StatusCode != http.StatusUnauthorized || decodeErrorBody(t, data).Code != "invalid_credentials" {
		t.Fatalf("unknown e-mail = %d %s", resp.StatusCode, data)
	}
	data = env.mustDo(t, http.MethodPost, "/v1/tokenizer/auth/login", "", map[string]any{
		"email": "USER@example.com", "password": "secret-password",
	}, http.StatusOK)
	var login struct {
		Token string `json:"token"`
	}
	decodeInto(t, data, &login)
	if len(login.Token) < 10 || login.Token[:4] != auth.SessionPrefix {
		t.Fatalf("login token = %q", login.Token)
	}

	// Account self-service API keys.
	data = env.mustDo(t, http.MethodPost, "/v1/tokenizer/account/keys", login.Token,
		map[string]any{"name": "my-app"}, http.StatusCreated)
	var key keyCreatedResp
	decodeInto(t, data, &key)
	if key.Key == "" || key.Key[:4] != auth.KeyPrefix || key.AccountID == nil || *key.AccountID != acct.ID {
		t.Fatalf("created key = %+v", key)
	}
	if len(key.Scopes) != 2 || key.Scopes[0] != auth.ScopeChat || key.Scopes[1] != auth.ScopeModelsRead {
		t.Errorf("account key scopes = %v", key.Scopes)
	}
	// Top up the credits method account so the key can chat.
	env.mustDo(t, http.MethodPost, fmt.Sprintf("/v1/tokenizer/accounts/%d/credits", acct.ID), admin,
		map[string]any{"kind": "topup", "amount": "1"}, http.StatusCreated)
	// The key works for chat.
	env.mustDo(t, http.MethodPost, "/v1/chat/completions", key.Key, chatBody("qwen3-30b", false), http.StatusOK)

	var keyList struct {
		Data []keyCreatedResp `json:"data"`
	}
	decodeInto(t, env.mustDo(t, http.MethodGet, "/v1/tokenizer/account/keys", login.Token, nil, http.StatusOK), &keyList)
	if len(keyList.Data) != 1 || keyList.Data[0].ID != key.ID {
		t.Errorf("account keys = %+v", keyList.Data)
	}

	// Logout invalidates the session.
	env.mustDo(t, http.MethodPost, "/v1/tokenizer/auth/logout", login.Token, nil, http.StatusNoContent)
	resp, data = env.do(t, http.MethodGet, "/v1/tokenizer/account/me", login.Token, nil)
	if resp.StatusCode != http.StatusUnauthorized || decodeErrorBody(t, data).Code != "invalid_session" {
		t.Fatalf("me after logout = %d %s", resp.StatusCode, data)
	}

	// Revoking the key stops chat access.
	env.mustDo(t, http.MethodDelete, fmt.Sprintf("/v1/tokenizer/account/keys/%d", key.ID), session, nil, http.StatusNoContent)
	resp, _ = env.do(t, http.MethodPost, "/v1/chat/completions", key.Key, chatBody("qwen3-30b", false))
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("revoked key chat = %d, want 401", resp.StatusCode)
	}

	// Disabling an account blocks its keys and sessions.
	data = env.mustDo(t, http.MethodPost, "/v1/tokenizer/accounts", admin, map[string]any{
		"email": "admin-made@example.com", "password": "secret-password",
	}, http.StatusCreated)
	var created adminAccountDetailResp
	decodeInto(t, data, &created)
	data = env.mustDo(t, http.MethodPost, fmt.Sprintf("/v1/tokenizer/accounts/%d/keys", created.Account.ID), admin,
		map[string]any{"name": "bot"}, http.StatusCreated)
	var botKey keyCreatedResp
	decodeInto(t, data, &botKey)
	env.mustDo(t, http.MethodPatch, fmt.Sprintf("/v1/tokenizer/accounts/%d", created.Account.ID), admin,
		map[string]any{"status": "disabled"}, http.StatusOK)
	resp, data = env.do(t, http.MethodPost, "/v1/chat/completions", botKey.Key, chatBody("qwen3-30b", false))
	if resp.StatusCode != http.StatusForbidden || decodeErrorBody(t, data).Code != "account_disabled" {
		t.Fatalf("disabled account key = %d %s", resp.StatusCode, data)
	}
	resp, data = env.do(t, http.MethodPost, "/v1/tokenizer/auth/login", "", map[string]any{
		"email": "admin-made@example.com", "password": "secret-password",
	})
	if resp.StatusCode != http.StatusForbidden || decodeErrorBody(t, data).Code != "account_disabled" {
		t.Fatalf("disabled account login = %d %s", resp.StatusCode, data)
	}
	// Re-enable allows the key again.
	env.mustDo(t, http.MethodPatch, fmt.Sprintf("/v1/tokenizer/accounts/%d", created.Account.ID), admin,
		map[string]any{"status": "active"}, http.StatusOK)
	env.mustDo(t, http.MethodPost, "/v1/chat/completions", botKey.Key, chatBody("qwen3-30b", false), http.StatusOK)
}

func TestCreditsBillingFlow(t *testing.T) {
	env, admin := newBillingEnv(t, nil)

	data := env.mustDo(t, http.MethodPost, "/v1/tokenizer/accounts", admin, map[string]any{
		"email": "credits@example.com", "password": "secret-password",
		"billing": map[string]any{"billing_method": "credits"},
	}, http.StatusCreated)
	var acct adminAccountDetailResp
	decodeInto(t, data, &acct)
	if acct.EffectiveBilling.Method != "credits" {
		t.Fatalf("effective billing = %+v", acct.EffectiveBilling)
	}
	accountID := acct.Account.ID

	data = env.mustDo(t, http.MethodPost, fmt.Sprintf("/v1/tokenizer/accounts/%d/keys", accountID), admin,
		map[string]any{"name": "app"}, http.StatusCreated)
	var key keyCreatedResp
	decodeInto(t, data, &key)

	// Zero balance blocks chat before the provider is called.
	resp, body := env.do(t, http.MethodPost, "/v1/chat/completions", key.Key, chatBody("qwen3-30b", false))
	if resp.StatusCode != http.StatusPaymentRequired {
		t.Fatalf("zero balance chat = %d: %s", resp.StatusCode, body)
	}
	if e := decodeErrorBody(t, body); e.Code != "insufficient_credits" || e.Type != "billing_error" {
		t.Errorf("error = %+v", e)
	}
	if env.upstream.lastRequestBody() != nil {
		t.Error("the provider must not be called when credits are exhausted")
	}

	// Top up 10 units through the admin API.
	data = env.mustDo(t, http.MethodPost, fmt.Sprintf("/v1/tokenizer/accounts/%d/credits", accountID), admin,
		map[string]any{"kind": "topup", "amount": "10", "note": "initial"}, http.StatusCreated)
	var adjust struct {
		Balance       string `json:"balance"`
		BalanceMicros int64  `json:"balance_micros"`
	}
	decodeInto(t, data, &adjust)
	if adjust.Balance != "10" || adjust.BalanceMicros != 10_000_000 {
		t.Fatalf("topup response = %+v", adjust)
	}
	for _, bad := range []map[string]any{
		{"kind": "topup", "amount": "-1"},
		{"kind": "topup", "amount": "0"},
		{"kind": "adjustment", "amount": "0"},
		{"kind": "magic", "amount": "1"},
	} {
		resp, data = env.do(t, http.MethodPost, fmt.Sprintf("/v1/tokenizer/accounts/%d/credits", accountID), admin, bad)
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("invalid credit adjustment %v = %d %s", bad, resp.StatusCode, data)
		}
	}

	// Non-streaming chat charges 25 micros.
	env.mustDo(t, http.MethodPost, "/v1/chat/completions", key.Key, chatBody("qwen3-30b", false), http.StatusOK)
	// Streaming chat charges once after the stream completes.
	env.mustDo(t, http.MethodPost, "/v1/chat/completions", key.Key, chatBody("qwen3-30b", true), http.StatusOK)

	ledger := env.accountLedger(t, func() string {
		// Log in through the API to get a session token.
		data := env.mustDo(t, http.MethodPost, "/v1/tokenizer/auth/login", "", map[string]any{
			"email": "credits@example.com", "password": "secret-password",
		}, http.StatusOK)
		var login struct {
			Token string `json:"token"`
		}
		decodeInto(t, data, &login)
		return login.Token
	}())
	if len(ledger.Data) != 3 {
		t.Fatalf("ledger entries = %d, want 3 (topup + two charges): %+v", len(ledger.Data), ledger.Data)
	}
	streamCharge, nonStreamCharge, topup := ledger.Data[0], ledger.Data[1], ledger.Data[2]
	if streamCharge.Kind != "usage_consume" || nonStreamCharge.Kind != "usage_consume" {
		t.Errorf("charge kinds = %q, %q", streamCharge.Kind, nonStreamCharge.Kind)
	}
	if nonStreamCharge.CostMicros != 25 || nonStreamCharge.AmountMicros != -25 ||
		nonStreamCharge.PromptTokens != 11 || nonStreamCharge.CompletionTokens != 7 ||
		nonStreamCharge.UsageEventID == 0 {
		t.Errorf("non-stream charge = %+v", nonStreamCharge)
	}
	if streamCharge.CostMicros != 25 || streamCharge.AmountMicros != -25 {
		t.Errorf("stream charge = %+v", streamCharge)
	}
	if topup.Kind != "topup" || topup.AmountMicros != 10_000_000 {
		t.Errorf("topup entry = %+v", topup)
	}
	if streamCharge.BalanceMicros != 10_000_000-50 {
		t.Errorf("balance after two charges = %d, want %d", streamCharge.BalanceMicros, 10_000_000-50)
	}

	// Signed manual adjustment.
	env.mustDo(t, http.MethodPost, fmt.Sprintf("/v1/tokenizer/accounts/%d/credits", accountID), admin,
		map[string]any{"kind": "adjustment", "amount": "-1.5"}, http.StatusCreated)
	detail := env.mustDo(t, http.MethodGet, fmt.Sprintf("/v1/tokenizer/accounts/%d", accountID), admin, nil, http.StatusOK)
	var got adminAccountDetailResp
	decodeInto(t, detail, &got)
	if got.Account.Balance != "8.49995" || got.Account.BalanceMicros != 10_000_000-50-1_500_000 {
		t.Errorf("balance after adjustment = %+v", got.Account)
	}

	// Admin ledger endpoint.
	adminLedgerData := env.mustDo(t, http.MethodGet, fmt.Sprintf("/v1/tokenizer/accounts/%d/ledger", accountID), admin, nil, http.StatusOK)
	var adminLedger ledgerResp
	decodeInto(t, adminLedgerData, &adminLedger)
	if len(adminLedger.Data) != 4 {
		t.Errorf("admin ledger entries = %d, want 4", len(adminLedger.Data))
	}
}

func TestPayPerTokenFreeAndGroupPrecedence(t *testing.T) {
	env, admin := newBillingEnv(t, nil)

	// Group "partners": credits method with negative balance allowed and a custom prompt price (3 units/1M = 3 micro/token).
	data := env.mustDo(t, http.MethodPost, "/v1/tokenizer/account-groups", admin, map[string]any{
		"name": "partners", "description": "Partner accounts",
		"billing": map[string]any{
			"billing_method":         "credits",
			"allow_negative_balance": true,
			"pricing":                map[string]any{"prompt": "3"},
		},
	}, http.StatusCreated)
	var group struct {
		ID      int64 `json:"id"`
		Billing struct {
			BillingMethod *string `json:"billing_method"`
		} `json:"billing"`
	}
	decodeInto(t, data, &group)
	if group.ID == 0 || group.Billing.BillingMethod == nil || *group.Billing.BillingMethod != "credits" {
		t.Fatalf("group = %+v", group)
	}
	// Duplicate group name is a conflict.
	resp, data := env.do(t, http.MethodPost, "/v1/tokenizer/account-groups", admin, map[string]any{"name": "partners"})
	if resp.StatusCode != http.StatusConflict || decodeErrorBody(t, data).Code != "group_name_exists" {
		t.Fatalf("duplicate group = %d %s", resp.StatusCode, data)
	}

	createAccountWithKey := func(email string, patch map[string]any) (int64, string) {
		data := env.mustDo(t, http.MethodPost, "/v1/tokenizer/accounts", admin, map[string]any{
			"email": email, "password": "secret-password",
		}, http.StatusCreated)
		var detail adminAccountDetailResp
		decodeInto(t, data, &detail)
		if patch != nil {
			env.mustDo(t, http.MethodPatch, fmt.Sprintf("/v1/tokenizer/accounts/%d", detail.Account.ID), admin, patch, http.StatusOK)
		}
		data = env.mustDo(t, http.MethodPost, fmt.Sprintf("/v1/tokenizer/accounts/%d/keys", detail.Account.ID), admin,
			map[string]any{"name": "app"}, http.StatusCreated)
		var key keyCreatedResp
		decodeInto(t, data, &key)
		return detail.Account.ID, key.Key
	}

	// pay_per_token: never blocks, meters cost without changing balance.
	ppID, ppKey := createAccountWithKey("pp@example.com", map[string]any{
		"billing": map[string]any{"billing_method": "pay_per_token"},
	})
	env.mustDo(t, http.MethodPost, "/v1/chat/completions", ppKey, chatBody("qwen3-30b", false), http.StatusOK)
	ledgerData := env.mustDo(t, http.MethodGet, fmt.Sprintf("/v1/tokenizer/accounts/%d/ledger", ppID), admin, nil, http.StatusOK)
	var ppLedger ledgerResp
	decodeInto(t, ledgerData, &ppLedger)
	if len(ppLedger.Data) != 1 || ppLedger.Data[0].Kind != "usage_charge" ||
		ppLedger.Data[0].AmountMicros != 0 || ppLedger.Data[0].CostMicros != 25 {
		t.Fatalf("pay_per_token ledger = %+v", ppLedger.Data)
	}

	// free: no ledger entries at all.
	freeID, freeKey := createAccountWithKey("free@example.com", nil)
	env.mustDo(t, http.MethodPost, "/v1/chat/completions", freeKey, chatBody("qwen3-30b", false), http.StatusOK)
	ledgerData = env.mustDo(t, http.MethodGet, fmt.Sprintf("/v1/tokenizer/accounts/%d/ledger", freeID), admin, nil, http.StatusOK)
	var freeLedger ledgerResp
	decodeInto(t, ledgerData, &freeLedger)
	if len(freeLedger.Data) != 0 {
		t.Errorf("free account ledger = %+v", freeLedger.Data)
	}

	// Account in the partners group: credits method, negative balance allowed,
	// group prompt price 3 -> 11*3 + 7*2 = 47 micros.
	groupID := group.ID
	partnerID, partnerKey := createAccountWithKey("partner@example.com", map[string]any{"group_id": groupID})
	env.mustDo(t, http.MethodPost, "/v1/chat/completions", partnerKey, chatBody("qwen3-30b", false), http.StatusOK)
	ledgerData = env.mustDo(t, http.MethodGet, fmt.Sprintf("/v1/tokenizer/accounts/%d/ledger", partnerID), admin, nil, http.StatusOK)
	var partnerLedger ledgerResp
	decodeInto(t, ledgerData, &partnerLedger)
	if len(partnerLedger.Data) != 1 || partnerLedger.Data[0].Kind != "usage_consume" ||
		partnerLedger.Data[0].CostMicros != 47 || partnerLedger.Data[0].BalanceMicros != -47 {
		t.Fatalf("group pricing ledger = %+v", partnerLedger.Data)
	}

	// Account-level override wins over the group (prompt price 5 -> 11*5 + 14 = 69).
	env.mustDo(t, http.MethodPatch, fmt.Sprintf("/v1/tokenizer/accounts/%d", partnerID), admin, map[string]any{
		"billing": map[string]any{
			"billing_method":         "credits",
			"allow_negative_balance": true,
			"pricing":                map[string]any{"prompt": "5"},
		},
	}, http.StatusOK)
	env.mustDo(t, http.MethodPost, "/v1/chat/completions", partnerKey, chatBody("qwen3-30b", false), http.StatusOK)
	ledgerData = env.mustDo(t, http.MethodGet, fmt.Sprintf("/v1/tokenizer/accounts/%d/ledger", partnerID), admin, nil, http.StatusOK)
	decodeInto(t, ledgerData, &partnerLedger)
	if partnerLedger.Data[0].CostMicros != 69 {
		t.Errorf("account override cost = %d, want 69", partnerLedger.Data[0].CostMicros)
	}

	// Deleting the group detaches members without removing their overrides.
	env.mustDo(t, http.MethodDelete, fmt.Sprintf("/v1/tokenizer/account-groups/%d", groupID), admin, nil, http.StatusNoContent)
	resp, data = env.do(t, http.MethodGet, fmt.Sprintf("/v1/tokenizer/accounts/%d", partnerID), admin, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("account after group delete = %d %s", resp.StatusCode, data)
	}
	var afterDelete adminAccountDetailResp
	decodeInto(t, data, &afterDelete)
	if afterDelete.Account.ID != partnerID || afterDelete.EffectiveBilling.Method != "credits" {
		t.Errorf("account after group delete = %+v", afterDelete)
	}
}

func TestSubscriptionQuotaFlow(t *testing.T) {
	env, admin := newBillingEnv(t, nil)

	// Tokens plan: quota 20, so the second chat pushes usage to 36 tokens.
	data := env.mustDo(t, http.MethodPost, "/v1/tokenizer/plans", admin, map[string]any{
		"slug": "tiny", "name": "Tiny", "period": "monthly", "basis": "tokens",
		"token_quota": 20, "overage": "block",
	}, http.StatusCreated)
	var plan struct {
		ID int64 `json:"id"`
	}
	decodeInto(t, data, &plan)

	data = env.mustDo(t, http.MethodPost, "/v1/tokenizer/accounts", admin, map[string]any{
		"email": "sub@example.com", "password": "secret-password",
		"billing": map[string]any{"billing_method": "credits"},
	}, http.StatusCreated)
	var acct adminAccountDetailResp
	decodeInto(t, data, &acct)
	accountID := acct.Account.ID
	env.mustDo(t, http.MethodPost, fmt.Sprintf("/v1/tokenizer/accounts/%d/credits", accountID), admin,
		map[string]any{"kind": "topup", "amount": "10"}, http.StatusCreated)
	data = env.mustDo(t, http.MethodPost, fmt.Sprintf("/v1/tokenizer/accounts/%d/keys", accountID), admin,
		map[string]any{"name": "app"}, http.StatusCreated)
	var key keyCreatedResp
	decodeInto(t, data, &key)

	// Assign the subscription.
	data = env.mustDo(t, http.MethodPost, "/v1/tokenizer/subscriptions", admin, map[string]any{
		"account_id": accountID, "plan_id": plan.ID,
	}, http.StatusCreated)
	var sub subStatusResp
	decodeInto(t, data, &sub)
	if sub.Status != "active" || sub.PlanSlug != "tiny" || sub.TokenQuota == nil || *sub.TokenQuota != 20 {
		t.Fatalf("created subscription = %+v", sub)
	}
	// A second active subscription is rejected.
	resp, body := env.do(t, http.MethodPost, "/v1/tokenizer/subscriptions", admin, map[string]any{
		"account_id": accountID, "plan_id": plan.ID,
	})
	if resp.StatusCode != http.StatusConflict || decodeErrorBody(t, body).Code != "subscription_exists" {
		t.Fatalf("second subscription = %d %s", resp.StatusCode, body)
	}

	// Two chats fit the quota (18 + 18 tokens); both are plan_usage.
	env.mustDo(t, http.MethodPost, "/v1/chat/completions", key.Key, chatBody("qwen3-30b", false), http.StatusOK)
	env.mustDo(t, http.MethodPost, "/v1/chat/completions", key.Key, chatBody("qwen3-30b", false), http.StatusOK)
	ledgerData := env.mustDo(t, http.MethodGet, fmt.Sprintf("/v1/tokenizer/accounts/%d/ledger", accountID), admin, nil, http.StatusOK)
	var ledger ledgerResp
	decodeInto(t, ledgerData, &ledger)
	// newest first: chat, chat, topup
	if len(ledger.Data) != 3 || ledger.Data[0].Kind != "plan_usage" || ledger.Data[1].Kind != "plan_usage" {
		t.Fatalf("subscription ledger = %+v", ledger.Data)
	}
	if ledger.Data[0].Note != "tiny" || ledger.Data[0].CostMicros != 25 || ledger.Data[0].AmountMicros != 0 {
		t.Errorf("plan_usage entry = %+v", ledger.Data[0])
	}

	// Third chat is over quota -> 402 quota_exceeded.
	resp, body = env.do(t, http.MethodPost, "/v1/chat/completions", key.Key, chatBody("qwen3-30b", false))
	if resp.StatusCode != http.StatusPaymentRequired {
		t.Fatalf("over quota chat = %d %s", resp.StatusCode, body)
	}
	if e := decodeErrorBody(t, body); e.Code != "quota_exceeded" {
		t.Errorf("over quota error = %+v", e)
	}

	// Account me shows subscription usage under the top-level billing block.
	loginData := env.mustDo(t, http.MethodPost, "/v1/tokenizer/auth/login", "", map[string]any{
		"email": "sub@example.com", "password": "secret-password",
	}, http.StatusOK)
	var login struct {
		Token string `json:"token"`
	}
	decodeInto(t, loginData, &login)
	me := env.accountMe(t, login.Token)
	if me.Billing.Subscription == nil || me.Billing.Subscription.TokensUsed == nil || *me.Billing.Subscription.TokensUsed != 36 ||
		me.Billing.Subscription.TokensRemaining == nil || *me.Billing.Subscription.TokensRemaining != 0 {
		t.Errorf("me subscription = %+v", me.Billing.Subscription)
	}
	if me.Billing.BalanceMicros != 10_000_000 {
		t.Errorf("plan usage must not touch balance: %+v", me.Billing)
	}

	// Switch the plan to overage=fallback: the account's credits take over.
	env.mustDo(t, http.MethodPatch, fmt.Sprintf("/v1/tokenizer/plans/%d", plan.ID), admin,
		map[string]any{"overage": "fallback"}, http.StatusOK)
	env.mustDo(t, http.MethodPost, "/v1/chat/completions", key.Key, chatBody("qwen3-30b", false), http.StatusOK)
	ledgerData = env.mustDo(t, http.MethodGet, fmt.Sprintf("/v1/tokenizer/accounts/%d/ledger", accountID), admin, nil, http.StatusOK)
	decodeInto(t, ledgerData, &ledger)
	if ledger.Data[0].Kind != "usage_consume" || ledger.Data[0].AmountMicros != -25 || ledger.Data[0].CostMicros != 25 {
		t.Errorf("fallback ledger entry = %+v", ledger.Data[0])
	}

	// Cancel the subscription: the account falls back to its credits method and
	// the subscription is no longer reported.
	env.mustDo(t, http.MethodDelete, fmt.Sprintf("/v1/tokenizer/subscriptions/%d", sub.ID), admin, nil, http.StatusNoContent)
	me = env.accountMe(t, login.Token)
	if me.Billing.Subscription != nil {
		t.Errorf("subscription should be canceled: %+v", me.Billing.Subscription)
	}
	env.mustDo(t, http.MethodPost, "/v1/chat/completions", key.Key, chatBody("qwen3-30b", false), http.StatusOK)
}

func TestCatalogBillingMetadata(t *testing.T) {
	env, _ := newBillingEnv(t, func(cfg *config.Config) {
		cfg.Models[0].Pricing = &config.PriceConfig{Prompt: testPriceMust("0.5")}
	})
	data := env.mustDo(t, http.MethodGet, "/v1/tokenizer/catalog", env.token, nil, http.StatusOK)
	var catalog struct {
		Billing struct {
			DefaultMethod string `json:"default_method"`
			Unit          struct {
				Singular string `json:"singular"`
			} `json:"unit"`
			Methods []struct {
				Name string `json:"name"`
			} `json:"methods"`
		} `json:"billing"`
		Data []struct {
			ID      string `json:"id"`
			Pricing *struct {
				Prompt     string `json:"prompt"`
				Completion string `json:"completion"`
				Thinking   string `json:"thinking"`
			} `json:"pricing"`
		} `json:"data"`
	}
	decodeInto(t, data, &catalog)
	if catalog.Billing.DefaultMethod != "free" || catalog.Billing.Unit.Singular != "Credit" || len(catalog.Billing.Methods) != 3 {
		t.Errorf("catalog billing = %+v", catalog.Billing)
	}
	if len(catalog.Data) != 1 || catalog.Data[0].Pricing == nil {
		t.Fatalf("catalog pricing missing: %+v", catalog.Data)
	}
	p := catalog.Data[0].Pricing
	if p.Prompt != "0.5" || p.Completion != "2" || p.Thinking != "2" {
		t.Errorf("catalog pricing = %+v", p)
	}
}

func TestAccountBillingEndpoint(t *testing.T) {
	env, admin := newBillingEnv(t, nil)
	data := env.mustDo(t, http.MethodPost, "/v1/tokenizer/accounts", admin, map[string]any{
		"email": "bill@example.com", "password": "secret-password",
		"billing": map[string]any{"billing_method": "pay_per_token"},
	}, http.StatusCreated)
	var acct adminAccountDetailResp
	decodeInto(t, data, &acct)
	loginData := env.mustDo(t, http.MethodPost, "/v1/tokenizer/auth/login", "", map[string]any{
		"email": "bill@example.com", "password": "secret-password",
	}, http.StatusOK)
	var login struct {
		Token string `json:"token"`
	}
	decodeInto(t, loginData, &login)
	data = env.mustDo(t, http.MethodGet, "/v1/tokenizer/account/billing", login.Token, nil, http.StatusOK)
	var billing struct {
		Method  string `json:"method"`
		Tariffs []struct {
			ModelID    string `json:"model_id"`
			Prompt     string `json:"prompt"`
			Completion string `json:"completion"`
			Thinking   string `json:"thinking"`
		} `json:"tariffs"`
	}
	decodeInto(t, data, &billing)
	if billing.Method != "pay_per_token" || len(billing.Tariffs) != 1 {
		t.Fatalf("account billing = %+v", billing)
	}
	tr := billing.Tariffs[0]
	if tr.ModelID != "qwen3-30b" || tr.Prompt != "1" || tr.Completion != "2" || tr.Thinking != "2" {
		t.Errorf("tariff = %+v", tr)
	}
}
