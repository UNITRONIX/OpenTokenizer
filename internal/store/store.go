package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	_ "github.com/jackc/pgx/v5/stdlib"

	"github.com/UNITRONIX/OpenTokenizer/internal/auth"
	"github.com/UNITRONIX/OpenTokenizer/internal/config"
)

const sqliteSchema = `
CREATE TABLE IF NOT EXISTS api_keys (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  name TEXT NOT NULL,
  key_prefix TEXT NOT NULL,
  key_hash TEXT NOT NULL UNIQUE,
  scopes TEXT NOT NULL,
  created_at TEXT NOT NULL,
  revoked_at TEXT
);
CREATE TABLE IF NOT EXISTS usage_events (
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
CREATE INDEX IF NOT EXISTS idx_usage_events_ts ON usage_events(ts);
CREATE TABLE IF NOT EXISTS custom_models (
  id TEXT PRIMARY KEY,
  base TEXT NOT NULL,
  spec TEXT NOT NULL,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS tool_calls (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  ts TEXT NOT NULL,
  key_id INTEGER,
  key_name TEXT,
  model_id TEXT NOT NULL,
  server TEXT NOT NULL,
  tool TEXT NOT NULL,
  duration_ms INTEGER NOT NULL DEFAULT 0,
  status TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_tool_calls_ts ON tool_calls(ts);
CREATE TABLE IF NOT EXISTS account_groups (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  name TEXT NOT NULL UNIQUE,
  description TEXT NOT NULL DEFAULT '',
  spec TEXT NOT NULL DEFAULT '{}',
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS accounts (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  email TEXT NOT NULL UNIQUE,
  password_hash TEXT NOT NULL DEFAULT '',
  display_name TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL DEFAULT 'active',
  group_id INTEGER REFERENCES account_groups(id),
  billing_spec TEXT NOT NULL DEFAULT '{}',
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_accounts_group ON accounts(group_id);
CREATE TABLE IF NOT EXISTS sessions (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  account_id INTEGER NOT NULL REFERENCES accounts(id),
  token_hash TEXT NOT NULL UNIQUE,
  created_at TEXT NOT NULL,
  expires_at TEXT NOT NULL,
  revoked_at TEXT
);
CREATE INDEX IF NOT EXISTS idx_sessions_account ON sessions(account_id);
CREATE TABLE IF NOT EXISTS plans (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  slug TEXT NOT NULL UNIQUE,
  name TEXT NOT NULL,
  description TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL DEFAULT 'active',
  period TEXT NOT NULL,
  basis TEXT NOT NULL,
  token_quota INTEGER NOT NULL DEFAULT 0,
  credit_allowance_micros INTEGER NOT NULL DEFAULT 0,
  overage TEXT NOT NULL DEFAULT 'block',
  price_cents INTEGER NOT NULL DEFAULT 0,
  currency TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS subscriptions (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  account_id INTEGER NOT NULL REFERENCES accounts(id),
  plan_id INTEGER NOT NULL REFERENCES plans(id),
  status TEXT NOT NULL DEFAULT 'active',
  auto_renew INTEGER NOT NULL DEFAULT 1,
  current_period_start TEXT NOT NULL,
  current_period_end TEXT NOT NULL,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  canceled_at TEXT
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_subscriptions_active ON subscriptions(account_id) WHERE status = 'active';
CREATE INDEX IF NOT EXISTS idx_subscriptions_plan ON subscriptions(plan_id);
CREATE TABLE IF NOT EXISTS billing_ledger (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  account_id INTEGER NOT NULL REFERENCES accounts(id),
  ts TEXT NOT NULL,
  kind TEXT NOT NULL,
  amount_micros INTEGER NOT NULL DEFAULT 0,
  cost_micros INTEGER NOT NULL DEFAULT 0,
  balance_after_micros INTEGER NOT NULL DEFAULT 0,
  usage_event_id INTEGER,
  model_id TEXT NOT NULL DEFAULT '',
  prompt_tokens INTEGER NOT NULL DEFAULT 0,
  completion_tokens INTEGER NOT NULL DEFAULT 0,
  thinking_tokens INTEGER NOT NULL DEFAULT 0,
  note TEXT NOT NULL DEFAULT '',
  created_by TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_billing_ledger_account ON billing_ledger(account_id, id);
CREATE INDEX IF NOT EXISTS idx_billing_ledger_usage ON billing_ledger(usage_event_id);
CREATE TABLE IF NOT EXISTS credit_lots (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  account_id INTEGER NOT NULL REFERENCES accounts(id),
  amount_micros INTEGER NOT NULL,
  remaining_micros INTEGER NOT NULL,
  expires_at TEXT,
  note TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_credit_lots_account ON credit_lots(account_id);
CREATE TABLE IF NOT EXISTS credit_reservations (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  account_id INTEGER NOT NULL REFERENCES accounts(id),
  amount_micros INTEGER NOT NULL,
  created_at TEXT NOT NULL,
  expires_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_credit_reservations_account ON credit_reservations(account_id, expires_at);
CREATE TABLE IF NOT EXISTS billing_orders (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  account_id INTEGER NOT NULL REFERENCES accounts(id),
  kind TEXT NOT NULL,
  plan_id INTEGER,
  amount_cents INTEGER NOT NULL DEFAULT 0,
  currency TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL DEFAULT 'pending',
  provider TEXT NOT NULL DEFAULT '',
  provider_ref TEXT NOT NULL DEFAULT '',
  metadata TEXT NOT NULL DEFAULT '{}',
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  completed_at TEXT
);
CREATE INDEX IF NOT EXISTS idx_billing_orders_account ON billing_orders(account_id);
CREATE TABLE IF NOT EXISTS billing_invoices (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  account_id INTEGER NOT NULL REFERENCES accounts(id),
  number TEXT NOT NULL UNIQUE,
  period_start TEXT NOT NULL,
  period_end TEXT NOT NULL,
  currency TEXT NOT NULL DEFAULT '',
  total_micros INTEGER NOT NULL DEFAULT 0,
  lines TEXT NOT NULL DEFAULT '[]',
  status TEXT NOT NULL DEFAULT 'issued',
  created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_billing_invoices_account ON billing_invoices(account_id);
CREATE TABLE IF NOT EXISTS billing_alerts (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  account_id INTEGER NOT NULL REFERENCES accounts(id),
  kind TEXT NOT NULL,
  message TEXT NOT NULL,
  period_key TEXT NOT NULL DEFAULT '',
  ts TEXT NOT NULL,
  UNIQUE(account_id, kind, period_key)
);
CREATE INDEX IF NOT EXISTS idx_billing_alerts_account ON billing_alerts(account_id);
CREATE TABLE IF NOT EXISTS payment_events (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  provider TEXT NOT NULL,
  event_id TEXT NOT NULL,
  order_id INTEGER NOT NULL DEFAULT 0,
  type TEXT NOT NULL,
  status TEXT NOT NULL,
  message TEXT NOT NULL DEFAULT '',
  payload TEXT NOT NULL DEFAULT '',
  ts TEXT NOT NULL,
  UNIQUE(provider, event_id)
);
CREATE INDEX IF NOT EXISTS idx_payment_events_order ON payment_events(order_id);
`

