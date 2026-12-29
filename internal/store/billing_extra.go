package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

var (
	ErrInvoiceExists       = errors.New("invoice already exists for this account and period")
	ErrInvoiceNotFound     = errors.New("invoice not found")
	ErrOrderNotFound       = errors.New("order not found")
	ErrInvalidOrderStatus  = errors.New("invalid order status transition")
	ErrReservationNotFound = errors.New("reservation not found")
)

type CreditLot struct {
	ID              int64
	AccountID       int64
	AmountMicros    int64
	RemainingMicros int64
	ExpiresAt       *time.Time
	Note            string
	CreatedAt       time.Time
}

type Order struct {
	ID          int64
	AccountID   int64
	Kind        string
	PlanID      int64
	AmountCents int64
	Currency    string
	Status      string
	Provider    string
	ProviderRef string
	Metadata    string
	CreatedAt   time.Time
	UpdatedAt   time.Time
	CompletedAt *time.Time
}

type InvoiceLine struct {
	Description  string `json:"description"`
	ModelID      string `json:"model_id,omitempty"`
	Quantity     int64  `json:"quantity,omitempty"`
	Unit         string `json:"unit,omitempty"`
	AmountMicros int64  `json:"amount_micros"`
}

type Invoice struct {
	ID          int64
	AccountID   int64
	Number      string
	PeriodStart time.Time
	PeriodEnd   time.Time
	Currency    string
	TotalMicros int64
	Lines       []InvoiceLine
	Status      string
	CreatedAt   time.Time
}

type BillingAlert struct {
	ID        int64
	AccountID int64
	Kind      string
	Message   string
	PeriodKey string
	TS        time.Time
}

type UsageReportRow struct {
	AccountID        int64
	ModelID          string
	Provider         string
	Day              string
	Requests         int64
	Errors           int64
	PromptTokens     int64
	CompletionTokens int64
	ThinkingTokens   int64
	ToolCalls        int64
	CostMicros       int64
}

type UsageFilter struct {
	AccountID int64
	Since     time.Time
	Until     time.Time
	ByDay     bool
}

// TopupCredits appends a topup ledger entry and records a credit lot so the
// purchased amount can be reported and expired.
func (s *Store) TopupCredits(ctx context.Context, accountID, amountMicros int64, expiresAt *time.Time, note, createdBy string) (LedgerEntry, error) {
	if amountMicros <= 0 {
		return LedgerEntry{}, errors.New("topup amount must be greater than 0")
	}
	now := time.Now().UTC()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return LedgerEntry{}, fmt.Errorf("topup credits: %w", err)
	}
	defer tx.Rollback()
	bal, err := s.lockAccountTx(ctx, tx, accountID)
	if err != nil {
		return LedgerEntry{}, err
	}
	balAfter := bal + amountMicros
	var id int64
	err = tx.QueryRowContext(ctx, s.d.rebind(
		`INSERT INTO billing_ledger (account_id, ts, kind, amount_micros, cost_micros, balance_after_micros, model_id, note, created_by)
		 VALUES (?, ?, 'topup', ?, 0, ?, '', ?, ?) RETURNING id`),
		accountID, formatTime(now), amountMicros, balAfter, note, createdBy).Scan(&id)
	if err != nil {
		return LedgerEntry{}, fmt.Errorf("insert ledger entry: %w", err)
	}
	var exp any
	if expiresAt != nil {
		exp = formatTime(expiresAt.UTC())
	}
	if _, err := tx.ExecContext(ctx, s.d.rebind(
		`INSERT INTO credit_lots (account_id, amount_micros, remaining_micros, expires_at, note, created_at)
		 VALUES (?, ?, ?, ?, ?, ?)`),
		accountID, amountMicros, amountMicros, exp, note, formatTime(now)); err != nil {
		return LedgerEntry{}, fmt.Errorf("insert credit lot: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return LedgerEntry{}, fmt.Errorf("topup credits: %w", err)
	}
	return LedgerEntry{
		ID:                 id,
		AccountID:          accountID,
		TS:                 now,
		Kind:               "topup",
		AmountMicros:       amountMicros,
		BalanceAfterMicros: balAfter,
		Note:               note,
		CreatedBy:          createdBy,
	}, nil
}

