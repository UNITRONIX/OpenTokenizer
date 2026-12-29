package store

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestTopupCreditsAndLots(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	acct, err := st.CreateAccount(ctx, "lots@example.com", "h", "", "")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	exp := now.Add(24 * time.Hour)
	entry, err := st.TopupCredits(ctx, acct.ID, 5_000_000, &exp, "promo", "admin")
	if err != nil {
		t.Fatal(err)
	}
	if entry.Kind != "topup" || entry.BalanceAfterMicros != 5_000_000 {
		t.Fatalf("topup entry = %+v", entry)
	}
	if _, err := st.TopupCredits(ctx, acct.ID, 0, nil, "", "admin"); err == nil {
		t.Error("zero topup must fail")
	}
	if _, err := st.TopupCredits(ctx, 9999, 100, nil, "", "admin"); !errors.Is(err, ErrAccountNotFound) {
		t.Errorf("topup missing account err = %v, want ErrAccountNotFound", err)
	}
	// A lot without expiry stays forever.
	if _, err := st.TopupCredits(ctx, acct.ID, 2_000_000, nil, "manual", "admin"); err != nil {
		t.Fatal(err)
	}

	lots, err := st.ListCreditLots(ctx, acct.ID)
	if err != nil || len(lots) != 2 {
		t.Fatalf("lots = %+v, %v", lots, err)
	}
	if lots[0].RemainingMicros != 5_000_000 || lots[0].ExpiresAt == nil || !lots[0].ExpiresAt.Equal(exp.Truncate(time.Second)) {
		t.Errorf("first lot = %+v", lots[0])
	}
	if lots[1].ExpiresAt != nil || lots[1].Note != "manual" {
		t.Errorf("second lot = %+v", lots[1])
	}

	// Before expiry nothing is written off.
	n, amount, err := st.ExpireCreditLots(ctx, now.Add(time.Hour))
	if err != nil || n != 0 || amount != 0 {
		t.Fatalf("early expiry = %d, %d, %v", n, amount, err)
	}
	// After expiry the expiring lot is zeroed with a negative ledger entry.
	n, amount, err = st.ExpireCreditLots(ctx, exp.Add(time.Minute))
	if err != nil || n != 1 || amount != 5_000_000 {
		t.Fatalf("expiry = %d, %d, %v", n, amount, err)
	}
	bal, err := st.CreditBalance(ctx, acct.ID)
	if err != nil || bal != 2_000_000 {
		t.Errorf("balance after expiry = %d, %v; want 2000000", bal, err)
	}
	entries, err := st.ListLedger(ctx, acct.ID, 10, 0)
	if err != nil || len(entries) != 3 || entries[0].Kind != "expiration" || entries[0].AmountMicros != -5_000_000 {
		t.Fatalf("ledger after expiry = %+v, %v", entries, err)
	}
	// Re-running expiry is a no-op.
	n, amount, err = st.ExpireCreditLots(ctx, exp.Add(time.Hour))
	if err != nil || n != 0 || amount != 0 {
		t.Errorf("second expiry = %d, %d, %v", n, amount, err)
	}
}