const postgresSchema = `
CREATE TABLE IF NOT EXISTS api_keys (
  id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  name TEXT NOT NULL,
  key_prefix TEXT NOT NULL,
  key_hash TEXT NOT NULL UNIQUE,
  scopes TEXT NOT NULL,
  created_at TEXT NOT NULL,
  revoked_at TEXT
);
CREATE TABLE IF NOT EXISTS usage_events (
  id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  ts TEXT NOT NULL,
  key_id BIGINT,
  key_name TEXT,
  model_id TEXT NOT NULL,
  provider TEXT NOT NULL,
  prompt_tokens BIGINT NOT NULL DEFAULT 0,
  completion_tokens BIGINT NOT NULL DEFAULT 0,
  thinking_tokens BIGINT NOT NULL DEFAULT 0,
  tool_calls BIGINT NOT NULL DEFAULT 0,
  latency_ms BIGINT NOT NULL DEFAULT 0,
  status TEXT NOT NULL,
  stream BOOLEAN NOT NULL DEFAULT FALSE
);
CREATE INDEX IF NOT EXISTS idx_usage_events_ts ON usage_events(ts);
CREATE TABLE IF NOT EXISTS custom_models (
  id TEXT PRIMARY KEY,
  base TEXT NOT NULL,
  spec TEXT NOT NULL,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS tool_calls (
  id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  ts TEXT NOT NULL,
  key_id BIGINT,
  key_name TEXT,
  model_id TEXT NOT NULL,
  server TEXT NOT NULL,
  tool TEXT NOT NULL,
  duration_ms BIGINT NOT NULL DEFAULT 0,
  status TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_tool_calls_ts ON tool_calls(ts);
CREATE TABLE IF NOT EXISTS account_groups (
  id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  name TEXT NOT NULL UNIQUE,
  description TEXT NOT NULL DEFAULT '',
  spec TEXT NOT NULL DEFAULT '{}',
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS accounts (
  id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  email TEXT NOT NULL UNIQUE,
  password_hash TEXT NOT NULL DEFAULT '',
  display_name TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL DEFAULT 'active',
  group_id BIGINT REFERENCES account_groups(id),
  billing_spec TEXT NOT NULL DEFAULT '{}',
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_accounts_group ON accounts(group_id);
CREATE TABLE IF NOT EXISTS sessions (
  id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  account_id BIGINT NOT NULL REFERENCES accounts(id),
  token_hash TEXT NOT NULL UNIQUE,
  created_at TEXT NOT NULL,
  expires_at TEXT NOT NULL,
  revoked_at TEXT
);
CREATE INDEX IF NOT EXISTS idx_sessions_account ON sessions(account_id);
CREATE TABLE IF NOT EXISTS plans (
  id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  slug TEXT NOT NULL UNIQUE,
  name TEXT NOT NULL,
  description TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL DEFAULT 'active',
  period TEXT NOT NULL,
  basis TEXT NOT NULL,
  token_quota BIGINT NOT NULL DEFAULT 0,
  credit_allowance_micros BIGINT NOT NULL DEFAULT 0,
  overage TEXT NOT NULL DEFAULT 'block',
  price_cents BIGINT NOT NULL DEFAULT 0,
  currency TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS subscriptions (
  id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  account_id BIGINT NOT NULL REFERENCES accounts(id),
  plan_id BIGINT NOT NULL REFERENCES plans(id),
  status TEXT NOT NULL DEFAULT 'active',
  auto_renew BOOLEAN NOT NULL DEFAULT TRUE,
  current_period_start TEXT NOT NULL,
  current_period_end TEXT NOT NULL,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  canceled_at TEXT
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_subscriptions_active ON subscriptions(account_id) WHERE status = 'active';
CREATE INDEX IF NOT EXISTS idx_subscriptions_plan ON subscriptions(plan_id);
CREATE TABLE IF NOT EXISTS billing_ledger (
  id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  account_id BIGINT NOT NULL REFERENCES accounts(id),
  ts TEXT NOT NULL,
  kind TEXT NOT NULL,
  amount_micros BIGINT NOT NULL DEFAULT 0,
  cost_micros BIGINT NOT NULL DEFAULT 0,
  balance_after_micros BIGINT NOT NULL DEFAULT 0,
  usage_event_id BIGINT,
  model_id TEXT NOT NULL DEFAULT '',
  prompt_tokens BIGINT NOT NULL DEFAULT 0,
  completion_tokens BIGINT NOT NULL DEFAULT 0,
  thinking_tokens BIGINT NOT NULL DEFAULT 0,
  note TEXT NOT NULL DEFAULT '',
  created_by TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_billing_ledger_account ON billing_ledger(account_id, id);
CREATE INDEX IF NOT EXISTS idx_billing_ledger_usage ON billing_ledger(usage_event_id);
CREATE TABLE IF NOT EXISTS credit_lots (
  id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  account_id BIGINT NOT NULL REFERENCES accounts(id),
  amount_micros BIGINT NOT NULL,
  remaining_micros BIGINT NOT NULL,
  expires_at TEXT,
  note TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_credit_lots_account ON credit_lots(account_id);
CREATE TABLE IF NOT EXISTS credit_reservations (
  id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  account_id BIGINT NOT NULL REFERENCES accounts(id),
  amount_micros BIGINT NOT NULL,
  created_at TEXT NOT NULL,
  expires_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_credit_reservations_account ON credit_reservations(account_id, expires_at);
CREATE TABLE IF NOT EXISTS billing_orders (
  id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  account_id BIGINT NOT NULL REFERENCES accounts(id),
  kind TEXT NOT NULL,
  plan_id BIGINT,
  amount_cents BIGINT NOT NULL DEFAULT 0,
  currency TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL DEFAULT 'pending',
  provider TEXT NOT NULL DEFAULT '',
  provider_ref TEXT NOT NULL DEFAULT '',
  metadata TEXT NOT NULL DEFAULT '{}',
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  completed_at TEXT
);
CREATE INDEX IF NOT EXISTS idx_billing_orders_account ON billing_orders(account_id);
CREATE TABLE IF NOT EXISTS billing_invoices (
  id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  account_id BIGINT NOT NULL REFERENCES accounts(id),
  number TEXT NOT NULL UNIQUE,
  period_start TEXT NOT NULL,
  period_end TEXT NOT NULL,
  currency TEXT NOT NULL DEFAULT '',
  total_micros BIGINT NOT NULL DEFAULT 0,
  lines TEXT NOT NULL DEFAULT '[]',
  status TEXT NOT NULL DEFAULT 'issued',
  created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_billing_invoices_account ON billing_invoices(account_id);
CREATE TABLE IF NOT EXISTS billing_alerts (
  id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  account_id BIGINT NOT NULL REFERENCES accounts(id),
  kind TEXT NOT NULL,
  message TEXT NOT NULL,
  period_key TEXT NOT NULL DEFAULT '',
  ts TEXT NOT NULL,
  UNIQUE(account_id, kind, period_key)
);
CREATE INDEX IF NOT EXISTS idx_billing_alerts_account ON billing_alerts(account_id);
CREATE TABLE IF NOT EXISTS payment_events (
  id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  provider TEXT NOT NULL,
  event_id TEXT NOT NULL,
  order_id BIGINT NOT NULL DEFAULT 0,
  type TEXT NOT NULL,
  status TEXT NOT NULL,
  message TEXT NOT NULL DEFAULT '',
  payload TEXT NOT NULL DEFAULT '',
  ts TEXT NOT NULL,
  UNIQUE(provider, event_id)
);
CREATE INDEX IF NOT EXISTS idx_payment_events_order ON payment_events(order_id);
`

