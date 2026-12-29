package billing

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/UNITRONIX/OpenTokenizer/internal/config"
	"github.com/UNITRONIX/OpenTokenizer/internal/store"
)

func ptrPrice(t *testing.T, s string) *config.Price {
	t.Helper()
	p, err := config.ParsePrice(s)
	if err != nil {
		t.Fatal(err)
	}
	return &p
}

func strPtr(s string) *string { return &s }

func testEngineEnv(t *testing.T, customize func(*config.Config)) (*Engine, *store.Store, *config.Config) {
	t.Helper()
	cfg := &config.Config{
		Storage: config.StorageConfig{Driver: "sqlite", Path: filepath.Join(t.TempDir(), "test.db")},
		Billing: config.BillingConfig{
			Unit:          config.BillingUnit{Singular: "Credit", Plural: "Credits"},
			DefaultMethod: "free",
			Methods: map[string]config.MethodConfig{
				"free":          {Enabled: boolPtr(true), SelfService: boolPtr(true), Title: "Free"},
				"credits":       {Enabled: boolPtr(true), Title: "Credits"},
				"pay_per_token": {Enabled: boolPtr(true), Title: "Pay per token"},
			},
			DefaultPrices: config.PriceConfig{
				Prompt:     ptrPrice(t, "1"),
				Completion: ptrPrice(t, "2"),
			},
		},
	}
	if customize != nil {
		customize(cfg)
	}
	st, err := store.Open(cfg.Storage)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return New(cfg, st, nil), st, cfg
}

func boolPtr(v bool) *bool { return &v }

func TestComputeCost(t *testing.T) {
	tariff := Tariff{Prompt: 150_000, Completion: 600_000, Thinking: 600_000}
	cases := []struct {
		name                      string
		prompt, completion, think int
		want                      int64
	}{
		{"zero", 0, 0, 0, 0},
		{"one million prompt", 1_000_000, 0, 0, 150_000},
		{"mixed", 1_000_000, 500_000, 100_000, 150_000 + 300_000 + 60_000},
		{"tiny rounds down", 1, 0, 0, 0},
		{"large", 1_000_000_000, 0, 0, 150_000_000},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ComputeCost(tariff, tc.prompt, tc.completion, tc.think); got != tc.want {
				t.Errorf("ComputeCost = %d, want %d", got, tc.want)
			}
		})
	}
	// Half-up rounding: 1 token at 1.5 units/1M = 1.5 micro -> 2 micro.
	if got := ComputeCost(Tariff{Prompt: 1_500_000}, 1, 0, 0); got != 2 {
		t.Errorf("half-up rounding = %d, want 2", got)
	}
	if got := ComputeCost(Tariff{}, 1000, 1000, 1000); got != 0 {
		t.Errorf("zero tariff cost = %d, want 0", got)
	}
}

