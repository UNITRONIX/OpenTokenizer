package store

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/UNITRONIX/OpenTokenizer/internal/config"
)

func testSQLiteConfig(path string) config.StorageConfig {
	return config.StorageConfig{Driver: "sqlite", Path: path}
}

func openSQLiteRaw(path string) (*sql.DB, error) {
	return sql.Open("sqlite", path)
}

func TestAccountCRUDAndEmailNormalization(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	acct, err := st.CreateAccount(ctx, "  User@Example.COM ", "hash", "User", "")
	if err != nil {
		t.Fatal(err)
	}
	if acct.ID == 0 || acct.Email != "user@example.com" || acct.Status != "active" || acct.BillingSpec != "{}" {
		t.Fatalf("unexpected account: %+v", acct)
	}
	if _, err := st.CreateAccount(ctx, "user@example.com", "h2", "", ""); !errors.Is(err, ErrEmailExists) {
		t.Fatalf("duplicate CreateAccount err = %v, want ErrEmailExists", err)
	}

	got, err := st.GetAccount(ctx, acct.ID)
	if err != nil || got.Email != "user@example.com" || got.DisplayName != "User" {
		t.Fatalf("GetAccount = %+v, %v", got, err)
	}
	if _, err := st.GetAccount(ctx, 9999); !errors.Is(err, ErrAccountNotFound) {
		t.Errorf("GetAccount(missing) err = %v, want ErrAccountNotFound", err)
	}

	byEmail, err := st.GetAccountByEmail(ctx, "USER@example.com")
	if err != nil || byEmail == nil || byEmail.ID != acct.ID {
		t.Fatalf("GetAccountByEmail = %+v, %v", byEmail, err)
	}
	if missing, err := st.GetAccountByEmail(ctx, "nobody@example.com"); err != nil || missing != nil {
		t.Errorf("GetAccountByEmail(missing) = %v, %v; want nil, nil", missing, err)
	}

	name := "Updated"
	status := "disabled"
	spec := `{"billing_method":"credits"}`
	ok, err := st.UpdateAccount(ctx, acct.ID, &name, &status, nil, &spec)
	if err != nil || !ok {
		t.Fatalf("UpdateAccount = %v, %v", ok, err)
	}
	got, _ = st.GetAccount(ctx, acct.ID)
	if got.DisplayName != "Updated" || got.Status != "disabled" || got.BillingSpec != spec {
		t.Errorf("update not applied: %+v", got)
	}
	if ok, err := st.UpdateAccount(ctx, 9999, &name, nil, nil, nil); err != nil || ok {
		t.Errorf("UpdateAccount(missing) = %v, %v; want false, nil", ok, err)
	}

	list, err := st.ListAccounts(ctx)
	if err != nil || len(list) != 1 || list[0].ID != acct.ID {
		t.Fatalf("ListAccounts = %+v, %v", list, err)
	}
}

