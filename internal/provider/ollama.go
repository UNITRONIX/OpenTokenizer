package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
)

type ollama struct {
	name    string
	base    string
	headers map[string]string
	client  *http.Client
}

func newOllama(name, baseURL string, headers map[string]string) *ollama {
	return &ollama{
		name:    name,
		base:    strings.TrimRight(baseURL, "/"),
		headers: headers,
		client:  &http.Client{},
	}
}

func (o *ollama) Name() string {
	return o.name
}

func (o *ollama) newRequest(ctx context.Context, method, path string, body io.Reader) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, o.base+path, body)
	if err != nil {
		return nil, err
	}
	for k, v := range o.headers {
		req.Header.Set(k, v)
	}
	return req, nil
}

func (o *ollama) Health(ctx context.Context) error {
	req, err := o.newRequest(ctx, http.MethodGet, "/api/tags", nil)
	if err != nil {
		return Unavailable(o.name, err)
	}
	resp, err := o.client.Do(req)
	if err != nil {
		return transportError(o.name, err)
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return Unavailable(o.name, fmt.Errorf("HTTP %d from /api/tags", resp.StatusCode))
	}
	return nil
}

func (o *ollama) ListModels(ctx context.Context) ([]string, error) {
	req, err := o.newRequest(ctx, http.MethodGet, "/api/tags", nil)
	if err != nil {
		return nil, Unavailable(o.name, err)
	}
	resp, err := o.client.Do(req)
	if err != nil {
		return nil, transportError(o.name, err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, Unavailable(o.name, fmt.Errorf("HTTP %d from /api/tags: %s", resp.StatusCode, readErrorBody(resp)))
	}
	defer resp.Body.Close()

	var out struct {
		Models []struct {
			Name string `json:"name"`
		} `json:"models"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, streamError(o.name, ctx, err)
	}
	names := make([]string, 0, len(out.Models))
	for _, m := range out.Models {
		names = append(names, m.Name)
	}
	return names, nil
}

func ollamaMessages(msgs []Message) []map[string]any {
	out := make([]map[string]any, 0, len(msgs))
	for _, m := range msgs {
		msg := map[string]any{"role": m.Role, "content": m.Content}
		if len(m.ToolCalls) > 0 {
			calls := make([]map[string]any, 0, len(m.ToolCalls))
			for _, tc := range m.ToolCalls {
				args := any(map[string]any{})
				if tc.Arguments != "" {
					var parsed any
					if err := json.Unmarshal([]byte(tc.Arguments), &parsed); err == nil && parsed != nil {
						args = parsed
					}
				}
				calls = append(calls, map[string]any{
					"function": map[string]any{"name": tc.Name, "arguments": args},
				})
			}
			msg["tool_calls"] = calls
		}
		if m.Role == "tool" && m.Name != "" {
			msg["tool_name"] = m.Name
		}
		out = append(out, msg)
	}
	return out
}

func ollamaArguments(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return "{}"
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err == nil && s != "" {
			return s
		}
	}
	var buf bytes.Buffer
	if err := json.Compact(&buf, trimmed); err == nil {
		return buf.String()
	}
	return string(trimmed)
}

func (o *ollama) Chat(ctx context.Context, p ChatParams, emit func(Chunk) error) (Usage, error) {
	var usage Usage

	body := map[string]any{
		"model":    p.Model,
		"messages": ollamaMessages(p.Messages),
		"stream":   true,
	}
	if len(p.Tools) > 0 {
		body["tools"] = openAITools(p.Tools)
	}
	for k, v := range p.Extra {
		body[k] = v
	}
	opts := map[string]any{}
	for k, v := range p.Options {
		opts[k] = v
	}
	if p.Temperature != nil {
		opts["temperature"] = *p.Temperature
	}
	if p.TopP != nil {
		opts["top_p"] = *p.TopP
	}
	if p.MaxTokens != nil {
		opts["num_predict"] = *p.MaxTokens
	}
	if len(opts) > 0 {
		body["options"] = opts
	}

	payload, err := json.Marshal(body)
	if err != nil {
		return usage, &Error{Status: http.StatusInternalServerError, Type: "server_error", Code: "internal_error", Message: err.Error()}
	}
	req, err := o.newRequest(ctx, http.MethodPost, "/api/chat", bytes.NewReader(payload))
	if err != nil {
		return usage, Unavailable(o.name, err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := o.client.Do(req)
	if err != nil {
		return usage, transportError(o.name, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return usage, UpstreamStatus(o.name, resp.StatusCode, readErrorBody(resp))
	}

	dec := json.NewDecoder(resp.Body)
	sawDone := false
	hadToolCalls := false
	for {
		var line struct {
			Message struct {
				Content   string `json:"content"`
				Thinking  string `json:"thinking"`
				ToolCalls []struct {
					ID       string `json:"id"`
					Function struct {
						Name      string          `json:"name"`
						Arguments json.RawMessage `json:"arguments"`
					} `json:"function"`
				} `json:"tool_calls"`
			} `json:"message"`
			Done            bool   `json:"done"`
			DoneReason      string `json:"done_reason"`
			PromptEvalCount int    `json:"prompt_eval_count"`
			EvalCount       int    `json:"eval_count"`
			Error           string `json:"error"`
		}
		if err := dec.Decode(&line); err != nil {
			if err == io.EOF {
				break
			}
			return usage, streamError(o.name, ctx, err)
		}
		if line.Error != "" {
			return usage, &Error{
				Status:  http.StatusBadGateway,
				Type:    "server_error",
				Code:    "upstream_error",
				Message: fmt.Sprintf("provider %q: %s", o.name, line.Error),
			}
		}
		if line.Message.Content != "" || line.Message.Thinking != "" {
			if err := emit(Chunk{Content: line.Message.Content, Reasoning: line.Message.Thinking}); err != nil {
				return usage, err
			}
		}
		if len(line.Message.ToolCalls) > 0 {
			calls := make([]ToolCall, 0, len(line.Message.ToolCalls))
			for _, tc := range line.Message.ToolCalls {
				id := tc.ID
				if id == "" {
					id = newToolCallID()
				}
				calls = append(calls, ToolCall{
					ID:        id,
					Name:      tc.Function.Name,
					Arguments: ollamaArguments(tc.Function.Arguments),
				})
			}
			hadToolCalls = true
			if err := emit(Chunk{ToolCalls: calls}); err != nil {
				return usage, err
			}
		}
		if line.Done {
			sawDone = true
			usage.PromptTokens = line.PromptEvalCount
			usage.CompletionTokens = line.EvalCount
			reason := mapFinishReason(line.DoneReason)
			if hadToolCalls && reason == "stop" {
				reason = "tool_calls"
			}
			if err := emit(Chunk{FinishReason: reason}); err != nil {
				return usage, err
			}
			break
		}
	}
	if !sawDone {
		return usage, &Error{
			Status:  http.StatusBadGateway,
			Type:    "server_error",
			Code:    "upstream_error",
			Message: fmt.Sprintf("provider %q ended the stream unexpectedly", o.name),
		}
	}
	return usage, nil
}
