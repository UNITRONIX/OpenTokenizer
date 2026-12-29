package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/UNITRONIX/OpenTokenizer/internal/app"
	"github.com/UNITRONIX/OpenTokenizer/internal/auth"
	"github.com/UNITRONIX/OpenTokenizer/internal/config"
)

type fixtureEchoArgs struct {
	Text string `json:"text" jsonschema:"text to echo"`
}

type fixtureSleepArgs struct {
	Ms int `json:"ms" jsonschema:"milliseconds to sleep"`
}

func newAPIFixtureServer() *sdk.Server {
	srv := sdk.NewServer(&sdk.Implementation{Name: "fixture", Version: "1.0.0"}, nil)
	sdk.AddTool(srv, &sdk.Tool{Name: "echo", Description: "Echoes text"}, func(_ context.Context, _ *sdk.CallToolRequest, in fixtureEchoArgs) (*sdk.CallToolResult, any, error) {
		return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: "echo: " + in.Text}}}, nil, nil
	})
	sdk.AddTool(srv, &sdk.Tool{Name: "hidden", Description: "Not in the allow-list"}, func(_ context.Context, _ *sdk.CallToolRequest, in fixtureEchoArgs) (*sdk.CallToolResult, any, error) {
		return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: in.Text}}}, nil, nil
	})
	sdk.AddTool(srv, &sdk.Tool{Name: "fail", Description: "Fails"}, func(_ context.Context, _ *sdk.CallToolRequest, _ fixtureEchoArgs) (*sdk.CallToolResult, any, error) {
		return nil, nil, fmt.Errorf("boom failure")
	})
	sdk.AddTool(srv, &sdk.Tool{Name: "slow", Description: "Sleeps"}, func(ctx context.Context, _ *sdk.CallToolRequest, in fixtureSleepArgs) (*sdk.CallToolResult, any, error) {
		select {
		case <-time.After(time.Duration(in.Ms) * time.Millisecond):
			return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: "slow done"}}}, nil, nil
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		}
	})
	return srv
}

func TestMain(m *testing.M) {
	if os.Getenv("OT_API_TEST_MCP_STDIO") == "1" {
		if err := newAPIFixtureServer().Run(context.Background(), &sdk.StdioTransport{}); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func newAPIMCPHTTP(t *testing.T) *httptest.Server {
	t.Helper()
	handler := sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server {
		return newAPIFixtureServer()
	}, nil)
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return srv
}

type scriptedUpstream struct {
	server *httptest.Server

	mu      sync.Mutex
	bodies  []map[string]any
	scripts []string
}

func newScriptedUpstream(t *testing.T, scripts ...string) *scriptedUpstream {
	t.Helper()
	u := &scriptedUpstream{scripts: scripts}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/tags", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"models":[{"name":"qwen3:30b"}]}`)
	})
	mux.HandleFunc("/api/chat", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var parsed map[string]any
		_ = json.Unmarshal(body, &parsed)
		u.mu.Lock()
		u.bodies = append(u.bodies, parsed)
		idx := len(u.bodies) - 1
		var script string
		switch {
		case idx < len(u.scripts):
			script = u.scripts[idx]
		case len(u.scripts) > 0:
			script = u.scripts[len(u.scripts)-1]
		default:
			script = ollamaTextScript("ok", 1, 1)
		}
		u.mu.Unlock()
		w.Header().Set("Content-Type", "application/x-ndjson")
		flusher := w.(http.Flusher)
		for _, line := range strings.Split(strings.TrimSpace(script), "\n") {
			io.WriteString(w, line+"\n")
			flusher.Flush()
		}
	})
	u.server = httptest.NewServer(mux)
	t.Cleanup(u.server.Close)
	return u
}

func (u *scriptedUpstream) snapshotBodies() []map[string]any {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]map[string]any(nil), u.bodies...)
}

func ollamaToolCallScript(tool, argsJSON string, promptTokens, completionTokens int) string {
	return fmt.Sprintf(`{"message":{"role":"assistant","content":"","tool_calls":[{"function":{"name":%q,"arguments":%s}}]},"done":false}
{"message":{"role":"assistant","content":""},"done":true,"done_reason":"stop","prompt_eval_count":%d,"eval_count":%d}`,
		tool, argsJSON, promptTokens, completionTokens)
}