func TestResolveTariffLayers(t *testing.T) {
	engine, _, _ := testEngineEnv(t, func(cfg *config.Config) {
		cfg.Billing.DefaultPrices = config.PriceConfig{
			Prompt:     ptrPrice(t, "0.15"),
			Completion: ptrPrice(t, "0.6"),
		}
	})
	group := &store.AccountGroup{Spec: `{
		"billing_method":"credits",
		"allow_negative_balance":true,
		"pricing":{
			"prompt":"0.5",
			"models":{"m2":{"completion":"1.25"}}
		}
	}`}
	acct := &store.Account{BillingSpec: `{"pricing":{"prompt":"0.75"}}`}

	// Global -> group -> account for the effective method.
	settings, err := engine.Effective(acct, group)
	if err != nil {
		t.Fatal(err)
	}
	if settings.Method != "credits" || !settings.AllowNegativeBalance {
		t.Errorf("group settings not applied: %+v", settings)
	}
	acctMethod := &store.Account{BillingSpec: `{"billing_method":"pay_per_token","allow_negative_balance":false}`}
	settings, err = engine.Effective(acctMethod, group)
	if err != nil {
		t.Fatal(err)
	}
	if settings.Method != "pay_per_token" || settings.AllowNegativeBalance {
		t.Errorf("account override should win over group: %+v", settings)
	}
	settings, _ = engine.Effective(nil, nil)
	if settings.Method != "free" || settings.AllowNegativeBalance {
		t.Errorf("global defaults = %+v", settings)
	}

	// Model m1: account generic prompt beats group generic; thinking falls back to completion.
	m1 := config.ModelConfig{ID: "m1"}
	tariff, err := engine.ResolveTariff(m1, acct, group)
	if err != nil {
		t.Fatal(err)
	}
	if tariff.Prompt != 750_000 || tariff.Completion != 600_000 || tariff.Thinking != 600_000 {
		t.Errorf("m1 tariff = %+v", tariff)
	}
	// Model m2: group model-specific completion applies; account generic prompt applies.
	m2 := config.ModelConfig{ID: "m2"}
	tariff, err = engine.ResolveTariff(m2, acct, group)
	if err != nil {
		t.Fatal(err)
	}
	if tariff.Prompt != 750_000 || tariff.Completion != 1_250_000 || tariff.Thinking != 1_250_000 {
		t.Errorf("m2 tariff = %+v", tariff)
	}

	// Model-level config pricing overrides defaults; thinking follows an
	// overridden completion when not set explicitly.
	modelPriced := config.ModelConfig{ID: "m3", Pricing: &config.PriceConfig{Completion: ptrPrice(t, "0.25")}}
	tariff, err = engine.ResolveTariff(modelPriced, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if tariff.Prompt != 150_000 || tariff.Completion != 250_000 || tariff.Thinking != 250_000 {
		t.Errorf("model pricing tariff = %+v", tariff)
	}

	// An explicitly configured thinking price is kept.
	engine2, _, _ := testEngineEnv(t, func(cfg *config.Config) {
		cfg.Billing.DefaultPrices = config.PriceConfig{
			Prompt:     ptrPrice(t, "0.15"),
			Completion: ptrPrice(t, "0.6"),
			Thinking:   ptrPrice(t, "0.9"),
		}
	})
	tariff, err = engine2.ResolveTariff(modelPriced, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if tariff.Thinking != 900_000 {
		t.Errorf("explicit thinking price = %d, want 900000", tariff.Thinking)
	}

	if _, err := engine.Effective(&store.Account{BillingSpec: "{bad"}, nil); err == nil {
		t.Error("expected error for invalid billing spec")
	}
}

func testKey(accountID int64, scopes ...string) *store.APIKey {
	if len(scopes) == 0 {
		scopes = []string{"chat"}
	}
	return &store.APIKey{ID: 1, Name: "k", Scopes: scopes, AccountID: accountID, AccountStatus: "active"}
}

func TestMethodsPrecheckAndCharge(t *testing.T) {
	ctx := context.Background()
	engine, st, _ := testEngineEnv(t, nil)
	model := config.ModelConfig{ID: "m1"}

	if got := engine.Methods(true); len(got) != 1 || got[0].Name != "free" {
		t.Errorf("public methods = %+v, want only free", got)
	}
	if got := engine.Methods(false); len(got) != 3 {
		t.Errorf("all methods = %+v, want 3", got)
	}

	// Unbound keys and admin keys are never billed.
	if err := engine.Precheck(ctx, nil, model); err != nil {
		t.Errorf("nil key precheck = %v", err)
	}
	if err := engine.Precheck(ctx, testKey(0), model); err != nil {
		t.Errorf("unbound key precheck = %v", err)
	}

	freeAcct, _ := st.CreateAccount(ctx, "free@example.com", "h", "", "")
	key := testKey(freeAcct.ID)
	if err := engine.Precheck(ctx, key, model); err != nil {
		t.Fatalf("free precheck = %v", err)
	}
	if err := engine.RecordUsage(ctx, store.UsageEvent{AccountID: freeAcct.ID, ModelID: "m1", PromptTokens: 100, CompletionTokens: 50, Status: "ok"}, model, true); err != nil {
		t.Fatalf("free record: %v", err)
	}
	if entries, _ := st.ListLedger(ctx, freeAcct.ID, 10, 0); len(entries) != 0 {
		t.Errorf("free method should not write ledger entries: %+v", entries)
	}

	// credits: blocked at balance <= 0, deducts after top-up.
	creditsAcct, _ := st.CreateAccount(ctx, "credits@example.com", "h", "", `{"billing_method":"credits"}`)
	key = testKey(creditsAcct.ID)
	if err := engine.Precheck(ctx, key, model); !errors.Is(err, ErrInsufficientCredits) {
		t.Fatalf("credits precheck with zero balance = %v, want ErrInsufficientCredits", err)
	}
	if _, err := st.AdjustCredits(ctx, creditsAcct.ID, 1_000_000, "topup", "", "test"); err != nil {
		t.Fatal(err)
	}
	if err := engine.Precheck(ctx, key, model); err != nil {
		t.Fatalf("credits precheck after top-up = %v", err)
	}
	if err := engine.RecordUsage(ctx, store.UsageEvent{AccountID: creditsAcct.ID, ModelID: "m1", PromptTokens: 100, CompletionTokens: 50, Status: "ok"}, model, true); err != nil {
		t.Fatal(err)
	}
	if bal, _ := st.CreditBalance(ctx, creditsAcct.ID); bal != 1_000_000-200 {
		t.Errorf("balance after credits charge = %d, want 999800", bal)
	}
	entries, _ := st.ListLedger(ctx, creditsAcct.ID, 10, 0)
	if len(entries) != 2 || entries[0].Kind != "usage_consume" || entries[0].AmountMicros != -200 || entries[0].CostMicros != 200 {
		t.Errorf("credits ledger = %+v", entries)
	}

	// admin-scoped keys bound to an account are not billed.
	if err := engine.Precheck(ctx, testKey(creditsAcct.ID, "chat", "admin"), model); err != nil {
		t.Errorf("admin key precheck = %v", err)
	}
	if err := engine.RecordUsage(ctx, store.UsageEvent{AccountID: creditsAcct.ID, ModelID: "m1", PromptTokens: 100, Status: "ok"}, model, false); err != nil {
		t.Fatal(err)
	}
	if bal, _ := st.CreditBalance(ctx, creditsAcct.ID); bal != 1_000_000-200 {
		t.Errorf("non-billable usage changed balance: %d", bal)
	}

	// credits with allow_negative_balance=true never blocks.
	negAcct, _ := st.CreateAccount(ctx, "neg@example.com", "h", "", `{"billing_method":"credits","allow_negative_balance":true}`)
	if err := engine.Precheck(ctx, testKey(negAcct.ID), model); err != nil {
		t.Fatalf("allow_negative_balance precheck = %v", err)
	}
	if err := engine.RecordUsage(ctx, store.UsageEvent{AccountID: negAcct.ID, ModelID: "m1", PromptTokens: 100, CompletionTokens: 50, Status: "ok"}, model, true); err != nil {
		t.Fatal(err)
	}
	if bal, _ := st.CreditBalance(ctx, negAcct.ID); bal != -200 {
		t.Errorf("negative balance = %d, want -200", bal)
	}

	// credits on a free-tariff model is never blocked.
	engineFree, stFree, _ := testEngineEnv(t, func(cfg *config.Config) {
		cfg.Billing.DefaultPrices = config.PriceConfig{}
	})
	freeModelAcct, _ := stFree.CreateAccount(ctx, "freemodel@example.com", "h", "", `{"billing_method":"credits"}`)
	if err := engineFree.Precheck(ctx, testKey(freeModelAcct.ID), model); err != nil {
		t.Errorf("credits precheck with zero tariff = %v", err)
	}

	// pay_per_token: never blocks; records metering without changing balance.
	ppAcct, _ := st.CreateAccount(ctx, "pp@example.com", "h", "", `{"billing_method":"pay_per_token"}`)
	if err := engine.Precheck(ctx, testKey(ppAcct.ID), model); err != nil {
		t.Fatalf("pay_per_token precheck = %v", err)
	}
	if err := engine.RecordUsage(ctx, store.UsageEvent{AccountID: ppAcct.ID, ModelID: "m1", PromptTokens: 100, CompletionTokens: 50, Status: "ok"}, model, true); err != nil {
		t.Fatal(err)
	}
	entries, _ = st.ListLedger(ctx, ppAcct.ID, 10, 0)
	if len(entries) != 1 || entries[0].Kind != "usage_charge" || entries[0].AmountMicros != 0 || entries[0].CostMicros != 200 {
		t.Errorf("pay_per_token ledger = %+v", entries)
	}
	if bal, _ := st.CreditBalance(ctx, ppAcct.ID); bal != 0 {
		t.Errorf("pay_per_token changed balance: %d", bal)
	}
}

func TestSubscriptionBilling(t *testing.T) {
	ctx := context.Background()
	engine, st, _ := testEngineEnv(t, nil)
	model := config.ModelConfig{ID: "m1"}

	// tokens basis, overage=block.
	plan, err := st.CreatePlan(ctx, store.Plan{Slug: "starter", Name: "Starter", Period: "monthly", Basis: "tokens", TokenQuota: 100, Overage: "block"})
	if err != nil {
		t.Fatal(err)
	}
	acct, _ := st.CreateAccount(ctx, "sub@example.com", "h", "", `{"billing_method":"credits"}`)
	if _, err := st.AdjustCredits(ctx, acct.ID, 1_000_000, "topup", "", "test"); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if _, err := st.CreateSubscription(ctx, acct.ID, plan.ID, true, now.Add(-time.Hour), now.Add(29*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	key := testKey(acct.ID)

	record := func(promptTokens int) error {
		return engine.RecordUsage(ctx, store.UsageEvent{AccountID: acct.ID, ModelID: "m1", PromptTokens: promptTokens, Status: "ok"}, model, true)
	}

	if err := engine.Precheck(ctx, key, model); err != nil {
		t.Fatalf("covered precheck = %v", err)
	}
	if err := record(60); err != nil {
		t.Fatal(err)
	}
	entries, _ := st.ListLedger(ctx, acct.ID, 10, 0)
	if entries[0].Kind != "plan_usage" || entries[0].AmountMicros != 0 || entries[0].CostMicros != 60 || entries[0].Note != "starter" {
		t.Errorf("plan_usage entry = %+v", entries[0])
	}
	if bal, _ := st.CreditBalance(ctx, acct.ID); bal != 1_000_000 {
		t.Errorf("plan_usage must not touch balance: %d", bal)
	}

	if err := engine.Precheck(ctx, key, model); err != nil {
		t.Fatalf("precheck within quota = %v", err)
	}
	if err := record(50); err != nil {
		t.Fatal(err)
	}
	if err := engine.Precheck(ctx, key, model); !errors.Is(err, ErrQuotaExceeded) {
		t.Fatalf("precheck over quota = %v, want ErrQuotaExceeded", err)
	}

	// overage=fallback lets the account method take over.
	fallback := "fallback"
	if ok, err := st.UpdatePlan(ctx, plan.ID, store.PlanUpdate{Overage: &fallback}); err != nil || !ok {
		t.Fatalf("UpdatePlan = %v, %v", ok, err)
	}
	if err := engine.Precheck(ctx, key, model); err != nil {
		t.Fatalf("fallback precheck = %v, want nil", err)
	}
	balanceBefore, _ := st.CreditBalance(ctx, acct.ID)
	if err := record(100); err != nil {
		t.Fatal(err)
	}
	entries, _ = st.ListLedger(ctx, acct.ID, 10, 0)
	// 100 prompt tokens at 1 unit/1M = 100 micro.
	if entries[0].Kind != "usage_consume" || entries[0].AmountMicros != -100 {
		t.Errorf("fallback should charge account credits, got %+v", entries[0])
	}
	if bal, _ := st.CreditBalance(ctx, acct.ID); bal != balanceBefore-100 {
		t.Errorf("balance after fallback = %d, want %d", bal, balanceBefore-100)
	}

	// Cancel subscription: account returns to its own method.
	active, _ := st.GetActiveSubscription(ctx, acct.ID)
	if ok, err := st.CancelSubscription(ctx, active.ID); err != nil || !ok {
		t.Fatalf("CancelSubscription = %v, %v", ok, err)
	}
	if sub, _ := st.GetActiveSubscription(ctx, acct.ID); sub != nil {
		t.Errorf("subscription still active after cancel: %+v", sub)
	}

	// credits basis plan: allowance consumed by priced cost.
	creditsPlan, err := st.CreatePlan(ctx, store.Plan{Slug: "credits-pack", Name: "Credits Pack", Period: "monthly", Basis: "credits", CreditAllowanceMicros: 500, Overage: "block"})
	if err != nil {
		t.Fatal(err)
	}
	acct2, _ := st.CreateAccount(ctx, "allowance@example.com", "h", "", `{"billing_method":"credits"}`)
	if _, err := st.CreateSubscription(ctx, acct2.ID, creditsPlan.ID, true, now.Add(-time.Minute), now.Add(29*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	key2 := testKey(acct2.ID)
	if err := engine.Precheck(ctx, key2, model); err != nil {
		t.Fatalf("credits allowance precheck = %v", err)
	}
	// 200 prompt tokens = 200 micro cost.
	if err := engine.RecordUsage(ctx, store.UsageEvent{AccountID: acct2.ID, ModelID: "m1", PromptTokens: 200, Status: "ok"}, model, true); err != nil {
		t.Fatal(err)
	}
	if err := engine.Precheck(ctx, key2, model); err != nil {
		t.Fatalf("credits allowance precheck at 200/500 = %v", err)
	}
	// 400 prompt tokens -> 400 micro; crosses the 500 allowance.
	if err := engine.RecordUsage(ctx, store.UsageEvent{AccountID: acct2.ID, ModelID: "m1", PromptTokens: 400, Status: "ok"}, model, true); err != nil {
		t.Fatal(err)
	}
	if err := engine.Precheck(ctx, key2, model); !errors.Is(err, ErrQuotaExceeded) {
		t.Fatalf("credits allowance over limit = %v, want ErrQuotaExceeded", err)
	}
}

func TestLazyRenewalAndExpiry(t *testing.T) {
	ctx := context.Background()
	engine, st, _ := testEngineEnv(t, nil)
	model := config.ModelConfig{ID: "m1"}
	plan, err := st.CreatePlan(ctx, store.Plan{Slug: "renew", Name: "Renew", Period: "monthly", Basis: "tokens", TokenQuota: 1000})
	if err != nil {
		t.Fatal(err)
	}

	// Auto-renewing subscription with an elapsed period is rolled forward on use.
	acct, _ := st.CreateAccount(ctx, "renew@example.com", "h", "", "")
	now := time.Now().UTC()
	pastStart := now.AddDate(0, -2, 0)
	pastEnd := now.AddDate(0, -1, 0)
	sub, err := st.CreateSubscription(ctx, acct.ID, plan.ID, true, pastStart, pastEnd)
	if err != nil {
		t.Fatal(err)
	}
	if err := engine.Precheck(ctx, testKey(acct.ID), model); err != nil {
		t.Fatalf("precheck with stale subscription = %v", err)
	}
	updated, _ := st.GetSubscription(ctx, sub.ID)
	if updated.Status != "active" || !now.Before(updated.CurrentPeriodEnd) || now.Before(updated.CurrentPeriodStart) {
		t.Errorf("subscription not renewed: %+v", updated)
	}

	// Non-renewing subscription expires lazily and the account falls back.
	expAcct, _ := st.CreateAccount(ctx, "expire@example.com", "h", "", `{"billing_method":"credits"}`)
	expSub, err := st.CreateSubscription(ctx, expAcct.ID, plan.ID, false, pastStart, pastEnd)
	if err != nil {
		t.Fatal(err)
	}
	if err := engine.Precheck(ctx, testKey(expAcct.ID), model); !errors.Is(err, ErrInsufficientCredits) {
		t.Fatalf("precheck after expiry = %v, want ErrInsufficientCredits (credits method fallback)", err)
	}
	expired, _ := st.GetSubscription(ctx, expSub.ID)
	if expired.Status != "expired" {
		t.Errorf("subscription status = %q, want expired", expired.Status)
	}
}

func TestMethodHelpers(t *testing.T) {
	engine, _, _ := testEngineEnv(t, func(cfg *config.Config) {
		cfg.Billing.DefaultMethod = "credits"
		cfg.Billing.Registration.AllowMethodChoice = true
		cfg.Billing.Methods["credits"] = config.MethodConfig{Enabled: boolPtr(true), SelfService: boolPtr(true), Title: "Credits"}
	})
	if engine.DefaultMethod() != "credits" || !engine.AllowMethodChoice() {
		t.Errorf("defaults not reflected: %q %v", engine.DefaultMethod(), engine.AllowMethodChoice())
	}
	if !engine.MethodEnabled("credits") || engine.MethodEnabled("nope") {
		t.Error("MethodEnabled mismatch")
	}
	if !engine.MethodSelectableAtRegistration("credits") || engine.MethodSelectableAtRegistration("pay_per_token") {
		t.Error("MethodSelectableAtRegistration mismatch")
	}
	if unit := engine.Unit(); unit.Singular != "Credit" || unit.Plural != "Credits" {
		t.Errorf("unit = %+v", unit)
	}
	if info := engine.Methods(true); len(info) != 2 || info[0].Name != "free" || info[1].Name != "credits" {
		t.Errorf("public methods = %+v", info)
	}
	if !strings.Contains(engine.Methods(false)[2].Title, "Pay per token") {
		t.Errorf("methods = %+v", engine.Methods(false))
	}
}
