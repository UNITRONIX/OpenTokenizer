package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"github.com/UNITRONIX/OpenTokenizer/internal/auth"
)

const schema = `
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
`

type Store struct {
	db *sql.DB
}

type APIKey struct {
	ID        int64
	Name      string
	Prefix    string
	Hash      string
	Scopes    []string
	CreatedAt time.Time
	RevokedAt *time.Time
}

type UsageEvent struct {
	TS               time.Time
	KeyID            int64
	KeyName          string
	ModelID          string
	Provider         string
	PromptTokens     int
	CompletionTokens int
	ThinkingTokens   int
	ToolCalls        int
	LatencyMs        int64
	Status           string
	Stream           bool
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

func Open(path string) (*Store, error) {
	if path != ":memory:" && !strings.HasPrefix(path, "file:") {
		if dir := filepath.Dir(path); dir != "." && dir != "" {
			if err := os.MkdirAll(dir, 0o755); err != nil {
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
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrate database: %w", err)
	}
	if err := addMissingColumns(db); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrate database: %w", err)
	}
	return &Store{db: db}, nil
}

// addMissingColumns upgrades databases created by older releases, because
// CREATE TABLE IF NOT EXISTS does not add new columns to existing tables.
func addMissingColumns(db *sql.DB) error {
	rows, err := db.Query(`PRAGMA table_info(usage_events)`)
	if err != nil {
		return err
	}
	hasToolCalls := false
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
			rows.Close()
			return err
		}
		if name == "tool_calls" {
			hasToolCalls = true
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	if !hasToolCalls {
		if _, err := db.Exec(`ALTER TABLE usage_events ADD COLUMN tool_calls INTEGER NOT NULL DEFAULT 0`); err != nil {
			return err
		}
	}
	return nil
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

func (s *Store) CreateKey(ctx context.Context, name, prefix, hash string, scopes []string) (APIKey, error) {
	now := time.Now().UTC()
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO api_keys (name, key_prefix, key_hash, scopes, created_at) VALUES (?, ?, ?, ?, ?)`,
		name, prefix, hash, auth.JoinScopes(scopes), formatTime(now))
	if err != nil {
		return APIKey{}, fmt.Errorf("insert api key: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return APIKey{}, fmt.Errorf("insert api key: %w", err)
	}
	return APIKey{
		ID:        id,
		Name:      name,
		Prefix:    prefix,
		Hash:      hash,
		Scopes:    scopes,
		CreatedAt: now,
	}, nil
}

func (s *Store) ListKeys(ctx context.Context) ([]APIKey, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, name, key_prefix, key_hash, scopes, created_at, revoked_at FROM api_keys ORDER BY id`)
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
		)
		if err := rows.Scan(&k.ID, &k.Name, &k.Prefix, &k.Hash, &scopesRaw, &created, &revoked); err != nil {
			return nil, fmt.Errorf("scan api key: %w", err)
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
		keys = append(keys, k)
	}
	return keys, rows.Err()
}

// LookupKey returns the active (not revoked) key matching the hash, or nil if
// no such key exists.
func (s *Store) LookupKey(ctx context.Context, hash string) (*APIKey, error) {
	var (
		k         APIKey
		scopesRaw string
		created   string
	)
	err := s.db.QueryRowContext(ctx,
		`SELECT id, name, key_prefix, key_hash, scopes, created_at FROM api_keys
		 WHERE key_hash = ? AND revoked_at IS NULL`, hash).
		Scan(&k.ID, &k.Name, &k.Prefix, &k.Hash, &scopesRaw, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("lookup api key: %w", err)
	}
	k.Scopes = auth.SplitScopes(scopesRaw)
	if k.CreatedAt, err = parseTime(created); err != nil {
		return nil, err
	}
	return &k, nil
}

// RevokeKey marks the key as revoked. It reports false when the key does not
// exist or was already revoked.
func (s *Store) RevokeKey(ctx context.Context, id int64) (bool, error) {
	res, err := s.db.ExecContext(ctx,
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

func (s *Store) RecordUsage(ctx context.Context, ev UsageEvent) error {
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
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO usage_events
		 (ts, key_id, key_name, model_id, provider, prompt_tokens, completion_tokens, thinking_tokens, tool_calls, latency_ms, status, stream)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		formatTime(ts), keyID, keyName, ev.ModelID, ev.Provider,
		ev.PromptTokens, ev.CompletionTokens, ev.ThinkingTokens, ev.ToolCalls,
		ev.LatencyMs, ev.Status, ev.Stream)
	if err != nil {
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
	_, err := s.db.ExecContext(ctx,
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
	rows, err := s.db.QueryContext(ctx, query, args...)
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
		COUNT(*),
		SUM(CASE WHEN status != 'ok' THEN 1 ELSE 0 END),
		SUM(prompt_tokens), SUM(completion_tokens), SUM(thinking_tokens), SUM(tool_calls)
		FROM usage_events`
	args := []any{}
	if !since.IsZero() {
		query += ` WHERE ts >= ?`
		args = append(args, formatTime(since))
	}
	query += ` GROUP BY model_id, provider ORDER BY model_id, provider`

	rows, err := s.db.QueryContext(ctx, query, args...)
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
	_, err := s.db.ExecContext(ctx,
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
	res, err := s.db.ExecContext(ctx,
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
	res, err := s.db.ExecContext(ctx, `DELETE FROM custom_models WHERE id = ?`, id)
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
	err := s.db.QueryRowContext(ctx,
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
	rows, err := s.db.QueryContext(ctx,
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
