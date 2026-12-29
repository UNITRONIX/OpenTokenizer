package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/UNITRONIX/OpenTokenizer/internal/config"
)

func openTestStore(t *testing.T) *Store {
	t.Helper()
	st, err := Open(config.StorageConfig{Driver: "sqlite", Path: filepath.Join(t.TempDir(), "test.db")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

func TestKeyLifecycle(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	key, err := st.CreateKey(ctx, "discord-bot", "otk_abcd1234", "hash1", []string{"chat", "models:read"}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if key.ID == 0 {
		t.Fatal("expected an assigned id")
	}

	found, err := st.LookupKey(ctx, "hash1")
	if err != nil || found == nil {
		t.Fatalf("LookupKey = %v, %v", found, err)
	}
	if found.Name != "discord-bot" || len(found.Scopes) != 2 {
		t.Errorf("unexpected key: %+v", found)
	}

	missing, err := st.LookupKey(ctx, "unknown")
	if err != nil || missing != nil {
		t.Errorf("LookupKey(unknown) = %v, %v; want nil, nil", missing, err)
	}

	keys, err := st.ListKeys(ctx)
	if err != nil || len(keys) != 1 {
		t.Fatalf("ListKeys = %v, %v", keys, err)
	}
	if keys[0].RevokedAt != nil {
		t.Error("key should be active")
	}

	ok, err := st.RevokeKey(ctx, key.ID)
	if err != nil || !ok {
		t.Fatalf("RevokeKey = %v, %v", ok, err)
	}
	again, err := st.RevokeKey(ctx, key.ID)
	if err != nil || again {
		t.Fatalf("second RevokeKey = %v, %v; want false", again, err)
	}

	revoked, err := st.LookupKey(ctx, "hash1")
	if err != nil || revoked != nil {
		t.Errorf("revoked key should not be returned, got %v, %v", revoked, err)
	}
	keys, _ = st.ListKeys(ctx)
	if keys[0].RevokedAt == nil {
		t.Error("key should be marked revoked")
	}
}

func TestCustomModelCRUD(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	if _, err := st.CreateCustomModel(ctx, "cactus-xt", "gpt-oss", `{"id":"cactus-xt"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateCustomModel(ctx, "cactus-mini", "cactus-xt", `{"id":"cactus-mini"}`); err != nil {
		t.Fatal(err)
	}

	got, err := st.GetCustomModel(ctx, "cactus-xt")
	if err != nil || got == nil {
		t.Fatalf("GetCustomModel = %v, %v", got, err)
	}
	if got.Base != "gpt-oss" || got.Spec != `{"id":"cactus-xt"}` || got.CreatedAt.IsZero() {
		t.Errorf("unexpected record: %+v", got)
	}
	missing, err := st.GetCustomModel(ctx, "nope")
	if err != nil || missing != nil {
		t.Errorf("GetCustomModel(missing) = %v, %v", missing, err)
	}

	list, err := st.ListCustomModels(ctx)
	if err != nil || len(list) != 2 {
		t.Fatalf("ListCustomModels = %v, %v", list, err)
	}
	if list[0].ID != "cactus-mini" || list[1].ID != "cactus-xt" {
		t.Errorf("ListCustomModels should be ordered by id: %+v", list)
	}

	ok, err := st.UpdateCustomModel(ctx, "cactus-mini", "gpt-oss", `{"id":"cactus-mini","display_name":"Mini"}`)
	if err != nil || !ok {
		t.Fatalf("UpdateCustomModel = %v, %v", ok, err)
	}
	updated, _ := st.GetCustomModel(ctx, "cactus-mini")
	if updated.Base != "gpt-oss" || updated.Spec != `{"id":"cactus-mini","display_name":"Mini"}` {
		t.Errorf("update not applied: %+v", updated)
	}
	if ok, err := st.UpdateCustomModel(ctx, "nope", "x", "{}"); err != nil || ok {
		t.Errorf("UpdateCustomModel(missing) = %v, %v; want false, nil", ok, err)
	}

	if ok, err := st.DeleteCustomModel(ctx, "cactus-mini"); err != nil || !ok {
		t.Fatalf("DeleteCustomModel = %v, %v", ok, err)
	}
	if ok, err := st.DeleteCustomModel(ctx, "cactus-mini"); err != nil || ok {
		t.Errorf("second DeleteCustomModel = %v, %v; want false, nil", ok, err)
	}
	list, _ = st.ListCustomModels(ctx)
	if len(list) != 1 || list[0].ID != "cactus-xt" {
		t.Errorf("unexpected list after delete: %+v", list)
	}
}

func TestUsageSummary(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	now := time.Now().UTC()
	events := []UsageEvent{
		{TS: now.Add(-2 * time.Hour), KeyID: 1, KeyName: "bot", ModelID: "m1", Provider: "p1", PromptTokens: 10, CompletionTokens: 5, Status: "ok", Stream: true},
		{TS: now.Add(-time.Hour), KeyID: 1, KeyName: "bot", ModelID: "m1", Provider: "p1", PromptTokens: 20, CompletionTokens: 7, ThinkingTokens: 3, Status: "ok"},
		{TS: now, ModelID: "m1", Provider: "p1", Status: "error"},
		{TS: now, ModelID: "m2", Provider: "p2", PromptTokens: 1, CompletionTokens: 1, Status: "ok"},
	}
	for _, ev := range events {
		if err := st.RecordUsage(ctx, ev); err != nil {
			t.Fatal(err)
		}
	}

	rows, err := st.UsageSummary(ctx, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("expected 2 summary rows, got %d: %+v", len(rows), rows)
	}
	m1 := rows[0]
	if m1.ModelID != "m1" || m1.Requests != 3 || m1.Errors != 1 ||
		m1.PromptTokens != 30 || m1.CompletionTokens != 12 || m1.ThinkingTokens != 3 {
		t.Errorf("unexpected m1 summary: %+v", m1)
	}

	recent, err := st.UsageSummary(ctx, now.Add(-90*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if len(recent) != 2 {
		t.Fatalf("expected 2 rows since cutoff, got %+v", recent)
	}
	if recent[0].Requests != 2 {
		t.Errorf("m1 requests since cutoff = %d, want 2", recent[0].Requests)
	}
}

func TestToolCallsAuditAndLegacyMigration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	// Schema shipped before M4: usage_events has no tool_calls column and there
	// is no tool_calls table.
	_, err = db.Exec(`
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
		  latency_ms INTEGER NOT NULL DEFAULT 0,
		  status TEXT NOT NULL,
		  stream INTEGER NOT NULL DEFAULT 0
		);`)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	st, err := Open(config.StorageConfig{Driver: "sqlite", Path: path})
	if err != nil {
		t.Fatalf("Open legacy database: %v", err)
	}
	defer st.Close()
	ctx := context.Background()

	if err := st.RecordUsage(ctx, UsageEvent{
		ModelID: "m", Provider: "p", PromptTokens: 3, CompletionTokens: 2, ToolCalls: 2, Status: "ok",
	}); err != nil {
		t.Fatalf("RecordUsage after migration: %v", err)
	}
	rows, err := st.UsageSummary(ctx, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].ToolCalls != 2 || rows[0].Requests != 1 {
		t.Errorf("usage summary = %+v", rows)
	}

	if err := st.RecordToolCall(ctx, ToolCallEvent{
		ModelID: "m", KeyID: 7, KeyName: "app", Server: "web", Tool: "search", DurationMs: 12, Status: "ok",
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordToolCall(ctx, ToolCallEvent{
		ModelID: "m", Server: "web", Tool: "fetch", DurationMs: 3, Status: "error",
	}); err != nil {
		t.Fatal(err)
	}
	calls, err := st.ListToolCalls(ctx, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if len(calls) != 2 {
		t.Fatalf("tool calls = %+v", calls)
	}
	if calls[0].Server != "web" || calls[0].Tool != "search" || calls[0].Status != "ok" ||
		calls[0].KeyID != 7 || calls[0].KeyName != "app" || calls[0].DurationMs != 12 {
		t.Errorf("first tool call = %+v", calls[0])
	}
	if calls[1].Tool != "fetch" || calls[1].Status != "error" || calls[1].KeyID != 0 {
		t.Errorf("second tool call = %+v", calls[1])
	}
	recent, err := st.ListToolCalls(ctx, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(recent) != 0 {
		t.Errorf("future cutoff should return nothing, got %+v", recent)
	}
}
