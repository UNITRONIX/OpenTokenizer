package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

const (
	PaymentStatusProcessed = "processed"
	PaymentStatusIgnored   = "ignored"
	PaymentStatusDuplicate = "duplicate"
)

// PaymentEventRecord is a normalized payment event delivered by a payment
// plugin. (Provider, EventID) is the idempotency key.
type PaymentEventRecord struct {
	Provider    string
	EventID     string
	OrderID     int64
	Type        string
	ProviderRef string
	Payload     string
}

type PaymentResult struct {
	Status    string
	OrderID   int64
	Applied   bool
	Message   string
	Order     *Order
	AccountID int64
}

type PaymentEvent struct {
	ID       int64
	Provider string
	EventID  string
	OrderID  int64
	Type     string
	Status   string
	Message  string
	Payload  string
	TS       time.Time
}

func (s *Store) insertPaymentEventTx(ctx context.Context, tx *sql.Tx, rec PaymentEventRecord, now time.Time) (bool, error) {
	_, err := tx.ExecContext(ctx, s.d.rebind(
		`INSERT INTO payment_events (provider, event_id, order_id, type, status, message, payload, ts)
		 VALUES (?, ?, ?, ?, 'received', '', ?, ?)`),
		rec.Provider, rec.EventID, rec.OrderID, rec.Type, rec.Payload, formatTime(now))
	if err != nil {
		if isUniqueViolation(err) {
			return false, nil
		}
		return false, fmt.Errorf("insert payment event: %w", err)
	}
	return true, nil
}

func (s *Store) finishPaymentEventTx(ctx context.Context, tx *sql.Tx, rec PaymentEventRecord, status, message string, orderID int64) error {
	if _, err := tx.ExecContext(ctx, s.d.rebind(
		`UPDATE payment_events SET status = ?, message = ?, order_id = ? WHERE provider = ? AND event_id = ?`),
		status, message, orderID, rec.Provider, rec.EventID); err != nil {
		return fmt.Errorf("update payment event: %w", err)
	}
	return nil
}

func (s *Store) loadOrderTx(ctx context.Context, tx *sql.Tx, id int64) (*Order, error) {
	o, err := scanOrder(tx.QueryRowContext(ctx,
		s.d.rebind(`SELECT `+orderColumns+` FROM billing_orders WHERE id = ?`+s.d.lockSuffix), id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("load order: %w", err)
	}
	return &o, nil
}

func (s *Store) markOrderPaidTx(ctx context.Context, tx *sql.Tx, o *Order, providerRef string, now time.Time) error {
	if providerRef != "" {
		o.ProviderRef = providerRef
	}
	o.Status = "paid"
	o.UpdatedAt = now
	o.CompletedAt = &now
	_, err := tx.ExecContext(ctx, s.d.rebind(
		`UPDATE billing_orders SET status = 'paid', provider_ref = ?, updated_at = ?, completed_at = ? WHERE id = ?`),
		o.ProviderRef, formatTime(now), formatTime(now), o.ID)
	if err != nil {
		return fmt.Errorf("mark order paid: %w", err)
	}
	return nil
}

// ProcessPaymentStatusEvent marks a pending order as failed, canceled or
// expired from a normalized payment event.
func (s *Store) ProcessPaymentStatusEvent(ctx context.Context, rec PaymentEventRecord, newStatus string) (PaymentResult, error) {
	if newStatus != "failed" && newStatus != "canceled" && newStatus != "expired" {
		return PaymentResult{}, fmt.Errorf("invalid payment status %q", newStatus)
	}
	now := time.Now().UTC()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return PaymentResult{}, fmt.Errorf("process payment event: %w", err)
	}
	defer tx.Rollback()
	inserted, err := s.insertPaymentEventTx(ctx, tx, rec, now)
	if err != nil {
		return PaymentResult{}, err
	}
	if !inserted {
		return PaymentResult{Status: PaymentStatusDuplicate, OrderID: rec.OrderID}, nil
	}
	o, err := s.loadOrderTx(ctx, tx, rec.OrderID)
	if err != nil {
		return PaymentResult{}, err
	}
	if o == nil {
		if err := s.finishPaymentEventTx(ctx, tx, rec, PaymentStatusIgnored, "order not found", rec.OrderID); err != nil {
			return PaymentResult{}, err
		}
		if err := tx.Commit(); err != nil {
			return PaymentResult{}, fmt.Errorf("process payment event: %w", err)
		}
		return PaymentResult{Status: PaymentStatusIgnored, OrderID: rec.OrderID, Message: "order not found"}, nil
	}
	if o.Status != "pending" {
		msg := "order is not pending (status " + o.Status + ")"
		if err := s.finishPaymentEventTx(ctx, tx, rec, PaymentStatusIgnored, msg, o.ID); err != nil {
			return PaymentResult{}, err
		}
		if err := tx.Commit(); err != nil {
			return PaymentResult{}, fmt.Errorf("process payment event: %w", err)
		}
		return PaymentResult{Status: PaymentStatusIgnored, OrderID: o.ID, Message: msg, Order: o}, nil
	}
	if rec.ProviderRef != "" {
		o.ProviderRef = rec.ProviderRef
	}
	o.Status = newStatus
	o.UpdatedAt = now
	o.CompletedAt = &now
	if _, err := tx.ExecContext(ctx, s.d.rebind(
		`UPDATE billing_orders SET status = ?, provider_ref = ?, updated_at = ?, completed_at = ? WHERE id = ?`),
		o.Status, o.ProviderRef, formatTime(now), formatTime(now), o.ID); err != nil {
		return PaymentResult{}, fmt.Errorf("update order status: %w", err)
	}
	if err := s.finishPaymentEventTx(ctx, tx, rec, PaymentStatusProcessed, "", o.ID); err != nil {
		return PaymentResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return PaymentResult{}, fmt.Errorf("process payment event: %w", err)
	}
	return PaymentResult{Status: PaymentStatusProcessed, OrderID: o.ID, Applied: true, Order: o, AccountID: o.AccountID}, nil
}