type dialect struct {
	name   string
	schema string
	// lockSuffix is appended to SELECTs that must lock rows; SQLite serializes
	// writes through a single connection, PostgreSQL needs FOR UPDATE.
	lockSuffix string
}

func (d dialect) rebind(query string) string {
	if d.name != "postgres" {
		return query
	}
	var b strings.Builder
	b.Grow(len(query) + 8)
	n := 0
	for i := 0; i < len(query); i++ {
		if query[i] == '?' {
			n++
			b.WriteByte('$')
			b.WriteString(strconv.Itoa(n))
		} else {
			b.WriteByte(query[i])
		}
	}
	return b.String()
}

type Store struct {
	db *sql.DB
	d  dialect
}

type APIKey struct {
	ID            int64
	Name          string
	Prefix        string
	Hash          string
	Scopes        []string
	AccountID     int64
	AccountStatus string
	CreatedAt     time.Time
	RevokedAt     *time.Time
}

type UsageEvent struct {
	TS               time.Time
	KeyID            int64
	KeyName          string
	AccountID        int64
	ModelID          string
	Provider         string
	PromptTokens     int
	CompletionTokens int
	ThinkingTokens   int
	ToolCalls        int
	LatencyMs        int64
	Status           string
	Stream           bool
	CostMicros       int64
}

