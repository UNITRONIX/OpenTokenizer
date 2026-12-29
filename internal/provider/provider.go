package provider

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"

	"github.com/UNITRONIX/OpenTokenizer/internal/config"
)

type Message struct {
	Role       string     `json:"role"`
	Content    string     `json:"content"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
	Name       string     `json:"name,omitempty"`
}

type ToolCall struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type ToolDefinition struct {
	Name        string
	Description string
	Parameters  json.RawMessage
}

type ChatParams struct {
	Model       string
	Messages    []Message
	Temperature *float64
	TopP        *float64
	MaxTokens   *int
	Tools       []ToolDefinition
	// Extra is merged into the top level of the upstream request body
	// (for example Ollama's "think" or OpenAI's "reasoning_effort").
	Extra map[string]any
	// Options is used by providers that nest parameters, such as the Ollama
	// "options" object.
	Options map[string]any
}

type Chunk struct {
	Content      string
	Reasoning    string
	FinishReason string
	ToolCalls    []ToolCall
}

type Usage struct {
	PromptTokens     int
	CompletionTokens int
	ThinkingTokens   int
}

// Provider is a local AI engine (or an external plugin) that OpenTokenizer
// exposes to integrators.
type Provider interface {
	Name() string
	Health(ctx context.Context) error
	// ListModels returns the model names reported by the engine.
	ListModels(ctx context.Context) ([]string, error)
	// Chat runs a chat completion. Text deltas are delivered through emit;
	// the returned Usage reflects the engine's token counts when available.
	Chat(ctx context.Context, p ChatParams, emit func(Chunk) error) (Usage, error)
}

func New(cfg config.ProviderConfig) (Provider, error) {
	switch cfg.Type {
	case "ollama":
		return newOllama(cfg.Name, cfg.URL, cfg.Headers), nil
	case "openai-compatible":
		return newOpenAICompatible(cfg.Name, cfg.URL, cfg.APIKey, cfg.Headers), nil
	case "external":
		return newExternal(cfg.Name, cfg.URL, cfg.APIKey, cfg.Headers), nil
	default:
		return nil, fmt.Errorf("unsupported provider type %q", cfg.Type)
	}
}

func newToolCallID() string {
	buf := make([]byte, 8)
	if _, err := rand.Read(buf); err != nil {
		return fmt.Sprintf("call_%d", len(buf))
	}
	return "call_" + hex.EncodeToString(buf)
}

func mapFinishReason(reason string) string {
	switch reason {
	case "length":
		return "length"
	case "tool_calls", "function_call":
		return "tool_calls"
	default:
		return "stop"
	}
}
