package billing

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/UNITRONIX/OpenTokenizer/internal/config"
	"github.com/UNITRONIX/OpenTokenizer/internal/store"
)

func TestPrecheckEstimateAndReservations(t *testing.T) {
	ctx := context.Background()
	engine, st, _ := testEngineEnv(t, nil)
	model := config.ModelConfig{ID: "m1"}

	acct, err := st.CreateAccount(ctx, "est@example.com", "h", "", `{"billing_method":"credits"}`)
	if err != nil {
		t.Fatal(err)
	}
	key := testKey(acct.ID)
	if _, err := engine.TopupWithExpiry(ctx, acct.ID, 10_000, nil, "", "test"); err != nil {
		t.Fatal(err)
	}
	// 100 prompt tokens at 1 micro each + 1000 completion tokens at 2 micros = 2100.
	est := Estimate{PromptTokens: 100, CompletionTokens: 1000}
	res, err := engine.PrecheckAndReserve(ctx, key, model, est)
	if err != nil || res == nil {
		t.Fatalf("PrecheckAndReserve = %+v, %v", res, err)
	}
	// The reservation lowers the available balance: 10000 - 2100 = 7900 left.
	if _, err := engine.PrecheckAndReserve(ctx, key, model, Estimate{PromptTokens: 0, CompletionTokens: 4000}); !errors.Is(err, ErrInsufficientCredits) {
		t.Errorf("over-committed precheck err = %v, want ErrInsufficientCredits", err)
	}
	// An estimate that fits (7900 available, cost 2000) succeeds.
	res2, err := engine.PrecheckAndReserve(ctx, key, model, Estimate{CompletionTokens: 1000})
	if err != nil || res2 == nil {
		t.Fatalf("second reservation = %+v, %v", res2, err)
	}
	res2.Release()
	res.Release()
	// Both released: 10000 available again.
	if _, err := engine.PrecheckAndReserve(ctx, key, model, Estimate{CompletionTokens: 4000}); err != nil {
		t.Errorf("precheck after release = %v", err)
	}

	// A positive but too small balance now blocks before the provider call.
	smallAcct, _ := st.CreateAccount(ctx, "small@example.com", "h", "", `{"billing_method":"credits"}`)
	if _, err := engine.TopupWithExpiry(ctx, smallAcct.ID, 500, nil, "", "test"); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.PrecheckAndReserve(ctx, testKey(smallAcct.ID), model, est); !errors.Is(err, ErrInsufficientCredits) {
		t.Errorf("small balance precheck err = %v, want ErrInsufficientCredits", err)
	}

	// Free and pay_per_token models with no charge are not estimated.
	freeModel := config.ModelConfig{ID: "free", Pricing: &config.PriceConfig{
		Prompt: ptrPrice(t, "0"), Completion: ptrPrice(t, "0"), Thinking: ptrPrice(t, "0"),
	}}
	if res, err := engine.PrecheckAndReserve(ctx, key, freeModel, est); err != nil || res != nil {
		t.Errorf("free model precheck = %+v, %v; want nil reservation", res, err)
	}
}

func TestPostpaidUnpaidLimit(t *testing.T) {
	ctx := context.Background()
	limit := config.Price(1_000) // 0.001 units
	engine, st, cfg := testEngineEnv(t, func(cfg *config.Config) {
		cfg.Billing.Limits.MaxUnpaidBalance = &limit
	})
	model := config.ModelConfig{ID: "m1"}

	ppAcct, _ := st.CreateAccount(ctx, "pp@example.com", "h", "", `{"billing_method":"pay_per_token"}`)
	key := testKey(ppAcct.ID)
	// Estimate cost 2100 > limit 1000 with zero balance -> blocked.
	if _, err := engine.PrecheckAndReserve(ctx, key, model, Estimate{CompletionTokens: 1000}); !errors.Is(err, ErrCreditLimitExceeded) {
		t.Errorf("pay_per_token over limit err = %v, want ErrCreditLimitExceeded", err)
	}
	// A cheaper estimate (500 micros) is within the 1000 micros limit.
	if res, err := engine.PrecheckAndReserve(ctx, key, model, Estimate{CompletionTokens: 250}); err != nil {
		t.Errorf("pay_per_token within limit = %+v, %v", res, err)
	} else if res != nil {
		res.Release()
	}

	// Credits with allow_negative_balance use the same limit.
	negAcct, _ := st.CreateAccount(ctx, "neg@example.com", "h", "",
		`{"billing_method":"credits","allow_negative_balance":true}`)
	if _, err := engine.PrecheckAndReserve(ctx, testKey(negAcct.ID), model, Estimate{CompletionTokens: 1000}); !errors.Is(err, ErrCreditLimitExceeded) {
		t.Errorf("credits negative over limit err = %v, want ErrCreditLimitExceeded", err)
	}
	// Without an unpaid limit the same account can go negative freely.
	cfg.Billing.Limits.MaxUnpaidBalance = nil
	if res, err := engine.PrecheckAndReserve(ctx, testKey(negAcct.ID), model, Estimate{CompletionTokens: 1000}); err != nil {
		t.Errorf("unlimited negative balance = %+v, %v", res, err)
	} else if res != nil {
		res.Release()
	}
}