type ToolCallEvent struct {
	TS         time.Time
	KeyID      int64
	KeyName    string
	ModelID    string
	Server     string
	Tool       string
	DurationMs int64
	Status     string
}

type UsageSummaryRow struct {
	ModelID          string
	Provider         string
	Requests         int64
	Errors           int64
	PromptTokens     int64
	CompletionTokens int64
	ThinkingTokens   int64
	ToolCalls        int64
}

func Open(cfg config.StorageConfig) (*Store, error) {
	driver := cfg.Driver
	if driver == "" {
		driver = config.DefaultStorageDriver
	}
	switch driver {
	case "postgres":
		return openPostgres(cfg)
	case "sqlite":
		return openSQLite(cfg.Path)
	default:
		return nil, fmt.Errorf("unsupported storage driver %q", driver)
	}
}

func openSQLite(path string) (*Store, error) {
	if path == "" {
		return nil, errors.New("storage.path is required for the sqlite driver")
	}
	if path != ":memory:" && !strings.HasPrefix(path, "file:") {
		if dir := filepath.Dir(path); dir != "." && dir != "" {
			if err := os.MkdirAll(dir, 0o750); err != nil {
				return nil, fmt.Errorf("create database directory: %w", err)
			}
		}
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}
	// A single connection keeps SQLite writes serialized and avoids
	// SQLITE_BUSY errors without tuning pragmas per connection.
	db.SetMaxOpenConns(1)
	if _, err := db.Exec("PRAGMA busy_timeout = 5000"); err != nil {
		db.Close()
		return nil, fmt.Errorf("configure database: %w", err)
	}
	if _, err := db.Exec("PRAGMA foreign_keys = ON"); err != nil {
		db.Close()
		return nil, fmt.Errorf("configure database: %w", err)
	}
	st := &Store{db: db, d: dialect{name: "sqlite", schema: sqliteSchema}}
	if err := st.migrate(context.Background()); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrate database: %w", err)
	}
	return st, nil
}