// ProcessTopupPaidEvent atomically marks a pending top-up order as paid and
// credits the account with a new credit lot. Duplicate events and events for
// non-pending orders are recorded as ignored and change nothing.
func (s *Store) ProcessTopupPaidEvent(ctx context.Context, rec PaymentEventRecord, creditsMicros int64, expiresAt *time.Time, note string) (PaymentResult, error) {
	if creditsMicros <= 0 {
		return PaymentResult{}, errors.New("topup order has no credits amount")
	}
	now := time.Now().UTC()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return PaymentResult{}, fmt.Errorf("process payment event: %w", err)
	}
	defer tx.Rollback()
	inserted, err := s.insertPaymentEventTx(ctx, tx, rec, now)
	if err != nil {
		return PaymentResult{}, err
	}
	if !inserted {
		return PaymentResult{Status: PaymentStatusDuplicate, OrderID: rec.OrderID}, nil
	}
	o, err := s.loadOrderTx(ctx, tx, rec.OrderID)
	if err != nil {
		return PaymentResult{}, err
	}
	ignore := func(msg string, order *Order) (PaymentResult, error) {
		if err := s.finishPaymentEventTx(ctx, tx, rec, PaymentStatusIgnored, msg, rec.OrderID); err != nil {
			return PaymentResult{}, err
		}
		if err := tx.Commit(); err != nil {
			return PaymentResult{}, fmt.Errorf("process payment event: %w", err)
		}
		return PaymentResult{Status: PaymentStatusIgnored, OrderID: rec.OrderID, Message: msg, Order: order}, nil
	}
	if o == nil {
		return ignore("order not found", nil)
	}
	if o.Kind != "topup" {
		return ignore("order kind is "+o.Kind, o)
	}
	if o.Status != "pending" {
		return ignore("order is not pending (status "+o.Status+")", o)
	}
	if err := s.markOrderPaidTx(ctx, tx, o, rec.ProviderRef, now); err != nil {
		return PaymentResult{}, err
	}
	bal, err := s.lockAccountTx(ctx, tx, o.AccountID)
	if err != nil {
		return PaymentResult{}, err
	}
	balAfter := bal + creditsMicros
	if note == "" {
		note = fmt.Sprintf("order #%d", o.ID)
	}
	if _, err := tx.ExecContext(ctx, s.d.rebind(
		`INSERT INTO billing_ledger (account_id, ts, kind, amount_micros, cost_micros, balance_after_micros, model_id, note, created_by)
		 VALUES (?, ?, 'topup', ?, 0, ?, '', ?, ?)`),
		o.AccountID, formatTime(now), creditsMicros, balAfter, note, "payment:"+rec.Provider); err != nil {
		return PaymentResult{}, fmt.Errorf("insert ledger entry: %w", err)
	}
	var exp any
	if expiresAt != nil {
		exp = formatTime(expiresAt.UTC())
	}
	if _, err := tx.ExecContext(ctx, s.d.rebind(
		`INSERT INTO credit_lots (account_id, amount_micros, remaining_micros, expires_at, note, created_at)
		 VALUES (?, ?, ?, ?, ?, ?)`),
		o.AccountID, creditsMicros, creditsMicros, exp, note, formatTime(now)); err != nil {
		return PaymentResult{}, fmt.Errorf("insert credit lot: %w", err)
	}
	if err := s.finishPaymentEventTx(ctx, tx, rec, PaymentStatusProcessed, "", o.ID); err != nil {
		return PaymentResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return PaymentResult{}, fmt.Errorf("process payment event: %w", err)
	}
	return PaymentResult{Status: PaymentStatusProcessed, OrderID: o.ID, Applied: true, Order: o, AccountID: o.AccountID}, nil
}

