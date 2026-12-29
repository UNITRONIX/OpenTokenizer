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