func openPostgres(cfg config.StorageConfig) (*Store, error) {
	if strings.TrimSpace(cfg.DSN) == "" {
		return nil, errors.New("storage.dsn is required for the postgres driver")
	}
	db, err := sql.Open("pgx", cfg.DSN)
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}
	maxConns := cfg.MaxOpenConns
	if maxConns <= 0 {
		maxConns = config.DefaultMaxOpenConns
	}
	db.SetMaxOpenConns(maxConns)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		db.Close()
		return nil, fmt.Errorf("connect to postgres: %w", err)
	}
	st := &Store{db: db, d: dialect{name: "postgres", schema: postgresSchema, lockSuffix: " FOR UPDATE"}}
	if err := st.migrate(ctx); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrate database: %w", err)
	}
	return st, nil
}

func (s *Store) migrate(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	for _, stmt := range splitStatements(s.d.schema) {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			tx.Rollback()
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if err := s.addMissingColumns(ctx); err != nil {
		return err
	}
	if _, err := s.exec(ctx, `CREATE INDEX IF NOT EXISTS idx_usage_events_account ON usage_events(account_id, ts)`); err != nil {
		return err
	}
	return nil
}

func splitStatements(schema string) []string {
	var out []string
	for _, part := range strings.Split(schema, ";") {
		part = strings.TrimSpace(part)
		if part != "" {
			out = append(out, part)
		}
	}
	return out
}

type columnMigration struct {
	table       string
	column      string
	sqliteDDL   string
	postgresDDL string
}

var columnMigrations = []columnMigration{
	{"usage_events", "tool_calls", `ALTER TABLE usage_events ADD COLUMN tool_calls INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE usage_events ADD COLUMN tool_calls BIGINT NOT NULL DEFAULT 0`},
	{"api_keys", "account_id", `ALTER TABLE api_keys ADD COLUMN account_id INTEGER REFERENCES accounts(id)`,
		`ALTER TABLE api_keys ADD COLUMN account_id BIGINT REFERENCES accounts(id)`},
	{"usage_events", "account_id", `ALTER TABLE usage_events ADD COLUMN account_id INTEGER`,
		`ALTER TABLE usage_events ADD COLUMN account_id BIGINT`},
	{"usage_events", "cost_micros", `ALTER TABLE usage_events ADD COLUMN cost_micros INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE usage_events ADD COLUMN cost_micros BIGINT NOT NULL DEFAULT 0`},
}

// addMissingColumns upgrades databases created by older releases, because
// CREATE TABLE IF NOT EXISTS does not add new columns to existing tables.
func (s *Store) addMissingColumns(ctx context.Context) error {
	for _, m := range columnMigrations {
		ok, err := s.hasColumn(ctx, m.table, m.column)
		if err != nil {
			return err
		}
		if !ok {
			ddl := m.sqliteDDL
			if s.d.name == "postgres" {
				ddl = m.postgresDDL
			}
			if _, err := s.exec(ctx, ddl); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *Store) hasColumn(ctx context.Context, table, column string) (bool, error) {
	if s.d.name == "postgres" {
		var n int
		if err := s.queryRow(ctx,
			`SELECT COUNT(*) FROM information_schema.columns WHERE table_name = $1 AND column_name = $2`,
			table, column).Scan(&n); err != nil {
			return false, err
		}
		return n > 0, nil
	}
	rows, err := s.query(ctx, `PRAGMA table_info(`+table+`)`)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	found := false
	for rows.Next() {
		var (
			cid       int
			name      string
			ctype     string
			notNull   int
			dfltValue sql.NullString
			pk        int
		)
		if err := rows.Scan(&cid, &name, &ctype, &notNull, &dfltValue, &pk); err != nil {
			return false, err
		}
		if name == column {
			found = true
		}
	}
	return found, rows.Err()
}

func (s *Store) exec(ctx context.Context, query string, args ...any) (sql.Result, error) {
	return s.db.ExecContext(ctx, s.d.rebind(query), args...)
}

func (s *Store) query(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	return s.db.QueryContext(ctx, s.d.rebind(query), args...)
}

func (s *Store) queryRow(ctx context.Context, query string, args ...any) *sql.Row {
	return s.db.QueryRowContext(ctx, s.d.rebind(query), args...)
}

// isUniqueViolation reports whether err is a UNIQUE constraint violation on
// either supported database.
func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return pgErr.Code == "23505"
	}
	return strings.Contains(err.Error(), "UNIQUE constraint failed")
}

func (s *Store) Close() error {
	return s.db.Close()
}

func (s *Store) Ping(ctx context.Context) error {
	return s.db.PingContext(ctx)
}

func formatTime(t time.Time) string {
	return t.UTC().Format(time.RFC3339)
}

func parseTime(raw string) (time.Time, error) {
	t, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return time.Time{}, fmt.Errorf("parse time %q: %w", raw, err)
	}
	return t, nil
}