// ProcessSubscriptionPaidEvent atomically marks a pending subscription order
// as paid and activates or renews the plan subscription. A matching active
// subscription is extended by one period; an active subscription on another
// plan is canceled and replaced.
func (s *Store) ProcessSubscriptionPaidEvent(ctx context.Context, rec PaymentEventRecord, autoRenew bool) (PaymentResult, error) {
	now := time.Now().UTC()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return PaymentResult{}, fmt.Errorf("process payment event: %w", err)
	}
	defer tx.Rollback()
	inserted, err := s.insertPaymentEventTx(ctx, tx, rec, now)
	if err != nil {
		return PaymentResult{}, err
	}
	if !inserted {
		return PaymentResult{Status: PaymentStatusDuplicate, OrderID: rec.OrderID}, nil
	}
	o, err := s.loadOrderTx(ctx, tx, rec.OrderID)
	if err != nil {
		return PaymentResult{}, err
	}
	ignore := func(msg string, order *Order) (PaymentResult, error) {
		if err := s.finishPaymentEventTx(ctx, tx, rec, PaymentStatusIgnored, msg, rec.OrderID); err != nil {
			return PaymentResult{}, err
		}
		if err := tx.Commit(); err != nil {
			return PaymentResult{}, fmt.Errorf("process payment event: %w", err)
		}
		return PaymentResult{Status: PaymentStatusIgnored, OrderID: rec.OrderID, Message: msg, Order: order}, nil
	}
	if o == nil {
		return ignore("order not found", nil)
	}
	if o.Kind != "subscription" || o.PlanID <= 0 {
		return ignore("order is not a subscription order", o)
	}
	if o.Status != "pending" {
		return ignore("order is not pending (status "+o.Status+")", o)
	}
	plan, err := scanPlan(tx.QueryRowContext(ctx, s.d.rebind(
		`SELECT `+planColumns+` FROM plans WHERE id = ?`+s.d.lockSuffix), o.PlanID))
	if errors.Is(err, sql.ErrNoRows) {
		return PaymentResult{}, ErrPlanNotFound
	}
	if err != nil {
		return PaymentResult{}, fmt.Errorf("load plan: %w", err)
	}
	if err := s.markOrderPaidTx(ctx, tx, o, rec.ProviderRef, now); err != nil {
		return PaymentResult{}, err
	}

	var (
		active    *Subscription
		sub       Subscription
		pStart    string
		pEnd      string
		cCreated  string
		cUpdated  string
		cCanceled sql.NullString
	)
	row := tx.QueryRowContext(ctx, s.d.rebind(
		`SELECT `+subscriptionColumns+` FROM subscriptions WHERE account_id = ? AND status = 'active'`+s.d.lockSuffix),
		o.AccountID)
	err = row.Scan(&sub.ID, &sub.AccountID, &sub.PlanID, &sub.Status, &sub.AutoRenew,
		&pStart, &pEnd, &cCreated, &cUpdated, &cCanceled)
	switch {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return PaymentResult{}, fmt.Errorf("load active subscription: %w", err)
	default:
		if sub.CurrentPeriodStart, err = parseTime(pStart); err != nil {
			return PaymentResult{}, err
		}
		if sub.CurrentPeriodEnd, err = parseTime(pEnd); err != nil {
			return PaymentResult{}, err
		}
		active = &sub
	}

	var note string
	switch {
	case active != nil && active.PlanID == plan.ID:
		start := active.CurrentPeriodStart
		end := AddPeriod(plan.Period, active.CurrentPeriodEnd)
		if !end.After(now) {
			start = now
			end = AddPeriod(plan.Period, now)
		}
		if _, err := tx.ExecContext(ctx, s.d.rebind(
			`UPDATE subscriptions SET current_period_start = ?, current_period_end = ?, auto_renew = ?, updated_at = ? WHERE id = ?`),
			formatTime(start), formatTime(end), autoRenew, formatTime(now), active.ID); err != nil {
			return PaymentResult{}, fmt.Errorf("renew subscription: %w", err)
		}
		note = "subscription renewed"
	default:
		if active != nil {
			if _, err := tx.ExecContext(ctx, s.d.rebind(
				`UPDATE subscriptions SET status = 'canceled', canceled_at = ?, updated_at = ? WHERE id = ?`),
				formatTime(now), formatTime(now), active.ID); err != nil {
				return PaymentResult{}, fmt.Errorf("cancel subscription: %w", err)
			}
		}
		end := AddPeriod(plan.Period, now)
		if _, err := tx.ExecContext(ctx, s.d.rebind(
			`INSERT INTO subscriptions (account_id, plan_id, status, auto_renew, current_period_start, current_period_end, created_at, updated_at)
			 VALUES (?, ?, 'active', ?, ?, ?, ?, ?)`),
			o.AccountID, plan.ID, autoRenew, formatTime(now), formatTime(end), formatTime(now), formatTime(now)); err != nil {
			return PaymentResult{}, fmt.Errorf("activate subscription: %w", err)
		}
		note = "subscription activated"
	}
	if err := s.finishPaymentEventTx(ctx, tx, rec, PaymentStatusProcessed, note, o.ID); err != nil {
		return PaymentResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return PaymentResult{}, fmt.Errorf("process payment event: %w", err)
	}
	return PaymentResult{Status: PaymentStatusProcessed, OrderID: o.ID, Applied: true, Message: note, Order: o, AccountID: o.AccountID}, nil
}

