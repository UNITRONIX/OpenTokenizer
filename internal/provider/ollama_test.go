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

func TestOllamaChatStream(t *testing.T) {
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/chat" {
			http.NotFound(w, r)
			return
		}
		body, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(body, &gotBody); err != nil {
			t.Errorf("bad request body: %v", err)
		}
		w.Header().Set("Content-Type", "application/x-ndjson")
		flusher := w.(http.Flusher)
		lines := []string{
			`{"message":{"role":"assistant","thinking":"myślę "},"done":false}`,
			`{"message":{"role":"assistant","content":"Cześć"},"done":false}`,
			`{"message":{"role":"assistant","content":"!"},"done":false}`,
			`{"message":{"role":"assistant","content":""},"done":true,"done_reason":"stop","prompt_eval_count":11,"eval_count":7}`,
		}
		for _, l := range lines {
			io.WriteString(w, l+"\n")
			flusher.Flush()
		}
	}))
	defer srv.Close()

	p := newOllama("test", srv.URL+"/", nil)
	temp := 0.5
	maxTokens := 2
	var content, reasoning strings.Builder
	var finish string
	usage, err := p.Chat(context.Background(), ChatParams{
		Model:       "qwen3:30b",
		Messages:    []Message{{Role: "user", Content: "hej"}},
		Temperature: &temp,
		MaxTokens:   &maxTokens,
		Extra:       map[string]any{"think": "high"},
		Options:     map[string]any{"seed": 1},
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
	if content.String() != "Cześć!" {
		t.Errorf("content = %q, want %q", content.String(), "Cześć!")
	}
	if reasoning.String() != "myślę " {
		t.Errorf("reasoning = %q, want %q", reasoning.String(), "myślę ")
	}
	if finish != "stop" {
		t.Errorf("finish reason = %q, want stop", finish)
	}
	if usage.PromptTokens != 11 || usage.CompletionTokens != 7 {
		t.Errorf("usage = %+v, want prompt 11 completion 7", usage)
	}

	if gotBody["model"] != "qwen3:30b" {
		t.Errorf("upstream model = %v", gotBody["model"])
	}
	if gotBody["think"] != "high" {
		t.Errorf("top-level think = %v, want high", gotBody["think"])
	}
	opts, _ := gotBody["options"].(map[string]any)
	if opts["temperature"] != 0.5 {
		t.Errorf("options.temperature = %v, want 0.5", opts["temperature"])
	}
	if opts["num_predict"] != float64(2) {
		t.Errorf("options.num_predict = %v, want 2", opts["num_predict"])
	}
	if opts["seed"] != float64(1) {
		t.Errorf("options.seed = %v, want 1", opts["seed"])
	}
}

func TestOllamaErrorMapping(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		io.WriteString(w, `{"error":"model 'nope' not found"}`)
	}))
	defer srv.Close()

	p := newOllama("test", srv.URL, nil)
	_, err := p.Chat(context.Background(), ChatParams{Model: "nope"}, func(Chunk) error { return nil })
	var perr *Error
	if !errors.As(err, &perr) {
		t.Fatalf("expected *Error, got %T: %v", err, err)
	}
	if perr.Status != http.StatusNotFound || perr.Code != "model_not_found" {
		t.Errorf("unexpected error: %+v", perr)
	}
	if !strings.Contains(perr.Message, "model 'nope' not found") {
		t.Errorf("message lost upstream detail: %q", perr.Message)
	}
}

func TestOllamaListModelsAndHealth(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/tags" {
			http.NotFound(w, r)
			return
		}
		io.WriteString(w, `{"models":[{"name":"qwen3:30b"},{"name":"llama3:8b"}]}`)
	}))
	defer srv.Close()

	p := newOllama("test", srv.URL, nil)
	names, err := p.ListModels(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(names) != 2 || names[0] != "qwen3:30b" || names[1] != "llama3:8b" {
		t.Errorf("unexpected models: %v", names)
	}
	if err := p.Health(context.Background()); err != nil {
		t.Errorf("Health returned error: %v", err)
	}
}
