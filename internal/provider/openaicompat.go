package provider

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
)

type openAICompat struct {
	name    string
	base    string
	apiKey  string
	headers map[string]string
	client  *http.Client
}

func newOpenAICompatible(name, baseURL, apiKey string, headers map[string]string) *openAICompat {
	return &openAICompat{
		name:    name,
		base:    strings.TrimRight(baseURL, "/"),
		apiKey:  apiKey,
		headers: headers,
		client:  &http.Client{},
	}
}

func (c *openAICompat) Name() string {
	return c.name
}

func (c *openAICompat) newRequest(ctx context.Context, method, path string, body io.Reader) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return nil, err
	}
	if c.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.apiKey)
	}
	for k, v := range c.headers {
		req.Header.Set(k, v)
	}
	return req, nil
}

func (c *openAICompat) Health(ctx context.Context) error {
	req, err := c.newRequest(ctx, http.MethodGet, "/models", nil)
	if err != nil {
		return Unavailable(c.name, err)
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return transportError(c.name, err)
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return Unavailable(c.name, fmt.Errorf("HTTP %d from /models", resp.StatusCode))
	}
	return nil
}

func (c *openAICompat) ListModels(ctx context.Context) ([]string, error) {
	req, err := c.newRequest(ctx, http.MethodGet, "/models", nil)
	if err != nil {
		return nil, Unavailable(c.name, err)
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return nil, transportError(c.name, err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, Unavailable(c.name, fmt.Errorf("HTTP %d from /models: %s", resp.StatusCode, readErrorBody(resp)))
	}
	defer resp.Body.Close()

	var out struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, streamError(c.name, ctx, err)
	}
	names := make([]string, 0, len(out.Data))
	for _, m := range out.Data {
		names = append(names, m.ID)
	}
	return names, nil
}

type oaiUsage struct {
	PromptTokens            int `json:"prompt_tokens"`
	CompletionTokens        int `json:"completion_tokens"`
	CompletionTokensDetails *struct {
		ReasoningTokens int `json:"reasoning_tokens"`
	} `json:"completion_tokens_details"`
}

func (u *oaiUsage) toUsage() Usage {
	if u == nil {
		return Usage{}
	}
	usage := Usage{
		PromptTokens:     u.PromptTokens,
		CompletionTokens: u.CompletionTokens,
	}
	if u.CompletionTokensDetails != nil {
		usage.ThinkingTokens = u.CompletionTokensDetails.ReasoningTokens
	}
	return usage
}

func openAITools(defs []ToolDefinition) []map[string]any {
	tools := make([]map[string]any, 0, len(defs))
	for _, t := range defs {
		fn := map[string]any{"name": t.Name}
		if t.Description != "" {
			fn["description"] = t.Description
		}
		var params any
		if len(t.Parameters) > 0 {
			if err := json.Unmarshal(t.Parameters, &params); err != nil {
				params = nil
			}
		}
		if params == nil {
			params = map[string]any{"type": "object", "properties": map[string]any{}}
		}
		fn["parameters"] = params
		tools = append(tools, map[string]any{"type": "function", "function": fn})
	}
	return tools
}

func openAIMessages(msgs []Message) []map[string]any {
	out := make([]map[string]any, 0, len(msgs))
	for _, m := range msgs {
		msg := map[string]any{"role": m.Role, "content": m.Content}
		if len(m.ToolCalls) > 0 {
			calls := make([]map[string]any, 0, len(m.ToolCalls))
			for _, tc := range m.ToolCalls {
				calls = append(calls, map[string]any{
					"id":   tc.ID,
					"type": "function",
					"function": map[string]any{
						"name":      tc.Name,
						"arguments": tc.Arguments,
					},
				})
			}
			msg["tool_calls"] = calls
		}
		if m.Role == "tool" {
			msg["tool_call_id"] = m.ToolCallID
		}
		out = append(out, msg)
	}
	return out
}