func (s *Store) ListCreditLots(ctx context.Context, accountID int64) ([]CreditLot, error) {
	query := `SELECT id, account_id, amount_micros, remaining_micros, expires_at, note, created_at FROM credit_lots`
	args := []any{}
	if accountID > 0 {
		query += ` WHERE account_id = ?`
		args = append(args, accountID)
	}
	query += ` ORDER BY id`
	rows, err := s.query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list credit lots: %w", err)
	}
	defer rows.Close()
	var out []CreditLot
	for rows.Next() {
		var (
			l       CreditLot
			expires sql.NullString
			created string
		)
		if err := rows.Scan(&l.ID, &l.AccountID, &l.AmountMicros, &l.RemainingMicros, &expires, &l.Note, &created); err != nil {
			return nil, fmt.Errorf("scan credit lot: %w", err)
		}
		if l.CreatedAt, err = parseTime(created); err != nil {
			return nil, err
		}
		if expires.Valid {
			t, err := parseTime(expires.String)
			if err != nil {
				return nil, err
			}
			l.ExpiresAt = &t
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// ExpireCreditLots writes off every credit lot whose expiry passed and still
// has remaining credits. Each write-off is a negative "expiration" ledger
// entry so the account balance stays the sum of the ledger.
func (s *Store) ExpireCreditLots(ctx context.Context, now time.Time) (lots int, amountMicros int64, err error) {
	rows, err := s.query(ctx,
		`SELECT id, account_id, remaining_micros FROM credit_lots
		 WHERE remaining_micros > 0 AND expires_at IS NOT NULL AND expires_at <= ?
		 ORDER BY account_id, id`, formatTime(now))
	if err != nil {
		return 0, 0, fmt.Errorf("find expiring credit lots: %w", err)
	}
	type dueLot struct {
		id, accountID, remaining int64
	}
	byAccount := map[int64][]dueLot{}
	var accountOrder []int64
	for rows.Next() {
		var l dueLot
		if err := rows.Scan(&l.id, &l.accountID, &l.remaining); err != nil {
			rows.Close()
			return 0, 0, fmt.Errorf("scan expiring credit lot: %w", err)
		}
		if _, ok := byAccount[l.accountID]; !ok {
			accountOrder = append(accountOrder, l.accountID)
		}
		byAccount[l.accountID] = append(byAccount[l.accountID], l)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, 0, err
	}
	rows.Close()

	for _, accountID := range accountOrder {
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return lots, amountMicros, fmt.Errorf("expire credit lots: %w", err)
		}
		bal, err := s.lockAccountTx(ctx, tx, accountID)
		if err != nil {
			tx.Rollback()
			return lots, amountMicros, err
		}
		for _, l := range byAccount[accountID] {
			bal -= l.remaining
			if _, err := tx.ExecContext(ctx, s.d.rebind(
				`INSERT INTO billing_ledger (account_id, ts, kind, amount_micros, cost_micros, balance_after_micros, model_id, note, created_by)
				 VALUES (?, ?, 'expiration', ?, 0, ?, '', ?, 'billing-worker')`),
				accountID, formatTime(now), -l.remaining, bal, fmt.Sprintf("expired credit lot %d", l.id)); err != nil {
				tx.Rollback()
				return lots, amountMicros, fmt.Errorf("insert expiration entry: %w", err)
			}
			if _, err := tx.ExecContext(ctx,
				s.d.rebind(`UPDATE credit_lots SET remaining_micros = 0 WHERE id = ?`), l.id); err != nil {
				tx.Rollback()
				return lots, amountMicros, fmt.Errorf("zero expired credit lot: %w", err)
			}
			lots++
			amountMicros += l.remaining
		}
		if err := tx.Commit(); err != nil {
			return lots, amountMicros, fmt.Errorf("expire credit lots: %w", err)
		}
	}
	return lots, amountMicros, nil
}

// AvailableCredit returns the account balance minus credits currently
// reserved by in-flight requests.
func (s *Store) AvailableCredit(ctx context.Context, accountID int64, now time.Time) (balance, reserved int64, err error) {
	balance, err = s.CreditBalance(ctx, accountID)
	if err != nil {
		return 0, 0, err
	}
	if err := s.queryRow(ctx,
		`SELECT CAST(COALESCE(SUM(amount_micros), 0) AS BIGINT) FROM credit_reservations
		 WHERE account_id = ? AND expires_at > ?`, accountID, formatTime(now)).Scan(&reserved); err != nil {
		return 0, 0, fmt.Errorf("reserved credit: %w", err)
	}
	return balance, reserved, nil
}

// ReserveCredits creates a temporary credit reservation that expires after
// ttl. It returns 0 when amountMicros is not positive.
func (s *Store) ReserveCredits(ctx context.Context, accountID, amountMicros int64, now time.Time, ttl time.Duration) (int64, error) {
	if amountMicros <= 0 {
		return 0, nil
	}
	if ttl <= 0 {
		ttl = time.Minute
	}
	if _, err := s.exec(ctx,
		`DELETE FROM credit_reservations WHERE account_id = ? AND expires_at <= ?`,
		accountID, formatTime(now)); err != nil {
		return 0, fmt.Errorf("purge expired reservations: %w", err)
	}
	var id int64
	if err := s.queryRow(ctx,
		`INSERT INTO credit_reservations (account_id, amount_micros, created_at, expires_at)
		 VALUES (?, ?, ?, ?) RETURNING id`,
		accountID, amountMicros, formatTime(now), formatTime(now.Add(ttl))).Scan(&id); err != nil {
		return 0, fmt.Errorf("insert credit reservation: %w", err)
	}
	return id, nil
}

// ReleaseReservation removes a credit reservation. Missing reservations are
// treated as already released.
func (s *Store) ReleaseReservation(ctx context.Context, id int64) error {
	if id <= 0 {
		return nil
	}
	if _, err := s.exec(ctx, `DELETE FROM credit_reservations WHERE id = ?`, id); err != nil {
		return fmt.Errorf("release credit reservation: %w", err)
	}
	return nil
}

var validOrderStatuses = map[string]bool{
	"pending":  true,
	"paid":     true,
	"failed":   true,
	"canceled": true,
	"expired":  true,
}

func ValidOrderStatus(status string) bool {
	return validOrderStatuses[status]
}

const orderColumns = `id, account_id, kind, COALESCE(plan_id, 0), amount_cents, currency, status,
	provider, provider_ref, metadata, created_at, updated_at, completed_at`

func scanOrder(row rowScanner) (Order, error) {
	var (
		o                Order
		created, updated string
		completed        sql.NullString
	)
	if err := row.Scan(&o.ID, &o.AccountID, &o.Kind, &o.PlanID, &o.AmountCents, &o.Currency,
		&o.Status, &o.Provider, &o.ProviderRef, &o.Metadata, &created, &updated, &completed); err != nil {
		return Order{}, err
	}
	var err error
	if o.CreatedAt, err = parseTime(created); err != nil {
		return Order{}, err
	}
	if o.UpdatedAt, err = parseTime(updated); err != nil {
		return Order{}, err
	}
	if completed.Valid {
		t, err := parseTime(completed.String)
		if err != nil {
			return Order{}, err
		}
		o.CompletedAt = &t
	}
	return o, nil
}

func (s *Store) CreateOrder(ctx context.Context, o Order) (Order, error) {
	if o.Status == "" {
		o.Status = "pending"
	}
	if !validOrderStatuses[o.Status] {
		return Order{}, ErrInvalidOrderStatus
	}
	if strings.TrimSpace(o.Metadata) == "" {
		o.Metadata = "{}"
	}
	now := time.Now().UTC()
	var (
		planID any
		id     int64
	)
	if o.PlanID > 0 {
		planID = o.PlanID
	}
	if err := s.queryRow(ctx,
		`INSERT INTO billing_orders (account_id, kind, plan_id, amount_cents, currency, status, provider, provider_ref, metadata, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) RETURNING id`,
		o.AccountID, o.Kind, planID, o.AmountCents, o.Currency, o.Status, o.Provider, o.ProviderRef,
		o.Metadata, formatTime(now), formatTime(now)).Scan(&id); err != nil {
		return Order{}, fmt.Errorf("insert order: %w", err)
	}
	o.ID = id
	o.CreatedAt = now
	o.UpdatedAt = now
	return o, nil
}

func (s *Store) GetOrder(ctx context.Context, id int64) (*Order, error) {
	o, err := scanOrder(s.queryRow(ctx, `SELECT `+orderColumns+` FROM billing_orders WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrOrderNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get order: %w", err)
	}
	return &o, nil
}

func (s *Store) ListOrders(ctx context.Context, accountID int64, status string) ([]Order, error) {
	query := `SELECT ` + orderColumns + ` FROM billing_orders`
	var where []string
	var args []any
	if accountID > 0 {
		where = append(where, "account_id = ?")
		args = append(args, accountID)
	}
	if status != "" {
		where = append(where, "status = ?")
		args = append(args, status)
	}
	if len(where) > 0 {
		query += " WHERE " + strings.Join(where, " AND ")
	}
	query += ` ORDER BY id`
	rows, err := s.query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list orders: %w", err)
	}
	defer rows.Close()
	var out []Order
	for rows.Next() {
		o, err := scanOrder(rows)
		if err != nil {
			return nil, fmt.Errorf("scan order: %w", err)
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

// UpdateOrder transitions a pending order to a terminal status (paid, failed,
// canceled or expired). Passing an empty status only updates provider fields.
func (s *Store) UpdateOrder(ctx context.Context, id int64, status, providerRef, metadata string) (Order, error) {
	now := time.Now().UTC()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Order{}, fmt.Errorf("update order: %w", err)
	}
	defer tx.Rollback()
	o, err := scanOrder(tx.QueryRowContext(ctx,
		s.d.rebind(`SELECT `+orderColumns+` FROM billing_orders WHERE id = ?`+s.d.lockSuffix), id))
	if errors.Is(err, sql.ErrNoRows) {
		return Order{}, ErrOrderNotFound
	}
	if err != nil {
		return Order{}, fmt.Errorf("update order: %w", err)
	}
	if o.Status != "pending" {
		return Order{}, ErrInvalidOrderStatus
	}
	if status != "" {
		if status == "pending" || !validOrderStatuses[status] {
			return Order{}, ErrInvalidOrderStatus
		}
		o.Status = status
	}
	if providerRef != "" {
		o.ProviderRef = providerRef
	}
	if metadata != "" {
		o.Metadata = metadata
	}
	var completed any
	if o.Status != "pending" {
		completed = formatTime(now)
		o.CompletedAt = &now
	}
	o.UpdatedAt = now
	if _, err := tx.ExecContext(ctx, s.d.rebind(
		`UPDATE billing_orders SET status = ?, provider_ref = ?, metadata = ?, updated_at = ?, completed_at = ? WHERE id = ?`),
		o.Status, o.ProviderRef, o.Metadata, formatTime(now), completed, id); err != nil {
		return Order{}, fmt.Errorf("update order: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return Order{}, fmt.Errorf("update order: %w", err)
	}
	return o, nil
}

const invoiceColumns = `id, account_id, number, period_start, period_end, currency, total_micros, lines, status, created_at`

func scanInvoice(row rowScanner) (Invoice, error) {
	var (
		inv                    Invoice
		periodStart, periodEnd string
		linesRaw               string
		created                string
	)
	if err := row.Scan(&inv.ID, &inv.AccountID, &inv.Number, &periodStart, &periodEnd,
		&inv.Currency, &inv.TotalMicros, &linesRaw, &inv.Status, &created); err != nil {
		return Invoice{}, err
	}
	var err error
	if inv.PeriodStart, err = parseTime(periodStart); err != nil {
		return Invoice{}, err
	}
	if inv.PeriodEnd, err = parseTime(periodEnd); err != nil {
		return Invoice{}, err
	}
	if inv.CreatedAt, err = parseTime(created); err != nil {
		return Invoice{}, err
	}
	if err := json.Unmarshal([]byte(linesRaw), &inv.Lines); err != nil {
		return Invoice{}, fmt.Errorf("decode invoice lines: %w", err)
	}
	if inv.Lines == nil {
		inv.Lines = []InvoiceLine{}
	}
	return inv, nil
}

func (s *Store) CreateInvoice(ctx context.Context, inv Invoice) (Invoice, error) {
	if inv.Status == "" {
		inv.Status = "issued"
	}
	if strings.TrimSpace(inv.Number) == "" {
		inv.Number = fmt.Sprintf("INV-%d-%s-%s", inv.AccountID,
			inv.PeriodStart.UTC().Format("20060102"), inv.PeriodEnd.UTC().Format("20060102"))
	}
	if inv.Lines == nil {
		inv.Lines = []InvoiceLine{}
	}
	linesRaw, err := json.Marshal(inv.Lines)
	if err != nil {
		return Invoice{}, fmt.Errorf("encode invoice lines: %w", err)
	}
	now := time.Now().UTC()
	var id int64
	err = s.queryRow(ctx,
		`INSERT INTO billing_invoices (account_id, number, period_start, period_end, currency, total_micros, lines, status, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?) RETURNING id`,
		inv.AccountID, inv.Number, formatTime(inv.PeriodStart), formatTime(inv.PeriodEnd),
		inv.Currency, inv.TotalMicros, string(linesRaw), inv.Status, formatTime(now)).Scan(&id)
	if err != nil {
		if isUniqueViolation(err) {
			return Invoice{}, ErrInvoiceExists
		}
		return Invoice{}, fmt.Errorf("insert invoice: %w", err)
	}
	inv.ID = id
	inv.CreatedAt = now
	return inv, nil
}

func (s *Store) GetInvoice(ctx context.Context, id int64) (*Invoice, error) {
	inv, err := scanInvoice(s.queryRow(ctx, `SELECT `+invoiceColumns+` FROM billing_invoices WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrInvoiceNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get invoice: %w", err)
	}
	return &inv, nil
}

func (s *Store) ListInvoices(ctx context.Context, accountID int64) ([]Invoice, error) {
	query := `SELECT ` + invoiceColumns + ` FROM billing_invoices`
	args := []any{}
	if accountID > 0 {
		query += ` WHERE account_id = ?`
		args = append(args, accountID)
	}
	query += ` ORDER BY id`
	rows, err := s.query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list invoices: %w", err)
	}
	defer rows.Close()
	var out []Invoice
	for rows.Next() {
		inv, err := scanInvoice(rows)
		if err != nil {
			return nil, fmt.Errorf("scan invoice: %w", err)
		}
		out = append(out, inv)
	}
	return out, rows.Err()
}

// CreateAlertIfAbsent records an alert unless an alert with the same account,
// kind and period key already exists. It reports whether a new alert was made.
func (s *Store) CreateAlertIfAbsent(ctx context.Context, accountID int64, kind, message, periodKey string, now time.Time) (bool, error) {
	_, err := s.exec(ctx,
		`INSERT INTO billing_alerts (account_id, kind, message, period_key, ts) VALUES (?, ?, ?, ?, ?)`,
		accountID, kind, message, periodKey, formatTime(now))
	if err != nil {
		if isUniqueViolation(err) {
			return false, nil
		}
		return false, fmt.Errorf("insert billing alert: %w", err)
	}
	return true, nil
}

// ClearAlert removes an alert matching the account, kind and period key.
func (s *Store) ClearAlert(ctx context.Context, accountID int64, kind, periodKey string) (bool, error) {
	res, err := s.exec(ctx,
		`DELETE FROM billing_alerts WHERE account_id = ? AND kind = ? AND period_key = ?`,
		accountID, kind, periodKey)
	if err != nil {
		return false, fmt.Errorf("clear billing alert: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("clear billing alert: %w", err)
	}
	return n > 0, nil
}

func (s *Store) ListAlerts(ctx context.Context, accountID int64) ([]BillingAlert, error) {
	query := `SELECT id, account_id, kind, message, period_key, ts FROM billing_alerts`
	args := []any{}
	if accountID > 0 {
		query += ` WHERE account_id = ?`
		args = append(args, accountID)
	}
	query += ` ORDER BY id DESC`
	rows, err := s.query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list billing alerts: %w", err)
	}
	defer rows.Close()
	var out []BillingAlert
	for rows.Next() {
		var (
			a  BillingAlert
			ts string
		)
		if err := rows.Scan(&a.ID, &a.AccountID, &a.Kind, &a.Message, &a.PeriodKey, &ts); err != nil {
			return nil, fmt.Errorf("scan billing alert: %w", err)
		}
		if a.TS, err = parseTime(ts); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// PeriodTopupMicros returns the credited top-up total within [start, end).
func (s *Store) PeriodTopupMicros(ctx context.Context, accountID int64, start, end time.Time) (int64, error) {
	var total int64
	err := s.queryRow(ctx,
		`SELECT CAST(COALESCE(SUM(amount_micros), 0) AS BIGINT) FROM billing_ledger
		 WHERE account_id = ? AND kind = 'topup' AND ts >= ? AND ts < ?`,
		accountID, formatTime(start), formatTime(end)).Scan(&total)
	if err != nil {
		return 0, fmt.Errorf("period topups: %w", err)
	}
	return total, nil
}

// UsageReport aggregates usage events with optional account, time range and
// per-day grouping.
func (s *Store) UsageReport(ctx context.Context, f UsageFilter) ([]UsageReportRow, error) {
	cols := []string{
		`CAST(COALESCE(account_id, 0) AS BIGINT)`,
		`model_id`, `provider`,
	}
	if f.ByDay {
		cols = append(cols, `substr(ts, 1, 10) AS day`)
	}
	cols = append(cols,
		`CAST(COUNT(*) AS BIGINT)`,
		`CAST(COALESCE(SUM(CASE WHEN status != 'ok' THEN 1 ELSE 0 END), 0) AS BIGINT)`,
		`CAST(COALESCE(SUM(prompt_tokens), 0) AS BIGINT)`,
		`CAST(COALESCE(SUM(completion_tokens), 0) AS BIGINT)`,
		`CAST(COALESCE(SUM(thinking_tokens), 0) AS BIGINT)`,
		`CAST(COALESCE(SUM(tool_calls), 0) AS BIGINT)`,
		`CAST(COALESCE(SUM(cost_micros), 0) AS BIGINT)`)

	query := `SELECT ` + strings.Join(cols, ", ") + ` FROM usage_events`
	var where []string
	var args []any
	if f.AccountID > 0 {
		where = append(where, "account_id = ?")
		args = append(args, f.AccountID)
	}
	if !f.Since.IsZero() {
		where = append(where, "ts >= ?")
		args = append(args, formatTime(f.Since))
	}
	if !f.Until.IsZero() {
		where = append(where, "ts < ?")
		args = append(args, formatTime(f.Until))
	}
	if len(where) > 0 {
		query += " WHERE " + strings.Join(where, " AND ")
	}
	groupBy := `COALESCE(account_id, 0), model_id, provider`
	orderBy := `model_id, provider, COALESCE(account_id, 0)`
	if f.ByDay {
		groupBy = `substr(ts, 1, 10), ` + groupBy
		orderBy = `day, ` + orderBy
	}
	query += ` GROUP BY ` + groupBy + ` ORDER BY ` + orderBy

	rows, err := s.query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("usage report: %w", err)
	}
	defer rows.Close()
	var out []UsageReportRow
	for rows.Next() {
		var r UsageReportRow
		if f.ByDay {
			if err := rows.Scan(&r.AccountID, &r.ModelID, &r.Provider, &r.Day, &r.Requests, &r.Errors,
				&r.PromptTokens, &r.CompletionTokens, &r.ThinkingTokens, &r.ToolCalls, &r.CostMicros); err != nil {
				return nil, fmt.Errorf("scan usage report: %w", err)
			}
		} else {
			if err := rows.Scan(&r.AccountID, &r.ModelID, &r.Provider, &r.Requests, &r.Errors,
				&r.PromptTokens, &r.CompletionTokens, &r.ThinkingTokens, &r.ToolCalls, &r.CostMicros); err != nil {
				return nil, fmt.Errorf("scan usage report: %w", err)
			}
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
