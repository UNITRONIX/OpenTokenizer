package billing

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/UNITRONIX/OpenTokenizer/internal/config"
	"github.com/UNITRONIX/OpenTokenizer/internal/store"
)

const (
	AlertKindLowBalance        = "low_balance"
	AlertKindSubscriptionUsage = "subscription_usage"
)

// MaintenanceReport summarises one billing maintenance pass.
type MaintenanceReport struct {
	SubscriptionsRefreshed int
	SubscriptionsExpired   int
	LotsExpired            int
	ExpiredMicros          int64
	AlertsCreated          int
	AlertsCleared          int
}

// ResolveTopupExpiry returns the default credit lot expiry for a top-up
// performed at now, or nil when credits never expire.
func (e *Engine) ResolveTopupExpiry(now time.Time) *time.Time {
	if e.cfg == nil || e.cfg.Billing.CreditLots.Expiry.Duration <= 0 {
		return nil
	}
	t := now.UTC().Add(e.cfg.Billing.CreditLots.Expiry.Duration)
	return &t
}

// Topup credits an account and records a credit lot whose expiry follows
// billing.credit_lots.expiry (a zero expiry never expires).
func (e *Engine) Topup(ctx context.Context, accountID, amountMicros int64, note, createdBy string) (store.LedgerEntry, error) {
	return e.TopupWithExpiry(ctx, accountID, amountMicros, e.ResolveTopupExpiry(time.Now()), note, createdBy)
}

// TopupWithExpiry credits an account with an explicit lot expiry (nil means
// the credits never expire).
func (e *Engine) TopupWithExpiry(ctx context.Context, accountID, amountMicros int64, expiresAt *time.Time, note, createdBy string) (store.LedgerEntry, error) {
	return e.store.TopupCredits(ctx, accountID, amountMicros, expiresAt, note, createdBy)
}

// RunMaintenance refreshes due subscriptions, expires credit lots and
// evaluates billing alerts as of now. Individual failures are logged and
// joined into the returned error so one bad account does not stop the pass.
func (e *Engine) RunMaintenance(ctx context.Context, now time.Time) (MaintenanceReport, error) {
	var (
		rep  MaintenanceReport
		errs []error
	)
	subs, err := e.store.ListSubscriptions(ctx, 0, "active")
	if err != nil {
		return rep, err
	}
	for _, sub := range subs {
		refreshed, err := e.store.RefreshSubscription(ctx, sub.ID, now)
		if err != nil {
			errs = append(errs, fmt.Errorf("refresh subscription %d: %w", sub.ID, err))
			continue
		}
		if refreshed.Status != "active" {
			rep.SubscriptionsExpired++
			continue
		}
		if !refreshed.CurrentPeriodEnd.Equal(sub.CurrentPeriodEnd) {
			rep.SubscriptionsRefreshed++
		}
	}

	lots, expiredMicros, err := e.store.ExpireCreditLots(ctx, now)
	if err != nil {
		errs = append(errs, err)
	} else {
		rep.LotsExpired = lots
		rep.ExpiredMicros = expiredMicros
	}

	if e.cfg != nil && e.cfg.Billing.Alerts.Enabled {
		created, cleared, alertErrs := e.evaluateAlerts(ctx, now)
		rep.AlertsCreated = created
		rep.AlertsCleared = cleared
		errs = append(errs, alertErrs...)
	}
	return rep, errors.Join(errs...)
}

func (e *Engine) evaluateAlerts(ctx context.Context, now time.Time) (created, cleared int, errs []error) {
	cfgAlerts := e.cfg.Billing.Alerts
	percent := cfgAlerts.SubscriptionUsagePercent
	if percent <= 0 {
		percent = config.DefaultAlertUsagePercent
	}
	var lowBalanceMicros int64
	hasLowBalance := cfgAlerts.LowBalance != nil
	if hasLowBalance {
		lowBalanceMicros = int64(*cfgAlerts.LowBalance)
	}
	accounts, err := e.store.ListAccounts(ctx)
	if err != nil {
		return 0, 0, []error{err}
	}
	unit := e.Unit()
	for _, acct := range accounts {
		if acct.Status != "active" {
			continue
		}
		if hasLowBalance {
			if acct.BalanceMicros <= lowBalanceMicros {
				ok, err := e.store.CreateAlertIfAbsent(ctx, acct.ID, AlertKindLowBalance,
					fmt.Sprintf("balance %s %s is at or below the low-balance threshold of %s %s",
						config.Price(acct.BalanceMicros).String(), unit.Plural,
						config.Price(lowBalanceMicros).String(), unit.Plural),
					"", now)
				if err != nil {
					errs = append(errs, err)
				} else if ok {
					created++
					e.logger.Warn("billing alert", "kind", AlertKindLowBalance, "account_id", acct.ID,
						"balance_micros", acct.BalanceMicros)
				}
			} else {
				removed, err := e.store.ClearAlert(ctx, acct.ID, AlertKindLowBalance, "")
				if err != nil {
					errs = append(errs, err)
				} else if removed {
					cleared++
				}
			}
		}
		sub, err := e.store.GetActiveSubscription(ctx, acct.ID)
		if err != nil || sub == nil {
			if err != nil {
				errs = append(errs, err)
			}
			continue
		}
		plan, err := e.store.GetPlan(ctx, sub.PlanID)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		tokens, cost, err := e.store.PeriodUsage(ctx, acct.ID, sub.CurrentPeriodStart, sub.CurrentPeriodEnd)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		used, limit := planUsage(plan, tokens, cost)
		if limit <= 0 {
			continue
		}
		pct := used * 100 / limit
		if pct < int64(percent) {
			continue
		}
		periodKey := sub.CurrentPeriodStart.UTC().Format(time.RFC3339)
		ok, err := e.store.CreateAlertIfAbsent(ctx, acct.ID, AlertKindSubscriptionUsage,
			fmt.Sprintf("subscription %s is at %d%% of its current period allowance", plan.Slug, pct),
			periodKey, now)
		if err != nil {
			errs = append(errs, err)
		} else if ok {
			created++
			e.logger.Warn("billing alert", "kind", AlertKindSubscriptionUsage, "account_id", acct.ID,
				"plan", plan.Slug, "percent", pct)
		}
	}
	return created, cleared, errs
}

// StartWorker runs RunMaintenance immediately and then on the configured
// interval. The returned stop function is safe to call more than once.
func (e *Engine) StartWorker(ctx context.Context) func() {
	if e == nil || e.cfg == nil || !e.cfg.Billing.Worker.Enabled {
		return func() {}
	}
	interval := e.cfg.Billing.Worker.Interval.Duration
	if interval <= 0 {
		interval = config.DefaultBillingWorkerEvery
	}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		run := func() {
			passCtx, passCancel := context.WithTimeout(ctx, interval)
			defer passCancel()
			rep, err := e.RunMaintenance(passCtx, time.Now().UTC())
			if err != nil {
				e.logger.Error("billing maintenance failed", "err", err)
				return
			}
			if rep.SubscriptionsRefreshed > 0 || rep.SubscriptionsExpired > 0 || rep.LotsExpired > 0 || rep.AlertsCreated > 0 {
				e.logger.Info("billing maintenance",
					"subscriptions_refreshed", rep.SubscriptionsRefreshed,
					"subscriptions_expired", rep.SubscriptionsExpired,
					"lots_expired", rep.LotsExpired,
					"alerts_created", rep.AlertsCreated)
			}
		}
		run()
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				run()
			}
		}
	}()
	var stopped bool
	return func() {
		if stopped {
			return
		}
		stopped = true
		cancel()
		<-done
	}
}
