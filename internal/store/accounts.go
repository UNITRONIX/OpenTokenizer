package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

var (
	ErrEmailExists          = errors.New("account email already exists")
	ErrAccountNotFound      = errors.New("account not found")
	ErrGroupNotFound        = errors.New("account group not found")
	ErrGroupNameExists      = errors.New("account group name already exists")
	ErrPlanNotFound         = errors.New("plan not found")
	ErrPlanSlugExists       = errors.New("plan slug already exists")
	ErrPlanInUse            = errors.New("plan has subscriptions")
	ErrSubscriptionNotFound = errors.New("subscription not found")
	ErrSubscriptionExists   = errors.New("account already has an active subscription")
)

type Account struct {
	ID            int64
	Email         string
	PasswordHash  string
	DisplayName   string
	Status        string
	GroupID       int64
	BillingSpec   string
	BalanceMicros int64
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

type AccountGroup struct {
	ID           int64
	Name         string
	Description  string
	Spec         string
	AccountCount int64
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

type Session struct {
	ID        int64
	AccountID int64
	TokenHash string
	CreatedAt time.Time
	ExpiresAt time.Time
	RevokedAt *time.Time
}

type LedgerEntry struct {
	ID                 int64
	AccountID          int64
	TS                 time.Time
	Kind               string
	AmountMicros       int64
	CostMicros         int64
	BalanceAfterMicros int64
	UsageEventID       int64
	ModelID            string
	PromptTokens       int
	CompletionTokens   int
	ThinkingTokens     int
	Note               string
	CreatedBy          string
}

type UsageCharge struct {
	AccountID        int64
	Kind             string
	CostMicros       int64
	Deduct           bool
	ModelID          string
	PromptTokens     int
	CompletionTokens int
	ThinkingTokens   int
	Note             string
}

type Plan struct {
	ID                    int64
	Slug                  string
	Name                  string
	Description           string
	Status                string
	Period                string
	Basis                 string
	TokenQuota            int64
	CreditAllowanceMicros int64
	Overage               string
	PriceCents            int64
	Currency              string
	CreatedAt             time.Time
	UpdatedAt             time.Time
}

type PlanUpdate struct {
	Slug                  *string
	Name                  *string
	Description           *string
	Status                *string
	Period                *string
	Basis                 *string
	Overage               *string
	Currency              *string
	TokenQuota            *int64
	CreditAllowanceMicros *int64
	PriceCents            *int64
}

type Subscription struct {
	ID                 int64
	AccountID          int64
	PlanID             int64
	Status             string
	AutoRenew          bool
	CurrentPeriodStart time.Time
	CurrentPeriodEnd   time.Time
	CreatedAt          time.Time
	UpdatedAt          time.Time
	CanceledAt         *time.Time
}

func normalizeEmail(email string) string {
	return strings.ToLower(strings.TrimSpace(email))
}

const accountColumns = `a.id, a.email, a.password_hash, a.display_name, a.status,
	COALESCE(a.group_id, 0), a.billing_spec,
	CAST(COALESCE((SELECT SUM(l.amount_micros) FROM billing_ledger l WHERE l.account_id = a.id), 0) AS BIGINT),
	a.created_at, a.updated_at`

type rowScanner interface {
	Scan(dest ...any) error
}

func scanAccount(row rowScanner) (Account, error) {
	var (
		a              Account
		createdUpdated [2]string
	)
	if err := row.Scan(&a.ID, &a.Email, &a.PasswordHash, &a.DisplayName, &a.Status,
		&a.GroupID, &a.BillingSpec, &a.BalanceMicros, &createdUpdated[0], &createdUpdated[1]); err != nil {
		return Account{}, err
	}
	var err error
	if a.CreatedAt, err = parseTime(createdUpdated[0]); err != nil {
		return Account{}, err
	}
	if a.UpdatedAt, err = parseTime(createdUpdated[1]); err != nil {
		return Account{}, err
	}
	return a, nil
}

// CreateAccount creates an active account. The e-mail address is normalized
// (trimmed, lowercased); duplicates return ErrEmailExists.
func (s *Store) CreateAccount(ctx context.Context, email, passwordHash, displayName, billingSpec string) (Account, error) {
	email = normalizeEmail(email)
	if billingSpec == "" {
		billingSpec = "{}"
	}
	now := time.Now().UTC()
	var id int64
	err := s.queryRow(ctx,
		`INSERT INTO accounts (email, password_hash, display_name, status, billing_spec, created_at, updated_at)
		 VALUES (?, ?, ?, 'active', ?, ?, ?) RETURNING id`,
		email, passwordHash, displayName, billingSpec, formatTime(now), formatTime(now)).Scan(&id)
	if err != nil {
		if isUniqueViolation(err) {
			return Account{}, ErrEmailExists
		}
		return Account{}, fmt.Errorf("insert account: %w", err)
	}
	return Account{
		ID:           id,
		Email:        email,
		PasswordHash: passwordHash,
		DisplayName:  displayName,
		Status:       "active",
		BillingSpec:  billingSpec,
		CreatedAt:    now,
		UpdatedAt:    now,
	}, nil
}

func (s *Store) GetAccount(ctx context.Context, id int64) (*Account, error) {
	a, err := scanAccount(s.queryRow(ctx, `SELECT `+accountColumns+` FROM accounts a WHERE a.id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrAccountNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get account: %w", err)
	}
	return &a, nil
}

// GetAccountByEmail returns the account with the given e-mail address or nil
// when no such account exists.
func (s *Store) GetAccountByEmail(ctx context.Context, email string) (*Account, error) {
	a, err := scanAccount(s.queryRow(ctx, `SELECT `+accountColumns+` FROM accounts a WHERE a.email = ?`, normalizeEmail(email)))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get account by email: %w", err)
	}
	return &a, nil
}

func (s *Store) ListAccounts(ctx context.Context) ([]Account, error) {
	rows, err := s.query(ctx, `SELECT `+accountColumns+` FROM accounts a ORDER BY a.id`)
	if err != nil {
		return nil, fmt.Errorf("list accounts: %w", err)
	}
	defer rows.Close()
	var out []Account
	for rows.Next() {
		a, err := scanAccount(rows)
		if err != nil {
			return nil, fmt.Errorf("scan account: %w", err)
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// UpdateAccount updates the provided fields of an account. It reports false
// when the account does not exist.
func (s *Store) UpdateAccount(ctx context.Context, id int64, displayName, status, passwordHash, billingSpec *string) (bool, error) {
	sets := []string{"updated_at = ?"}
	args := []any{formatTime(time.Now())}
	if displayName != nil {
		sets = append(sets, "display_name = ?")
		args = append(args, *displayName)
	}
	if status != nil {
		sets = append(sets, "status = ?")
		args = append(args, *status)
	}
	if passwordHash != nil {
		sets = append(sets, "password_hash = ?")
		args = append(args, *passwordHash)
	}
	if billingSpec != nil {
		sets = append(sets, "billing_spec = ?")
		args = append(args, *billingSpec)
	}
	args = append(args, id)
	res, err := s.exec(ctx, `UPDATE accounts SET `+strings.Join(sets, ", ")+` WHERE id = ?`, args...)
	if err != nil {
		return false, fmt.Errorf("update account: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("update account: %w", err)
	}
	return n > 0, nil
}

// SetAccountGroup assigns the account to a group; 0 detaches it.
func (s *Store) SetAccountGroup(ctx context.Context, id, groupID int64) (bool, error) {
	var g any
	if groupID > 0 {
		g = groupID
	}
	res, err := s.exec(ctx,
		`UPDATE accounts SET group_id = ?, updated_at = ? WHERE id = ?`,
		g, formatTime(time.Now()), id)
	if err != nil {
		return false, fmt.Errorf("set account group: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("set account group: %w", err)
	}
	return n > 0, nil
}

func (s *Store) CreateAccountGroup(ctx context.Context, name, description, spec string) (AccountGroup, error) {
	if spec == "" {
		spec = "{}"
	}
	now := time.Now().UTC()
	var id int64
	err := s.queryRow(ctx,
		`INSERT INTO account_groups (name, description, spec, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?) RETURNING id`,
		name, description, spec, formatTime(now), formatTime(now)).Scan(&id)
	if err != nil {
		if isUniqueViolation(err) {
			return AccountGroup{}, ErrGroupNameExists
		}
		return AccountGroup{}, fmt.Errorf("insert account group: %w", err)
	}
	return AccountGroup{ID: id, Name: name, Description: description, Spec: spec, CreatedAt: now, UpdatedAt: now}, nil
}

const groupColumns = `g.id, g.name, g.description, g.spec,
	CAST((SELECT COUNT(*) FROM accounts a WHERE a.group_id = g.id) AS BIGINT),
	g.created_at, g.updated_at`

func scanGroup(row rowScanner) (AccountGroup, error) {
	var (
		g              AccountGroup
		createdUpdated [2]string
	)
	if err := row.Scan(&g.ID, &g.Name, &g.Description, &g.Spec, &g.AccountCount, &createdUpdated[0], &createdUpdated[1]); err != nil {
		return AccountGroup{}, err
	}
	var err error
	if g.CreatedAt, err = parseTime(createdUpdated[0]); err != nil {
		return AccountGroup{}, err
	}
	if g.UpdatedAt, err = parseTime(createdUpdated[1]); err != nil {
		return AccountGroup{}, err
	}
	return g, nil
}

func (s *Store) GetAccountGroup(ctx context.Context, id int64) (*AccountGroup, error) {
	g, err := scanGroup(s.queryRow(ctx, `SELECT `+groupColumns+` FROM account_groups g WHERE g.id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrGroupNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get account group: %w", err)
	}
	return &g, nil
}

func (s *Store) GetAccountGroupByName(ctx context.Context, name string) (*AccountGroup, error) {
	g, err := scanGroup(s.queryRow(ctx, `SELECT `+groupColumns+` FROM account_groups g WHERE g.name = ?`, name))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrGroupNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get account group by name: %w", err)
	}
	return &g, nil
}

func (s *Store) ListAccountGroups(ctx context.Context) ([]AccountGroup, error) {
	rows, err := s.query(ctx, `SELECT `+groupColumns+` FROM account_groups g ORDER BY g.id`)
	if err != nil {
		return nil, fmt.Errorf("list account groups: %w", err)
	}
	defer rows.Close()
	var out []AccountGroup
	for rows.Next() {
		g, err := scanGroup(rows)
		if err != nil {
			return nil, fmt.Errorf("scan account group: %w", err)
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

func (s *Store) UpdateAccountGroup(ctx context.Context, id int64, name, description, spec *string) (bool, error) {
	sets := []string{"updated_at = ?"}
	args := []any{formatTime(time.Now())}
	if name != nil {
		sets = append(sets, "name = ?")
		args = append(args, *name)
	}
	if description != nil {
		sets = append(sets, "description = ?")
		args = append(args, *description)
	}
	if spec != nil {
		sets = append(sets, "spec = ?")
		args = append(args, *spec)
	}
	args = append(args, id)
	res, err := s.exec(ctx, `UPDATE account_groups SET `+strings.Join(sets, ", ")+` WHERE id = ?`, args...)
	if err != nil {
		if isUniqueViolation(err) {
			return false, ErrGroupNameExists
		}
		return false, fmt.Errorf("update account group: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("update account group: %w", err)
	}
	return n > 0, nil
}

// DeleteAccountGroup removes a group and detaches its members.
func (s *Store) DeleteAccountGroup(ctx context.Context, id int64) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("delete account group: %w", err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, s.d.rebind(`UPDATE accounts SET group_id = NULL WHERE group_id = ?`), id); err != nil {
		return false, fmt.Errorf("detach group members: %w", err)
	}
	res, err := tx.ExecContext(ctx, s.d.rebind(`DELETE FROM account_groups WHERE id = ?`), id)
	if err != nil {
		return false, fmt.Errorf("delete account group: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("delete account group: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("delete account group: %w", err)
	}
	return n > 0, nil
}

const sessionColumns = `id, account_id, token_hash, created_at, expires_at, revoked_at`

func scanSession(row rowScanner) (Session, error) {
	var (
		s       Session
		created string
		expires string
		revoked sql.NullString
	)
	if err := row.Scan(&s.ID, &s.AccountID, &s.TokenHash, &created, &expires, &revoked); err != nil {
		return Session{}, err
	}
	var err error
	if s.CreatedAt, err = parseTime(created); err != nil {
		return Session{}, err
	}
	if s.ExpiresAt, err = parseTime(expires); err != nil {
		return Session{}, err
	}
	if revoked.Valid {
		t, err := parseTime(revoked.String)
		if err != nil {
			return Session{}, err
		}
		s.RevokedAt = &t
	}
	return s, nil
}

func (s *Store) CreateSession(ctx context.Context, accountID int64, tokenHash string, expiresAt time.Time) (Session, error) {
	now := time.Now().UTC()
	var id int64
	err := s.queryRow(ctx,
		`INSERT INTO sessions (account_id, token_hash, created_at, expires_at) VALUES (?, ?, ?, ?) RETURNING id`,
		accountID, tokenHash, formatTime(now), formatTime(expiresAt)).Scan(&id)
	if err != nil {
		return Session{}, fmt.Errorf("insert session: %w", err)
	}
	return Session{ID: id, AccountID: accountID, TokenHash: tokenHash, CreatedAt: now, ExpiresAt: expiresAt.UTC()}, nil
}

// LookupSession returns the active (not revoked and not expired) session for
// the token hash, or nil when none exists.
func (s *Store) LookupSession(ctx context.Context, tokenHash string) (*Session, error) {
	sess, err := scanSession(s.queryRow(ctx,
		`SELECT `+sessionColumns+` FROM sessions
		 WHERE token_hash = ? AND revoked_at IS NULL AND expires_at > ?`,
		tokenHash, formatTime(time.Now().UTC())))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("lookup session: %w", err)
	}
	return &sess, nil
}

func (s *Store) RevokeSession(ctx context.Context, tokenHash string) (bool, error) {
	res, err := s.exec(ctx,
		`UPDATE sessions SET revoked_at = ? WHERE token_hash = ? AND revoked_at IS NULL`,
		formatTime(time.Now()), tokenHash)
	if err != nil {
		return false, fmt.Errorf("revoke session: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("revoke session: %w", err)
	}
	return n > 0, nil
}

func (s *Store) RevokeAccountSessions(ctx context.Context, accountID int64) (int64, error) {
	res, err := s.exec(ctx,
		`UPDATE sessions SET revoked_at = ? WHERE account_id = ? AND revoked_at IS NULL`,
		formatTime(time.Now()), accountID)
	if err != nil {
		return 0, fmt.Errorf("revoke account sessions: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("revoke account sessions: %w", err)
	}
	return n, nil
}

func (s *Store) CreditBalance(ctx context.Context, accountID int64) (int64, error) {
	var bal int64
	err := s.queryRow(ctx,
		`SELECT CAST(COALESCE(SUM(amount_micros), 0) AS BIGINT) FROM billing_ledger WHERE account_id = ?`,
		accountID).Scan(&bal)
	if err != nil {
		return 0, fmt.Errorf("credit balance: %w", err)
	}
	return bal, nil
}

// lockAccountTx locks the account row (PostgreSQL) and returns its current
// balance. All balance-changing transactions call this first.
func (s *Store) lockAccountTx(ctx context.Context, tx *sql.Tx, accountID int64) (int64, error) {
	var one int
	err := tx.QueryRowContext(ctx, s.d.rebind(`SELECT 1 FROM accounts WHERE id = ?`+s.d.lockSuffix), accountID).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrAccountNotFound
	}
	if err != nil {
		return 0, err
	}
	var bal int64
	if err := tx.QueryRowContext(ctx, s.d.rebind(
		`SELECT CAST(COALESCE(SUM(amount_micros), 0) AS BIGINT) FROM billing_ledger WHERE account_id = ?`),
		accountID).Scan(&bal); err != nil {
		return 0, err
	}
	return bal, nil
}

// AdjustCredits appends a ledger entry (topup, adjustment, refund) and returns
// it with the resulting balance.
func (s *Store) AdjustCredits(ctx context.Context, accountID, amountMicros int64, kind, note, createdBy string) (LedgerEntry, error) {
	now := time.Now().UTC()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return LedgerEntry{}, fmt.Errorf("adjust credits: %w", err)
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
		 VALUES (?, ?, ?, ?, 0, ?, '', ?, ?) RETURNING id`),
		accountID, formatTime(now), kind, amountMicros, balAfter, note, createdBy).Scan(&id)
	if err != nil {
		return LedgerEntry{}, fmt.Errorf("insert ledger entry: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return LedgerEntry{}, fmt.Errorf("adjust credits: %w", err)
	}
	return LedgerEntry{
		ID:                 id,
		AccountID:          accountID,
		TS:                 now,
		Kind:               kind,
		AmountMicros:       amountMicros,
		BalanceAfterMicros: balAfter,
		Note:               note,
		CreatedBy:          createdBy,
	}, nil
}

func (s *Store) ListLedger(ctx context.Context, accountID int64, limit int, beforeID int64) ([]LedgerEntry, error) {
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	query := `SELECT id, account_id, ts, kind, amount_micros, cost_micros, balance_after_micros,
		COALESCE(usage_event_id, 0), model_id, prompt_tokens, completion_tokens, thinking_tokens, note, created_by
		FROM billing_ledger WHERE account_id = ?`
	args := []any{accountID}
	if beforeID > 0 {
		query += ` AND id < ?`
		args = append(args, beforeID)
	}
	query += ` ORDER BY id DESC LIMIT ?`
	args = append(args, limit)

	rows, err := s.query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list ledger: %w", err)
	}
	defer rows.Close()
	var out []LedgerEntry
	for rows.Next() {
		var (
			e     LedgerEntry
			ts    string
			usage int64
		)
		if err := rows.Scan(&e.ID, &e.AccountID, &ts, &e.Kind, &e.AmountMicros, &e.CostMicros,
			&e.BalanceAfterMicros, &usage, &e.ModelID, &e.PromptTokens, &e.CompletionTokens,
			&e.ThinkingTokens, &e.Note, &e.CreatedBy); err != nil {
			return nil, fmt.Errorf("scan ledger entry: %w", err)
		}
		if e.TS, err = parseTime(ts); err != nil {
			return nil, err
		}
		e.UsageEventID = usage
		out = append(out, e)
	}
	return out, rows.Err()
}

// RecordUsageAndCharge inserts the usage event and, when charge is non-nil,
// the corresponding ledger entry in the same transaction.
func (s *Store) RecordUsageAndCharge(ctx context.Context, ev UsageEvent, charge *UsageCharge) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("record usage: %w", err)
	}
	defer tx.Rollback()

	usageID, err := s.insertUsage(ctx, tx, ev)
	if err != nil {
		return fmt.Errorf("record usage: %w", err)
	}
	if charge != nil {
		accountID := charge.AccountID
		if accountID == 0 {
			accountID = ev.AccountID
		}
		if accountID == 0 {
			return errors.New("record usage: charge requires an account")
		}
		bal, err := s.lockAccountTx(ctx, tx, accountID)
		if err != nil {
			return fmt.Errorf("record usage: %w", err)
		}
		amount := int64(0)
		if charge.Deduct {
			amount = -charge.CostMicros
		}
		balAfter := bal + amount
		ts := ev.TS
		if ts.IsZero() {
			ts = time.Now()
		}
		modelID := charge.ModelID
		if modelID == "" {
			modelID = ev.ModelID
		}
		if _, err := tx.ExecContext(ctx, s.d.rebind(
			`INSERT INTO billing_ledger
			 (account_id, ts, kind, amount_micros, cost_micros, balance_after_micros, usage_event_id, model_id, prompt_tokens, completion_tokens, thinking_tokens, note, created_by)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`),
			accountID, formatTime(ts), charge.Kind, amount, charge.CostMicros, balAfter,
			usageID, modelID, charge.PromptTokens, charge.CompletionTokens, charge.ThinkingTokens,
			charge.Note, "usage"); err != nil {
			return fmt.Errorf("insert ledger entry: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("record usage: %w", err)
	}
	return nil
}

const planColumns = `id, slug, name, description, status, period, basis, token_quota,
	credit_allowance_micros, overage, price_cents, currency, created_at, updated_at`

func scanPlan(row rowScanner) (Plan, error) {
	var (
		p              Plan
		createdUpdated [2]string
	)
	if err := row.Scan(&p.ID, &p.Slug, &p.Name, &p.Description, &p.Status, &p.Period, &p.Basis,
		&p.TokenQuota, &p.CreditAllowanceMicros, &p.Overage, &p.PriceCents, &p.Currency,
		&createdUpdated[0], &createdUpdated[1]); err != nil {
		return Plan{}, err
	}
	var err error
	if p.CreatedAt, err = parseTime(createdUpdated[0]); err != nil {
		return Plan{}, err
	}
	if p.UpdatedAt, err = parseTime(createdUpdated[1]); err != nil {
		return Plan{}, err
	}
	return p, nil
}

func (s *Store) CreatePlan(ctx context.Context, p Plan) (Plan, error) {
	now := time.Now().UTC()
	if p.Status == "" {
		p.Status = "active"
	}
	if p.Overage == "" {
		p.Overage = "block"
	}
	var id int64
	err := s.queryRow(ctx,
		`INSERT INTO plans (slug, name, description, status, period, basis, token_quota, credit_allowance_micros, overage, price_cents, currency, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) RETURNING id`,
		p.Slug, p.Name, p.Description, p.Status, p.Period, p.Basis, p.TokenQuota,
		p.CreditAllowanceMicros, p.Overage, p.PriceCents, p.Currency,
		formatTime(now), formatTime(now)).Scan(&id)
	if err != nil {
		if isUniqueViolation(err) {
			return Plan{}, ErrPlanSlugExists
		}
		return Plan{}, fmt.Errorf("insert plan: %w", err)
	}
	p.ID = id
	p.CreatedAt = now
	p.UpdatedAt = now
	return p, nil
}

func (s *Store) GetPlan(ctx context.Context, id int64) (*Plan, error) {
	p, err := scanPlan(s.queryRow(ctx, `SELECT `+planColumns+` FROM plans WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrPlanNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get plan: %w", err)
	}
	return &p, nil
}

func (s *Store) GetPlanBySlug(ctx context.Context, slug string) (*Plan, error) {
	p, err := scanPlan(s.queryRow(ctx, `SELECT `+planColumns+` FROM plans WHERE slug = ?`, slug))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrPlanNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get plan by slug: %w", err)
	}
	return &p, nil
}

func (s *Store) ListPlans(ctx context.Context, includeArchived bool) ([]Plan, error) {
	query := `SELECT ` + planColumns + ` FROM plans`
	if !includeArchived {
		query += ` WHERE status != 'archived'`
	}
	query += ` ORDER BY id`
	rows, err := s.query(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("list plans: %w", err)
	}
	defer rows.Close()
	var out []Plan
	for rows.Next() {
		p, err := scanPlan(rows)
		if err != nil {
			return nil, fmt.Errorf("scan plan: %w", err)
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *Store) UpdatePlan(ctx context.Context, id int64, u PlanUpdate) (bool, error) {
	sets := []string{"updated_at = ?"}
	args := []any{formatTime(time.Now())}
	addStr := func(col string, v *string) {
		if v != nil {
			sets = append(sets, col+" = ?")
			args = append(args, *v)
		}
	}
	addInt := func(col string, v *int64) {
		if v != nil {
			sets = append(sets, col+" = ?")
			args = append(args, *v)
		}
	}
	addStr("slug", u.Slug)
	addStr("name", u.Name)
	addStr("description", u.Description)
	addStr("status", u.Status)
	addStr("period", u.Period)
	addStr("basis", u.Basis)
	addStr("overage", u.Overage)
	addStr("currency", u.Currency)
	addInt("token_quota", u.TokenQuota)
	addInt("credit_allowance_micros", u.CreditAllowanceMicros)
	addInt("price_cents", u.PriceCents)
	args = append(args, id)
	res, err := s.exec(ctx, `UPDATE plans SET `+strings.Join(sets, ", ")+` WHERE id = ?`, args...)
	if err != nil {
		if isUniqueViolation(err) {
			return false, ErrPlanSlugExists
		}
		return false, fmt.Errorf("update plan: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("update plan: %w", err)
	}
	return n > 0, nil
}

func (s *Store) DeletePlan(ctx context.Context, id int64) (bool, error) {
	var subs int64
	if err := s.queryRow(ctx, `SELECT COUNT(*) FROM subscriptions WHERE plan_id = ?`, id).Scan(&subs); err != nil {
		return false, fmt.Errorf("delete plan: %w", err)
	}
	if subs > 0 {
		return false, ErrPlanInUse
	}
	res, err := s.exec(ctx, `DELETE FROM plans WHERE id = ?`, id)
	if err != nil {
		return false, fmt.Errorf("delete plan: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("delete plan: %w", err)
	}
	return n > 0, nil
}

const subscriptionColumns = `id, account_id, plan_id, status, auto_renew,
	current_period_start, current_period_end, created_at, updated_at, canceled_at`

func scanSubscription(row rowScanner) (Subscription, error) {
	var (
		sub                    Subscription
		periodStart, periodEnd string
		created, updated       string
		canceled               sql.NullString
	)
	if err := row.Scan(&sub.ID, &sub.AccountID, &sub.PlanID, &sub.Status, &sub.AutoRenew,
		&periodStart, &periodEnd, &created, &updated, &canceled); err != nil {
		return Subscription{}, err
	}
	var err error
	if sub.CurrentPeriodStart, err = parseTime(periodStart); err != nil {
		return Subscription{}, err
	}
	if sub.CurrentPeriodEnd, err = parseTime(periodEnd); err != nil {
		return Subscription{}, err
	}
	if sub.CreatedAt, err = parseTime(created); err != nil {
		return Subscription{}, err
	}
	if sub.UpdatedAt, err = parseTime(updated); err != nil {
		return Subscription{}, err
	}
	if canceled.Valid {
		t, err := parseTime(canceled.String)
		if err != nil {
			return Subscription{}, err
		}
		sub.CanceledAt = &t
	}
	return sub, nil
}

func (s *Store) CreateSubscription(ctx context.Context, accountID, planID int64, autoRenew bool, periodStart, periodEnd time.Time) (Subscription, error) {
	now := time.Now().UTC()
	var id int64
	err := s.queryRow(ctx,
		`INSERT INTO subscriptions (account_id, plan_id, status, auto_renew, current_period_start, current_period_end, created_at, updated_at)
		 VALUES (?, ?, 'active', ?, ?, ?, ?, ?) RETURNING id`,
		accountID, planID, autoRenew, formatTime(periodStart), formatTime(periodEnd), formatTime(now), formatTime(now)).Scan(&id)
	if err != nil {
		if isUniqueViolation(err) {
			return Subscription{}, ErrSubscriptionExists
		}
		return Subscription{}, fmt.Errorf("insert subscription: %w", err)
	}
	return Subscription{
		ID:                 id,
		AccountID:          accountID,
		PlanID:             planID,
		Status:             "active",
		AutoRenew:          autoRenew,
		CurrentPeriodStart: periodStart.UTC(),
		CurrentPeriodEnd:   periodEnd.UTC(),
		CreatedAt:          now,
		UpdatedAt:          now,
	}, nil
}

func (s *Store) GetSubscription(ctx context.Context, id int64) (*Subscription, error) {
	sub, err := scanSubscription(s.queryRow(ctx, `SELECT `+subscriptionColumns+` FROM subscriptions WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrSubscriptionNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get subscription: %w", err)
	}
	return &sub, nil
}

// GetActiveSubscription returns the account's active subscription or nil.
func (s *Store) GetActiveSubscription(ctx context.Context, accountID int64) (*Subscription, error) {
	sub, err := scanSubscription(s.queryRow(ctx,
		`SELECT `+subscriptionColumns+` FROM subscriptions WHERE account_id = ? AND status = 'active'`, accountID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get active subscription: %w", err)
	}
	return &sub, nil
}

func (s *Store) ListSubscriptions(ctx context.Context, accountID int64, status string) ([]Subscription, error) {
	query := `SELECT ` + subscriptionColumns + ` FROM subscriptions`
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
		return nil, fmt.Errorf("list subscriptions: %w", err)
	}
	defer rows.Close()
	var out []Subscription
	for rows.Next() {
		sub, err := scanSubscription(rows)
		if err != nil {
			return nil, fmt.Errorf("scan subscription: %w", err)
		}
		out = append(out, sub)
	}
	return out, rows.Err()
}

func (s *Store) UpdateSubscription(ctx context.Context, id int64, planID *int64, autoRenew *bool, status *string) (bool, error) {
	sets := []string{"updated_at = ?"}
	args := []any{formatTime(time.Now())}
	if planID != nil {
		sets = append(sets, "plan_id = ?")
		args = append(args, *planID)
	}
	if autoRenew != nil {
		sets = append(sets, "auto_renew = ?")
		args = append(args, *autoRenew)
	}
	if status != nil {
		sets = append(sets, "status = ?")
		args = append(args, *status)
	}
	args = append(args, id)
	res, err := s.exec(ctx, `UPDATE subscriptions SET `+strings.Join(sets, ", ")+` WHERE id = ?`, args...)
	if err != nil {
		if isUniqueViolation(err) {
			return false, ErrSubscriptionExists
		}
		return false, fmt.Errorf("update subscription: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("update subscription: %w", err)
	}
	return n > 0, nil
}

// CancelSubscription ends an active subscription immediately.
func (s *Store) CancelSubscription(ctx context.Context, id int64) (bool, error) {
	now := formatTime(time.Now())
	res, err := s.exec(ctx,
		`UPDATE subscriptions SET status = 'canceled', canceled_at = ?, updated_at = ? WHERE id = ? AND status = 'active'`,
		now, now, id)
	if err != nil {
		return false, fmt.Errorf("cancel subscription: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("cancel subscription: %w", err)
	}
	return n > 0, nil
}

// AddPeriod returns the next period boundary for a plan's period ("monthly" or
// "yearly"), keeping the day of month clamped to the target month's length.
func AddPeriod(period string, start time.Time) time.Time {
	months := 1
	if period == "yearly" {
		months = 12
	}
	return addMonths(start, months)
}

func addMonths(t time.Time, months int) time.Time {
	t = t.UTC()
	year, month, day := t.Date()
	target := time.Date(year, month, 1, t.Hour(), t.Minute(), t.Second(), t.Nanosecond(), time.UTC).AddDate(0, months, 0)
	daysInTarget := time.Date(target.Year(), target.Month(), 1, 0, 0, 0, 0, time.UTC).AddDate(0, 1, -1).Day()
	if day > daysInTarget {
		day = daysInTarget
	}
	return time.Date(target.Year(), target.Month(), day, target.Hour(), target.Minute(), target.Second(), target.Nanosecond(), time.UTC)
}

// RefreshSubscription applies lazy renewal or expiry to a subscription whose
// period has ended before now. Auto-renewing subscriptions advance their
// period; others become "expired".
func (s *Store) RefreshSubscription(ctx context.Context, id int64, now time.Time) (*Subscription, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("refresh subscription: %w", err)
	}
	defer tx.Rollback()

	var (
		sub                    Subscription
		periodStart, periodEnd string
		created, updated       string
		canceled               sql.NullString
		planPeriod             string
	)
	row := tx.QueryRowContext(ctx, s.d.rebind(
		`SELECT s.id, s.account_id, s.plan_id, s.status, s.auto_renew,
		        s.current_period_start, s.current_period_end, s.created_at, s.updated_at, s.canceled_at,
		        p.period
		 FROM subscriptions s JOIN plans p ON p.id = s.plan_id
		 WHERE s.id = ?`+s.d.lockSuffix), id)
	err = row.Scan(&sub.ID, &sub.AccountID, &sub.PlanID, &sub.Status, &sub.AutoRenew,
		&periodStart, &periodEnd, &created, &updated, &canceled, &planPeriod)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrSubscriptionNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("refresh subscription: %w", err)
	}
	if sub.CurrentPeriodStart, err = parseTime(periodStart); err != nil {
		return nil, err
	}
	if sub.CurrentPeriodEnd, err = parseTime(periodEnd); err != nil {
		return nil, err
	}
	if sub.CreatedAt, err = parseTime(created); err != nil {
		return nil, err
	}
	if sub.UpdatedAt, err = parseTime(updated); err != nil {
		return nil, err
	}
	if canceled.Valid {
		t, err := parseTime(canceled.String)
		if err != nil {
			return nil, err
		}
		sub.CanceledAt = &t
	}

	if sub.Status == "active" && !now.Before(sub.CurrentPeriodEnd) {
		start, end := sub.CurrentPeriodStart, sub.CurrentPeriodEnd
		changed := false
		for !now.Before(end) {
			if !sub.AutoRenew {
				sub.Status = "expired"
				changed = true
				break
			}
			start = end
			end = AddPeriod(planPeriod, start)
			changed = true
		}
		if changed {
			sub.CurrentPeriodStart = start
			sub.CurrentPeriodEnd = end
			sub.UpdatedAt = now.UTC()
			if _, err := tx.ExecContext(ctx, s.d.rebind(
				`UPDATE subscriptions SET status = ?, current_period_start = ?, current_period_end = ?, updated_at = ? WHERE id = ?`),
				sub.Status, formatTime(start), formatTime(end), formatTime(now), id); err != nil {
				return nil, fmt.Errorf("refresh subscription: %w", err)
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("refresh subscription: %w", err)
	}
	return &sub, nil
}

// PeriodUsage returns the token total and priced cost recorded for an account
// within [start, end).
func (s *Store) PeriodUsage(ctx context.Context, accountID int64, start, end time.Time) (tokens int64, costMicros int64, err error) {
	err = s.queryRow(ctx,
		`SELECT CAST(COALESCE(SUM(prompt_tokens + completion_tokens + thinking_tokens), 0) AS BIGINT),
		        CAST(COALESCE(SUM(cost_micros), 0) AS BIGINT)
		 FROM usage_events
		 WHERE account_id = ? AND ts >= ? AND ts < ?`,
		accountID, formatTime(start), formatTime(end)).Scan(&tokens, &costMicros)
	if err != nil {
		return 0, 0, fmt.Errorf("period usage: %w", err)
	}
	return tokens, costMicros, nil
}
