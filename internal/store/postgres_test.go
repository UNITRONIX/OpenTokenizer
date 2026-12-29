package store

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/UNITRONIX/OpenTokenizer/internal/config"
)

func openPostgresTestStore(t *testing.T) *Store {
	t.Helper()
	dsn := os.Getenv("OT_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("OT_TEST_POSTGRES_DSN not set; skipping PostgreSQL integration test")
	}
	st, err := Open(config.StorageConfig{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatalf("open postgres: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

func TestPostgresAccountsAndConcurrentCharges(t *testing.T) {
	ctx := context.Background()
	st := openPostgresTestStore(t)
	suffix := fmt.Sprintf("%d", time.Now().UnixNano())

	email := "pg-" + suffix + "@example.com"
	acct, err := st.CreateAccount(ctx, email, "hash", "PG", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateAccount(ctx, email, "hash", "", ""); !errors.Is(err, ErrEmailExists) {
		t.Fatalf("duplicate account err = %v, want ErrEmailExists", err)
	}
	const initialBalance = int64(100_000_000)
	if _, err := st.AdjustCredits(ctx, acct.ID, initialBalance, "topup", "test", "test"); err != nil {
		t.Fatal(err)
	}

	const workers, perWorker = 8, 5
	const cost = int64(1_000_000)
	var wg sync.WaitGroup
	errCh := make(chan error, workers*perWorker)
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < perWorker; i++ {
				ev := UsageEvent{AccountID: acct.ID, ModelID: "pg-model", Provider: "p", PromptTokens: 10, Status: "ok", CostMicros: cost}
				charge := &UsageCharge{AccountID: acct.ID, Kind: "usage_consume", CostMicros: cost, Deduct: true}
				if err := st.RecordUsageAndCharge(ctx, ev, charge); err != nil {
					errCh <- err
				}
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Errorf("concurrent charge: %v", err)
	}

	want := initialBalance - workers*perWorker*cost
	bal, err := st.CreditBalance(ctx, acct.ID)
	if err != nil || bal != want {
		t.Fatalf("balance = %d, %v; want %d", bal, err, want)
	}
	entries, err := st.ListLedger(ctx, acct.ID, 200, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != workers*perWorker+1 {
		t.Fatalf("ledger entries = %d, want %d", len(entries), workers*perWorker+1)
	}
	if entries[0].BalanceAfterMicros != want {
		t.Errorf("newest balance_after = %d, want %d", entries[0].BalanceAfterMicros, want)
	}
	for i := 1; i < len(entries); i++ {
		if entries[i].BalanceAfterMicros != entries[i-1].BalanceAfterMicros+cost {
			t.Fatalf("entry %d balance_after = %d, want %d (chain must be consistent)",
				i, entries[i].BalanceAfterMicros, entries[i-1].BalanceAfterMicros+cost)
		}
	}

	plan, err := st.CreatePlan(ctx, Plan{Slug: "pg-" + suffix, Name: "PG", Period: "monthly", Basis: "tokens", TokenQuota: 1000})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	sub, err := st.CreateSubscription(ctx, acct.ID, plan.ID, true, now, AddPeriod("monthly", now))
	if err != nil {
		t.Fatal(err)
	}
	refreshed, err := st.RefreshSubscription(ctx, sub.ID, now.Add(72*time.Hour))
	if err != nil || refreshed.Status != "active" {
		t.Fatalf("RefreshSubscription = %+v, %v", refreshed, err)
	}
}

func TestPostgresBillingFollowups(t *testing.T) {
	ctx := context.Background()
	st := openPostgresTestStore(t)
	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	acct, err := st.CreateAccount(ctx, "pg-fu-"+suffix+"@example.com", "hash", "PG", "")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	exp := now.Add(time.Hour)
	if _, err := st.TopupCredits(ctx, acct.ID, 5_000_000, &exp, "pg", "test"); err != nil {
		t.Fatal(err)
	}
	lots, err := st.ListCreditLots(ctx, acct.ID)
	if err != nil || len(lots) != 1 || lots[0].ExpiresAt == nil {
		t.Fatalf("lots = %+v, %v", lots, err)
	}
	// Reservations.
	resID, err := st.ReserveCredits(ctx, acct.ID, 1_000_000, now, time.Minute)
	if err != nil || resID == 0 {
		t.Fatalf("reserve = %d, %v", resID, err)
	}
	_, reserved, err := st.AvailableCredit(ctx, acct.ID, now)
	if err != nil || reserved != 1_000_000 {
		t.Fatalf("reserved = %d, %v", reserved, err)
	}
	if err := st.ReleaseReservation(ctx, resID); err != nil {
		t.Fatal(err)
	}
	// Expiry write-off.
	n, amount, err := st.ExpireCreditLots(ctx, exp.Add(time.Minute))
	if err != nil || n != 1 || amount != 5_000_000 {
		t.Fatalf("expire lots = %d, %d, %v", n, amount, err)
	}
	// Orders.
	order, err := st.CreateOrder(ctx, Order{AccountID: acct.ID, Kind: "topup", AmountCents: 500, Currency: "PLN"})
	if err != nil {
		t.Fatal(err)
	}
	if paid, err := st.UpdateOrder(ctx, order.ID, "paid", "ref-1", ""); err != nil || paid.Status != "paid" {
		t.Fatalf("update order = %+v, %v", paid, err)
	}
	if _, err := st.UpdateOrder(ctx, order.ID, "canceled", "", ""); !errors.Is(err, ErrInvalidOrderStatus) {
		t.Errorf("re-transition err = %v, want ErrInvalidOrderStatus", err)
	}
	// Invoices.
	inv, err := st.CreateInvoice(ctx, Invoice{
		AccountID: acct.ID, PeriodStart: now.Add(-time.Hour), PeriodEnd: now, TotalMicros: 25,
		Lines: []InvoiceLine{{Description: "Usage: m1", ModelID: "m1", Quantity: 10, Unit: "tokens", AmountMicros: 25}},
	})
	if err != nil || inv.TotalMicros != 25 {
		t.Fatalf("invoice = %+v, %v", inv, err)
	}
	if _, err := st.CreateInvoice(ctx, Invoice{AccountID: acct.ID, PeriodStart: now.Add(-time.Hour), PeriodEnd: now}); !errors.Is(err, ErrInvoiceExists) {
		t.Errorf("duplicate invoice err = %v", err)
	}
	// Alerts dedupe.
	created, err := st.CreateAlertIfAbsent(ctx, acct.ID, "low_balance", "low", "", now)
	if err != nil || !created {
		t.Fatalf("alert = %v, %v", created, err)
	}
	created, err = st.CreateAlertIfAbsent(ctx, acct.ID, "low_balance", "low", "", now)
	if err != nil || created {
		t.Fatalf("duplicate alert = %v, %v", created, err)
	}
	// Usage report with day grouping.
	if err := st.RecordUsage(ctx, UsageEvent{TS: now, AccountID: acct.ID, ModelID: "m1", Provider: "p", PromptTokens: 10, Status: "ok", CostMicros: 25}); err != nil {
		t.Fatal(err)
	}
	rows, err := st.UsageReport(ctx, UsageFilter{AccountID: acct.ID, ByDay: true})
	if err != nil || len(rows) != 1 || rows[0].Day != now.Format("2006-01-02") || rows[0].CostMicros != 25 {
		t.Fatalf("usage report = %+v, %v", rows, err)
	}
}

func TestPostgresPaymentEvents(t *testing.T) {
	ctx := context.Background()
	st := openPostgresTestStore(t)
	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	acct, err := st.CreateAccount(ctx, "pg-pay-"+suffix+"@example.com", "hash", "PG", "")
	if err != nil {
		t.Fatal(err)
	}
	order, err := st.CreateOrder(ctx, Order{
		AccountID: acct.ID, Kind: "topup", Provider: "stub", AmountCents: 1000, Currency: "PLN",
		Metadata: `{"credits_micros":10000000}`,
	})
	if err != nil {
		t.Fatal(err)
	}
	rec := PaymentEventRecord{
		Provider: "stub", EventID: "pg-evt-" + suffix, OrderID: order.ID, Type: "payment.paid",
		ProviderRef: "pay-1", Payload: `{"id":"pg-evt"}`,
	}
	res, err := st.ProcessTopupPaidEvent(ctx, rec, 10_000_000, nil, "")
	if err != nil || res.Status != PaymentStatusProcessed || !res.Applied {
		t.Fatalf("ProcessTopupPaidEvent = %+v, %v", res, err)
	}
	if bal, _ := st.CreditBalance(ctx, acct.ID); bal != 10_000_000 {
		t.Errorf("balance = %d, want 10000000", bal)
	}
	dup, err := st.ProcessTopupPaidEvent(ctx, rec, 10_000_000, nil, "")
	if err != nil || dup.Status != PaymentStatusDuplicate || dup.Applied {
		t.Fatalf("duplicate event = %+v, %v", dup, err)
	}
	if bal, _ := st.CreditBalance(ctx, acct.ID); bal != 10_000_000 {
		t.Errorf("balance after duplicate = %d", bal)
	}
	events, err := st.ListPaymentEvents(ctx, order.ID, 10)
	if err != nil || len(events) != 1 || events[0].Status != PaymentStatusProcessed {
		t.Fatalf("payment events = %+v, %v", events, err)
	}

	plan, err := st.CreatePlan(ctx, Plan{Slug: "pg-pay-" + suffix, Name: "PG Pay", Period: "monthly", Basis: "tokens", TokenQuota: 100})
	if err != nil {
		t.Fatal(err)
	}
	subOrder, err := st.CreateOrder(ctx, Order{AccountID: acct.ID, Kind: "subscription", PlanID: plan.ID, Provider: "stub", AmountCents: 1999, Currency: "PLN"})
	if err != nil {
		t.Fatal(err)
	}
	subRec := PaymentEventRecord{Provider: "stub", EventID: "pg-sub-" + suffix, OrderID: subOrder.ID, Type: "payment.paid"}
	if res, err := st.ProcessSubscriptionPaidEvent(ctx, subRec, true); err != nil || res.Status != PaymentStatusProcessed || !res.Applied {
		t.Fatalf("ProcessSubscriptionPaidEvent = %+v, %v", res, err)
	}
	sub, err := st.GetActiveSubscription(ctx, acct.ID)
	if err != nil || sub == nil || sub.PlanID != plan.ID {
		t.Fatalf("active subscription = %+v, %v", sub, err)
	}
}