func ollamaTextAndToolCallScript(text, tool, argsJSON string, promptTokens, completionTokens int) string {
	encoded, _ := json.Marshal(text)
	return fmt.Sprintf(`{"message":{"role":"assistant","content":%s,"tool_calls":[{"function":{"name":%q,"arguments":%s}}]},"done":false}
{"message":{"role":"assistant","content":""},"done":true,"done_reason":"stop","prompt_eval_count":%d,"eval_count":%d}`,
		encoded, tool, argsJSON, promptTokens, completionTokens)
}

func ollamaTextScript(text string, promptTokens, completionTokens int) string {
	encoded, _ := json.Marshal(text)
	return fmt.Sprintf(`{"message":{"role":"assistant","content":%s},"done":false}
{"message":{"role":"assistant","content":""},"done":true,"done_reason":"stop","prompt_eval_count":%d,"eval_count":%d}`,
		encoded, promptTokens, completionTokens)
}

type toolTestEnv struct {
	api      *httptest.Server
	upstream *scriptedUpstream
	app      *app.App
	cfg      *config.Config
	token    string
}

func newToolTestEnv(t *testing.T, customize func(*config.Config), scripts ...string) *toolTestEnv {
	t.Helper()
	up := newScriptedUpstream(t, scripts...)
	cfg := &config.Config{
		Server: config.ServerConfig{
			Listen:         "127.0.0.1:0",
			RequestTimeout: config.Duration{Duration: 30 * time.Second},
		},
		Auth:              config.AuthConfig{Mode: "keys"},
		Storage:           config.StorageConfig{Driver: "sqlite", Path: filepath.Join(t.TempDir(), "test.db")},
		MaxToolIterations: config.DefaultMaxToolIterations,
		Providers: []config.ProviderConfig{
			{Name: "local-ollama", Type: "ollama", URL: up.server.URL},
		},
		Models: []config.ModelConfig{{
			ID:              "qwen3-30b",
			DisplayName:     "Qwen3 30B",
			Provider:        "local-ollama",
			UpstreamModel:   "qwen3:30b",
			ContextWindow:   32768,
			MaxOutputTokens: 8192,
			Capabilities:    []string{"chat", "tools"},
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

	plain, prefix, hash, err := auth.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Store.CreateKey(context.Background(), "test-key", prefix, hash,
		[]string{auth.ScopeChat, auth.ScopeModelsRead}, 0); err != nil {
		t.Fatal(err)
	}
	return &toolTestEnv{api: apiSrv, upstream: up, app: a, cfg: cfg, token: plain}
}

func (e *toolTestEnv) do(t *testing.T, method, path string, body any) (*http.Response, []byte) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return e.doContext(t, ctx, method, path, body)
}

func (e *toolTestEnv) doContext(t *testing.T, ctx context.Context, method, path string, body any) (*http.Response, []byte) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		payload, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		reader = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, e.api.URL+path, reader)
	if err != nil {
		t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Authorization", "Bearer "+e.token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, nil
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return resp, nil
	}
	return resp, data
}

func parseSSEEvents(t *testing.T, data []byte) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if payload == "" || payload == "[DONE]" {
			continue
		}
		var ev map[string]any
		if err := json.Unmarshal([]byte(payload), &ev); err != nil {
			t.Fatalf("invalid SSE payload %q: %v", payload, err)
		}
		out = append(out, ev)
	}
	return out
}

