package mcp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/UNITRONIX/OpenTokenizer/internal/config"
)

type textArgs struct {
	Text string `json:"text" jsonschema:"text to process"`
}

type sleepArgs struct {
	Ms int `json:"ms" jsonschema:"milliseconds to sleep"`
}

func newFixtureServer() *sdk.Server {
	srv := sdk.NewServer(&sdk.Implementation{Name: "fixture", Version: "1.0.0"}, nil)
	sdk.AddTool(srv, &sdk.Tool{Name: "echo", Description: "Echoes the given text"}, func(_ context.Context, _ *sdk.CallToolRequest, in textArgs) (*sdk.CallToolResult, any, error) {
		return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: "echo: " + in.Text}}}, nil, nil
	})
	sdk.AddTool(srv, &sdk.Tool{Name: "hidden", Description: "Not in the allow-list"}, func(_ context.Context, _ *sdk.CallToolRequest, in textArgs) (*sdk.CallToolResult, any, error) {
		return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: in.Text}}}, nil, nil
	})
	sdk.AddTool(srv, &sdk.Tool{Name: "fail", Description: "Always fails"}, func(_ context.Context, _ *sdk.CallToolRequest, _ textArgs) (*sdk.CallToolResult, any, error) {
		return nil, nil, errors.New("tool exploded")
	})
	sdk.AddTool(srv, &sdk.Tool{Name: "big", Description: "Returns a large payload"}, func(_ context.Context, _ *sdk.CallToolRequest, _ textArgs) (*sdk.CallToolResult, any, error) {
		return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: strings.Repeat("x", MaxToolResultBytes+500)}}}, nil, nil
	})
	sdk.AddTool(srv, &sdk.Tool{Name: "slow", Description: "Sleeps before answering"}, func(ctx context.Context, _ *sdk.CallToolRequest, in sleepArgs) (*sdk.CallToolResult, any, error) {
		select {
		case <-time.After(time.Duration(in.Ms) * time.Millisecond):
			return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: "done"}}}, nil, nil
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		}
	})
	return srv
}

func TestMain(m *testing.M) {
	if os.Getenv("OT_MCP_TEST_STDIO") == "1" {
		if err := newFixtureServer().Run(context.Background(), &sdk.StdioTransport{}); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func newHTTPFixture(t *testing.T, checkHeader string, headerValue string) *httptest.Server {
	t.Helper()
	mcpHandler := sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server {
		return newFixtureServer()
	}, nil)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if checkHeader != "" && r.Header.Get(checkHeader) != headerValue {
			http.Error(w, "missing header", http.StatusUnauthorized)
			return
		}
		mcpHandler.ServeHTTP(w, r)
	})
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return srv
}

func testLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func TestHTTPTransportToolsAndCall(t *testing.T) {
	srv := newHTTPFixture(t, "X-Api-Key", "secret")
	mgr := NewManager([]config.MCPServerConfig{{
		Name:      "web",
		Transport: "http",
		URL:       srv.URL,
		Headers:   map[string]string{"X-Api-Key": "secret"},
		Timeout:   config.Duration{Duration: 5 * time.Second},
		Tools:     []string{"echo"},
	}}, testLogger())
	defer mgr.Close()

	tools, err := mgr.Tools(context.Background(), []string{"web"})
	if err != nil {
		t.Fatalf("Tools: %v", err)
	}
	if len(tools) != 1 || tools[0].Name != "echo" || tools[0].Server != "web" || tools[0].Description == "" {
		t.Fatalf("tools = %+v", tools)
	}
	if !strings.Contains(string(tools[0].InputSchema), `"text"`) {
		t.Errorf("input schema = %s", tools[0].InputSchema)
	}

	out, err := mgr.CallTool(context.Background(), "web", "echo", []byte(`{"text":"hi"}`))
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if out != "echo: hi" {
		t.Errorf("result = %q", out)
	}

	if got := mgr.Statuses(context.Background()); got["web"] != StatusAvailable {
		t.Errorf("statuses = %v", got)
	}
}

func TestHTTPTransportRequiresHeaders(t *testing.T) {
	srv := newHTTPFixture(t, "X-Api-Key", "secret")
	mgr := NewManager([]config.MCPServerConfig{{
		Name:      "web",
		Transport: "http",
		URL:       srv.URL,
		// headers intentionally missing
	}}, testLogger())
	defer mgr.Close()

	tools, err := mgr.Tools(context.Background(), []string{"web"})
	if err != nil {
		t.Fatalf("Tools should skip unreachable server, got err: %v", err)
	}
	if len(tools) != 0 {
		t.Errorf("expected no tools without valid headers, got %+v", tools)
	}
	if got := mgr.Statuses(context.Background())["web"]; got != StatusUnavailable {
		t.Errorf("status = %q, want unavailable", got)
	}
}

