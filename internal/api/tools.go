package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/UNITRONIX/OpenTokenizer/internal/config"
	"github.com/UNITRONIX/OpenTokenizer/internal/provider"
	"github.com/UNITRONIX/OpenTokenizer/internal/store"
)

const maxExposedToolName = 64

type toolTarget struct {
	server string
	tool   string
}

type toolRegistry struct {
	clientNames map[string]bool
	mcpTargets  map[string]toolTarget
	defs        []provider.ToolDefinition
}

func (r *toolRegistry) definitions() []provider.ToolDefinition {
	if r == nil {
		return nil
	}
	return r.defs
}

func (r *toolRegistry) isClientCall(name string) bool {
	return r != nil && r.clientNames[name]
}

func (r *toolRegistry) mcpCall(name string) (toolTarget, bool) {
	if r == nil {
		return toolTarget{}, false
	}
	t, ok := r.mcpTargets[name]
	return t, ok
}

func sanitizeToolNamePart(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') || ch == '_' || ch == '-' {
			b.WriteByte(ch)
		} else {
			b.WriteByte('_')
		}
	}
	if b.Len() == 0 {
		return "_"
	}
	return b.String()
}

func toolNameHash(server, tool string) string {
	sum := sha256.Sum256([]byte(server + "\x00" + tool))
	return hex.EncodeToString(sum[:4])
}

// exposedMCPToolName builds the name a model sees for an MCP tool. The
// mcp__<server>__<tool> prefix keeps MCP tools apart from client tool names.
func exposedMCPToolName(server, tool string) string {
	name := "mcp__" + sanitizeToolNamePart(server) + "__" + sanitizeToolNamePart(tool)
	if len(name) <= maxExposedToolName {
		return name
	}
	return name[:maxExposedToolName-9] + "_" + toolNameHash(server, tool)
}

func uniqueMCPToolName(reg *toolRegistry, server, tool string) string {
	name := exposedMCPToolName(server, tool)
	if _, exists := reg.mcpTargets[name]; !exists {
		return name
	}
	base := name
	if len(base) > maxExposedToolName-9 {
		base = base[:maxExposedToolName-9]
	}
	return base + "_" + toolNameHash(server, tool)
}

// buildToolRegistry collects client-provided tools and the tools of the MCP
// servers attached to the model. Tools are offered only to models that declare
// the "tools" capability.
func (s *Server) buildToolRegistry(ctx context.Context, model config.ModelConfig, clientTools []chatTool) (*toolRegistry, error) {
	if !model.HasCapability("tools") {
		return nil, nil
	}
	reg := &toolRegistry{
		clientNames: make(map[string]bool),
		mcpTargets:  make(map[string]toolTarget),
	}
	for _, t := range clientTools {
		if t.Type != "" && t.Type != "function" {
			continue
		}
		name := t.Function.Name
		if name == "" || reg.clientNames[name] {
			continue
		}
		reg.clientNames[name] = true
		params := t.Function.Parameters
		if len(params) == 0 {
			params = json.RawMessage(`{"type":"object","properties":{}}`)
		}
		reg.defs = append(reg.defs, provider.ToolDefinition{
			Name:        name,
			Description: t.Function.Description,
			Parameters:  params,
		})
	}
	if s.mcp != nil && !s.mcp.Empty() {
		serverNames := model.MCPServerSelection(s.cfg.MCPServers)
		tools, err := s.mcp.Tools(ctx, serverNames)
		if err != nil {
			return nil, err
		}
		for _, t := range tools {
			exposed := uniqueMCPToolName(reg, t.Server, t.Name)
			reg.mcpTargets[exposed] = toolTarget{server: t.Server, tool: t.Name}
			schema := t.InputSchema
			if len(schema) == 0 {
				schema = json.RawMessage(`{"type":"object","properties":{}}`)
			}
			reg.defs = append(reg.defs, provider.ToolDefinition{
				Name:        exposed,
				Description: t.Description,
				Parameters:  schema,
			})
		}
	}
	if len(reg.defs) == 0 {
		return nil, nil
	}
	return reg, nil
}

type toolEvent struct {
	Object     string `json:"object"`
	Type       string `json:"type"`
	ID         string `json:"id,omitempty"`
	Server     string `json:"server"`
	Tool       string `json:"tool"`
	Arguments  any    `json:"arguments,omitempty"`
	Result     string `json:"result,omitempty"`
	Error      string `json:"error,omitempty"`
	DurationMs int64  `json:"duration_ms,omitempty"`
}

