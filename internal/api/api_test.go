package api

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/UNITRONIX/OpenTokenizer/internal/app"
	"github.com/UNITRONIX/OpenTokenizer/internal/auth"
	"github.com/UNITRONIX/OpenTokenizer/internal/catalog"
	"github.com/UNITRONIX/OpenTokenizer/internal/config"
)

type mockOllama struct {
	server *httptest.Server

	mu       sync.Mutex
	lastBody map[string]any
	status   int
}

func newMockOllama(t *testing.T) *mockOllama {
	t.Helper()
	m := &mockOllama{}

	mux := http.NewServeMux()
	mux.HandleFunc("/api/tags", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"models":[{"name":"qwen3:30b"}]}`)
	})
	mux.HandleFunc("/api/chat", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var parsed map[string]any
		_ = json.Unmarshal(body, &parsed)
		m.mu.Lock()
		m.lastBody = parsed
		status := m.status
		m.mu.Unlock()

		if status != 0 {
			w.WriteHeader(status)
			io.WriteString(w, `{"error":"model 'qwen3:30b' not found"}`)
			return
		}

		w.Header().Set("Content-Type", "application/x-ndjson")
		flusher := w.(http.Flusher)
		lines := []string{
			`{"message":{"role":"assistant","thinking":"myślę "},"done":false}`,
			`{"message":{"role":"assistant","content":"Cześć"},"done":false}`,
			`{"message":{"role":"assistant","content":"!"},"done":false}`,
			`{"message":{"role":"assistant","content":""},"done":true,"done_reason":"stop","prompt_eval_count":11,"eval_count":7}`,
		}
		for _, l := range lines {
			io.WriteString(w, l+"\n")
			flusher.Flush()
		}
	})
	m.server = httptest.NewServer(mux)
	t.Cleanup(m.server.Close)
	return m
}

func (m *mockOllama) lastRequestBody() map[string]any {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.lastBody
}

func (m *mockOllama) setStatus(status int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.status = status
}

type testEnv struct {
	api      *httptest.Server
	upstream *mockOllama
	token    string
	app      *app.App
	cfg      *config.Config
}

func (e *testEnv) createKey(t *testing.T, scopes ...string) string {
	t.Helper()
	plain, prefix, hash, err := auth.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.app.Store.CreateKey(context.Background(), "test-"+strings.Join(scopes, "-"), prefix, hash, scopes, 0); err != nil {
		t.Fatal(err)
	}
	return plain
}

func newTestEnv(t *testing.T, authMode string) *testEnv {
	t.Helper()
	return newTestEnvWithConfig(t, authMode, nil)
}

func newTestEnvWithConfig(t *testing.T, authMode string, customize func(*config.Config)) *testEnv {
	t.Helper()
	upstream := newMockOllama(t)
	cfg := &config.Config{
		Server: config.ServerConfig{
			Listen:         "127.0.0.1:0",
			RequestTimeout: config.Duration{Duration: 30 * time.Second},
		},
		Auth:    config.AuthConfig{Mode: authMode},
		Storage: config.StorageConfig{Driver: "sqlite", Path: filepath.Join(t.TempDir(), "test.db")},
		Providers: []config.ProviderConfig{
			{Name: "local-ollama", Type: "ollama", URL: upstream.server.URL},
		},
		Models: []config.ModelConfig{{
			ID:              "qwen3-30b",
			DisplayName:     "Qwen3 30B",
			Provider:        "local-ollama",
			UpstreamModel:   "qwen3:30b",
			ContextWindow:   32768,
			MaxOutputTokens: 8192,
			Capabilities:    []string{"chat"},
			Thinking: &config.ThinkingConfig{
				Default: "medium",
				Modes: map[string]config.ThinkingMode{
					"off":    {Param: "think", Value: false},
					"low":    {Param: "think", Value: "low"},
					"medium": {Param: "think", Value: "medium"},
					"high":   {Param: "think", Value: "high"},
				},
			},
		}},
	}
	if customize != nil {
		customize(cfg)
	}

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	a, err := app.Build(cfg, logger)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.Close() })

	srv := New(cfg, a.Catalog, a.Providers, a.MCP, a.Store, logger)
	apiSrv := httptest.NewServer(srv.Handler())
	t.Cleanup(apiSrv.Close)

	env := &testEnv{api: apiSrv, upstream: upstream, app: a, cfg: cfg}
	if authMode == "keys" {
		plain, prefix, hash, err := auth.GenerateKey()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := a.Store.CreateKey(context.Background(), "test-key", prefix, hash,
			[]string{auth.ScopeChat, auth.ScopeModelsRead}, 0); err != nil {
			t.Fatal(err)
		}
		env.token = plain
	}
	return env
}

func (e *testEnv) do(t *testing.T, method, path, token string, body any) (*http.Response, []byte) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		payload, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		reader = bytes.NewReader(payload)
	}
	req, err := http.NewRequest(method, e.api.URL+path, reader)
	if err != nil {
		t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp, data
}

func decodeErrorBody(t *testing.T, data []byte) apiError {
	t.Helper()
	var env apiErrorEnvelope
	if err := json.Unmarshal(data, &env); err != nil {
		t.Fatalf("decode error envelope: %v (%s)", err, data)
	}
	return env.Error
}

func TestAuth(t *testing.T) {
	env := newTestEnv(t, "keys")

	resp, data := env.do(t, http.MethodGet, "/v1/models", "", nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", resp.StatusCode)
	}
	if e := decodeErrorBody(t, data); e.Code != "missing_api_key" {
		t.Errorf("error code = %q", e.Code)
	}

	resp, data = env.do(t, http.MethodGet, "/v1/models", "otk_wrong", nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", resp.StatusCode)
	}
	if e := decodeErrorBody(t, data); e.Code != "invalid_api_key" {
		t.Errorf("error code = %q", e.Code)
	}

	resp, data = env.do(t, http.MethodGet, "/v1/models", env.token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", resp.StatusCode, data)
	}

	// A key with only the chat scope may not read the catalog.
	plain, prefix, hash, err := auth.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.app.Store.CreateKey(context.Background(), "chat-only", prefix, hash, []string{auth.ScopeChat}, 0); err != nil {
		t.Fatal(err)
	}
	resp, data = env.do(t, http.MethodGet, "/v1/models", plain, nil)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", resp.StatusCode)
	}
	if e := decodeErrorBody(t, data); e.Code != "insufficient_scope" {
		t.Errorf("error code = %q", e.Code)
	}
}

func TestCatalog(t *testing.T) {
	env := newTestEnv(t, "keys")

	resp, data := env.do(t, http.MethodGet, "/v1/tokenizer/catalog", env.token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d: %s", resp.StatusCode, data)
	}
	var list struct {
		Object string `json:"object"`
		Source string `json:"source"`
		Data   []struct {
			ID              string   `json:"id"`
			Object          string   `json:"object"`
			ContextWindow   int      `json:"context_window"`
			MaxOutputTokens int      `json:"max_output_tokens"`
			Capabilities    []string `json:"capabilities"`
			Status          string   `json:"status"`
			Thinking        *struct {
				Default string   `json:"default"`
				Modes   []string `json:"modes"`
			} `json:"thinking"`
		} `json:"data"`
	}
	if err := json.Unmarshal(data, &list); err != nil {
		t.Fatalf("decode catalog: %v", err)
	}
	if list.Object != "list" || list.Source != "local" || len(list.Data) != 1 {
		t.Fatalf("unexpected catalog: %+v", list)
	}
	m := list.Data[0]
	if m.ID != "qwen3-30b" || m.Object != "tokenizer.model" || m.Status != "available" ||
		m.ContextWindow != 32768 || m.MaxOutputTokens != 8192 {
		t.Errorf("unexpected model info: %+v", m)
	}
	if m.Thinking == nil || m.Thinking.Default != "medium" ||
		strings.Join(m.Thinking.Modes, ",") != "off,high,low,medium" {
		t.Errorf("unexpected thinking info: %+v", m.Thinking)
	}

	resp, data = env.do(t, http.MethodGet, "/v1/tokenizer/catalog/qwen3-30b", env.token, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(data), `"tokenizer.model"`) {
		t.Errorf("single model: %d %s", resp.StatusCode, data)
	}

	resp, data = env.do(t, http.MethodGet, "/v1/tokenizer/catalog/nope", env.token, nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("unknown model status = %d, want 404", resp.StatusCode)
	}
	if e := decodeErrorBody(t, data); e.Code != "model_not_found" {
		t.Errorf("error code = %q", e.Code)
	}
}

func TestChatNonStream(t *testing.T) {
	env := newTestEnv(t, "keys")

	resp, data := env.do(t, http.MethodPost, "/v1/chat/completions", env.token, map[string]any{
		"model":       "qwen3-30b",
		"messages":    []map[string]string{{"role": "user", "content": "hej"}},
		"thinking":    "high",
		"temperature": 0.3,
		"max_tokens":  50,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d: %s", resp.StatusCode, data)
	}
	var out chatCompletionResponse
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if out.Object != "chat.completion" || out.Model != "qwen3-30b" || len(out.Choices) != 1 {
		t.Fatalf("unexpected response: %+v", out)
	}
	choice := out.Choices[0]
	if choice.Message.Content != "Cześć!" || choice.Message.ReasoningContent != "myślę " {
		t.Errorf("unexpected message: %+v", choice.Message)
	}
	if choice.FinishReason != "stop" {
		t.Errorf("finish_reason = %q", choice.FinishReason)
	}
	if out.Usage.PromptTokens != 11 || out.Usage.CompletionTokens != 7 || out.Usage.TotalTokens != 18 {
		t.Errorf("unexpected usage: %+v", out.Usage)
	}

	upstreamBody := env.upstream.lastRequestBody()
	if upstreamBody["think"] != "high" {
		t.Errorf("think = %v, want high", upstreamBody["think"])
	}
	opts, _ := upstreamBody["options"].(map[string]any)
	if opts["temperature"] != 0.3 || opts["num_predict"] != float64(50) {
		t.Errorf("unexpected upstream options: %v", opts)
	}

	// reasoning_effort is accepted as an alias for a thinking mode name.
	resp, data = env.do(t, http.MethodPost, "/v1/chat/completions", env.token, map[string]any{
		"model":            "qwen3-30b",
		"messages":         []map[string]string{{"role": "user", "content": "hej"}},
		"reasoning_effort": "low",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("reasoning_effort request failed: %d %s", resp.StatusCode, data)
	}
	if got := env.upstream.lastRequestBody()["think"]; got != "low" {
		t.Errorf("think = %v, want low", got)
	}

	// Without an explicit mode the model default ("medium") is used.
	resp, _ = env.do(t, http.MethodPost, "/v1/chat/completions", env.token, map[string]any{
		"model":    "qwen3-30b",
		"messages": []map[string]string{{"role": "user", "content": "hej"}},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("default mode request failed: %d", resp.StatusCode)
	}
	if got := env.upstream.lastRequestBody()["think"]; got != "medium" {
		t.Errorf("think = %v, want medium", got)
	}

	rows, err := env.app.Store.UsageSummary(context.Background(), time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Requests != 3 || rows[0].PromptTokens != 33 || rows[0].CompletionTokens != 21 {
		t.Errorf("unexpected usage summary: %+v", rows)
	}
}

func TestChatStream(t *testing.T) {
	env := newTestEnv(t, "keys")

	resp, data := env.do(t, http.MethodPost, "/v1/chat/completions", env.token, map[string]any{
		"model":          "qwen3-30b",
		"messages":       []map[string]string{{"role": "user", "content": "hej"}},
		"stream":         true,
		"stream_options": map[string]any{"include_usage": true},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d: %s", resp.StatusCode, data)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Errorf("Content-Type = %q", ct)
	}

	type chunk struct {
		Object  string `json:"object"`
		ID      string `json:"id"`
		Model   string `json:"model"`
		Choices []struct {
			Delta        map[string]any `json:"delta"`
			FinishReason *string        `json:"finish_reason"`
		} `json:"choices"`
		Usage *usagePayload `json:"usage"`
	}

	var (
		content, reasoning strings.Builder
		finishReason       string
		finalUsage         *usagePayload
		done               bool
	)
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		line := sc.Text()
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if payload == "[DONE]" {
			done = true
			continue
		}
		var c chunk
		if err := json.Unmarshal([]byte(payload), &c); err != nil {
			t.Fatalf("bad chunk %q: %v", payload, err)
		}
		if c.Object != "chat.completion.chunk" || c.Model != "qwen3-30b" || c.ID == "" {
			t.Errorf("unexpected chunk metadata: %+v", c)
		}
		if c.Usage != nil {
			finalUsage = c.Usage
		}
		for _, ch := range c.Choices {
			if v, ok := ch.Delta["content"].(string); ok {
				content.WriteString(v)
			}
			if v, ok := ch.Delta["reasoning_content"].(string); ok {
				reasoning.WriteString(v)
			}
			if ch.FinishReason != nil && *ch.FinishReason != "" {
				finishReason = *ch.FinishReason
			}
		}
	}
	if !done {
		t.Error("stream did not end with [DONE]")
	}
	if content.String() != "Cześć!" {
		t.Errorf("content = %q", content.String())
	}
	if reasoning.String() != "myślę " {
		t.Errorf("reasoning = %q", reasoning.String())
	}
	if finishReason != "stop" {
		t.Errorf("finish_reason = %q", finishReason)
	}
	if finalUsage == nil || finalUsage.PromptTokens != 11 || finalUsage.CompletionTokens != 7 {
		t.Errorf("final usage = %+v", finalUsage)
	}

	rows, err := env.app.Store.UsageSummary(context.Background(), time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Requests != 1 || rows[0].Errors != 0 {
		t.Errorf("unexpected usage summary: %+v", rows)
	}
}

func TestChatValidation(t *testing.T) {
	env := newTestEnv(t, "keys")

	cases := []struct {
		name       string
		body       map[string]any
		wantStatus int
		wantCode   string
	}{
		{
			name:       "unknown model",
			body:       map[string]any{"model": "nope", "messages": []map[string]string{{"role": "user", "content": "hi"}}},
			wantStatus: http.StatusNotFound,
			wantCode:   "model_not_found",
		},
		{
			name:       "invalid thinking mode",
			body:       map[string]any{"model": "qwen3-30b", "messages": []map[string]string{{"role": "user", "content": "hi"}}, "thinking": "extreme"},
			wantStatus: http.StatusBadRequest,
			wantCode:   "invalid_thinking_mode",
		},
		{
			name:       "invalid reasoning effort",
			body:       map[string]any{"model": "qwen3-30b", "messages": []map[string]string{{"role": "user", "content": "hi"}}, "reasoning_effort": "turbo"},
			wantStatus: http.StatusBadRequest,
			wantCode:   "invalid_thinking_mode",
		},
		{
			name:       "missing messages",
			body:       map[string]any{"model": "qwen3-30b"},
			wantStatus: http.StatusBadRequest,
			wantCode:   "invalid_request",
		},
		{
			name:       "bad role",
			body:       map[string]any{"model": "qwen3-30b", "messages": []map[string]string{{"role": "wizard", "content": "hi"}}},
			wantStatus: http.StatusBadRequest,
			wantCode:   "invalid_request",
		},
		{
			name:       "missing model",
			body:       map[string]any{"messages": []map[string]string{{"role": "user", "content": "hi"}}},
			wantStatus: http.StatusBadRequest,
			wantCode:   "invalid_request",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp, data := env.do(t, http.MethodPost, "/v1/chat/completions", env.token, tc.body)
			if resp.StatusCode != tc.wantStatus {
				t.Fatalf("status = %d, want %d: %s", resp.StatusCode, tc.wantStatus, data)
			}
			if e := decodeErrorBody(t, data); e.Code != tc.wantCode {
				t.Errorf("code = %q, want %q", e.Code, tc.wantCode)
			}
		})
	}
}

func TestChatUpstreamError(t *testing.T) {
	env := newTestEnv(t, "keys")
	env.upstream.setStatus(http.StatusNotFound)

	resp, data := env.do(t, http.MethodPost, "/v1/chat/completions", env.token, map[string]any{
		"model":    "qwen3-30b",
		"messages": []map[string]string{{"role": "user", "content": "hej"}},
	})
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("status = %d, want 404: %s", resp.StatusCode, data)
	}
	if e := decodeErrorBody(t, data); e.Code != "model_not_found" {
		t.Errorf("code = %q", e.Code)
	}

	rows, err := env.app.Store.UsageSummary(context.Background(), time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Requests != 1 || rows[0].Errors != 1 {
		t.Errorf("unexpected usage summary: %+v", rows)
	}
}

func TestOpenAuthMode(t *testing.T) {
	env := newTestEnv(t, "open")

	resp, data := env.do(t, http.MethodGet, "/v1/models", "", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d: %s", resp.StatusCode, data)
	}
	resp, data = env.do(t, http.MethodPost, "/v1/chat/completions", "", map[string]any{
		"model":    "qwen3-30b",
		"messages": []map[string]string{{"role": "user", "content": "hej"}},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("chat failed: %d %s", resp.StatusCode, data)
	}
	rows, err := env.app.Store.UsageSummary(context.Background(), time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Requests != 1 {
		t.Errorf("usage should be recorded in open mode too: %+v", rows)
	}
}

func TestReadyz(t *testing.T) {
	env := newTestEnv(t, "keys")
	resp, data := env.do(t, http.MethodGet, "/readyz", "", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d: %s", resp.StatusCode, data)
	}
	if !strings.Contains(string(data), `"status":"ok"`) {
		t.Errorf("unexpected readyz body: %s", data)
	}
}

func TestCustomModelAPI(t *testing.T) {
	env := newTestEnv(t, "keys")
	admin := env.createKey(t, auth.ScopeAdmin)

	createBody := map[string]any{
		"id":           "cactus-xt",
		"display_name": "Cactus XT",
		"based_on":     "qwen3-30b",
		"generation":   map[string]any{"temperature": 0.6, "top_p": 0.9, "max_tokens": 123},
		"thinking": map[string]any{
			"default": "high",
			"modes": map[string]any{
				"off":  map[string]any{"param": "think", "value": false},
				"high": map[string]any{"param": "think", "value": "high"},
			},
		},
	}

	resp, data := env.do(t, http.MethodPost, "/v1/tokenizer/models", env.token, createBody)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("create without admin scope: status = %d: %s", resp.StatusCode, data)
	}

	resp, data = env.do(t, http.MethodPost, "/v1/tokenizer/models", admin, createBody)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create: status = %d: %s", resp.StatusCode, data)
	}
	var created catalog.Info
	if err := json.Unmarshal(data, &created); err != nil {
		t.Fatalf("decode created model: %v", err)
	}
	if created.ID != "cactus-xt" || created.BasedOn != "qwen3-30b" || created.DisplayName != "Cactus XT" ||
		created.Provider != "local-ollama" || created.ContextWindow != 32768 || created.MaxOutputTokens != 8192 {
		t.Errorf("unexpected created info: %+v", created)
	}
	if created.Thinking == nil || created.Thinking.Default != "high" ||
		strings.Join(created.Thinking.Modes, ",") != "off,high" {
		t.Errorf("unexpected thinking info: %+v", created.Thinking)
	}
	if strings.Join(created.Capabilities, ",") != "chat" {
		t.Errorf("capabilities = %v", created.Capabilities)
	}

	resp, data = env.do(t, http.MethodGet, "/v1/tokenizer/catalog", env.token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("catalog: status = %d: %s", resp.StatusCode, data)
	}
	var list struct {
		Data []catalog.Info `json:"data"`
	}
	if err := json.Unmarshal(data, &list); err != nil {
		t.Fatalf("decode catalog: %v", err)
	}
	if len(list.Data) != 2 {
		t.Fatalf("catalog has %d models, want 2: %+v", len(list.Data), list.Data)
	}
	found := false
	for _, m := range list.Data {
		if m.ID == "cactus-xt" && m.BasedOn == "qwen3-30b" && m.ContextWindow == 32768 {
			found = true
		}
	}
	if !found {
		t.Errorf("catalog does not expose the derived model with resolved metadata: %+v", list.Data)
	}

	// Chat uses the base upstream model, the derived generation defaults and thinking mode.
	resp, data = env.do(t, http.MethodPost, "/v1/chat/completions", env.token, map[string]any{
		"model":    "cactus-xt",
		"messages": []map[string]string{{"role": "user", "content": "hej"}},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("chat derived: status = %d: %s", resp.StatusCode, data)
	}
	upstream := env.upstream.lastRequestBody()
	if upstream["model"] != "qwen3:30b" {
		t.Errorf("upstream model = %v, want qwen3:30b", upstream["model"])
	}
	if upstream["think"] != "high" {
		t.Errorf("upstream think = %v, want high", upstream["think"])
	}
	opts, _ := upstream["options"].(map[string]any)
	if opts["temperature"] != 0.6 || opts["top_p"] != 0.9 || opts["num_predict"] != float64(123) {
		t.Errorf("unexpected default upstream options: %v", opts)
	}

	// Explicit request values win over the derived defaults.
	resp, data = env.do(t, http.MethodPost, "/v1/chat/completions", env.token, map[string]any{
		"model":       "cactus-xt",
		"messages":    []map[string]string{{"role": "user", "content": "hej"}},
		"temperature": 0.1,
		"max_tokens":  50,
		"thinking":    "off",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("chat derived explicit: status = %d: %s", resp.StatusCode, data)
	}
	upstream = env.upstream.lastRequestBody()
	if upstream["think"] != false {
		t.Errorf("upstream think = %v, want false", upstream["think"])
	}
	opts, _ = upstream["options"].(map[string]any)
	if opts["temperature"] != 0.1 || opts["top_p"] != 0.9 || opts["num_predict"] != float64(50) {
		t.Errorf("explicit values should override defaults: %v", opts)
	}

	// PATCH replaces the overrides.
	resp, data = env.do(t, http.MethodPatch, "/v1/tokenizer/models/cactus-xt", admin, map[string]any{
		"based_on":     "qwen3-30b",
		"display_name": "Cactus XT v2",
		"generation":   map[string]any{"temperature": 0.7},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("update: status = %d: %s", resp.StatusCode, data)
	}
	var updated catalog.Info
	if err := json.Unmarshal(data, &updated); err != nil {
		t.Fatalf("decode updated model: %v", err)
	}
	if updated.DisplayName != "Cactus XT v2" || updated.Thinking == nil || updated.Thinking.Default != "medium" {
		t.Errorf("unexpected updated info: %+v", updated)
	}
	resp, data = env.do(t, http.MethodPatch, "/v1/tokenizer/models/cactus-xt", admin, map[string]any{
		"id":       "other",
		"based_on": "qwen3-30b",
	})
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("update with mismatched id: status = %d: %s", resp.StatusCode, data)
	}
	resp, _ = env.do(t, http.MethodPost, "/v1/chat/completions", env.token, map[string]any{
		"model":    "cactus-xt",
		"messages": []map[string]string{{"role": "user", "content": "hej"}},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("chat after update failed: %d", resp.StatusCode)
	}
	upstream = env.upstream.lastRequestBody()
	if upstream["think"] != "medium" {
		t.Errorf("updated model should inherit base thinking: %v", upstream["think"])
	}
	opts, _ = upstream["options"].(map[string]any)
	if opts["temperature"] != 0.7 || opts["top_p"] != nil || opts["num_predict"] != nil {
		t.Errorf("updated generation defaults = %v", opts)
	}

	// Derived custom models (chains) and delete protection.
	resp, data = env.do(t, http.MethodPost, "/v1/tokenizer/models", admin, map[string]any{
		"id":       "cactus-mini",
		"based_on": "cactus-xt",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create chained: status = %d: %s", resp.StatusCode, data)
	}
	resp, data = env.do(t, http.MethodDelete, "/v1/tokenizer/models/cactus-xt", admin, nil)
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("delete base in use: status = %d: %s", resp.StatusCode, data)
	}
	if e := decodeErrorBody(t, data); e.Code != "model_in_use" {
		t.Errorf("error code = %q, want model_in_use", e.Code)
	}

	// Validation and protection of config models.
	resp, data = env.do(t, http.MethodPost, "/v1/tokenizer/models", admin, map[string]any{
		"id":       "qwen3-30b",
		"based_on": "qwen3-30b",
	})
	if resp.StatusCode != http.StatusConflict {
		t.Errorf("id collision: status = %d: %s", resp.StatusCode, data)
	}
	if e := decodeErrorBody(t, data); e.Code != "model_exists" {
		t.Errorf("error code = %q, want model_exists", e.Code)
	}
	resp, data = env.do(t, http.MethodPost, "/v1/tokenizer/models", admin, map[string]any{
		"id":       "bad",
		"based_on": "nope",
	})
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("unknown base: status = %d: %s", resp.StatusCode, data)
	}
	if e := decodeErrorBody(t, data); e.Code != "invalid_model" {
		t.Errorf("error code = %q, want invalid_model", e.Code)
	}
	resp, data = env.do(t, http.MethodPost, "/v1/tokenizer/models", admin, map[string]any{"id": "bad"})
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("missing based_on: status = %d: %s", resp.StatusCode, data)
	}
	resp, data = env.do(t, http.MethodPatch, "/v1/tokenizer/models/qwen3-30b", admin, map[string]any{
		"based_on": "qwen3-30b",
	})
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("update config model: status = %d: %s", resp.StatusCode, data)
	}
	if e := decodeErrorBody(t, data); e.Code != "not_custom_model" {
		t.Errorf("error code = %q, want not_custom_model", e.Code)
	}
	resp, data = env.do(t, http.MethodDelete, "/v1/tokenizer/models/qwen3-30b", admin, nil)
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("delete config model: status = %d: %s", resp.StatusCode, data)
	}
	resp, data = env.do(t, http.MethodDelete, "/v1/tokenizer/models/nope", admin, nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("delete missing model: status = %d: %s", resp.StatusCode, data)
	}

	// Custom models are persisted across restarts.
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	rebuilt, err := app.Build(env.cfg, logger)
	if err != nil {
		t.Fatalf("rebuild app: %v", err)
	}
	defer rebuilt.Close()
	m, ok := rebuilt.Catalog.Get("cactus-xt")
	if !ok || m.BasedOn != "qwen3-30b" || m.DisplayName != "Cactus XT v2" {
		t.Errorf("custom model not restored after restart: %+v, ok=%v", m, ok)
	}
	if _, ok := rebuilt.Catalog.Get("cactus-mini"); !ok {
		t.Error("chained custom model not restored after restart")
	}

	resp, data = env.do(t, http.MethodDelete, "/v1/tokenizer/models/cactus-mini", admin, nil)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("delete child: status = %d: %s", resp.StatusCode, data)
	}
	resp, data = env.do(t, http.MethodDelete, "/v1/tokenizer/models/cactus-xt", admin, nil)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("delete custom: status = %d: %s", resp.StatusCode, data)
	}
	resp, data = env.do(t, http.MethodGet, "/v1/tokenizer/catalog/cactus-xt", env.token, nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("deleted model should be gone: status = %d: %s", resp.StatusCode, data)
	}

	rebuilt.Close()
	rebuilt2, err := app.Build(env.cfg, logger)
	if err != nil {
		t.Fatalf("rebuild app after delete: %v", err)
	}
	defer rebuilt2.Close()
	if _, ok := rebuilt2.Catalog.Get("cactus-xt"); ok {
		t.Error("deleted custom model came back after restart")
	}
}

func upstreamChatMessages(t *testing.T, body map[string]any) []map[string]string {
	t.Helper()
	raw, ok := body["messages"].([]any)
	if !ok {
		t.Fatalf("upstream body has no messages array: %v", body)
	}
	out := make([]map[string]string, 0, len(raw))
	for _, item := range raw {
		obj, ok := item.(map[string]any)
		if !ok {
			t.Fatalf("unexpected message entry: %#v", item)
		}
		role, _ := obj["role"].(string)
		content, _ := obj["content"].(string)
		out = append(out, map[string]string{"role": role, "content": content})
	}
	return out
}

func TestSystemPrompts(t *testing.T) {
	env := newTestEnvWithConfig(t, "keys", func(cfg *config.Config) {
		cfg.SystemPrompt = "Jesteś {{display_name}} ({{model_id}}). Data: {{date}} {{time}}."
		cfg.Models = append(cfg.Models,
			config.ModelConfig{ID: "own-prompt", BasedOn: "qwen3-30b", DisplayName: "Own", SystemPrompt: strPtr("Modelowy prompt.")},
			config.ModelConfig{ID: "no-global", BasedOn: "qwen3-30b", InheritSystemPrompt: boolPtr(false)},
			config.ModelConfig{ID: "no-global-own", BasedOn: "qwen3-30b", InheritSystemPrompt: boolPtr(false), SystemPrompt: strPtr("Tylko modelowy.")},
			config.ModelConfig{ID: "derived", BasedOn: "own-prompt"},
		)
	})

	chat := func(t *testing.T, body map[string]any) []map[string]string {
		t.Helper()
		resp, data := env.do(t, http.MethodPost, "/v1/chat/completions", env.token, body)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("chat failed: %d %s", resp.StatusCode, data)
		}
		return upstreamChatMessages(t, env.upstream.lastRequestBody())
	}

	// Global-only setup: the expanded global prompt comes first, client system
	// messages keep their original order after it.
	msgs := chat(t, map[string]any{
		"model": "qwen3-30b",
		"messages": []map[string]string{
			{"role": "system", "content": "Klient 1"},
			{"role": "user", "content": "hej"},
			{"role": "system", "content": "Klient 2"},
		},
	})
	if len(msgs) != 4 {
		t.Fatalf("messages = %v, want 4 entries", msgs)
	}
	if msgs[0]["role"] != "system" {
		t.Errorf("msg[0] role = %q, want system", msgs[0]["role"])
	}
	const prefix = "Jesteś Qwen3 30B (qwen3-30b). Data: "
	if !strings.HasPrefix(msgs[0]["content"], prefix) {
		t.Errorf("global prompt not expanded: %q", msgs[0]["content"])
	}
	dateTime := strings.TrimSuffix(strings.TrimPrefix(msgs[0]["content"], prefix), ".")
	if _, err := time.Parse("2006-01-02 15:04", dateTime); err != nil {
		t.Errorf("date/time placeholders not expanded: %q", dateTime)
	}
	wantClient := []map[string]string{
		{"role": "system", "content": "Klient 1"},
		{"role": "user", "content": "hej"},
		{"role": "system", "content": "Klient 2"},
	}
	for i, want := range wantClient {
		got := msgs[i+1]
		if got["role"] != want["role"] || got["content"] != want["content"] {
			t.Errorf("msgs[%d] = %v, want %v", i+1, got, want)
		}
	}

	// Global + model prompt are combined in order.
	msgs = chat(t, map[string]any{
		"model":    "own-prompt",
		"messages": []map[string]string{{"role": "user", "content": "hej"}},
	})
	if len(msgs) != 2 {
		t.Fatalf("own-prompt messages = %v, want 2 entries", msgs)
	}
	if !strings.HasPrefix(msgs[0]["content"], "Jesteś Own (own-prompt). Data: ") ||
		!strings.HasSuffix(msgs[0]["content"], "\n\nModelowy prompt.") {
		t.Errorf("combined prompt = %q", msgs[0]["content"])
	}

	// inherit_system_prompt: false drops the global prompt.
	msgs = chat(t, map[string]any{
		"model":    "no-global",
		"messages": []map[string]string{{"role": "user", "content": "hej"}},
	})
	if len(msgs) != 1 || msgs[0]["role"] != "user" || msgs[0]["content"] != "hej" {
		t.Errorf("no-global messages = %v, want only the client message", msgs)
	}

	// inherit_system_prompt: false keeps the model's own prompt.
	msgs = chat(t, map[string]any{
		"model":    "no-global-own",
		"messages": []map[string]string{{"role": "user", "content": "hej"}},
	})
	if len(msgs) != 2 || msgs[0]["content"] != "Tylko modelowy." {
		t.Errorf("no-global-own messages = %v", msgs)
	}

	// A derived model inherits its base model's prompt.
	msgs = chat(t, map[string]any{
		"model":    "derived",
		"messages": []map[string]string{{"role": "user", "content": "hej"}},
	})
	if len(msgs) != 2 {
		t.Fatalf("derived messages = %v, want 2 entries", msgs)
	}
	if !strings.HasPrefix(msgs[0]["content"], "Jesteś derived (derived). Data: ") ||
		!strings.HasSuffix(msgs[0]["content"], "\n\nModelowy prompt.") {
		t.Errorf("derived prompt = %q", msgs[0]["content"])
	}

	// skip_default_system_prompt sends the client messages unchanged.
	msgs = chat(t, map[string]any{
		"model": "own-prompt",
		"messages": []map[string]string{
			{"role": "system", "content": "Klient"},
			{"role": "user", "content": "hej"},
		},
		"skip_default_system_prompt": true,
	})
	if len(msgs) != 2 || msgs[0]["role"] != "system" || msgs[0]["content"] != "Klient" ||
		msgs[1]["role"] != "user" || msgs[1]["content"] != "hej" {
		t.Errorf("skipped prompt messages = %v, want unchanged client messages", msgs)
	}

	// The catalog reports whether a prompt is active without exposing its text.
	resp, data := env.do(t, http.MethodGet, "/v1/tokenizer/catalog", env.token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("catalog: status = %d: %s", resp.StatusCode, data)
	}
	var list struct {
		Data []catalog.Info `json:"data"`
	}
	if err := json.Unmarshal(data, &list); err != nil {
		t.Fatalf("decode catalog: %v", err)
	}
	wantFlags := map[string]bool{
		"qwen3-30b":     true,
		"own-prompt":    true,
		"no-global":     false,
		"no-global-own": true,
		"derived":       true,
	}
	for _, m := range list.Data {
		want, ok := wantFlags[m.ID]
		if !ok {
			continue
		}
		if m.HasSystemPrompt != want {
			t.Errorf("model %q has_system_prompt = %v, want %v", m.ID, m.HasSystemPrompt, want)
		}
	}
	if strings.Contains(string(data), "Modelowy prompt.") || strings.Contains(string(data), "Jesteś Qwen3 30B") {
		t.Error("catalog must not expose system prompt text")
	}

	// Without a global prompt only models with their own prompt report one.
	env2 := newTestEnvWithConfig(t, "keys", func(cfg *config.Config) {
		cfg.Models = append(cfg.Models,
			config.ModelConfig{ID: "own-prompt", BasedOn: "qwen3-30b", SystemPrompt: strPtr("Modelowy.")},
			config.ModelConfig{ID: "derived", BasedOn: "own-prompt"},
		)
	})
	resp, data = env2.do(t, http.MethodGet, "/v1/tokenizer/catalog", env2.token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("catalog: status = %d: %s", resp.StatusCode, data)
	}
	var list2 struct {
		Data []catalog.Info `json:"data"`
	}
	if err := json.Unmarshal(data, &list2); err != nil {
		t.Fatalf("decode catalog: %v", err)
	}
	wantFlags2 := map[string]bool{"qwen3-30b": false, "own-prompt": true, "derived": true}
	for _, m := range list2.Data {
		if want, ok := wantFlags2[m.ID]; ok && m.HasSystemPrompt != want {
			t.Errorf("model %q has_system_prompt = %v, want %v", m.ID, m.HasSystemPrompt, want)
		}
	}
	resp, data = env2.do(t, http.MethodPost, "/v1/chat/completions", env2.token, map[string]any{
		"model":    "qwen3-30b",
		"messages": []map[string]string{{"role": "user", "content": "hej"}},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("chat without prompts failed: %d %s", resp.StatusCode, data)
	}
	msgs = upstreamChatMessages(t, env2.upstream.lastRequestBody())
	if len(msgs) != 1 || msgs[0]["role"] != "user" || msgs[0]["content"] != "hej" {
		t.Errorf("messages without prompts = %v, want only the client message", msgs)
	}
}