func TestStdioTransportToolsAndCall(t *testing.T) {
	mgr := NewManager([]config.MCPServerConfig{{
		Name:      "local",
		Transport: "stdio",
		Command:   os.Args[0],
		Args:      []string{"-test.run=^$"},
		Env:       map[string]string{"OT_MCP_TEST_STDIO": "1"},
		Tools:     []string{"*"},
	}}, testLogger())
	defer mgr.Close()

	tools, err := mgr.Tools(context.Background(), []string{"local"})
	if err != nil {
		t.Fatalf("Tools: %v", err)
	}
	names := map[string]bool{}
	for _, tool := range tools {
		names[tool.Name] = true
	}
	if !names["echo"] || !names["hidden"] {
		t.Fatalf("unexpected tools: %+v", tools)
	}

	out, err := mgr.CallTool(context.Background(), "local", "echo", []byte(`{"text":"stdio"}`))
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if out != "echo: stdio" {
		t.Errorf("result = %q", out)
	}
}

func TestToolErrorTruncationAndTimeout(t *testing.T) {
	srv := newHTTPFixture(t, "", "")
	mgr := NewManager([]config.MCPServerConfig{{
		Name:      "web",
		Transport: "http",
		URL:       srv.URL,
		Timeout:   config.Duration{Duration: 200 * time.Millisecond},
		Tools:     []string{"*"},
	}}, testLogger())
	defer mgr.Close()

	if _, err := mgr.CallTool(context.Background(), "web", "fail", []byte(`{"text":"x"}`)); err == nil || !strings.Contains(err.Error(), "tool exploded") {
		t.Errorf("fail error = %v", err)
	}

	big, err := mgr.CallTool(context.Background(), "web", "big", []byte(`{"text":"x"}`))
	if err != nil {
		t.Fatalf("big: %v", err)
	}
	if len(big) > MaxToolResultBytes+32 || !strings.HasSuffix(big, "[truncated]") {
		t.Errorf("big result length = %d, suffix = %q", len(big), big[len(big)-20:])
	}

	_, err = mgr.CallTool(context.Background(), "web", "slow", []byte(`{"ms":2000}`))
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("slow error = %v, want deadline exceeded", err)
	}
}

func TestContextCancellation(t *testing.T) {
	srv := newHTTPFixture(t, "", "")
	mgr := NewManager([]config.MCPServerConfig{{
		Name:      "web",
		Transport: "http",
		URL:       srv.URL,
		Timeout:   config.Duration{Duration: 10 * time.Second},
	}}, testLogger())
	defer mgr.Close()

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(150 * time.Millisecond)
		cancel()
	}()
	_, err := mgr.CallTool(ctx, "web", "slow", []byte(`{"ms":5000}`))
	if !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled", err)
	}
}

func TestUnavailableServerAndClose(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "down", http.StatusServiceUnavailable)
	}))
	url := srv.URL
	srv.Close()

	mgr := NewManager([]config.MCPServerConfig{
		{Name: "dead", Transport: "http", URL: url},
		{Name: "missing", Transport: "http", URL: url},
	}, testLogger())

	statuses := mgr.Statuses(context.Background())
	if statuses["dead"] != StatusUnavailable || statuses["missing"] != StatusUnavailable {
		t.Fatalf("statuses = %v", statuses)
	}
	tools, err := mgr.Tools(context.Background(), []string{"dead", "unknown"})
	if err != nil || len(tools) != 0 {
		t.Errorf("Tools = %+v, %v", tools, err)
	}
	mgr.Close()
	if _, err := mgr.CallTool(context.Background(), "dead", "echo", nil); err == nil {
		t.Error("CallTool after Close should fail")
	}
}

func TestClosedStdioManager(t *testing.T) {
	mgr := NewManager([]config.MCPServerConfig{{
		Name:      "local",
		Transport: "stdio",
		Command:   os.Args[0],
		Args:      []string{"-test.run=^$"},
		Env:       map[string]string{"OT_MCP_TEST_STDIO": "1"},
	}}, testLogger())
	if _, err := mgr.Tools(context.Background(), []string{"local"}); err != nil {
		t.Fatalf("Tools: %v", err)
	}
	mgr.Close()
	tools, err := mgr.Tools(context.Background(), []string{"local"})
	if err != nil || len(tools) != 0 {
		t.Errorf("Tools after Close = %+v, %v", tools, err)
	}
}