type toolResultEntry struct {
	Server     string `json:"server"`
	Tool       string `json:"tool"`
	Arguments  any    `json:"arguments,omitempty"`
	Status     string `json:"status"`
	DurationMs int64  `json:"duration_ms"`
	Result     string `json:"result,omitempty"`
	Error      string `json:"error,omitempty"`
}

type chatOutcome struct {
	content      string
	reasoning    string
	finishReason string
	toolCalls    []provider.ToolCall
	toolResults  []toolResultEntry
	usage        provider.Usage
	executed     int
}

type textEmitter func(content, reasoning string) error
type toolEventEmitter func(ev toolEvent) error

func addUsage(a, b provider.Usage) provider.Usage {
	return provider.Usage{
		PromptTokens:     a.PromptTokens + b.PromptTokens,
		CompletionTokens: a.CompletionTokens + b.CompletionTokens,
		ThinkingTokens:   a.ThinkingTokens + b.ThinkingTokens,
	}
}

// executeChat runs the provider call and, when the model requests MCP tools,
// executes them and loops until a final answer or the iteration limit.
func (s *Server) executeChat(
	ctx context.Context,
	key *store.APIKey,
	model config.ModelConfig,
	prov provider.Provider,
	base provider.ChatParams,
	reg *toolRegistry,
	maxIterations int,
	onText textEmitter,
	onToolEvent toolEventEmitter,
) (chatOutcome, error) {
	if maxIterations <= 0 {
		maxIterations = config.DefaultMaxToolIterations
	}
	messages := append([]provider.Message(nil), base.Messages...)
	out := chatOutcome{finishReason: "stop"}
	tools := reg.definitions()

	for iter := 0; iter < maxIterations; iter++ {
		params := base
		params.Messages = messages
		params.Tools = tools

		var turnContent, turnReasoning strings.Builder
		var turnCalls []provider.ToolCall
		turnFinish := "stop"

		usage, err := prov.Chat(ctx, params, func(c provider.Chunk) error {
			if c.Content != "" || c.Reasoning != "" {
				turnContent.WriteString(c.Content)
				turnReasoning.WriteString(c.Reasoning)
				if onText != nil {
					if err := onText(c.Content, c.Reasoning); err != nil {
						return err
					}
				}
			}
			if len(c.ToolCalls) > 0 {
				turnCalls = append(turnCalls, c.ToolCalls...)
			}
			if c.FinishReason != "" {
				turnFinish = c.FinishReason
			}
			return nil
		})
		out.usage = addUsage(out.usage, usage)
		out.content = turnContent.String()
		out.reasoning = turnReasoning.String()
		if err != nil {
			return out, err
		}

		if len(turnCalls) == 0 {
			out.finishReason = turnFinish
			return out, nil
		}

		// A turn that calls a client tool (or arrives without any tools being
		// registered) is passed through to the client untouched.
		passThrough := reg == nil
		if !passThrough {
			for _, call := range turnCalls {
				if reg.isClientCall(call.Name) {
					passThrough = true
					break
				}
			}
		}
		if passThrough {
			out.toolCalls = turnCalls
			out.finishReason = "tool_calls"
			return out, nil
		}

		if iter == maxIterations-1 {
			if out.content != "" {
				out.finishReason = "stop"
				return out, nil
			}
			return out, &provider.Error{
				Status:  http.StatusBadGateway,
				Type:    "server_error",
				Code:    "tool_iteration_limit",
				Message: fmt.Sprintf("the model exceeded the limit of %d tool-calling iterations without producing a final answer", maxIterations),
			}
		}

		assistant := provider.Message{Role: "assistant", Content: out.content, ToolCalls: turnCalls}
		next := make([]provider.Message, 0, len(messages)+1+len(turnCalls))
		next = append(next, messages...)
		next = append(next, assistant)
		for _, call := range turnCalls {
			resultMsg, entry, err := s.runToolCall(ctx, key, model, reg, call, onToolEvent)
			if err != nil {
				return out, err
			}
			out.toolResults = append(out.toolResults, entry)
			out.executed++
			next = append(next, resultMsg)
		}
		messages = next
	}
	return out, nil
}

