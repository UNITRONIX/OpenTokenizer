// Package mcp connects to external Model Context Protocol servers and exposes
// their tools to OpenTokenizer models.
package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/UNITRONIX/OpenTokenizer/internal/config"
)

const (
	MaxToolResultBytes = 64 * 1024

	StatusAvailable   = "available"
	StatusUnavailable = "unavailable"

	statusCacheTTL = 10 * time.Second
	connectTimeout = 10 * time.Second
	minBackoff     = 1 * time.Second
	maxBackoff     = 30 * time.Second
)

type Tool struct {
	Server      string
	Name        string
	Description string
	InputSchema json.RawMessage
}

type Manager struct {
	logger  *slog.Logger
	servers map[string]*serverState
	order   []string
}

func NewManager(cfgs []config.MCPServerConfig, logger *slog.Logger) *Manager {
	if logger == nil {
		logger = slog.Default()
	}
	m := &Manager{
		logger:  logger,
		servers: make(map[string]*serverState, len(cfgs)),
	}
	for _, raw := range cfgs {
		cfg := raw
		if cfg.Timeout.Duration == 0 {
			cfg.Timeout.Duration = config.DefaultMCPToolTimeout
		}
		if cfg.Tools == nil {
			cfg.Tools = []string{"*"}
		}
		cfg.Args = append([]string(nil), cfg.Args...)
		cfg.Tools = append([]string(nil), cfg.Tools...)
		cfg.Env = cloneMap(cfg.Env)
		cfg.Headers = cloneMap(cfg.Headers)
		m.servers[cfg.Name] = &serverState{
			cfg:    cfg,
			logger: logger.With("mcp_server", cfg.Name),
		}
		m.order = append(m.order, cfg.Name)
	}
	return m
}

func cloneMap(in map[string]string) map[string]string {
	if in == nil {
		return nil
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

// Empty reports whether any MCP servers are configured.
func (m *Manager) Empty() bool {
	return len(m.servers) == 0
}

// Names returns the configured server names in configuration order.
func (m *Manager) Names() []string {
	return append([]string(nil), m.order...)
}

// Server describes static server metadata (never exposing env or headers).
type Server struct {
	Name        string
	Description string
	Transport   string
}

func (m *Manager) Servers() []Server {
	out := make([]Server, 0, len(m.order))
	for _, name := range m.order {
		cfg := m.servers[name].cfg
		out = append(out, Server{Name: cfg.Name, Description: cfg.Description, Transport: cfg.Transport})
	}
	return out
}

// Tools returns the tools of the selected servers. Servers that cannot be
// reached are skipped (and marked unavailable); the returned error is non-nil
// only when the request context was cancelled.
func (m *Manager) Tools(ctx context.Context, serverNames []string) ([]Tool, error) {
	var out []Tool
	for _, name := range serverNames {
		st := m.servers[name]
		if st == nil {
			m.logger.Warn("mcp server is not configured; skipping", "server", name)
			continue
		}
		tools, err := st.list(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return out, ctx.Err()
			}
			m.logger.Warn("mcp server unavailable; skipping its tools", "server", name, "err", err)
			continue
		}
		out = append(out, tools...)
	}
	return out, nil
}

// CallTool invokes a tool on a server, applying the server's per-call timeout
// and result size cap.
func (m *Manager) CallTool(ctx context.Context, server, tool string, args json.RawMessage) (string, error) {
	st := m.servers[server]
	if st == nil {
		return "", fmt.Errorf("MCP server %q is not configured", server)
	}
	return st.callTool(ctx, tool, args)
}

// Statuses reports the availability of every configured server.
func (m *Manager) Statuses(ctx context.Context) map[string]string {
	out := make(map[string]string, len(m.servers))
	var mu sync.Mutex
	var wg sync.WaitGroup
	for name, st := range m.servers {
		wg.Add(1)
		go func(name string, st *serverState) {
			defer wg.Done()
			status := st.status(ctx)
			mu.Lock()
			out[name] = status
			mu.Unlock()
		}(name, st)
	}
	wg.Wait()
	return out
}

// Close terminates all sessions and spawned stdio processes.
func (m *Manager) Close() {
	for _, st := range m.servers {
		st.close()
	}
}

type serverState struct {
	cfg    config.MCPServerConfig
	logger *slog.Logger

	mu          sync.Mutex
	closed      bool
	session     *sdk.ClientSession
	tools       []Tool
	toolsLoaded bool

	backoff    time.Duration
	nextRetry  time.Time
	lastErr    error
	lastStatus string
	statusAt   time.Time
}

func (s *serverState) allowsTool(name string) bool {
	for _, allowed := range s.cfg.Tools {
		if allowed == "*" || allowed == name {
			return true
		}
	}
	return false
}

func (s *serverState) status(ctx context.Context) string {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return StatusUnavailable
	}
	if s.session != nil {
		s.mu.Unlock()
		return StatusAvailable
	}
	if !s.statusAt.IsZero() && time.Since(s.statusAt) < statusCacheTTL {
		st := s.lastStatus
		s.mu.Unlock()
		return st
	}
	s.mu.Unlock()

	if err := s.connect(ctx); err != nil {
		return StatusUnavailable
	}
	return StatusAvailable
}

