package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/UNITRONIX/OpenTokenizer/internal/billing"
	"github.com/UNITRONIX/OpenTokenizer/internal/catalog"
	"github.com/UNITRONIX/OpenTokenizer/internal/config"
	"github.com/UNITRONIX/OpenTokenizer/internal/provider"
	"github.com/UNITRONIX/OpenTokenizer/internal/store"
)

const maxRequestBodyBytes = 4 << 20

type chatMessage struct {
	Role       string         `json:"role"`
	Content    string         `json:"content"`
	ToolCalls  []chatToolCall `json:"tool_calls,omitempty"`
	ToolCallID string         `json:"tool_call_id,omitempty"`
	Name       string         `json:"name,omitempty"`
}

type chatToolCall struct {
	ID       string `json:"id"`
	Type     string `json:"type,omitempty"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

type chatTool struct {
	Type     string `json:"type"`
	Function struct {
		Name        string          `json:"name"`
		Description string          `json:"description"`
		Parameters  json.RawMessage `json:"parameters"`
	} `json:"function"`
}

type chatCompletionRequest struct {
	Model                   string        `json:"model"`
	Messages                []chatMessage `json:"messages"`
	Stream                  bool          `json:"stream"`
	Temperature             *float64      `json:"temperature"`
	TopP                    *float64      `json:"top_p"`
	MaxTokens               *int          `json:"max_tokens"`
	MaxCompletionTokens     *int          `json:"max_completion_tokens"`
	Thinking                *string       `json:"thinking"`
	ReasoningEffort         *string       `json:"reasoning_effort"`
	SkipDefaultSystemPrompt bool          `json:"skip_default_system_prompt"`
	Tools                   []chatTool    `json:"tools"`
	StreamOptions           *struct {
		IncludeUsage      bool `json:"include_usage"`
		IncludeToolEvents bool `json:"include_tool_events"`
	} `json:"stream_options"`
}

type completionTokensDetails struct {
	ReasoningTokens int `json:"reasoning_tokens"`
}

type usagePayload struct {
	PromptTokens            int                      `json:"prompt_tokens"`
	CompletionTokens        int                      `json:"completion_tokens"`
	TotalTokens             int                      `json:"total_tokens"`
	CompletionTokensDetails *completionTokensDetails `json:"completion_tokens_details,omitempty"`
}

func toUsagePayload(u provider.Usage) usagePayload {
	p := usagePayload{
		PromptTokens:     u.PromptTokens,
		CompletionTokens: u.CompletionTokens,
		TotalTokens:      u.PromptTokens + u.CompletionTokens,
	}
	if u.ThinkingTokens > 0 {
		p.CompletionTokensDetails = &completionTokensDetails{ReasoningTokens: u.ThinkingTokens}
	}
	return p
}

type chatResponseMessage struct {
	Role             string         `json:"role"`
	Content          string         `json:"content"`
	ReasoningContent string         `json:"reasoning_content,omitempty"`
	ToolCalls        []chatToolCall `json:"tool_calls,omitempty"`
}

type chatChoice struct {
	Index        int                 `json:"index"`
	Message      chatResponseMessage `json:"message"`
	FinishReason string              `json:"finish_reason"`
}

type chatCompletionResponse struct {
	ID          string            `json:"id"`
	Object      string            `json:"object"`
	Created     int64             `json:"created"`
	Model       string            `json:"model"`
	Choices     []chatChoice      `json:"choices"`
	Usage       usagePayload      `json:"usage"`
	ToolResults []toolResultEntry `json:"tool_results,omitempty"`
}

type chunkChoice struct {
	Index        int            `json:"index"`
	Delta        map[string]any `json:"delta"`
	FinishReason *string        `json:"finish_reason"`
}

type chatCompletionChunk struct {
	ID      string        `json:"id"`
	Object  string        `json:"object"`
	Created int64         `json:"created"`
	Model   string        `json:"model"`
	Choices []chunkChoice `json:"choices"`
	Usage   *usagePayload `json:"usage,omitempty"`
}

func toChatToolCall(tc provider.ToolCall) chatToolCall {
	out := chatToolCall{ID: tc.ID, Type: "function"}
	out.Function.Name = tc.Name
	out.Function.Arguments = tc.Arguments
	return out
}

func estimateChatTokens(req *chatCompletionRequest, modelCfg config.ModelConfig) billing.Estimate {
	prompt := 0
	for _, m := range req.Messages {
		prompt += 4 + (len(m.Content)+len(m.Name)+len(m.ToolCallID))/4
		for _, tc := range m.ToolCalls {
			prompt += 4 + (len(tc.Function.Name)+len(tc.Function.Arguments))/4
		}
	}
	for _, t := range req.Tools {
		prompt += 8 + (len(t.Function.Name)+len(t.Function.Description)+len(t.Function.Parameters))/4
	}
	if prompt < 1 {
		prompt = 1
	}
	completion := 0
	if req.MaxCompletionTokens != nil {
		completion = *req.MaxCompletionTokens
	} else if req.MaxTokens != nil {
		completion = *req.MaxTokens
	} else if modelCfg.Generation != nil && modelCfg.Generation.MaxTokens != nil {
		completion = *modelCfg.Generation.MaxTokens
	} else {
		completion = modelCfg.MaxOutputTokens
	}
	if completion < 0 {
		completion = 0
	}
	return billing.Estimate{PromptTokens: prompt, CompletionTokens: completion}
}

func (s *Server) handleChatCompletions(w http.ResponseWriter, r *http.Request, key *store.APIKey) {
	var req chatCompletionRequest
	body := http.MaxBytesReader(w, r.Body, maxRequestBodyBytes)
	if err := json.NewDecoder(body).Decode(&req); err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "invalid_body",
			"invalid JSON body: "+err.Error())
		return
	}

	if req.Model == "" {
		writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "invalid_request", "model is required")
		return
	}
	modelCfg, ok := s.cat.Get(req.Model)
	if !ok {
		writeAPIError(w, http.StatusNotFound, "invalid_request_error", "model_not_found",
			fmt.Sprintf("The model %q does not exist in the catalog", req.Model))
		return
	}
	if len(req.Messages) == 0 {
		writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "invalid_request",
			"messages must contain at least one message")
		return
	}
	for i, m := range req.Messages {
		switch m.Role {
		case "system", "user", "assistant":
		case "tool":
			if m.ToolCallID == "" {
				writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "invalid_request",
					fmt.Sprintf("messages[%d].tool_call_id is required when role is tool", i))
				return
			}
		default:
			writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "invalid_request",
				fmt.Sprintf("messages[%d].role must be one of system, user, assistant, tool", i))
			return
		}
	}

	mode, err := resolveThinkingMode(modelCfg, req.Thinking, req.ReasoningEffort)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "invalid_thinking_mode", err.Error())
		return
	}

	reservation, err := s.billing.PrecheckAndReserve(r.Context(), key, modelCfg, estimateChatTokens(&req, modelCfg))
	if err != nil {
		switch {
		case errors.Is(err, billing.ErrInsufficientCredits):
			writeAPIError(w, http.StatusPaymentRequired, "billing_error", "insufficient_credits",
				fmt.Sprintf("insufficient %s: top up your account balance", s.billing.Unit().Plural))
		case errors.Is(err, billing.ErrQuotaExceeded):
			writeAPIError(w, http.StatusPaymentRequired, "billing_error", "quota_exceeded",
				"the active subscription quota for the current period is exhausted")
		case errors.Is(err, billing.ErrCreditLimitExceeded):
			writeAPIError(w, http.StatusPaymentRequired, "billing_error", "credit_limit_exceeded",
				"the account reached the unpaid balance limit; settle the balance to continue")
		default:
			s.logger.Error("billing precheck failed", "model", modelCfg.ID, "err", err)
			writeAPIError(w, http.StatusInternalServerError, "server_error", "internal_error",
				"could not verify the account billing status")
		}
		return
	}
	defer reservation.Release()

	extra := map[string]any{}
	options := map[string]any{}
	if mode != "" && modelCfg.Thinking != nil {
		if tm, ok := modelCfg.Thinking.Modes[mode]; ok {
			if tm.InOptions {
				options[tm.Param] = tm.Value
			} else {
				extra[tm.Param] = tm.Value
			}
		}
	}

	msgs := chatMessages(req.Messages, buildInjectedPrompt(s.cfg.SystemPrompt, modelCfg, time.Now()), req.SkipDefaultSystemPrompt)
	temperature := req.Temperature
	topP := req.TopP
	maxTokens := req.MaxTokens
	if req.MaxCompletionTokens != nil {
		maxTokens = req.MaxCompletionTokens
	}
	if g := modelCfg.Generation; g != nil {
		if temperature == nil {
			temperature = g.Temperature
		}
		if topP == nil {
			topP = g.TopP
		}
		if maxTokens == nil {
			maxTokens = g.MaxTokens
		}
	}
	params := provider.ChatParams{
		Model:       modelCfg.UpstreamModel,
		Messages:    msgs,
		Temperature: temperature,
		TopP:        topP,
		MaxTokens:   maxTokens,
		Extra:       extra,
		Options:     options,
	}

	prov := s.providers[modelCfg.Provider]
	if prov == nil {
		writeAPIError(w, http.StatusBadGateway, "server_error", "provider_unavailable",
			fmt.Sprintf("provider %q is not configured", modelCfg.Provider))
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), s.cfg.Server.RequestTimeout.Duration)
	defer cancel()

	reg, err := s.buildToolRegistry(ctx, modelCfg, req.Tools)
	if err != nil {
		status, errType, code, msg, logStatus := classifyChatError(r, err)
		if logStatus == "cancelled" {
			return
		}
		writeAPIError(w, status, errType, code, msg)
		return
	}
	maxIter := s.cfg.MaxToolIterations
	if maxIter <= 0 {
		maxIter = config.DefaultMaxToolIterations
	}

	id := newChatCompletionID()
	created := time.Now().Unix()
	start := time.Now()

	if req.Stream {
		includeUsage := req.StreamOptions != nil && req.StreamOptions.IncludeUsage
		includeToolEvents := req.StreamOptions != nil && req.StreamOptions.IncludeToolEvents
		s.streamChat(w, r, ctx, key, modelCfg, prov, params, reg, maxIter, id, created, start, includeUsage, includeToolEvents)
		return
	}
	s.nonStreamChat(w, r, ctx, key, modelCfg, prov, params, reg, maxIter, id, created, start)
}

func resolveThinkingMode(m config.ModelConfig, thinking, reasoningEffort *string) (string, error) {
	tc := m.Thinking
	if tc == nil {
		if thinking != nil {
			return "", fmt.Errorf("model %q does not support thinking modes", m.ID)
		}
		return "", nil
	}
	modes := catalog.ModeNames(tc)
	if thinking != nil {
		if _, ok := tc.Modes[*thinking]; !ok {
			return "", fmt.Errorf("unknown thinking mode %q for model %q (available: %s)",
				*thinking, m.ID, strings.Join(modes, ", "))
		}
		return *thinking, nil
	}
	if reasoningEffort != nil {
		if _, ok := tc.Modes[*reasoningEffort]; ok {
			return *reasoningEffort, nil
		}
		return "", fmt.Errorf("unknown reasoning_effort %q for model %q (available thinking modes: %s)",
			*reasoningEffort, m.ID, strings.Join(modes, ", "))
	}
	return tc.Default, nil
}

func (s *Server) nonStreamChat(w http.ResponseWriter, r *http.Request, ctx context.Context, key *store.APIKey, modelCfg config.ModelConfig, prov provider.Provider, params provider.ChatParams, reg *toolRegistry, maxIter int, id string, created int64, start time.Time) {
	outcome, err := s.executeChat(ctx, key, modelCfg, prov, params, reg, maxIter, nil, nil)
	if err != nil {
		s.failChat(w, r, key, modelCfg, outcome.usage, outcome.executed, start, false, err)
		return
	}
	s.recordUsage(key, modelCfg, outcome.usage, time.Since(start), "ok", false, outcome.executed)

	msg := chatResponseMessage{
		Role:             "assistant",
		Content:          outcome.content,
		ReasoningContent: outcome.reasoning,
	}
	for _, tc := range outcome.toolCalls {
		msg.ToolCalls = append(msg.ToolCalls, toChatToolCall(tc))
	}
	writeJSON(w, http.StatusOK, chatCompletionResponse{
		ID:      id,
		Object:  "chat.completion",
		Created: created,
		Model:   modelCfg.ID,
		Choices: []chatChoice{{
			Index:        0,
			Message:      msg,
			FinishReason: outcome.finishReason,
		}},
		Usage:       toUsagePayload(outcome.usage),
		ToolResults: outcome.toolResults,
	})
}

func (s *Server) streamChat(w http.ResponseWriter, r *http.Request, ctx context.Context, key *store.APIKey, modelCfg config.ModelConfig, prov provider.Provider, params provider.ChatParams, reg *toolRegistry, maxIter int, id string, created int64, start time.Time, includeUsage, includeToolEvents bool) {
	flusher, canFlush := w.(http.Flusher)
	if !canFlush {
		writeAPIError(w, http.StatusInternalServerError, "server_error", "internal_error",
			"streaming is not supported by the response writer")
		return
	}

	started := false

	startSSE := func() error {
		if started {
			return nil
		}
		h := w.Header()
		h.Set("Content-Type", "text/event-stream")
		h.Set("Cache-Control", "no-cache")
		h.Set("Connection", "keep-alive")
		h.Set("X-Accel-Buffering", "no")
		w.WriteHeader(http.StatusOK)
		started = true
		return writeSSE(w, flusher, chatCompletionChunk{
			ID: id, Object: "chat.completion.chunk", Created: created, Model: modelCfg.ID,
			Choices: []chunkChoice{{
				Index: 0,
				Delta: map[string]any{"role": "assistant"},
			}},
		})
	}

	onText := func(content, reasoning string) error {
		if content == "" && reasoning == "" {
			return nil
		}
		if err := startSSE(); err != nil {
			return err
		}
		delta := map[string]any{}
		if reasoning != "" {
			delta["reasoning_content"] = reasoning
		}
		if content != "" {
			delta["content"] = content
		}
		return writeSSE(w, flusher, chatCompletionChunk{
			ID: id, Object: "chat.completion.chunk", Created: created, Model: modelCfg.ID,
			Choices: []chunkChoice{{Index: 0, Delta: delta}},
		})
	}

	var onToolEvent toolEventEmitter
	if includeToolEvents {
		onToolEvent = func(ev toolEvent) error {
			if err := startSSE(); err != nil {
				return err
			}
			return writeSSE(w, flusher, ev)
		}
	}

	outcome, err := s.executeChat(ctx, key, modelCfg, prov, params, reg, maxIter, onText, onToolEvent)
	if err != nil {
		status, errType, code, msg, logStatus := classifyChatError(r, err)
		s.recordUsage(key, modelCfg, outcome.usage, time.Since(start), logStatus, true, outcome.executed)
		if logStatus == "cancelled" {
			return
		}
		if !started {
			writeAPIError(w, status, errType, code, msg)
			return
		}
		// The stream is already in flight: report the failure in-band.
		_ = writeSSE(w, flusher, apiErrorEnvelope{Error: apiError{Message: msg, Type: errType, Code: code}})
		io.WriteString(w, "data: [DONE]\n\n")
		flusher.Flush()
		return
	}

	s.recordUsage(key, modelCfg, outcome.usage, time.Since(start), "ok", true, outcome.executed)

	if err := startSSE(); err != nil {
		return
	}
	if len(outcome.toolCalls) > 0 {
		deltas := make([]map[string]any, 0, len(outcome.toolCalls))
		for i, tc := range outcome.toolCalls {
			deltas = append(deltas, map[string]any{
				"index": i,
				"id":    tc.ID,
				"type":  "function",
				"function": map[string]any{
					"name":      tc.Name,
					"arguments": tc.Arguments,
				},
			})
		}
		if err := writeSSE(w, flusher, chatCompletionChunk{
			ID: id, Object: "chat.completion.chunk", Created: created, Model: modelCfg.ID,
			Choices: []chunkChoice{{Index: 0, Delta: map[string]any{"tool_calls": deltas}}},
		}); err != nil {
			return
		}
	}
	finish := outcome.finishReason
	if err := writeSSE(w, flusher, chatCompletionChunk{
		ID: id, Object: "chat.completion.chunk", Created: created, Model: modelCfg.ID,
		Choices: []chunkChoice{{Index: 0, Delta: map[string]any{}, FinishReason: &finish}},
	}); err != nil {
		return
	}
	if includeUsage {
		up := toUsagePayload(outcome.usage)
		if err := writeSSE(w, flusher, chatCompletionChunk{
			ID: id, Object: "chat.completion.chunk", Created: created, Model: modelCfg.ID,
			Choices: []chunkChoice{}, Usage: &up,
		}); err != nil {
			return
		}
	}
	io.WriteString(w, "data: [DONE]\n\n")
	flusher.Flush()
}

// failChat records the failure and writes an OpenAI-style error response,
// unless the client already went away.
func (s *Server) failChat(w http.ResponseWriter, r *http.Request, key *store.APIKey, modelCfg config.ModelConfig, usage provider.Usage, toolCalls int, start time.Time, stream bool, err error) {
	status, errType, code, msg, logStatus := classifyChatError(r, err)
	s.recordUsage(key, modelCfg, usage, time.Since(start), logStatus, stream, toolCalls)
	if logStatus == "cancelled" {
		return
	}
	s.logger.Warn("chat request failed", "model", modelCfg.ID, "code", code, "err", err)
	writeAPIError(w, status, errType, code, msg)
}

// classifyChatError maps an error from a provider or the server into an API
// error and a usage log status. A zero status means nothing should be written
// because the client is gone.
func classifyChatError(r *http.Request, err error) (status int, errType, code, msg, logStatus string) {
	if r.Context().Err() != nil {
		return 0, "", "", "", "cancelled"
	}
	var pe *provider.Error
	if errors.As(err, &pe) {
		return pe.Status, pe.Type, pe.Code, pe.Message, "error"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return http.StatusGatewayTimeout, "server_error", "upstream_timeout",
			"the model did not finish within the configured request_timeout", "error"
	}
	if errors.Is(err, context.Canceled) {
		return 0, "", "", "", "cancelled"
	}
	return http.StatusInternalServerError, "server_error", "internal_error", "internal server error", "error"
}

func (s *Server) recordUsage(key *store.APIKey, modelCfg config.ModelConfig, u provider.Usage, latency time.Duration, status string, stream bool, toolCalls int) {
	ev := store.UsageEvent{
		TS:               time.Now().UTC(),
		ModelID:          modelCfg.ID,
		Provider:         modelCfg.Provider,
		PromptTokens:     u.PromptTokens,
		CompletionTokens: u.CompletionTokens,
		ThinkingTokens:   u.ThinkingTokens,
		ToolCalls:        toolCalls,
		LatencyMs:        latency.Milliseconds(),
		Status:           status,
		Stream:           stream,
	}
	if key != nil {
		ev.KeyID = key.ID
		ev.KeyName = key.Name
		ev.AccountID = key.AccountID
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := s.billing.RecordUsage(ctx, ev, modelCfg, billing.Billable(key)); err != nil {
		s.logger.Error("record usage failed", "err", err)
	}
}

func writeSSE(w http.ResponseWriter, flusher http.Flusher, payload any) error {
	data, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(w, "data: %s\n\n", data); err != nil {
		return err
	}
	flusher.Flush()
	return nil
}

func newChatCompletionID() string {
	buf := make([]byte, 12)
	if _, err := rand.Read(buf); err != nil {
		return fmt.Sprintf("chatcmpl-%d", time.Now().UnixNano())
	}
	return "chatcmpl-" + hex.EncodeToString(buf)
}
