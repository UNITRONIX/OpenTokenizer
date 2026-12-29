package provider

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func sseHandler(lines []string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)
		for _, l := range lines {
			io.WriteString(w, l+"\n")
			flusher.Flush()
		}
	}
}

func TestOpenAICompatChatStream(t *testing.T) {
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		if got := r.Header.Get("Authorization"); got != "Bearer secret" {
			t.Errorf("Authorization = %q", got)
		}
		if got := r.Header.Get("X-Custom"); got != "yes" {
			t.Errorf("X-Custom = %q", got)
		}
		body, _ := io.ReadAll(r.Body)
		json.Unmarshal(body, &gotBody)
		sseHandler([]string{
			`data: {"choices":[{"delta":{"reasoning_content":"hmm "},"finish_reason":null}]}`,
			``,
			`data: {"choices":[{"delta":{"content":"Hi"},"finish_reason":null}]}`,
			`data: {"choices":[{"delta":{},"finish_reason":"length"}]}`,
			`data: {"choices":[],"usage":{"prompt_tokens":5,"completion_tokens":3,"completion_tokens_details":{"reasoning_tokens":1}}}`,
			`data: [DONE]`,
		})(w, r)
	}))
	defer srv.Close()

	p := newOpenAICompatible("llama", srv.URL+"/v1", "secret", map[string]string{"X-Custom": "yes"})
	var content, reasoning strings.Builder
	var finish string
	usage, err := p.Chat(context.Background(), ChatParams{
		Model:    "qwen3",
		Messages: []Message{{Role: "user", Content: "hej"}},
		Extra:    map[string]any{"reasoning_effort": "high"},
	}, func(c Chunk) error {
		content.WriteString(c.Content)
		reasoning.WriteString(c.Reasoning)
		if c.FinishReason != "" {
			finish = c.FinishReason
		}
		return nil
	})
	if err != nil {
		t.Fatalf("Chat returned error: %v", err)
	}
	if content.String() != "Hi" || reasoning.String() != "hmm " {
		t.Errorf("content=%q reasoning=%q", content.String(), reasoning.String())
	}
	if finish != "length" {
		t.Errorf("finish = %q, want length", finish)
	}
	if usage.PromptTokens != 5 || usage.CompletionTokens != 3 || usage.ThinkingTokens != 1 {
		t.Errorf("usage = %+v", usage)
	}
	if gotBody["reasoning_effort"] != "high" {
		t.Errorf("reasoning_effort not forwarded: %v", gotBody["reasoning_effort"])
	}
	so, _ := gotBody["stream_options"].(map[string]any)
	if so["include_usage"] != true {
		t.Errorf("stream_options.include_usage = %v, want true", so["include_usage"])
	}
	if gotBody["stream"] != true {
		t.Errorf("stream = %v, want true", gotBody["stream"])
	}
}

func TestOpenAICompatNonStreamFallback(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{
			"choices":[{"message":{"role":"assistant","content":"hello","reasoning_content":"think"},"finish_reason":"stop"}],
			"usage":{"prompt_tokens":2,"completion_tokens":1}
		}`)
	}))
	defer srv.Close()

	p := newOpenAICompatible("llama", srv.URL+"/v1", "", nil)
	var content, reasoning strings.Builder
	var finish string
	usage, err := p.Chat(context.Background(), ChatParams{Model: "m"}, func(c Chunk) error {
		content.WriteString(c.Content)
		reasoning.WriteString(c.Reasoning)
		if c.FinishReason != "" {
			finish = c.FinishReason
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if content.String() != "hello" || reasoning.String() != "think" || finish != "stop" {
		t.Errorf("content=%q reasoning=%q finish=%q", content.String(), reasoning.String(), finish)
	}
	if usage.PromptTokens != 2 || usage.CompletionTokens != 1 {
		t.Errorf("usage = %+v", usage)
	}
}

func TestOpenAICompatUpstreamError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		io.WriteString(w, `{"error":{"message":"boom"}}`)
	}))
	defer srv.Close()

	p := newOpenAICompatible("llama", srv.URL+"/v1", "", nil)
	_, err := p.Chat(context.Background(), ChatParams{Model: "m"}, func(Chunk) error { return nil })
	var perr *Error
	if !errors.As(err, &perr) {
		t.Fatalf("expected *Error, got %T: %v", err, err)
	}
	if perr.Status != http.StatusBadGateway || perr.Code != "upstream_error" || !strings.Contains(perr.Message, "boom") {
		t.Errorf("unexpected error: %+v", perr)
	}
}

func TestExternalPluginContract(t *testing.T) {
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		switch r.URL.Path {
		case "/v1/models":
			io.WriteString(w, `{"object":"list","data":[{"id":"plugin-model"}]}`)
		case "/v1/chat/completions":
			sseHandler([]string{
				`data: {"choices":[{"delta":{"content":"ok"},"finish_reason":"stop"}]}`,
				`data: [DONE]`,
			})(w, r)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	p := newExternal("plugin", srv.URL, "", nil)
	names, err := p.ListModels(context.Background())
	if err != nil || len(names) != 1 || names[0] != "plugin-model" {
		t.Fatalf("ListModels = %v, %v", names, err)
	}
	var content strings.Builder
	if _, err := p.Chat(context.Background(), ChatParams{Model: "plugin-model"}, func(c Chunk) error {
		content.WriteString(c.Content)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if content.String() != "ok" {
		t.Errorf("content = %q", content.String())
	}
	if len(paths) != 2 || paths[0] != "/v1/models" || paths[1] != "/v1/chat/completions" {
		t.Errorf("unexpected plugin paths: %v", paths)
	}
}
