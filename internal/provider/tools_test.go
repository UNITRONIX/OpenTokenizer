package provider

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestOpenAICompatToolsRequestAndStreamedCalls(t *testing.T) {
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		json.Unmarshal(body, &gotBody)
		sseHandler([]string{
			`data: {"choices":[{"delta":{"content":"szukam "},"finish_reason":null}]}`,
			`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_abc","type":"function","function":{"name":"web__","arguments":"{\"q\":"}}]},"finish_reason":null}]}`,
			`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"name":"search","arguments":"\"kot\"}"}}]},"finish_reason":null}]}`,
			`data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`,
			`data: {"choices":[],"usage":{"prompt_tokens":10,"completion_tokens":4}}`,
			`data: [DONE]`,
		})(w, r)
	}))
	defer srv.Close()

	p := newOpenAICompatible("llama", srv.URL+"/v1", "", nil)
	var content string
	var calls []ToolCall
	var finish string
	usage, err := p.Chat(context.Background(), ChatParams{
		Model: "m",
		Messages: []Message{
			{Role: "user", Content: "znajdź kota"},
			{Role: "assistant", ToolCalls: []ToolCall{{ID: "call_0", Name: "web__search", Arguments: `{"q":"pies"}`}}},
			{Role: "tool", Content: "wynik", ToolCallID: "call_0"},
		},
		Tools: []ToolDefinition{{
			Name:        "web__search",
			Description: "search the web",
			Parameters:  json.RawMessage(`{"type":"object","properties":{"q":{"type":"string"}}}`),
		}},
	}, func(c Chunk) error {
		content += c.Content
		if len(c.ToolCalls) > 0 {
			calls = append(calls, c.ToolCalls...)
		}
		if c.FinishReason != "" {
			finish = c.FinishReason
		}
		return nil
	})
	if err != nil {
		t.Fatalf("Chat: %v", err)
	}
	if content != "szukam " {
		t.Errorf("content = %q", content)
	}
	if finish != "tool_calls" {
		t.Errorf("finish = %q, want tool_calls", finish)
	}
	if len(calls) != 1 {
		t.Fatalf("tool calls = %+v", calls)
	}
	got := calls[0]
	if got.ID != "call_abc" || got.Name != "web__search" || got.Arguments != `{"q":"kot"}` {
		t.Errorf("tool call = %+v", got)
	}
	if usage.PromptTokens != 10 || usage.CompletionTokens != 4 {
		t.Errorf("usage = %+v", usage)
	}

	tools, _ := gotBody["tools"].([]any)
	if len(tools) != 1 {
		t.Fatalf("tools = %v", gotBody["tools"])
	}
	fn := tools[0].(map[string]any)["function"].(map[string]any)
	if fn["name"] != "web__search" || fn["description"] != "search the web" {
		t.Errorf("tool function = %v", fn)
	}
	if _, ok := fn["parameters"].(map[string]any); !ok {
		t.Errorf("parameters not decoded: %v", fn["parameters"])
	}

	msgs, _ := gotBody["messages"].([]any)
	if len(msgs) != 3 {
		t.Fatalf("messages = %v", gotBody["messages"])
	}
	assistant := msgs[1].(map[string]any)
	tc := assistant["tool_calls"].([]any)[0].(map[string]any)
	if tc["id"] != "call_0" || tc["type"] != "function" {
		t.Errorf("assistant tool call = %v", tc)
	}
	if tc["function"].(map[string]any)["arguments"] != `{"q":"pies"}` {
		t.Errorf("assistant tool call args = %v", tc)
	}
	toolMsg := msgs[2].(map[string]any)
	if toolMsg["role"] != "tool" || toolMsg["tool_call_id"] != "call_0" || toolMsg["content"] != "wynik" {
		t.Errorf("tool message = %v", toolMsg)
	}
}

func TestOpenAICompatNonStreamToolCalls(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{
			"choices":[{"message":{"role":"assistant","content":null,"tool_calls":[
				{"id":"call_1","type":"function","function":{"name":"get_time","arguments":"{}"}}
			]},"finish_reason":"tool_calls"}],
			"usage":{"prompt_tokens":3,"completion_tokens":2}
		}`)
	}))
	defer srv.Close()

	p := newOpenAICompatible("llama", srv.URL+"/v1", "", nil)
	var calls []ToolCall
	var finish string
	if _, err := p.Chat(context.Background(), ChatParams{Model: "m"}, func(c Chunk) error {
		calls = append(calls, c.ToolCalls...)
		if c.FinishReason != "" {
			finish = c.FinishReason
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 1 || calls[0].ID != "call_1" || calls[0].Name != "get_time" || calls[0].Arguments != "{}" {
		t.Errorf("calls = %+v", calls)
	}
	if finish != "tool_calls" {
		t.Errorf("finish = %q", finish)
	}
}

func TestOllamaToolsRequestAndResponse(t *testing.T) {
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		json.Unmarshal(body, &gotBody)
		w.Header().Set("Content-Type", "application/x-ndjson")
		lines := []string{
			`{"message":{"role":"assistant","content":"","tool_calls":[{"function":{"name":"web__search","arguments":{"q":"kot"}}}]},"done":false}`,
			`{"message":{"role":"assistant","content":""},"done":true,"done_reason":"stop","prompt_eval_count":20,"eval_count":8}`,
		}
		for _, l := range lines {
			io.WriteString(w, l+"\n")
		}
	}))
	defer srv.Close()

	p := newOllama("test", srv.URL, nil)
	var calls []ToolCall
	var finish string
	if _, err := p.Chat(context.Background(), ChatParams{
		Model: "qwen3:30b",
		Messages: []Message{
			{Role: "user", Content: "znajdź kota"},
			{Role: "assistant", ToolCalls: []ToolCall{{ID: "call_0", Name: "web__search", Arguments: `{"q":"pies"}`}}},
			{Role: "tool", Content: "wynik", Name: "web__search", ToolCallID: "call_0"},
		},
		Tools: []ToolDefinition{{
			Name:       "web__search",
			Parameters: json.RawMessage(`{"type":"object","properties":{"q":{"type":"string"}}}`),
		}},
	}, func(c Chunk) error {
		calls = append(calls, c.ToolCalls...)
		if c.FinishReason != "" {
			finish = c.FinishReason
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 1 || calls[0].Name != "web__search" || calls[0].Arguments != `{"q":"kot"}` || calls[0].ID == "" {
		t.Errorf("calls = %+v", calls)
	}
	if finish != "tool_calls" {
		t.Errorf("finish = %q, want tool_calls", finish)
	}

	if len(gotBody["tools"].([]any)) != 1 {
		t.Errorf("tools = %v", gotBody["tools"])
	}
	msgs := gotBody["messages"].([]any)
	assistant := msgs[1].(map[string]any)
	call := assistant["tool_calls"].([]any)[0].(map[string]any)["function"].(map[string]any)
	args, ok := call["arguments"].(map[string]any)
	if !ok || args["q"] != "pies" {
		t.Errorf("assistant tool arguments should be a JSON object, got %#v", call["arguments"])
	}
	toolMsg := msgs[2].(map[string]any)
	if toolMsg["role"] != "tool" || toolMsg["tool_name"] != "web__search" || toolMsg["content"] != "wynik" {
		t.Errorf("tool message = %v", toolMsg)
	}
}