func nullInt64(v int64) sql.NullInt64 {
	return sql.NullInt64{Int64: v, Valid: v > 0}
}

func (s *Store) CreateKey(ctx context.Context, name, prefix, hash string, scopes []string, accountID int64) (APIKey, error) {
	now := time.Now().UTC()
	var (
		id  int64
		acc any
	)
	if accountID > 0 {
		acc = accountID
	}
	err := s.queryRow(ctx,
		`INSERT INTO api_keys (name, key_prefix, key_hash, scopes, created_at, account_id) VALUES (?, ?, ?, ?, ?, ?) RETURNING id`,
		name, prefix, hash, auth.JoinScopes(scopes), formatTime(now), acc).Scan(&id)
	if err != nil {
		return APIKey{}, fmt.Errorf("insert api key: %w", err)
	}
	return APIKey{
		ID:        id,
		Name:      name,
		Prefix:    prefix,
		Hash:      hash,
		Scopes:    scopes,
		AccountID: accountID,
		CreatedAt: now,
	}, nil
}

func (s *Store) ListKeys(ctx context.Context) ([]APIKey, error) {
	rows, err := s.query(ctx,
		`SELECT id, name, key_prefix, key_hash, scopes, created_at, revoked_at, account_id FROM api_keys ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("list api keys: %w", err)
	}
	defer rows.Close()

	var keys []APIKey
	for rows.Next() {
		var (
			k         APIKey
			scopesRaw string
			created   string
			revoked   sql.NullString
			accountID sql.NullInt64
		)
		if err := rows.Scan(&k.ID, &k.Name, &k.Prefix, &k.Hash, &scopesRaw, &created, &revoked, &accountID); err != nil {
			return nil, fmt.Errorf("scan api key: %w", err)
		}
		k.Scopes = auth.SplitScopes(scopesRaw)
		if accountID.Valid {
			k.AccountID = accountID.Int64
		}
		if k.CreatedAt, err = parseTime(created); err != nil {
			return nil, err
		}
		if revoked.Valid {
			t, err := parseTime(revoked.String)
			if err != nil {
				return nil, err
			}
			k.RevokedAt = &t
		}
		keys = append(keys, k)
	}
	return keys, rows.Err()
}

// LookupKey returns the active (not revoked) key matching the hash, or nil if
// no such key exists. AccountStatus is empty for keys not bound to an account.
func (s *Store) LookupKey(ctx context.Context, hash string) (*APIKey, error) {
	var (
		k             APIKey
		scopesRaw     string
		created       string
		accountID     sql.NullInt64
		accountStatus sql.NullString
	)
	err := s.queryRow(ctx,
		`SELECT k.id, k.name, k.key_prefix, k.key_hash, k.scopes, k.created_at,
		        k.account_id, a.status
		 FROM api_keys k
		 LEFT JOIN accounts a ON a.id = k.account_id
		 WHERE k.key_hash = ? AND k.revoked_at IS NULL`, hash).
		Scan(&k.ID, &k.Name, &k.Prefix, &k.Hash, &scopesRaw, &created, &accountID, &accountStatus)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("lookup api key: %w", err)
	}
	k.Scopes = auth.SplitScopes(scopesRaw)
	if accountID.Valid {
		k.AccountID = accountID.Int64
	}
	if accountStatus.Valid {
		k.AccountStatus = accountStatus.String
	}
	if k.CreatedAt, err = parseTime(created); err != nil {
		return nil, err
	}
	return &k, nil
}

// GetKey returns the API key with the given id, including revoked keys, or
// nil when it does not exist.
func (s *Store) GetKey(ctx context.Context, id int64) (*APIKey, error) {
	var (
		k             APIKey
		scopesRaw     string
		created       string
		revoked       sql.NullString
		accountID     sql.NullInt64
		accountStatus sql.NullString
	)
	err := s.queryRow(ctx,
		`SELECT k.id, k.name, k.key_prefix, k.key_hash, k.scopes, k.created_at, k.revoked_at,
		        k.account_id, a.status
		 FROM api_keys k
		 LEFT JOIN accounts a ON a.id = k.account_id
		 WHERE k.id = ?`, id).
		Scan(&k.ID, &k.Name, &k.Prefix, &k.Hash, &scopesRaw, &created, &revoked, &accountID, &accountStatus)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get api key: %w", err)
	}
	k.Scopes = auth.SplitScopes(scopesRaw)
	if k.CreatedAt, err = parseTime(created); err != nil {
		return nil, err
	}
	if revoked.Valid {
		t, err := parseTime(revoked.String)
		if err != nil {
			return nil, err
		}
		k.RevokedAt = &t
	}
	if accountID.Valid {
		k.AccountID = accountID.Int64
	}
	if accountStatus.Valid {
		k.AccountStatus = accountStatus.String
	}
	return &k, nil
}

// RevokeKey marks the key as revoked. It reports false when the key does not
// exist or was already revoked.
func (s *Store) RevokeKey(ctx context.Context, id int64) (bool, error) {
	res, err := s.exec(ctx,
		`UPDATE api_keys SET revoked_at = ? WHERE id = ? AND revoked_at IS NULL`,
		formatTime(time.Now()), id)
	if err != nil {
		return false, fmt.Errorf("revoke api key: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("revoke api key: %w", err)
	}
	return n > 0, nil
}

type rowQuerier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func (s *Store) insertUsage(ctx context.Context, q rowQuerier, ev UsageEvent) (int64, error) {
	var (
		keyID, keyName, accountID any
	)
	if ev.KeyID > 0 {
		keyID = ev.KeyID
	}
	if ev.KeyName != "" {
		keyName = ev.KeyName
	}
	if ev.AccountID > 0 {
		accountID = ev.AccountID
	}
	ts := ev.TS
	if ts.IsZero() {
		ts = time.Now()
	}
	var id int64
	err := q.QueryRowContext(ctx, s.d.rebind(
		`INSERT INTO usage_events
		 (ts, key_id, key_name, account_id, model_id, provider, prompt_tokens, completion_tokens, thinking_tokens, tool_calls, latency_ms, status, stream, cost_micros)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) RETURNING id`),
		formatTime(ts), keyID, keyName, accountID, ev.ModelID, ev.Provider,
		ev.PromptTokens, ev.CompletionTokens, ev.ThinkingTokens, ev.ToolCalls,
		ev.LatencyMs, ev.Status, ev.Stream, ev.CostMicros).Scan(&id)
	if err != nil {
		return 0, err
	}
	return id, nil
}

func (s *Store) RecordUsage(ctx context.Context, ev UsageEvent) error {
	if _, err := s.insertUsage(ctx, s.db, ev); err != nil {
		return fmt.Errorf("record usage: %w", err)
	}
	return nil
}

func (s *Store) RecordToolCall(ctx context.Context, ev ToolCallEvent) error {
	var keyID sql.NullInt64
	if ev.KeyID > 0 {
		keyID = sql.NullInt64{Int64: ev.KeyID, Valid: true}
	}
	var keyName sql.NullString
	if ev.KeyName != "" {
		keyName = sql.NullString{String: ev.KeyName, Valid: true}
	}
	ts := ev.TS
	if ts.IsZero() {
		ts = time.Now()
	}
	_, err := s.exec(ctx,
		`INSERT INTO tool_calls (ts, key_id, key_name, model_id, server, tool, duration_ms, status)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		formatTime(ts), keyID, keyName, ev.ModelID, ev.Server, ev.Tool, ev.DurationMs, ev.Status)
	if err != nil {
		return fmt.Errorf("record tool call: %w", err)
	}
	return nil
}