func (s *serverState) connect(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureConnectedLocked(ctx); err != nil {
		return err
	}
	return nil
}

func (s *serverState) list(ctx context.Context) ([]Tool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureConnectedLocked(ctx); err != nil {
		return nil, err
	}
	if s.toolsLoaded {
		return append([]Tool(nil), s.tools...), nil
	}
	session := s.session
	lctx, cancel := context.WithTimeout(ctx, connectTimeout)
	defer cancel()
	var tools []Tool
	for t, err := range session.Tools(lctx, nil) {
		if err != nil {
			s.failLocked(session, err)
			return nil, err
		}
		if !s.allowsTool(t.Name) {
			continue
		}
		schema := json.RawMessage(`{"type":"object","properties":{}}`)
		if raw, err := json.Marshal(t.InputSchema); err == nil && len(raw) > 0 && string(raw) != "null" {
			schema = raw
		}
		tools = append(tools, Tool{
			Server:      s.cfg.Name,
			Name:        t.Name,
			Description: t.Description,
			InputSchema: schema,
		})
	}
	s.tools = tools
	s.toolsLoaded = true
	return append([]Tool(nil), tools...), nil
}

func (s *serverState) callTool(ctx context.Context, tool string, args json.RawMessage) (string, error) {
	s.mu.Lock()
	if err := s.ensureConnectedLocked(ctx); err != nil {
		s.mu.Unlock()
		return "", err
	}
	session := s.session
	timeout := s.cfg.Timeout.Duration
	s.mu.Unlock()

	var parsedArgs any
	if trimmed := bytes.TrimSpace(args); len(trimmed) > 0 {
		if err := json.Unmarshal(trimmed, &parsedArgs); err != nil {
			return "", fmt.Errorf("invalid arguments for tool %q: %v", tool, err)
		}
	}

	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	res, err := session.CallTool(callCtx, &sdk.CallToolParams{Name: tool, Arguments: parsedArgs})
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if callCtx.Err() != nil {
			if errors.Is(callCtx.Err(), context.DeadlineExceeded) {
				return "", fmt.Errorf("tool %q timed out after %s: %w", tool, timeout, context.DeadlineExceeded)
			}
			return "", callCtx.Err()
		}
		s.invalidate(session, err)
		return "", err
	}
	text := renderResult(res)
	if res.IsError {
		if text == "" {
			text = "tool returned an error"
		}
		return "", fmt.Errorf("%s", text)
	}
	return truncateResult(text), nil
}