// RecordIgnoredPaymentEvent records an event that cannot be applied (for
// example because its order does not exist) for auditing. Duplicate events
// return duplicate status.
func (s *Store) RecordIgnoredPaymentEvent(ctx context.Context, rec PaymentEventRecord, message string) (PaymentResult, error) {
	now := time.Now().UTC()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return PaymentResult{}, fmt.Errorf("record payment event: %w", err)
	}
	defer tx.Rollback()
	inserted, err := s.insertPaymentEventTx(ctx, tx, rec, now)
	if err != nil {
		return PaymentResult{}, err
	}
	if !inserted {
		return PaymentResult{Status: PaymentStatusDuplicate, OrderID: rec.OrderID}, nil
	}
	if err := s.finishPaymentEventTx(ctx, tx, rec, PaymentStatusIgnored, message, rec.OrderID); err != nil {
		return PaymentResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return PaymentResult{}, fmt.Errorf("record payment event: %w", err)
	}
	return PaymentResult{Status: PaymentStatusIgnored, OrderID: rec.OrderID, Message: message}, nil
}

// ListPaymentEvents returns recorded normalized payment events, newest first.
func (s *Store) ListPaymentEvents(ctx context.Context, orderID int64, limit int) ([]PaymentEvent, error) {
	if limit <= 0 {
		limit = 100
	}
	if limit > 500 {
		limit = 500
	}
	query := `SELECT id, provider, event_id, order_id, type, status, message, payload, ts FROM payment_events`
	args := []any{}
	if orderID > 0 {
		query += ` WHERE order_id = ?`
		args = append(args, orderID)
	}
	query += ` ORDER BY id DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list payment events: %w", err)
	}
	defer rows.Close()
	var out []PaymentEvent
	for rows.Next() {
		var (
			ev PaymentEvent
			ts string
		)
		if err := rows.Scan(&ev.ID, &ev.Provider, &ev.EventID, &ev.OrderID, &ev.Type, &ev.Status, &ev.Message, &ev.Payload, &ts); err != nil {
			return nil, fmt.Errorf("scan payment event: %w", err)
		}
		if ev.TS, err = parseTime(ts); err != nil {
			return nil, err
		}
		out = append(out, ev)
	}
	return out, rows.Err()
}