// ListToolCalls returns recorded tool calls ordered by time. When since is
// non-zero, only newer events are returned.
func (s *Store) ListToolCalls(ctx context.Context, since time.Time) ([]ToolCallEvent, error) {
	query := `SELECT ts, key_id, key_name, model_id, server, tool, duration_ms, status FROM tool_calls`
	args := []any{}
	if !since.IsZero() {
		query += ` WHERE ts >= ?`
		args = append(args, formatTime(since))
	}
	query += ` ORDER BY id`
	rows, err := s.query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list tool calls: %w", err)
	}
	defer rows.Close()
	var out []ToolCallEvent
	for rows.Next() {
		var (
			ev      ToolCallEvent
			ts      string
			keyID   sql.NullInt64
			keyName sql.NullString
		)
		if err := rows.Scan(&ts, &keyID, &keyName, &ev.ModelID, &ev.Server, &ev.Tool, &ev.DurationMs, &ev.Status); err != nil {
			return nil, fmt.Errorf("scan tool call: %w", err)
		}
		if ev.TS, err = parseTime(ts); err != nil {
			return nil, err
		}
		if keyID.Valid {
			ev.KeyID = keyID.Int64
		}
		if keyName.Valid {
			ev.KeyName = keyName.String
		}
		out = append(out, ev)
	}
	return out, rows.Err()
}