func TestChatMCPToolLoopNonStream(t *testing.T) {
	mcpSrv := newAPIMCPHTTP(t)
	env := newToolTestEnv(t, func(cfg *config.Config) {
		cfg.MCPServers = []config.MCPServerConfig{{
			Name:        "web",
			Description: "Web tools",
			Transport:   "http",
			URL:         mcpSrv.URL,
			Timeout:     config.Duration{Duration: 5 * time.Second},
			Tools:       []string{"echo"},
		}}
	},
		ollamaToolCallScript("mcp__web__echo", `{"text":"koty"}`, 10, 5),
		ollamaTextScript("Znaleziono: echo: koty", 12, 7),
	)

	resp, data := env.do(t, http.MethodPost, "/v1/chat/completions", map[string]any{
		"model":    "qwen3-30b",
		"messages": []map[string]string{{"role": "user", "content": "znajdź kota"}},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d: %s", resp.StatusCode, data)
	}
	var out chatCompletionResponse
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	choice := out.Choices[0]
	if choice.Message.Content != "Znaleziono: echo: koty" || choice.FinishReason != "stop" {
		t.Errorf("choice = %+v", choice)
	}
	if len(choice.Message.ToolCalls) != 0 {
		t.Errorf("MCP tool calls must be internal, got %+v", choice.Message.ToolCalls)
	}
	if out.Usage.PromptTokens != 22 || out.Usage.CompletionTokens != 12 || out.Usage.TotalTokens != 34 {
		t.Errorf("usage = %+v, want summed across iterations", out.Usage)
	}
	if len(out.ToolResults) != 1 {
		t.Fatalf("tool_results = %+v", out.ToolResults)
	}
	tr := out.ToolResults[0]
	if tr.Server != "web" || tr.Tool != "echo" || tr.Status != "ok" || tr.Result != "echo: koty" {
		t.Errorf("tool result = %+v", tr)
	}
	args, _ := tr.Arguments.(map[string]any)
	if args["text"] != "koty" {
		t.Errorf("tool arguments = %#v", tr.Arguments)
	}

	bodies := env.upstream.snapshotBodies()
	if len(bodies) != 2 {
		t.Fatalf("upstream calls = %d, want 2", len(bodies))
	}
	tools, _ := bodies[0]["tools"].([]any)
	if len(tools) != 1 {
		t.Fatalf("offered tools = %v, want only the allow-listed echo", bodies[0]["tools"])
	}
	fn := tools[0].(map[string]any)["function"].(map[string]any)
	if fn["name"] != "mcp__web__echo" {
		t.Errorf("offered tool name = %v", fn["name"])
	}
	msgs, _ := bodies[1]["messages"].([]any)
	if len(msgs) != 3 {
		t.Fatalf("second request messages = %d, want 3", len(msgs))
	}
	assistant := msgs[1].(map[string]any)
	tc := assistant["tool_calls"].([]any)[0].(map[string]any)
	if tc["function"].(map[string]any)["name"] != "mcp__web__echo" {
		t.Errorf("assistant tool call = %v", tc)
	}
	toolMsg := msgs[2].(map[string]any)
	if toolMsg["role"] != "tool" || toolMsg["content"] != "echo: koty" || toolMsg["tool_name"] != "mcp__web__echo" {
		t.Errorf("tool message = %v", toolMsg)
	}

	ctx := context.Background()
	rows, err := env.app.Store.ListToolCalls(ctx, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Server != "web" || rows[0].Tool != "echo" || rows[0].Status != "ok" ||
		rows[0].ModelID != "qwen3-30b" || rows[0].KeyName != "test-key" {
		t.Errorf("audit rows = %+v", rows)
	}
	summary, err := env.app.Store.UsageSummary(ctx, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if len(summary) != 1 || summary[0].Requests != 1 || summary[0].ToolCalls != 1 {
		t.Errorf("usage summary = %+v", summary)
	}
}

func TestChatMCPToolLoopStream(t *testing.T) {
	mcpSrv := newAPIMCPHTTP(t)
	scripts := []string{
		ollamaToolCallScript("mcp__web__echo", `{"text":"stream"}`, 10, 5),
		ollamaTextScript("wynik: echo: stream", 12, 7),
	}
	customize := func(cfg *config.Config) {
		cfg.MCPServers = []config.MCPServerConfig{{
			Name:      "web",
			Transport: "http",
			URL:       mcpSrv.URL,
			Timeout:   config.Duration{Duration: 5 * time.Second},
		}}
	}
	env := newToolTestEnv(t, customize, scripts...)

	resp, data := env.do(t, http.MethodPost, "/v1/chat/completions", map[string]any{
		"model":          "qwen3-30b",
		"messages":       []map[string]string{{"role": "user", "content": "hej"}},
		"stream":         true,
		"stream_options": map[string]any{"include_usage": true, "include_tool_events": true},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d: %s", resp.StatusCode, data)
	}
	events := parseSSEEvents(t, data)
	var (
		content       strings.Builder
		eventTypes    []string
		finishReason  string
		sawToolDeltas bool
		usage         *usagePayload
	)
	for _, ev := range events {
		if ev["object"] == "tokenizer.tool_event" {
			eventTypes = append(eventTypes, ev["type"].(string))
			if ev["server"] != "web" || ev["tool"] != "echo" {
				t.Errorf("bad tool event: %v", ev)
			}
			if ev["type"] == "tool_result" && ev["result"] != "echo: stream" {
				t.Errorf("tool_result payload = %v", ev)
			}
			continue
		}
		if ev["object"] != "chat.completion.chunk" {
			continue
		}
		if u, ok := ev["usage"].(map[string]any); ok {
			up := usagePayload{PromptTokens: int(u["prompt_tokens"].(float64)), CompletionTokens: int(u["completion_tokens"].(float64))}
			usage = &up
		}
		choices, _ := ev["choices"].([]any)
		if len(choices) == 0 {
			continue
		}
		choice := choices[0].(map[string]any)
		if fr, _ := choice["finish_reason"].(string); fr != "" {
			finishReason = fr
		}
		delta, _ := choice["delta"].(map[string]any)
		if c, _ := delta["content"].(string); c != "" {
			content.WriteString(c)
		}
		if _, ok := delta["tool_calls"]; ok {
			sawToolDeltas = true
		}
	}
	if content.String() != "wynik: echo: stream" {
		t.Errorf("streamed content = %q", content.String())
	}
	if strings.Join(eventTypes, ",") != "tool_call_start,tool_result" {
		t.Errorf("tool event types = %v", eventTypes)
	}
	if sawToolDeltas {
		t.Error("MCP tool calls should not be exposed as delta.tool_calls")
	}
	if finishReason != "stop" {
		t.Errorf("finish_reason = %q", finishReason)
	}
	if usage == nil || usage.PromptTokens != 22 || usage.CompletionTokens != 12 {
		t.Errorf("usage chunk = %+v", usage)
	}

	// Without include_tool_events no tokenizer.tool_event chunks are emitted.
	envNoEvents := newToolTestEnv(t, customize, scripts...)
	resp, data = envNoEvents.do(t, http.MethodPost, "/v1/chat/completions", map[string]any{
		"model":    "qwen3-30b",
		"messages": []map[string]string{{"role": "user", "content": "hej"}},
		"stream":   true,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d: %s", resp.StatusCode, data)
	}
	for _, ev := range parseSSEEvents(t, data) {
		if ev["object"] == "tokenizer.tool_event" {
			t.Errorf("unexpected tool event without include_tool_events: %v", ev)
		}
	}
}

func TestChatMCPStdioTransport(t *testing.T) {
	env := newToolTestEnv(t, func(cfg *config.Config) {
		cfg.MCPServers = []config.MCPServerConfig{{
			Name:      "local",
			Transport: "stdio",
			Command:   os.Args[0],
			Args:      []string{"-test.run=^$"},
			Env:       map[string]string{"OT_API_TEST_MCP_STDIO": "1"},
			Timeout:   config.Duration{Duration: 10 * time.Second},
			Tools:     []string{"*"},
		}}
	},
		ollamaToolCallScript("mcp__local__echo", `{"text":"stdio"}`, 3, 2),
		ollamaTextScript("wynik: echo: stdio", 4, 3),
	)

	resp, data := env.do(t, http.MethodPost, "/v1/chat/completions", map[string]any{
		"model":    "qwen3-30b",
		"messages": []map[string]string{{"role": "user", "content": "hej"}},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d: %s", resp.StatusCode, data)
	}
	var out chatCompletionResponse
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatal(err)
	}
	if out.Choices[0].Message.Content != "wynik: echo: stdio" {
		t.Errorf("content = %q", out.Choices[0].Message.Content)
	}
	if len(out.ToolResults) != 1 || out.ToolResults[0].Server != "local" || out.ToolResults[0].Result != "echo: stdio" {
		t.Errorf("tool_results = %+v", out.ToolResults)
	}
}

func TestChatMCPIterationLimit(t *testing.T) {
	mcpSrv := newAPIMCPHTTP(t)
	customize := func(cfg *config.Config) {
		cfg.MaxToolIterations = 2
		cfg.MCPServers = []config.MCPServerConfig{{
			Name:      "web",
			Transport: "http",
			URL:       mcpSrv.URL,
			Tools:     []string{"echo"},
		}}
	}

	t.Run("error when no text", func(t *testing.T) {
		env := newToolTestEnv(t, customize,
			ollamaToolCallScript("mcp__web__echo", `{"text":"1"}`, 1, 1),
			ollamaToolCallScript("mcp__web__echo", `{"text":"2"}`, 1, 1),
			ollamaTextScript("never", 1, 1),
		)
		resp, data := env.do(t, http.MethodPost, "/v1/chat/completions", map[string]any{
			"model":    "qwen3-30b",
			"messages": []map[string]string{{"role": "user", "content": "hej"}},
		})
		if resp.StatusCode != http.StatusBadGateway {
			t.Fatalf("status = %d, want 502: %s", resp.StatusCode, data)
		}
		if e := decodeErrorBody(t, data); e.Code != "tool_iteration_limit" {
			t.Errorf("error code = %q", e.Code)
		}
		if bodies := env.upstream.snapshotBodies(); len(bodies) != 2 {
			t.Errorf("upstream calls = %d, want 2", len(bodies))
		}
		rows, err := env.app.Store.ListToolCalls(context.Background(), time.Time{})
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) != 1 {
			t.Errorf("audit rows = %d, want 1 (only the executed round)", len(rows))
		}
	})

	t.Run("returns last text at the limit", func(t *testing.T) {
		env := newToolTestEnv(t, customize,
			ollamaToolCallScript("mcp__web__echo", `{"text":"1"}`, 1, 1),
			ollamaTextAndToolCallScript("ostatnia odpowiedź", "mcp__web__echo", `{"text":"2"}`, 2, 2),
		)
		resp, data := env.do(t, http.MethodPost, "/v1/chat/completions", map[string]any{
			"model":    "qwen3-30b",
			"messages": []map[string]string{{"role": "user", "content": "hej"}},
		})
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status = %d: %s", resp.StatusCode, data)
		}
		var out chatCompletionResponse
		if err := json.Unmarshal(data, &out); err != nil {
			t.Fatal(err)
		}
		if out.Choices[0].Message.Content != "ostatnia odpowiedź" || out.Choices[0].FinishReason != "stop" {
			t.Errorf("choice = %+v", out.Choices[0])
		}
	})
}

func TestChatMCPToolErrors(t *testing.T) {
	mcpSrv := newAPIMCPHTTP(t)
	env := newToolTestEnv(t, func(cfg *config.Config) {
		cfg.MCPServers = []config.MCPServerConfig{{
			Name:      "web",
			Transport: "http",
			URL:       mcpSrv.URL,
			Timeout:   config.Duration{Duration: 200 * time.Millisecond},
			Tools:     []string{"fail", "slow"},
		}}
	},
		ollamaToolCallScript("mcp__web__fail", `{"text":"x"}`, 1, 1),
		ollamaToolCallScript("mcp__web__slow", `{"ms":2000}`, 1, 1),
		ollamaToolCallScript("mcp__web__missing", `{}`, 1, 1),
		ollamaTextScript("odzyskano", 1, 1),
	)

	resp, data := env.do(t, http.MethodPost, "/v1/chat/completions", map[string]any{
		"model":    "qwen3-30b",
		"messages": []map[string]string{{"role": "user", "content": "hej"}},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d: %s", resp.StatusCode, data)
	}
	var out chatCompletionResponse
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatal(err)
	}
	if out.Choices[0].Message.Content != "odzyskano" {
		t.Errorf("content = %q", out.Choices[0].Message.Content)
	}
	if len(out.ToolResults) != 3 {
		t.Fatalf("tool_results = %+v", out.ToolResults)
	}
	if out.ToolResults[0].Status != "error" || !strings.Contains(out.ToolResults[0].Error, "boom failure") {
		t.Errorf("fail result = %+v", out.ToolResults[0])
	}
	if out.ToolResults[1].Status != "timeout" {
		t.Errorf("slow result = %+v", out.ToolResults[1])
	}
	if out.ToolResults[2].Status != "error" || !strings.Contains(out.ToolResults[2].Error, "unknown tool") {
		t.Errorf("unknown result = %+v", out.ToolResults[2])
	}

	bodies := env.upstream.snapshotBodies()
	if len(bodies) != 4 {
		t.Fatalf("upstream calls = %d, want 4", len(bodies))
	}
	msgs := bodies[3]["messages"].([]any)
	var toolContents []string
	for _, raw := range msgs {
		m := raw.(map[string]any)
		if m["role"] == "tool" {
			toolContents = append(toolContents, m["content"].(string))
		}
	}
	if len(toolContents) != 3 {
		t.Fatalf("tool messages = %v", toolContents)
	}
	for _, content := range toolContents {
		if !strings.HasPrefix(content, "Error:") {
			t.Errorf("tool error result should be visible to the model, got %q", content)
		}
	}

	rows, err := env.app.Store.ListToolCalls(context.Background(), time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("audit rows = %+v", rows)
	}
	if rows[0].Status != "error" || rows[1].Status != "timeout" {
		t.Errorf("audit statuses = %q, %q", rows[0].Status, rows[1].Status)
	}
}

func TestChatClientToolPassThrough(t *testing.T) {
	clientTools := []map[string]any{{
		"type": "function",
		"function": map[string]any{
			"name":        "get_weather",
			"description": "Weather lookup",
			"parameters": map[string]any{
				"type":       "object",
				"properties": map[string]any{"city": map[string]any{"type": "string"}},
			},
		},
	}}
	callScript := `{"message":{"role":"assistant","content":"sprawdzam","tool_calls":[{"function":{"name":"get_weather","arguments":{"city":"Paryż"}}}]},"done":false}
{"message":{"role":"assistant","content":""},"done":true,"done_reason":"stop","prompt_eval_count":5,"eval_count":3}`

	env := newToolTestEnv(t, nil, callScript)
	resp, data := env.do(t, http.MethodPost, "/v1/chat/completions", map[string]any{
		"model":    "qwen3-30b",
		"messages": []map[string]string{{"role": "user", "content": "jaka pogoda?"}},
		"tools":    clientTools,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d: %s", resp.StatusCode, data)
	}
	var out chatCompletionResponse
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatal(err)
	}
	choice := out.Choices[0]
	if choice.FinishReason != "tool_calls" || choice.Message.Content != "sprawdzam" {
		t.Errorf("choice = %+v", choice)
	}
	if len(choice.Message.ToolCalls) != 1 {
		t.Fatalf("tool_calls = %+v", choice.Message.ToolCalls)
	}
	tc := choice.Message.ToolCalls[0]
	if tc.ID == "" || tc.Function.Name != "get_weather" || tc.Function.Arguments != `{"city":"Paryż"}` {
		t.Errorf("tool call = %+v", tc)
	}
	if len(out.ToolResults) != 0 {
		t.Errorf("client tools must not be executed server-side: %+v", out.ToolResults)
	}
	bodies := env.upstream.snapshotBodies()
	if len(bodies) != 1 {
		t.Fatalf("upstream calls = %d, want 1", len(bodies))
	}
	if _, ok := bodies[0]["tools"]; !ok {
		t.Error("client tools were not forwarded upstream")
	}

	// Follow-up turn: the client sends the tool result back.
	envFollow := newToolTestEnv(t, nil, ollamaTextScript("Słonecznie", 2, 2))
	resp, data = envFollow.do(t, http.MethodPost, "/v1/chat/completions", map[string]any{
		"model": "qwen3-30b",
		"messages": []any{
			map[string]any{"role": "user", "content": "jaka pogoda?"},
			map[string]any{"role": "assistant", "content": "", "tool_calls": []any{map[string]any{
				"id": "call_0", "type": "function",
				"function": map[string]any{"name": "get_weather", "arguments": `{"city":"Paryż"}`},
			}}},
			map[string]any{"role": "tool", "tool_call_id": "call_0", "content": "20C słonecznie"},
		},
		"tools": clientTools,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("follow-up status = %d: %s", resp.StatusCode, data)
	}
	msgs := envFollow.upstream.snapshotBodies()[0]["messages"].([]any)
	if len(msgs) != 3 {
		t.Fatalf("follow-up messages = %d", len(msgs))
	}
	toolMsg := msgs[2].(map[string]any)
	// Ollama pairs tool results by position and has no tool_call_id field.
	if toolMsg["role"] != "tool" || toolMsg["content"] != "20C słonecznie" {
		t.Errorf("tool message forwarded = %v", toolMsg)
	}
	assistantMsg := msgs[1].(map[string]any)
	if _, ok := assistantMsg["tool_calls"]; !ok {
		t.Errorf("assistant tool_calls were not forwarded: %v", assistantMsg)
	}

	// Missing tool_call_id for role tool is rejected.
	badResp, badData := envFollow.do(t, http.MethodPost, "/v1/chat/completions", map[string]any{
		"model":    "qwen3-30b",
		"messages": []map[string]string{{"role": "tool", "content": "x"}},
	})
	if badResp.StatusCode != http.StatusBadRequest {
		t.Errorf("missing tool_call_id status = %d: %s", badResp.StatusCode, badData)
	}

	// Streaming emits delta.tool_calls and finish_reason tool_calls.
	envStream := newToolTestEnv(t, nil, callScript)
	resp, data = envStream.do(t, http.MethodPost, "/v1/chat/completions", map[string]any{
		"model":    "qwen3-30b",
		"messages": []map[string]string{{"role": "user", "content": "jaka pogoda?"}},
		"tools":    clientTools,
		"stream":   true,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("stream status = %d: %s", resp.StatusCode, data)
	}
	var (
		sawToolDeltas bool
		streamFinish  string
	)
	for _, ev := range parseSSEEvents(t, data) {
		if ev["object"] != "chat.completion.chunk" {
			continue
		}
		choices, _ := ev["choices"].([]any)
		if len(choices) == 0 {
			continue
		}
		choice := choices[0].(map[string]any)
		if fr, _ := choice["finish_reason"].(string); fr != "" {
			streamFinish = fr
		}
		delta, _ := choice["delta"].(map[string]any)
		if calls, ok := delta["tool_calls"].([]any); ok {
			sawToolDeltas = true
			fn := calls[0].(map[string]any)["function"].(map[string]any)
			if fn["name"] != "get_weather" {
				t.Errorf("streamed tool call = %v", calls[0])
			}
		}
	}
	if !sawToolDeltas || streamFinish != "tool_calls" {
		t.Errorf("sawToolDeltas=%v finish=%q", sawToolDeltas, streamFinish)
	}
}

func TestChatModelWithoutToolsCapability(t *testing.T) {
	mcpSrv := newAPIMCPHTTP(t)
	env := newToolTestEnv(t, func(cfg *config.Config) {
		cfg.Models[0].Capabilities = []string{"chat"}
		cfg.MCPServers = []config.MCPServerConfig{{
			Name:      "web",
			Transport: "http",
			URL:       mcpSrv.URL,
		}}
	}, ollamaTextScript("bez narzędzi", 1, 1))

	resp, data := env.do(t, http.MethodPost, "/v1/chat/completions", map[string]any{
		"model":    "qwen3-30b",
		"messages": []map[string]string{{"role": "user", "content": "hej"}},
		"tools": []map[string]any{{
			"type":     "function",
			"function": map[string]any{"name": "get_weather", "parameters": map[string]any{"type": "object"}},
		}},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d: %s", resp.StatusCode, data)
	}
	body := env.upstream.snapshotBodies()[0]
	if _, ok := body["tools"]; ok {
		t.Errorf("tools must not be offered to a model without the tools capability: %v", body["tools"])
	}
}

func TestCatalogMCPServers(t *testing.T) {
	mcpSrv := newAPIMCPHTTP(t)
	dead := httptest.NewServer(http.NotFoundHandler())
	deadURL := dead.URL
	dead.Close()

	env := newToolTestEnv(t, func(cfg *config.Config) {
		cfg.MCPServers = []config.MCPServerConfig{
			{Name: "web", Description: "Web tools", Transport: "http", URL: mcpSrv.URL, Tools: []string{"echo"}},
			{Name: "down", Description: "Down server", Transport: "http", URL: deadURL},
		}
		cfg.Models = []config.ModelConfig{
			{
				ID: "qwen3-30b", DisplayName: "Qwen3 30B", Provider: "local-ollama", UpstreamModel: "qwen3:30b",
				ContextWindow: 32768, Capabilities: []string{"chat", "tools"},
			},
			{ID: "no-mcp", BasedOn: "qwen3-30b", MCP: []string{}},
			{ID: "only-web", BasedOn: "qwen3-30b", MCP: []string{"web"}},
		}
	})

	resp, data := env.do(t, http.MethodGet, "/v1/tokenizer/catalog", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d: %s", resp.StatusCode, data)
	}
	var list struct {
		Data []struct {
			ID         string `json:"id"`
			MCPServers []struct {
				Name        string `json:"name"`
				Description string `json:"description"`
				Status      string `json:"status"`
				Tools       []struct {
					Name        string `json:"name"`
					Description string `json:"description"`
				} `json:"tools"`
			} `json:"mcp_servers"`
		} `json:"data"`
	}
	if err := json.Unmarshal(data, &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Data) != 3 {
		t.Fatalf("catalog models = %d", len(list.Data))
	}
	byID := map[string]struct {
		names  []string
		status map[string]string
		tools  map[string]int
	}{}
	for _, m := range list.Data {
		entry := struct {
			names  []string
			status map[string]string
			tools  map[string]int
		}{status: map[string]string{}, tools: map[string]int{}}
		for _, s := range m.MCPServers {
			entry.names = append(entry.names, s.Name)
			entry.status[s.Name] = s.Status
			entry.tools[s.Name] = len(s.Tools)
			if s.Name == "web" && (s.Description != "Web tools" || len(s.Tools) != 1 || s.Tools[0].Name != "echo" || s.Tools[0].Description == "") {
				t.Errorf("web entry for %s = %+v", m.ID, s)
			}
		}
		byID[m.ID] = entry
	}
	if got := strings.Join(byID["qwen3-30b"].names, ","); got != "web,down" {
		t.Errorf("all-global selection = %q", got)
	}
	if byID["qwen3-30b"].status["web"] != "available" || byID["qwen3-30b"].status["down"] != "unavailable" {
		t.Errorf("statuses = %v", byID["qwen3-30b"].status)
	}
	if byID["qwen3-30b"].tools["web"] != 1 {
		t.Errorf("web tools count = %d", byID["qwen3-30b"].tools["web"])
	}
	if len(byID["no-mcp"].names) != 0 {
		t.Errorf("mcp: [] must remove servers, got %v", byID["no-mcp"].names)
	}
	if got := strings.Join(byID["only-web"].names, ","); got != "web" {
		t.Errorf("explicit selection = %q", got)
	}

	resp, data = env.do(t, http.MethodGet, "/v1/tokenizer/catalog/only-web", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("detail status = %d: %s", resp.StatusCode, data)
	}
	if !strings.Contains(string(data), `"mcp_servers"`) || !strings.Contains(string(data), `"echo"`) {
		t.Errorf("detail missing mcp servers: %s", data)
	}
}

func TestReadyzMCPServers(t *testing.T) {
	mcpSrv := newAPIMCPHTTP(t)
	healthy := newToolTestEnv(t, func(cfg *config.Config) {
		cfg.MCPServers = []config.MCPServerConfig{{
			Name:      "web",
			Transport: "http",
			URL:       mcpSrv.URL,
		}}
	})
	resp, data := healthy.do(t, http.MethodGet, "/readyz", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("healthy readyz status = %d: %s", resp.StatusCode, data)
	}
	var ready struct {
		Status string         `json:"status"`
		Checks map[string]any `json:"checks"`
	}
	if err := json.Unmarshal(data, &ready); err != nil {
		t.Fatal(err)
	}
	mcpChecks, _ := ready.Checks["mcp_servers"].(map[string]any)
	if ready.Status != "ok" || mcpChecks["web"] != "available" {
		t.Errorf("healthy readyz = %+v", ready)
	}

	dead := httptest.NewServer(http.NotFoundHandler())
	deadURL := dead.URL
	dead.Close()
	unhealthy := newToolTestEnv(t, func(cfg *config.Config) {
		cfg.MCPServers = []config.MCPServerConfig{{
			Name:      "dead",
			Transport: "http",
			URL:       deadURL,
		}}
	})
	resp, data = unhealthy.do(t, http.MethodGet, "/readyz", nil)
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("unhealthy readyz status = %d: %s", resp.StatusCode, data)
	}
	if err := json.Unmarshal(data, &ready); err != nil {
		t.Fatal(err)
	}
	mcpChecks, _ = ready.Checks["mcp_servers"].(map[string]any)
	if ready.Status != "degraded" || mcpChecks["dead"] != "unavailable" {
		t.Errorf("unhealthy readyz = %+v", ready)
	}
}

func TestChatMCPCancellation(t *testing.T) {
	mcpSrv := newAPIMCPHTTP(t)
	env := newToolTestEnv(t, func(cfg *config.Config) {
		cfg.MCPServers = []config.MCPServerConfig{{
			Name:      "web",
			Transport: "http",
			URL:       mcpSrv.URL,
			Timeout:   config.Duration{Duration: 10 * time.Second},
			Tools:     []string{"echo", "slow"},
		}}
	},
		ollamaToolCallScript("mcp__web__slow", `{"ms":5000}`, 1, 1),
		ollamaTextScript("never", 1, 1),
	)

	// Warm up the connection so the request below reaches the tool call quickly.
	env.do(t, http.MethodGet, "/v1/tokenizer/catalog", nil)

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(500 * time.Millisecond)
		cancel()
	}()
	env.doContext(t, ctx, http.MethodPost, "/v1/chat/completions", map[string]any{
		"model":    "qwen3-30b",
		"messages": []map[string]string{{"role": "user", "content": "hej"}},
	})

	deadline := time.Now().Add(3 * time.Second)
	var rows []storeToolCall
	for time.Now().Before(deadline) {
		list, err := env.app.Store.ListToolCalls(context.Background(), time.Time{})
		if err != nil {
			t.Fatal(err)
		}
		if len(list) > 0 {
			rows = make([]storeToolCall, 0, len(list))
			for _, r := range list {
				rows = append(rows, storeToolCall{Status: r.Status, Server: r.Server, Tool: r.Tool})
			}
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if len(rows) != 1 || rows[0].Status != "cancelled" {
		t.Fatalf("audit rows after cancellation = %+v", rows)
	}
	if bodies := env.upstream.snapshotBodies(); len(bodies) != 1 {
		t.Errorf("upstream calls = %d, want 1 (loop must stop after cancel)", len(bodies))
	}
	summary, err := env.app.Store.UsageSummary(context.Background(), time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if len(summary) != 1 || summary[0].Requests != 1 || summary[0].Errors != 1 {
		t.Errorf("usage summary after cancellation = %+v", summary)
	}
}

type storeToolCall struct {
	Status string
	Server string
	Tool   string
}