func renderResult(res *sdk.CallToolResult) string {
	var parts []string
	for _, content := range res.Content {
		switch v := content.(type) {
		case *sdk.TextContent:
			parts = append(parts, v.Text)
		case *sdk.ImageContent:
			parts = append(parts, "[image content omitted]")
		case *sdk.AudioContent:
			parts = append(parts, "[audio content omitted]")
		default:
			parts = append(parts, fmt.Sprintf("[%T content omitted]", content))
		}
	}
	if len(parts) == 0 && res.StructuredContent != nil {
		if raw, err := json.Marshal(res.StructuredContent); err == nil {
			parts = append(parts, string(raw))
		}
	}
	return strings.Join(parts, "\n")
}

func truncateResult(text string) string {
	if len(text) <= MaxToolResultBytes {
		return text
	}
	cut := MaxToolResultBytes
	for cut > 0 && !utf8.ValidString(text[:cut]) {
		cut--
	}
	return text[:cut] + "\n[truncated]"
}

func (s *serverState) ensureConnectedLocked(ctx context.Context) error {
	if s.closed {
		return errors.New("MCP manager is closed")
	}
	if s.session != nil {
		return nil
	}
	now := time.Now()
	if now.Before(s.nextRetry) {
		if s.lastErr != nil {
			return s.lastErr
		}
		return errors.New("MCP server is waiting to reconnect")
	}
	cctx, cancel := context.WithTimeout(ctx, connectTimeout)
	defer cancel()
	session, err := s.dial(cctx)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		s.lastErr = err
		if s.backoff < minBackoff {
			s.backoff = minBackoff
		} else if s.backoff < maxBackoff {
			s.backoff *= 2
			if s.backoff > maxBackoff {
				s.backoff = maxBackoff
			}
		}
		s.nextRetry = time.Now().Add(s.backoff)
		s.lastStatus = StatusUnavailable
		s.statusAt = time.Now()
		s.logger.Warn("MCP server connection failed", "err", err, "retry_in", s.backoff)
		return err
	}
	s.session = session
	s.tools = nil
	s.toolsLoaded = false
	s.backoff = 0
	s.nextRetry = time.Time{}
	s.lastErr = nil
	s.lastStatus = StatusAvailable
	s.statusAt = time.Now()
	return nil
}

func (s *serverState) dial(ctx context.Context) (*sdk.ClientSession, error) {
	client := sdk.NewClient(&sdk.Implementation{Name: "openetokenizer", Version: "0.1.0"}, nil)
	switch s.cfg.Transport {
	case "stdio":
		cmd := exec.Command(s.cfg.Command, s.cfg.Args...) // #nosec G204 -- stdio MCP command is configured by the operator
		env := os.Environ()
		for k, v := range s.cfg.Env {
			env = append(env, k+"="+v)
		}
		cmd.Env = env
		return client.Connect(ctx, &sdk.CommandTransport{Command: cmd}, nil)
	case "http":
		httpClient := &http.Client{Transport: headerTransport{base: http.DefaultTransport, headers: s.cfg.Headers}}
		return client.Connect(ctx, &sdk.StreamableClientTransport{Endpoint: s.cfg.URL, HTTPClient: httpClient}, nil)
	default:
		return nil, fmt.Errorf("unsupported MCP transport %q", s.cfg.Transport)
	}
}

func (s *serverState) failLocked(session *sdk.ClientSession, err error) {
	if s.session == session {
		_ = session.Close()
		s.session = nil
		s.tools = nil
		s.toolsLoaded = false
		s.lastErr = err
		s.backoff = minBackoff
		s.nextRetry = time.Now().Add(s.backoff)
		s.lastStatus = StatusUnavailable
		s.statusAt = time.Now()
	}
}

func (s *serverState) invalidate(session *sdk.ClientSession, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failLocked(session, err)
}

func (s *serverState) close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	if s.session != nil {
		_ = s.session.Close()
		s.session = nil
	}
	s.tools = nil
	s.toolsLoaded = false
}

type headerTransport struct {
	base    http.RoundTripper
	headers map[string]string
}

func (t headerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if len(t.headers) == 0 {
		return t.base.RoundTrip(req)
	}
	clone := req.Clone(req.Context())
	for k, v := range t.headers {
		clone.Header.Set(k, v)
	}
	return t.base.RoundTrip(clone)
}