// UsageSummary aggregates usage events per model. When since is non-zero, only
// events newer than since are included.
func (s *Store) UsageSummary(ctx context.Context, since time.Time) ([]UsageSummaryRow, error) {
	query := `SELECT model_id, provider,
		CAST(COUNT(*) AS BIGINT),
		CAST(COALESCE(SUM(CASE WHEN status != 'ok' THEN 1 ELSE 0 END), 0) AS BIGINT),
		CAST(COALESCE(SUM(prompt_tokens), 0) AS BIGINT),
		CAST(COALESCE(SUM(completion_tokens), 0) AS BIGINT),
		CAST(COALESCE(SUM(thinking_tokens), 0) AS BIGINT),
		CAST(COALESCE(SUM(tool_calls), 0) AS BIGINT)
		FROM usage_events`
	args := []any{}
	if !since.IsZero() {
		query += ` WHERE ts >= ?`
		args = append(args, formatTime(since))
	}
	query += ` GROUP BY model_id, provider ORDER BY model_id, provider`

	rows, err := s.query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("usage summary: %w", err)
	}
	defer rows.Close()

	var out []UsageSummaryRow
	for rows.Next() {
		var r UsageSummaryRow
		if err := rows.Scan(&r.ModelID, &r.Provider, &r.Requests, &r.Errors,
			&r.PromptTokens, &r.CompletionTokens, &r.ThinkingTokens, &r.ToolCalls); err != nil {
			return nil, fmt.Errorf("scan usage summary: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

type CustomModel struct {
	ID        string
	Base      string
	Spec      string
	CreatedAt time.Time
	UpdatedAt time.Time
}

func (s *Store) CreateCustomModel(ctx context.Context, id, base, spec string) (CustomModel, error) {
	now := time.Now().UTC()
	_, err := s.exec(ctx,
		`INSERT INTO custom_models (id, base, spec, created_at, updated_at) VALUES (?, ?, ?, ?, ?)`,
		id, base, spec, formatTime(now), formatTime(now))
	if err != nil {
		return CustomModel{}, fmt.Errorf("insert custom model: %w", err)
	}
	return CustomModel{ID: id, Base: base, Spec: spec, CreatedAt: now, UpdatedAt: now}, nil
}

// UpdateCustomModel replaces the stored base and spec. It reports false when
// the custom model does not exist.
func (s *Store) UpdateCustomModel(ctx context.Context, id, base, spec string) (bool, error) {
	res, err := s.exec(ctx,
		`UPDATE custom_models SET base = ?, spec = ?, updated_at = ? WHERE id = ?`,
		base, spec, formatTime(time.Now()), id)
	if err != nil {
		return false, fmt.Errorf("update custom model: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("update custom model: %w", err)
	}
	return n > 0, nil
}

func (s *Store) DeleteCustomModel(ctx context.Context, id string) (bool, error) {
	res, err := s.exec(ctx, `DELETE FROM custom_models WHERE id = ?`, id)
	if err != nil {
		return false, fmt.Errorf("delete custom model: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("delete custom model: %w", err)
	}
	return n > 0, nil
}

// GetCustomModel returns the stored custom model or nil when it does not exist.
func (s *Store) GetCustomModel(ctx context.Context, id string) (*CustomModel, error) {
	var (
		cm      CustomModel
		created string
		updated string
	)
	err := s.queryRow(ctx,
		`SELECT id, base, spec, created_at, updated_at FROM custom_models WHERE id = ?`, id).
		Scan(&cm.ID, &cm.Base, &cm.Spec, &created, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get custom model: %w", err)
	}
	if cm.CreatedAt, err = parseTime(created); err != nil {
		return nil, err
	}
	if cm.UpdatedAt, err = parseTime(updated); err != nil {
		return nil, err
	}
	return &cm, nil
}

func (s *Store) ListCustomModels(ctx context.Context) ([]CustomModel, error) {
	rows, err := s.query(ctx,
		`SELECT id, base, spec, created_at, updated_at FROM custom_models ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("list custom models: %w", err)
	}
	defer rows.Close()

	var out []CustomModel
	for rows.Next() {
		var (
			cm      CustomModel
			created string
			updated string
		)
		if err := rows.Scan(&cm.ID, &cm.Base, &cm.Spec, &created, &updated); err != nil {
			return nil, fmt.Errorf("scan custom model: %w", err)
		}
		if cm.CreatedAt, err = parseTime(created); err != nil {
			return nil, err
		}
		if cm.UpdatedAt, err = parseTime(updated); err != nil {
			return nil, err
		}
		out = append(out, cm)
	}
	return out, rows.Err()
}