func TestCreditReservations(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	acct, err := st.CreateAccount(ctx, "res@example.com", "h", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.TopupCredits(ctx, acct.ID, 10_000_000, nil, "", "test"); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if id, err := st.ReserveCredits(ctx, acct.ID, 0, now, time.Minute); err != nil || id != 0 {
		t.Fatalf("zero reservation = %d, %v", id, err)
	}
	id1, err := st.ReserveCredits(ctx, acct.ID, 4_000_000, now, time.Minute)
	if err != nil || id1 == 0 {
		t.Fatalf("reserve = %d, %v", id1, err)
	}
	_, reserved, err := st.AvailableCredit(ctx, acct.ID, now)
	if err != nil || reserved != 4_000_000 {
		t.Fatalf("reserved = %d, %v", reserved, err)
	}
	// Expired reservations no longer count.
	_, reserved, err = st.AvailableCredit(ctx, acct.ID, now.Add(2*time.Minute))
	if err != nil || reserved != 0 {
		t.Fatalf("reserved after expiry = %d, %v", reserved, err)
	}
	if err := st.ReleaseReservation(ctx, id1); err != nil {
		t.Fatal(err)
	}
	if err := st.ReleaseReservation(ctx, id1); err != nil {
		t.Errorf("double release = %v", err)
	}
	_, reserved, _ = st.AvailableCredit(ctx, acct.ID, now)
	if reserved != 0 {
		t.Errorf("reserved after release = %d", reserved)
	}
}

func TestOrdersLifecycle(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	acct, _ := st.CreateAccount(ctx, "orders@example.com", "h", "", "")
	plan, err := st.CreatePlan(ctx, Plan{Slug: "pro", Name: "Pro", Period: "monthly", Basis: "tokens", TokenQuota: 100})
	if err != nil {
		t.Fatal(err)
	}
	order, err := st.CreateOrder(ctx, Order{
		AccountID: acct.ID, Kind: "subscription", PlanID: plan.ID, AmountCents: 1999, Currency: "PLN",
		Provider: "stub", Metadata: `{"checkout":"abc"}`,
	})
	if err != nil {
		t.Fatal(err)
	}
	if order.ID == 0 || order.Status != "pending" || order.PlanID != plan.ID {
		t.Fatalf("created order = %+v", order)
	}
	pending, err := st.ListOrders(ctx, acct.ID, "pending")
	if err != nil || len(pending) != 1 || pending[0].ID != order.ID {
		t.Fatalf("pending orders = %+v, %v", pending, err)
	}
	// Unknown status on create is rejected.
	if _, err := st.CreateOrder(ctx, Order{AccountID: acct.ID, Kind: "topup", Status: "weird"}); !errors.Is(err, ErrInvalidOrderStatus) {
		t.Errorf("create invalid status err = %v", err)
	}
	// Update provider ref without completing.
	updated, err := st.UpdateOrder(ctx, order.ID, "", "ext-123", "")
	if err != nil || updated.ProviderRef != "ext-123" || updated.Status != "pending" {
		t.Fatalf("update pending = %+v, %v", updated, err)
	}
	paid, err := st.UpdateOrder(ctx, order.ID, "paid", "ext-123", `{"paid":true}`)
	if err != nil || paid.Status != "paid" || paid.CompletedAt == nil {
		t.Fatalf("paid order = %+v, %v", paid, err)
	}
	// Terminal orders cannot change again.
	if _, err := st.UpdateOrder(ctx, order.ID, "canceled", "", ""); !errors.Is(err, ErrInvalidOrderStatus) {
		t.Errorf("update paid err = %v, want ErrInvalidOrderStatus", err)
	}
	if _, err := st.UpdateOrder(ctx, 9999, "paid", "", ""); !errors.Is(err, ErrOrderNotFound) {
		t.Errorf("update missing order err = %v, want ErrOrderNotFound", err)
	}
	if _, err := st.GetOrder(ctx, 9999); !errors.Is(err, ErrOrderNotFound) {
		t.Errorf("get missing order err = %v", err)
	}
}

func TestInvoices(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	acct, _ := st.CreateAccount(ctx, "inv@example.com", "h", "", "")
	start := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	end := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	inv, err := st.CreateInvoice(ctx, Invoice{
		AccountID: acct.ID, PeriodStart: start, PeriodEnd: end, TotalMicros: 250,
		Lines: []InvoiceLine{{Description: "Usage: m1", ModelID: "m1", Quantity: 100, Unit: "tokens", AmountMicros: 250}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if inv.ID == 0 || inv.Number != "INV-1-20261101-20261201" || inv.TotalMicros != 250 || len(inv.Lines) != 1 {
		t.Fatalf("invoice = %+v", inv)
	}
	// Same account and period cannot be invoiced twice.
	if _, err := st.CreateInvoice(ctx, Invoice{AccountID: acct.ID, PeriodStart: start, PeriodEnd: end}); !errors.Is(err, ErrInvoiceExists) {
		t.Errorf("duplicate invoice err = %v, want ErrInvoiceExists", err)
	}
	got, err := st.GetInvoice(ctx, inv.ID)
	if err != nil || got.Number != inv.Number || len(got.Lines) != 1 || got.Lines[0].AmountMicros != 250 {
		t.Fatalf("GetInvoice = %+v, %v", got, err)
	}
	if _, err := st.GetInvoice(ctx, 9999); !errors.Is(err, ErrInvoiceNotFound) {
		t.Errorf("missing invoice err = %v", err)
	}
	list, err := st.ListInvoices(ctx, acct.ID)
	if err != nil || len(list) != 1 {
		t.Fatalf("ListInvoices = %+v, %v", list, err)
	}
	if all, err := st.ListInvoices(ctx, 0); err != nil || len(all) != 1 {
		t.Fatalf("ListInvoices(all) = %+v, %v", all, err)
	}
}

func TestBillingAlertsAndUsageReport(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	acct, _ := st.CreateAccount(ctx, "report@example.com", "h", "", "")
	now := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	created, err := st.CreateAlertIfAbsent(ctx, acct.ID, "low_balance", "low", "", now)
	if err != nil || !created {
		t.Fatalf("create alert = %v, %v", created, err)
	}
	created, err = st.CreateAlertIfAbsent(ctx, acct.ID, "low_balance", "low again", "", now)
	if err != nil || created {
		t.Fatalf("duplicate alert = %v, %v", created, err)
	}
	alerts, err := st.ListAlerts(ctx, acct.ID)
	if err != nil || len(alerts) != 1 || alerts[0].Message != "low" {
		t.Fatalf("alerts = %+v, %v", alerts, err)
	}
	if removed, err := st.ClearAlert(ctx, acct.ID, "low_balance", ""); err != nil || !removed {
		t.Fatalf("clear alert = %v, %v", removed, err)
	}
	alerts, _ = st.ListAlerts(ctx, acct.ID)
	if len(alerts) != 0 {
		t.Errorf("alerts after clear = %+v", alerts)
	}

	events := []UsageEvent{
		{TS: now, AccountID: acct.ID, ModelID: "m1", Provider: "p1", PromptTokens: 100, CompletionTokens: 20, Status: "ok", CostMicros: 50},
		{TS: now.Add(time.Hour), AccountID: acct.ID, ModelID: "m1", Provider: "p1", PromptTokens: 50, CompletionTokens: 10, Status: "ok", CostMicros: 25},
		{TS: now.Add(24 * time.Hour), AccountID: acct.ID, ModelID: "m2", Provider: "p1", PromptTokens: 30, Status: "error", CostMicros: 5},
	}
	for _, ev := range events {
		if err := st.RecordUsage(ctx, ev); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := st.UsageReport(ctx, UsageFilter{AccountID: acct.ID})
	if err != nil || len(rows) != 2 {
		t.Fatalf("report by model = %+v, %v", rows, err)
	}
	if rows[0].ModelID != "m1" || rows[0].Requests != 2 || rows[0].PromptTokens != 150 || rows[0].CompletionTokens != 30 || rows[0].CostMicros != 75 {
		t.Errorf("m1 row = %+v", rows[0])
	}
	if rows[1].ModelID != "m2" || rows[1].Errors != 1 {
		t.Errorf("m2 row = %+v", rows[1])
	}
	byDay, err := st.UsageReport(ctx, UsageFilter{AccountID: acct.ID, ByDay: true})
	if err != nil || len(byDay) != 2 {
		t.Fatalf("report by day = %+v, %v", byDay, err)
	}
	if byDay[0].Day != "2026-12-29" || byDay[0].Requests != 2 || byDay[1].Day != "2026-12-30" {
		t.Errorf("by-day rows = %+v", byDay)
	}
	windowed, err := st.UsageReport(ctx, UsageFilter{AccountID: acct.ID, Since: now, Until: now.Add(time.Hour)})
	if err != nil || len(windowed) != 1 || windowed[0].Requests != 1 {
		t.Errorf("windowed report = %+v, %v", windowed, err)
	}
}