func TestTopupLotsMaintenanceAndInvoices(t *testing.T) {
	ctx := context.Background()
	engine, st, _ := testEngineEnv(t, func(cfg *config.Config) {
		cfg.Billing.CreditLots.Expiry = config.Duration{Duration: time.Hour}
	})
	acct, _ := st.CreateAccount(ctx, "maint@example.com", "h", "", `{"billing_method":"credits"}`)

	entry, err := engine.Topup(ctx, acct.ID, 3_000_000, "starter", "test")
	if err != nil {
		t.Fatal(err)
	}
	lots, err := st.ListCreditLots(ctx, acct.ID)
	if err != nil || len(lots) != 1 || lots[0].ExpiresAt == nil {
		t.Fatalf("lots after topup = %+v, %v", lots, err)
	}
	if !lots[0].ExpiresAt.Equal(entry.TS.Truncate(time.Second).Add(time.Hour)) {
		t.Errorf("lot expiry = %v, want %v", lots[0].ExpiresAt, entry.TS.Truncate(time.Second).Add(time.Hour))
	}
	// Record usage during the same period so an invoice has a usage line.
	model := config.ModelConfig{ID: "m1"}
	usageAt := entry.TS.Add(5 * time.Minute)
	if err := st.RecordUsage(ctx, store.UsageEvent{
		TS: usageAt, AccountID: acct.ID, ModelID: "m1", Provider: "p", PromptTokens: 1000, CompletionTokens: 500,
		Status: "ok", CostMicros: 2500,
	}); err != nil {
		t.Fatal(err)
	}
	start := entry.TS.Add(-time.Minute)
	end := entry.TS.Add(2 * time.Hour)
	inv, err := engine.BuildInvoice(ctx, acct.ID, start, end)
	if err != nil {
		t.Fatal(err)
	}
	if inv.TotalMicros != 2500 || len(inv.Lines) != 2 {
		t.Fatalf("invoice = %+v", inv)
	}
	if inv.Lines[0].ModelID != "m1" || inv.Lines[0].AmountMicros != 2500 || inv.Lines[1].Description != "Credit top-ups" {
		t.Errorf("invoice lines = %+v", inv.Lines)
	}
	if _, err := engine.BuildInvoice(ctx, acct.ID, start, end); !errors.Is(err, store.ErrInvoiceExists) {
		t.Errorf("duplicate invoice err = %v", err)
	}

	// Maintenance after the lot expiry writes off the credits.
	rep, err := engine.RunMaintenance(ctx, entry.TS.Add(2*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if rep.LotsExpired != 1 || rep.ExpiredMicros != 3_000_000 {
		t.Errorf("maintenance report = %+v", rep)
	}
	bal, _ := st.CreditBalance(ctx, acct.ID)
	if bal != 0 {
		t.Errorf("balance after expiry = %d, want 0", bal)
	}
	_ = model
}

func TestMaintenanceSubscriptionsAndAlerts(t *testing.T) {
	ctx := context.Background()
	low := config.Price(5_000_000) // 5 units
	engine, st, _ := testEngineEnv(t, func(cfg *config.Config) {
		cfg.Billing.Alerts = config.BillingAlertsConfig{
			Enabled:                  true,
			LowBalance:               &low,
			SubscriptionUsagePercent: 50,
		}
	})

	// Account A: zero balance triggers a low-balance alert; top-up clears it.
	acctA, _ := st.CreateAccount(ctx, "a@example.com", "h", "", `{"billing_method":"credits"}`)
	now := time.Now().UTC()
	rep, err := engine.RunMaintenance(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	if rep.AlertsCreated != 1 {
		t.Fatalf("alerts created = %d, want 1", rep.AlertsCreated)
	}
	alerts, _ := st.ListAlerts(ctx, acctA.ID)
	if len(alerts) != 1 || alerts[0].Kind != AlertKindLowBalance {
		t.Fatalf("alerts = %+v", alerts)
	}
	// Re-running does not duplicate the alert.
	rep, err = engine.RunMaintenance(ctx, now.Add(time.Minute))
	if err != nil || rep.AlertsCreated != 0 {
		t.Fatalf("second maintenance = %+v, %v", rep, err)
	}
	if _, err := engine.Topup(ctx, acctA.ID, 10_000_000, "", "test"); err != nil {
		t.Fatal(err)
	}
	rep, err = engine.RunMaintenance(ctx, now.Add(2*time.Minute))
	if err != nil || rep.AlertsCleared != 1 {
		t.Fatalf("maintenance after topup = %+v, %v", rep, err)
	}
	alerts, _ = st.ListAlerts(ctx, acctA.ID)
	if len(alerts) != 0 {
		t.Errorf("alerts after topup = %+v", alerts)
	}

	// Account B: subscription usage at >= 50% of the period allowance.
	acctB, _ := st.CreateAccount(ctx, "b@example.com", "h", "", `{"billing_method":"credits"}`)
	if _, err := engine.Topup(ctx, acctB.ID, 10_000_000, "", "test"); err != nil {
		t.Fatal(err)
	}
	plan, err := st.CreatePlan(ctx, store.Plan{Slug: "starter", Name: "Starter", Period: "monthly", Basis: "tokens", TokenQuota: 100})
	if err != nil {
		t.Fatal(err)
	}
	subStart := now.Add(-24 * time.Hour)
	subEnd := store.AddPeriod("monthly", subStart)
	if _, err := st.CreateSubscription(ctx, acctB.ID, plan.ID, true, subStart, subEnd); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordUsage(ctx, store.UsageEvent{
		TS: now.Add(-time.Hour), AccountID: acctB.ID, ModelID: "m1", Provider: "p",
		PromptTokens: 60, Status: "ok",
	}); err != nil {
		t.Fatal(err)
	}
	rep, err = engine.RunMaintenance(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	if rep.AlertsCreated != 1 {
		t.Fatalf("subscription alert not created: %+v", rep)
	}
	alerts, _ = st.ListAlerts(ctx, acctB.ID)
	if len(alerts) != 1 || alerts[0].Kind != AlertKindSubscriptionUsage || alerts[0].PeriodKey == "" {
		t.Fatalf("subscription alerts = %+v", alerts)
	}
	// Same period: deduplicated.
	rep, err = engine.RunMaintenance(ctx, now.Add(time.Hour))
	if err != nil || rep.AlertsCreated != 0 {
		t.Errorf("dedupe maintenance = %+v, %v", rep, err)
	}

	// Renewing and expiring subscriptions are handled in the same pass.
	acctC, _ := st.CreateAccount(ctx, "c@example.com", "h", "", "")
	if _, err := st.CreateSubscription(ctx, acctC.ID, plan.ID, true, now.Add(-40*24*time.Hour), now.Add(-10*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	acctD, _ := st.CreateAccount(ctx, "d@example.com", "h", "", "")
	if _, err := st.CreateSubscription(ctx, acctD.ID, plan.ID, false, now.Add(-40*24*time.Hour), now.Add(-10*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	rep, err = engine.RunMaintenance(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	if rep.SubscriptionsRefreshed != 1 || rep.SubscriptionsExpired != 1 {
		t.Errorf("renewal report = %+v, want 1 refreshed and 1 expired", rep)
	}
}