func TestAccountGroups(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	group, err := st.CreateAccountGroup(ctx, "partners", "Partner accounts", `{"billing_method":"credits"}`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateAccountGroup(ctx, "partners", "", ""); !errors.Is(err, ErrGroupNameExists) {
		t.Fatalf("duplicate group err = %v, want ErrGroupNameExists", err)
	}
	acct, err := st.CreateAccount(ctx, "p1@example.com", "h", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := st.SetAccountGroup(ctx, acct.ID, group.ID); err != nil || !ok {
		t.Fatalf("SetAccountGroup = %v, %v", ok, err)
	}
	got, err := st.GetAccount(ctx, acct.ID)
	if err != nil || got.GroupID != group.ID {
		t.Fatalf("account group = %+v, %v", got, err)
	}
	byName, err := st.GetAccountGroupByName(ctx, "partners")
	if err != nil || byName.ID != group.ID || byName.AccountCount != 1 {
		t.Fatalf("GetAccountGroupByName = %+v, %v", byName, err)
	}

	desc := "Updated description"
	if ok, err := st.UpdateAccountGroup(ctx, group.ID, nil, &desc, nil); err != nil || !ok {
		t.Fatalf("UpdateAccountGroup = %v, %v", ok, err)
	}
	other, _ := st.CreateAccountGroup(ctx, "other", "", "")
	dup := "other"
	if ok, err := st.UpdateAccountGroup(ctx, group.ID, &dup, nil, nil); ok || !errors.Is(err, ErrGroupNameExists) {
		t.Errorf("UpdateAccountGroup(duplicate name) = %v, %v; want ErrGroupNameExists", ok, err)
	}
	_ = other

	list, err := st.ListAccountGroups(ctx)
	if err != nil || len(list) != 2 {
		t.Fatalf("ListAccountGroups = %+v, %v", list, err)
	}

	if ok, err := st.DeleteAccountGroup(ctx, group.ID); err != nil || !ok {
		t.Fatalf("DeleteAccountGroup = %v, %v", ok, err)
	}
	if _, err := st.GetAccountGroup(ctx, group.ID); !errors.Is(err, ErrGroupNotFound) {
		t.Errorf("deleted group err = %v, want ErrGroupNotFound", err)
	}
	got, _ = st.GetAccount(ctx, acct.ID)
	if got.GroupID != 0 {
		t.Errorf("deleting a group should detach members, group_id = %d", got.GroupID)
	}
	if ok, err := st.DeleteAccountGroup(ctx, group.ID); err != nil || ok {
		t.Errorf("second DeleteAccountGroup = %v, %v; want false, nil", ok, err)
	}
}

func TestSessions(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	acct, err := st.CreateAccount(ctx, "s@example.com", "h", "", "")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	sess, err := st.CreateSession(ctx, acct.ID, "hash-active", now.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if sess.ID == 0 || sess.AccountID != acct.ID {
		t.Fatalf("unexpected session: %+v", sess)
	}
	found, err := st.LookupSession(ctx, "hash-active")
	if err != nil || found == nil || found.ID != sess.ID {
		t.Fatalf("LookupSession = %+v, %v", found, err)
	}
	if _, err := st.CreateSession(ctx, acct.ID, "hash-expired", now.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	if expired, err := st.LookupSession(ctx, "hash-expired"); err != nil || expired != nil {
		t.Errorf("expired session should not be returned: %+v, %v", expired, err)
	}
	if ok, err := st.RevokeSession(ctx, "hash-active"); err != nil || !ok {
		t.Fatalf("RevokeSession = %v, %v", ok, err)
	}
	if again, err := st.LookupSession(ctx, "hash-active"); err != nil || again != nil {
		t.Errorf("revoked session should not be returned: %+v, %v", again, err)
	}
	if ok, err := st.RevokeSession(ctx, "hash-active"); err != nil || ok {
		t.Errorf("second RevokeSession = %v, %v; want false, nil", ok, err)
	}

	if _, err := st.CreateSession(ctx, acct.ID, "hash-1", now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateSession(ctx, acct.ID, "hash-2", now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	n, err := st.RevokeAccountSessions(ctx, acct.ID)
	if err != nil || n != 3 {
		t.Fatalf("RevokeAccountSessions = %d, %v; want 3 (two active and one expired)", n, err)
	}
	for _, h := range []string{"hash-1", "hash-2"} {
		if s, _ := st.LookupSession(ctx, h); s != nil {
			t.Errorf("session %s should be revoked", h)
		}
	}
}

func TestCreditsAndLedger(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	acct, err := st.CreateAccount(ctx, "c@example.com", "h", "", "")
	if err != nil {
		t.Fatal(err)
	}

	topup, err := st.AdjustCredits(ctx, acct.ID, 10_000_000, "topup", "initial", "admin")
	if err != nil {
		t.Fatal(err)
	}
	if topup.BalanceAfterMicros != 10_000_000 || topup.AmountMicros != 10_000_000 || topup.ID == 0 {
		t.Fatalf("unexpected topup entry: %+v", topup)
	}
	adj, err := st.AdjustCredits(ctx, acct.ID, -2_500_000, "adjustment", "correction", "admin")
	if err != nil {
		t.Fatal(err)
	}
	if adj.BalanceAfterMicros != 7_500_000 {
		t.Errorf("balance_after = %d, want 7500000", adj.BalanceAfterMicros)
	}
	if bal, err := st.CreditBalance(ctx, acct.ID); err != nil || bal != 7_500_000 {
		t.Errorf("CreditBalance = %d, %v", bal, err)
	}
	got, _ := st.GetAccount(ctx, acct.ID)
	if got.BalanceMicros != 7_500_000 {
		t.Errorf("account balance = %d, want 7500000", got.BalanceMicros)
	}

	if _, err := st.AdjustCredits(ctx, 9999, 100, "topup", "", "admin"); !errors.Is(err, ErrAccountNotFound) {
		t.Errorf("AdjustCredits(missing) err = %v, want ErrAccountNotFound", err)
	}

	entries, err := st.ListLedger(ctx, acct.ID, 10, 0)
	if err != nil || len(entries) != 2 {
		t.Fatalf("ListLedger = %+v, %v", entries, err)
	}
	if entries[0].ID != adj.ID || entries[1].ID != topup.ID {
		t.Errorf("ListLedger should be newest first: %+v", entries)
	}
	page, err := st.ListLedger(ctx, acct.ID, 10, adj.ID)
	if err != nil || len(page) != 1 || page[0].ID != topup.ID {
		t.Errorf("ListLedger before = %+v, %v", page, err)
	}
}

func TestRecordUsageAndCharge(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	acct, err := st.CreateAccount(ctx, "u@example.com", "h", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.AdjustCredits(ctx, acct.ID, 5_000_000, "topup", "", "admin"); err != nil {
		t.Fatal(err)
	}
	ts := time.Now().UTC()

	// Deducting charge (credits method) writes usage and ledger atomically.
	ev := UsageEvent{TS: ts, AccountID: acct.ID, ModelID: "m1", Provider: "p", PromptTokens: 100, CompletionTokens: 50, Status: "ok", CostMicros: 150_000}
	charge := &UsageCharge{AccountID: acct.ID, Kind: "usage_consume", CostMicros: 150_000, Deduct: true,
		PromptTokens: 100, CompletionTokens: 50}
	if err := st.RecordUsageAndCharge(ctx, ev, charge); err != nil {
		t.Fatal(err)
	}
	if bal, _ := st.CreditBalance(ctx, acct.ID); bal != 4_850_000 {
		t.Errorf("balance after charge = %d, want 4850000", bal)
	}
	entries, _ := st.ListLedger(ctx, acct.ID, 10, 0)
	if len(entries) != 2 {
		t.Fatalf("ledger entries = %+v", entries)
	}
	chargeEntry := entries[0]
	if chargeEntry.Kind != "usage_consume" || chargeEntry.AmountMicros != -150_000 || chargeEntry.CostMicros != 150_000 ||
		chargeEntry.BalanceAfterMicros != 4_850_000 || chargeEntry.UsageEventID == 0 || chargeEntry.ModelID != "m1" {
		t.Errorf("unexpected charge entry: %+v", chargeEntry)
	}

	// Non-deducting charge (pay_per_token): metered but balance unchanged.
	ev2 := UsageEvent{TS: ts, AccountID: acct.ID, ModelID: "m2", Provider: "p", PromptTokens: 10, CompletionTokens: 5, Status: "ok", CostMicros: 20_000}
	charge2 := &UsageCharge{AccountID: acct.ID, Kind: "usage_charge", CostMicros: 20_000, Deduct: false}
	if err := st.RecordUsageAndCharge(ctx, ev2, charge2); err != nil {
		t.Fatal(err)
	}
	if bal, _ := st.CreditBalance(ctx, acct.ID); bal != 4_850_000 {
		t.Errorf("non-deducting charge changed balance: %d", bal)
	}
	entries, _ = st.ListLedger(ctx, acct.ID, 10, 0)
	if entries[0].Kind != "usage_charge" || entries[0].AmountMicros != 0 || entries[0].CostMicros != 20_000 {
		t.Errorf("unexpected metering entry: %+v", entries[0])
	}

	// Nil charge records usage only.
	ev3 := UsageEvent{TS: ts, AccountID: acct.ID, ModelID: "m3", Provider: "p", PromptTokens: 1, Status: "ok"}
	if err := st.RecordUsageAndCharge(ctx, ev3, nil); err != nil {
		t.Fatal(err)
	}
	entries, _ = st.ListLedger(ctx, acct.ID, 10, 0)
	if len(entries) != 3 {
		t.Errorf("nil charge should not add ledger entries, got %d", len(entries))
	}

	// Period usage aggregates tokens and cost from the recorded events.
	tokens, cost, err := st.PeriodUsage(ctx, acct.ID, ts.Add(-time.Minute), ts.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if tokens != 166 || cost != 170_000 {
		t.Errorf("PeriodUsage = %d tokens, %d cost; want 166, 170000", tokens, cost)
	}
	if tokens, _, _ := st.PeriodUsage(ctx, acct.ID, ts.Add(time.Hour), ts.Add(2*time.Hour)); tokens != 0 {
		t.Errorf("PeriodUsage outside window = %d, want 0", tokens)
	}

	// A failing charge rolls back the usage event as well.
	beforeTokens, _, _ := st.PeriodUsage(ctx, acct.ID, ts.Add(-time.Hour), ts.Add(time.Hour))
	badEv := UsageEvent{TS: ts, AccountID: 9999, ModelID: "m4", Provider: "p", PromptTokens: 7, Status: "ok", CostMicros: 1000}
	badCharge := &UsageCharge{AccountID: 9999, Kind: "usage_consume", CostMicros: 1000, Deduct: true}
	if err := st.RecordUsageAndCharge(ctx, badEv, badCharge); !errors.Is(err, ErrAccountNotFound) {
		t.Fatalf("charge for missing account err = %v, want ErrAccountNotFound", err)
	}
	rows, _ := st.UsageSummary(ctx, time.Time{})
	var total int64
	for _, r := range rows {
		total += r.PromptTokens + r.CompletionTokens + r.ThinkingTokens
	}
	if total != beforeTokens {
		t.Errorf("failed transaction leaked a usage event: tokens total = %d, want %d", total, beforeTokens)
	}
}

func TestPlansCRUD(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	plan, err := st.CreatePlan(ctx, Plan{Slug: "starter", Name: "Starter", Period: "monthly", Basis: "tokens", TokenQuota: 100_000, Overage: "block"})
	if err != nil {
		t.Fatal(err)
	}
	if plan.ID == 0 || plan.Status != "active" {
		t.Fatalf("unexpected plan: %+v", plan)
	}
	if _, err := st.CreatePlan(ctx, Plan{Slug: "starter", Name: "Dup", Period: "monthly", Basis: "tokens", TokenQuota: 1}); !errors.Is(err, ErrPlanSlugExists) {
		t.Fatalf("duplicate plan err = %v, want ErrPlanSlugExists", err)
	}
	got, err := st.GetPlan(ctx, plan.ID)
	if err != nil || got.Slug != "starter" || got.TokenQuota != 100_000 {
		t.Fatalf("GetPlan = %+v, %v", got, err)
	}
	bySlug, err := st.GetPlanBySlug(ctx, "starter")
	if err != nil || bySlug.ID != plan.ID {
		t.Fatalf("GetPlanBySlug = %+v, %v", bySlug, err)
	}
	if _, err := st.GetPlan(ctx, 9999); !errors.Is(err, ErrPlanNotFound) {
		t.Errorf("GetPlan(missing) err = %v, want ErrPlanNotFound", err)
	}

	if _, err := st.CreatePlan(ctx, Plan{Slug: "pro", Name: "Pro", Period: "monthly", Basis: "credits", CreditAllowanceMicros: 1_000_000, Overage: "fallback"}); err != nil {
		t.Fatal(err)
	}
	archived := "archived"
	price := int64(1999)
	if ok, err := st.UpdatePlan(ctx, plan.ID, PlanUpdate{Status: &archived, PriceCents: &price, Currency: strPtr("PLN")}); err != nil || !ok {
		t.Fatalf("UpdatePlan = %v, %v", ok, err)
	}
	active, _ := st.ListPlans(ctx, false)
	if len(active) != 1 || active[0].Slug != "pro" {
		t.Errorf("ListPlans(active) = %+v", active)
	}
	all, _ := st.ListPlans(ctx, true)
	if len(all) != 2 {
		t.Errorf("ListPlans(all) = %+v", all)
	}
	dupSlug := "pro"
	if ok, err := st.UpdatePlan(ctx, plan.ID, PlanUpdate{Slug: &dupSlug}); ok || !errors.Is(err, ErrPlanSlugExists) {
		t.Errorf("UpdatePlan(duplicate slug) = %v, %v; want ErrPlanSlugExists", ok, err)
	}

	acct, _ := st.CreateAccount(ctx, "plan@example.com", "h", "", "")
	if _, err := st.CreateSubscription(ctx, acct.ID, plan.ID, true, time.Now(), time.Now().Add(24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if ok, err := st.DeletePlan(ctx, plan.ID); ok || !errors.Is(err, ErrPlanInUse) {
		t.Errorf("DeletePlan(in use) = %v, %v; want ErrPlanInUse", ok, err)
	}
	pro, err := st.GetPlanBySlug(ctx, "pro")
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := st.DeletePlan(ctx, pro.ID); err != nil || !ok {
		t.Errorf("DeletePlan(unused) = %v, %v; want true", ok, err)
	}
}

func strPtr(s string) *string { return &s }

func TestSubscriptionsAndPeriods(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	// Period arithmetic clamps to the target month and preserves time of day.
	jan31 := time.Date(2026, 1, 31, 12, 30, 0, 0, time.UTC)
	if got := AddPeriod("monthly", jan31); !got.Equal(time.Date(2026, 2, 28, 12, 30, 0, 0, time.UTC)) {
		t.Errorf("AddPeriod monthly from Jan 31 = %v", got)
	}
	leapJan31 := time.Date(2028, 1, 31, 0, 0, 0, 0, time.UTC)
	if got := AddPeriod("monthly", leapJan31); !got.Equal(time.Date(2028, 2, 29, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("AddPeriod monthly from Jan 31 2028 = %v", got)
	}
	leapDay := time.Date(2024, 2, 29, 8, 0, 0, 0, time.UTC)
	if got := AddPeriod("yearly", leapDay); !got.Equal(time.Date(2025, 2, 28, 8, 0, 0, 0, time.UTC)) {
		t.Errorf("AddPeriod yearly from Feb 29 2024 = %v", got)
	}
	dec31 := time.Date(2026, 12, 31, 23, 0, 0, 0, time.UTC)
	if got := AddPeriod("monthly", dec31); !got.Equal(time.Date(2027, 1, 31, 23, 0, 0, 0, time.UTC)) {
		t.Errorf("AddPeriod across year boundary = %v", got)
	}

	plan, err := st.CreatePlan(ctx, Plan{Slug: "starter", Name: "Starter", Period: "monthly", Basis: "tokens", TokenQuota: 1000})
	if err != nil {
		t.Fatal(err)
	}
	acct, _ := st.CreateAccount(ctx, "sub@example.com", "h", "", "")
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	end := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	sub, err := st.CreateSubscription(ctx, acct.ID, plan.ID, true, start, end)
	if err != nil {
		t.Fatal(err)
	}
	if !sub.AutoRenew || sub.Status != "active" || !sub.CurrentPeriodEnd.Equal(end) {
		t.Fatalf("unexpected subscription: %+v", sub)
	}
	if _, err := st.CreateSubscription(ctx, acct.ID, plan.ID, true, start, end); !errors.Is(err, ErrSubscriptionExists) {
		t.Fatalf("second active subscription err = %v, want ErrSubscriptionExists", err)
	}
	active, err := st.GetActiveSubscription(ctx, acct.ID)
	if err != nil || active == nil || active.ID != sub.ID {
		t.Fatalf("GetActiveSubscription = %+v, %v", active, err)
	}
	if _, err := st.GetSubscription(ctx, 9999); !errors.Is(err, ErrSubscriptionNotFound) {
		t.Errorf("GetSubscription(missing) err = %v, want ErrSubscriptionNotFound", err)
	}

	// Refresh within the current period keeps it unchanged.
	same, err := st.RefreshSubscription(ctx, sub.ID, time.Date(2026, 1, 15, 0, 0, 0, 0, time.UTC))
	if err != nil || !same.CurrentPeriodEnd.Equal(end) || same.Status != "active" {
		t.Fatalf("RefreshSubscription(current) = %+v, %v", same, err)
	}
	// Auto-renew advances the period to cover "now".
	renewed, err := st.RefreshSubscription(ctx, sub.ID, time.Date(2026, 3, 15, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if renewed.Status != "active" ||
		!renewed.CurrentPeriodStart.Equal(time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)) ||
		!renewed.CurrentPeriodEnd.Equal(time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("renewed period = %v..%v (status %s)", renewed.CurrentPeriodStart, renewed.CurrentPeriodEnd, renewed.Status)
	}

	// Non-renewing subscription expires when the period ends.
	autoRenew := false
	if ok, err := st.UpdateSubscription(ctx, sub.ID, nil, &autoRenew, nil); err != nil || !ok {
		t.Fatalf("UpdateSubscription = %v, %v", ok, err)
	}
	expired, err := st.RefreshSubscription(ctx, sub.ID, time.Date(2026, 5, 2, 0, 0, 0, 0, time.UTC))
	if err != nil || expired.Status != "expired" {
		t.Fatalf("RefreshSubscription(no renew) = %+v, %v", expired, err)
	}
	if active, _ := st.GetActiveSubscription(ctx, acct.ID); active != nil {
		t.Errorf("expired subscription still active: %+v", active)
	}

	// Cancel an active subscription.
	sub2, err := st.CreateSubscription(ctx, acct.ID, plan.ID, true, start, end)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := st.CancelSubscription(ctx, sub2.ID); err != nil || !ok {
		t.Fatalf("CancelSubscription = %v, %v", ok, err)
	}
	canceled, err := st.GetSubscription(ctx, sub2.ID)
	if err != nil || canceled.Status != "canceled" || canceled.CanceledAt == nil {
		t.Errorf("canceled subscription = %+v, %v", canceled, err)
	}
	if ok, err := st.CancelSubscription(ctx, sub2.ID); err != nil || ok {
		t.Errorf("second CancelSubscription = %v, %v; want false, nil", ok, err)
	}

	list, err := st.ListSubscriptions(ctx, acct.ID, "canceled")
	if err != nil || len(list) != 1 || list[0].ID != sub2.ID {
		t.Errorf("ListSubscriptions(canceled) = %+v, %v", list, err)
	}
}

func TestLegacyAccountColumnsMigration(t *testing.T) {
	path := t.TempDir() + "/legacy.db"
	db, err := openSQLiteRaw(path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`
CREATE TABLE api_keys (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  name TEXT NOT NULL,
  key_prefix TEXT NOT NULL,
  key_hash TEXT NOT NULL UNIQUE,
  scopes TEXT NOT NULL,
  created_at TEXT NOT NULL,
  revoked_at TEXT
);
CREATE TABLE usage_events (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  ts TEXT NOT NULL,
  key_id INTEGER,
  key_name TEXT,
  model_id TEXT NOT NULL,
  provider TEXT NOT NULL,
  prompt_tokens INTEGER NOT NULL DEFAULT 0,
  completion_tokens INTEGER NOT NULL DEFAULT 0,
  thinking_tokens INTEGER NOT NULL DEFAULT 0,
  tool_calls INTEGER NOT NULL DEFAULT 0,
  latency_ms INTEGER NOT NULL DEFAULT 0,
  status TEXT NOT NULL,
  stream INTEGER NOT NULL DEFAULT 0
);
INSERT INTO api_keys (name, key_prefix, key_hash, scopes, created_at)
VALUES ('old', 'otk_old12345', 'oldhash', 'chat', '2026-01-01T00:00:00Z');
`)
	if err != nil {
		t.Fatal(err)
	}
	db.Close()

	st, err := Open(testSQLiteConfig(path))
	if err != nil {
		t.Fatalf("Open legacy database: %v", err)
	}
	defer st.Close()
	ctx := context.Background()

	old, err := st.LookupKey(ctx, "oldhash")
	if err != nil || old == nil || old.AccountID != 0 || old.AccountStatus != "" {
		t.Fatalf("legacy key = %+v, %v", old, err)
	}
	acct, err := st.CreateAccount(ctx, "m@example.com", "h", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateKey(ctx, "bound", "otk_new12345", "newhash", []string{"chat"}, acct.ID); err != nil {
		t.Fatal(err)
	}
	bound, err := st.LookupKey(ctx, "newhash")
	if err != nil || bound == nil || bound.AccountID != acct.ID || bound.AccountStatus != "active" {
		t.Fatalf("bound key = %+v, %v", bound, err)
	}
	ev := UsageEvent{AccountID: acct.ID, ModelID: "m", Provider: "p", PromptTokens: 5, Status: "ok", CostMicros: 10}
	if err := st.RecordUsageAndCharge(ctx, ev, nil); err != nil {
		t.Fatalf("RecordUsage with account after migration: %v", err)
	}
	tokens, cost, err := st.PeriodUsage(ctx, acct.ID, time.Now().Add(-time.Hour), time.Now().Add(time.Hour))
	if err != nil || tokens != 5 || cost != 10 {
		t.Errorf("PeriodUsage = %d, %d, %v", tokens, cost, err)
	}
}