func (s *Server) runToolCall(ctx context.Context, key *store.APIKey, model config.ModelConfig, reg *toolRegistry, call provider.ToolCall, onToolEvent toolEventEmitter) (provider.Message, toolResultEntry, error) {
	args := decodeToolArguments(call.Arguments)
	started := time.Now()

	target, isMCP := reg.mcpCall(call.Name)
	if !isMCP {
		errText := fmt.Sprintf("unknown tool %q", call.Name)
		entry := toolResultEntry{
			Tool:       call.Name,
			Arguments:  args,
			Status:     "error",
			DurationMs: time.Since(started).Milliseconds(),
			Error:      errText,
		}
		if onToolEvent != nil {
			if err := onToolEvent(toolEvent{
				Object: "tokenizer.tool_event", Type: "tool_error", ID: call.ID,
				Tool: call.Name, Arguments: args, Error: errText,
			}); err != nil {
				return provider.Message{}, toolResultEntry{}, err
			}
		}
		msg := provider.Message{Role: "tool", Content: "Error: " + errText, ToolCallID: call.ID, Name: call.Name}
		return msg, entry, nil
	}

	if onToolEvent != nil {
		if err := onToolEvent(toolEvent{
			Object: "tokenizer.tool_event", Type: "tool_call_start", ID: call.ID,
			Server: target.server, Tool: target.tool, Arguments: args,
		}); err != nil {
			return provider.Message{}, toolResultEntry{}, err
		}
	}

	result, err := s.mcp.CallTool(ctx, target.server, target.tool, json.RawMessage(call.Arguments))
	duration := time.Since(started)

	entry := toolResultEntry{
		Server:     target.server,
		Tool:       target.tool,
		Arguments:  args,
		DurationMs: duration.Milliseconds(),
	}
	var content string
	if err != nil {
		if ctx.Err() != nil {
			auditStatus := "cancelled"
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				auditStatus = "timeout"
			}
			s.recordToolCall(key, model, target.server, target.tool, duration, auditStatus)
			return provider.Message{}, toolResultEntry{}, ctx.Err()
		}
		errText := err.Error()
		entry.Status = "error"
		entry.Error = errText
		if errors.Is(err, context.DeadlineExceeded) {
			entry.Status = "timeout"
		}
		content = "Error: " + errText
		s.recordToolCall(key, model, target.server, target.tool, duration, entry.Status)
		if onToolEvent != nil {
			if err := onToolEvent(toolEvent{
				Object: "tokenizer.tool_event", Type: "tool_error", ID: call.ID,
				Server: target.server, Tool: target.tool, Arguments: args,
				Error: errText, DurationMs: duration.Milliseconds(),
			}); err != nil {
				return provider.Message{}, toolResultEntry{}, err
			}
		}
	} else {
		entry.Status = "ok"
		entry.Result = result
		content = result
		s.recordToolCall(key, model, target.server, target.tool, duration, "ok")
		if onToolEvent != nil {
			if err := onToolEvent(toolEvent{
				Object: "tokenizer.tool_event", Type: "tool_result", ID: call.ID,
				Server: target.server, Tool: target.tool, Arguments: args,
				Result: result, DurationMs: duration.Milliseconds(),
			}); err != nil {
				return provider.Message{}, toolResultEntry{}, err
			}
		}
	}

	msg := provider.Message{Role: "tool", Content: content, ToolCallID: call.ID, Name: call.Name}
	return msg, entry, nil
}

func decodeToolArguments(raw string) any {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return map[string]any{}
	}
	var v any
	if err := json.Unmarshal([]byte(trimmed), &v); err != nil {
		return raw
	}
	return v
}

func (s *Server) recordToolCall(key *store.APIKey, model config.ModelConfig, server, tool string, duration time.Duration, status string) {
	ev := store.ToolCallEvent{
		TS:         time.Now().UTC(),
		ModelID:    model.ID,
		Server:     server,
		Tool:       tool,
		DurationMs: duration.Milliseconds(),
		Status:     status,
	}
	if key != nil {
		ev.KeyID = key.ID
		ev.KeyName = key.Name
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := s.store.RecordToolCall(ctx, ev); err != nil {
		s.logger.Error("record tool call failed", "err", err)
	}
}