type oaiToolCallDelta struct {
	Index    int    `json:"index"`
	ID       string `json:"id"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

type toolCallBuilder struct {
	id   string
	name strings.Builder
	args strings.Builder
}

type toolCallAccumulator struct {
	order    []int
	builders map[int]*toolCallBuilder
}

func (a *toolCallAccumulator) add(deltas []oaiToolCallDelta) {
	if len(deltas) > 0 && a.builders == nil {
		a.builders = map[int]*toolCallBuilder{}
	}
	for _, d := range deltas {
		b := a.builders[d.Index]
		if b == nil {
			b = &toolCallBuilder{}
			a.builders[d.Index] = b
			a.order = append(a.order, d.Index)
		}
		if d.ID != "" {
			b.id = d.ID
		}
		b.name.WriteString(d.Function.Name)
		b.args.WriteString(d.Function.Arguments)
	}
}

func (a *toolCallAccumulator) take() []ToolCall {
	if len(a.order) == 0 {
		return nil
	}
	sort.Ints(a.order)
	calls := make([]ToolCall, 0, len(a.order))
	for _, idx := range a.order {
		b := a.builders[idx]
		id := b.id
		if id == "" {
			id = newToolCallID()
		}
		args := b.args.String()
		if args == "" {
			args = "{}"
		}
		calls = append(calls, ToolCall{ID: id, Name: b.name.String(), Arguments: args})
	}
	a.order = nil
	a.builders = nil
	return calls
}

func (c *openAICompat) Chat(ctx context.Context, p ChatParams, emit func(Chunk) error) (Usage, error) {
	var usage Usage

	body := map[string]any{
		"model":          p.Model,
		"messages":       openAIMessages(p.Messages),
		"stream":         true,
		"stream_options": map[string]any{"include_usage": true},
	}
	if p.Temperature != nil {
		body["temperature"] = *p.Temperature
	}
	if p.TopP != nil {
		body["top_p"] = *p.TopP
	}
	if p.MaxTokens != nil {
		body["max_tokens"] = *p.MaxTokens
	}
	if len(p.Tools) > 0 {
		body["tools"] = openAITools(p.Tools)
	}
	for k, v := range p.Extra {
		body[k] = v
	}

	payload, err := json.Marshal(body)
	if err != nil {
		return usage, &Error{Status: http.StatusInternalServerError, Type: "server_error", Code: "internal_error", Message: err.Error()}
	}
	req, err := c.newRequest(ctx, http.MethodPost, "/chat/completions", bytes.NewReader(payload))
	if err != nil {
		return usage, Unavailable(c.name, err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.client.Do(req)
	if err != nil {
		return usage, transportError(c.name, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return usage, UpstreamStatus(c.name, resp.StatusCode, readErrorBody(resp))
	}

	if !strings.Contains(resp.Header.Get("Content-Type"), "text/event-stream") {
		return c.chatNonStream(ctx, resp.Body, emit)
	}

	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	var acc toolCallAccumulator
	finishEmitted := false
	emitPending := func() (bool, error) {
		calls := acc.take()
		if len(calls) == 0 {
			return false, nil
		}
		return true, emit(Chunk{ToolCalls: calls})
	}
	for scanner.Scan() {
		line := strings.TrimRight(scanner.Text(), "\r")
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if payload == "" {
			continue
		}
		if payload == "[DONE]" {
			break
		}

		var chunk struct {
			Choices []struct {
				Delta struct {
					Content          string             `json:"content"`
					ReasoningContent string             `json:"reasoning_content"`
					Reasoning        string             `json:"reasoning"`
					ToolCalls        []oaiToolCallDelta `json:"tool_calls"`
				} `json:"delta"`
				FinishReason *string `json:"finish_reason"`
			} `json:"choices"`
			Usage *oaiUsage       `json:"usage"`
			Error json.RawMessage `json:"error"`
		}
		if err := json.Unmarshal([]byte(payload), &chunk); err != nil {
			return usage, streamError(c.name, ctx, err)
		}
		if len(chunk.Error) > 0 && string(chunk.Error) != "null" {
			return usage, &Error{
				Status:  http.StatusBadGateway,
				Type:    "server_error",
				Code:    "upstream_error",
				Message: fmt.Sprintf("provider %q: %s", c.name, parseErrorMessage([]byte(payload))),
			}
		}
		if chunk.Usage != nil {
			usage = chunk.Usage.toUsage()
		}
		if len(chunk.Choices) > 0 {
			delta := chunk.Choices[0].Delta
			acc.add(delta.ToolCalls)
			reasoning := delta.ReasoningContent
			if reasoning == "" {
				reasoning = delta.Reasoning
			}
			if delta.Content != "" || reasoning != "" {
				if err := emit(Chunk{Content: delta.Content, Reasoning: reasoning}); err != nil {
					return usage, err
				}
			}
			if fr := chunk.Choices[0].FinishReason; fr != nil && *fr != "" {
				hadCalls, err := emitPending()
				if err != nil {
					return usage, err
				}
				reason := mapFinishReason(*fr)
				if hadCalls && reason == "stop" {
					reason = "tool_calls"
				}
				if err := emit(Chunk{FinishReason: reason}); err != nil {
					return usage, err
				}
				finishEmitted = true
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return usage, streamError(c.name, ctx, err)
	}
	hadCalls, err := emitPending()
	if err != nil {
		return usage, err
	}
	if hadCalls && !finishEmitted {
		if err := emit(Chunk{FinishReason: "tool_calls"}); err != nil {
			return usage, err
		}
	}
	return usage, nil
}

func (c *openAICompat) chatNonStream(ctx context.Context, body io.Reader, emit func(Chunk) error) (Usage, error) {
	var out struct {
		Choices []struct {
			Message struct {
				Content          string `json:"content"`
				ReasoningContent string `json:"reasoning_content"`
				Reasoning        string `json:"reasoning"`
				ToolCalls        []struct {
					ID       string `json:"id"`
					Function struct {
						Name      string `json:"name"`
						Arguments string `json:"arguments"`
					} `json:"function"`
				} `json:"tool_calls"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
		Usage *oaiUsage `json:"usage"`
	}
	if err := json.NewDecoder(body).Decode(&out); err != nil {
		return Usage{}, streamError(c.name, ctx, err)
	}
	if len(out.Choices) == 0 {
		return out.Usage.toUsage(), &Error{
			Status:  http.StatusBadGateway,
			Type:    "server_error",
			Code:    "upstream_error",
			Message: fmt.Sprintf("provider %q returned no choices", c.name),
		}
	}
	msg := out.Choices[0].Message
	reasoning := msg.ReasoningContent
	if reasoning == "" {
		reasoning = msg.Reasoning
	}
	if msg.Content != "" || reasoning != "" {
		if err := emit(Chunk{Content: msg.Content, Reasoning: reasoning}); err != nil {
			return out.Usage.toUsage(), err
		}
	}
	if len(msg.ToolCalls) > 0 {
		calls := make([]ToolCall, 0, len(msg.ToolCalls))
		for _, tc := range msg.ToolCalls {
			id := tc.ID
			if id == "" {
				id = newToolCallID()
			}
			args := tc.Function.Arguments
			if args == "" {
				args = "{}"
			}
			calls = append(calls, ToolCall{ID: id, Name: tc.Function.Name, Arguments: args})
		}
		if err := emit(Chunk{ToolCalls: calls}); err != nil {
			return out.Usage.toUsage(), err
		}
	}
	reason := mapFinishReason(out.Choices[0].FinishReason)
	if len(msg.ToolCalls) > 0 && reason == "stop" {
		reason = "tool_calls"
	}
	if err := emit(Chunk{FinishReason: reason}); err != nil {
		return out.Usage.toUsage(), err
	}
	return out.Usage.toUsage(), nil
}
