package api

import (
	"testing"
	"time"

	"github.com/UNITRONIX/OpenTokenizer/internal/config"
)

func strPtr(s string) *string { return &s }
func boolPtr(b bool) *bool    { return &b }

func TestBuildInjectedPrompt(t *testing.T) {
	now := time.Date(2026, 12, 29, 14, 5, 0, 0, time.UTC)
	model := config.ModelConfig{ID: "cactus-xt", DisplayName: "Cactus XT"}

	cases := []struct {
		name         string
		globalPrompt string
		model        config.ModelConfig
		want         string
	}{
		{
			name:  "nothing configured",
			model: model,
		},
		{
			name:         "global only",
			globalPrompt: "Jesteś asystentem.",
			model:        model,
			want:         "Jesteś asystentem.",
		},
		{
			name:         "global and model prompt",
			globalPrompt: "Globalny.",
			model:        config.ModelConfig{ID: "m", SystemPrompt: strPtr("Modelowy.")},
			want:         "Globalny.\n\nModelowy.",
		},
		{
			name:         "inherit disabled",
			globalPrompt: "Globalny.",
			model:        config.ModelConfig{ID: "m", InheritSystemPrompt: boolPtr(false)},
			want:         "",
		},
		{
			name:         "inherit disabled keeps own prompt",
			globalPrompt: "Globalny.",
			model:        config.ModelConfig{ID: "m", InheritSystemPrompt: boolPtr(false), SystemPrompt: strPtr(" Modelowy. ")},
			want:         "Modelowy.",
		},
		{
			name:  "model prompt only",
			model: config.ModelConfig{ID: "m", SystemPrompt: strPtr("Modelowy.")},
			want:  "Modelowy.",
		},
		{
			name:         "whitespace prompts are ignored",
			globalPrompt: "  \n ",
			model:        config.ModelConfig{ID: "m", SystemPrompt: strPtr("\t")},
			want:         "",
		},
		{
			name:         "templates expanded",
			globalPrompt: "Jestem {{model_id}} ({{display_name}}) dnia {{date}} o {{time}}. {{unknown}}",
			model:        config.ModelConfig{ID: "cactus-xt", DisplayName: "Cactus XT", SystemPrompt: strPtr("Model {{model_id}}")},
			want:         "Jestem cactus-xt (Cactus XT) dnia 2026-12-29 o 14:05. {{unknown}}\n\nModel cactus-xt",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := buildInjectedPrompt(tc.globalPrompt, tc.model, now); got != tc.want {
				t.Errorf("buildInjectedPrompt = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestChatMessages(t *testing.T) {
	client := []chatMessage{
		{Role: "system", Content: "Klient"},
		{Role: "user", Content: "hej"},
	}

	msgs := chatMessages(client, "Wstrzyknięty.", false)
	if len(msgs) != 3 || msgs[0].Role != "system" || msgs[0].Content != "Wstrzyknięty." {
		t.Fatalf("unexpected messages: %+v", msgs)
	}
	if msgs[1].Role != "system" || msgs[1].Content != "Klient" || msgs[2].Role != "user" || msgs[2].Content != "hej" {
		t.Errorf("client messages must keep their order: %+v", msgs)
	}

	skipped := chatMessages(client, "Wstrzyknięty.", true)
	if len(skipped) != 2 || skipped[0].Content != "Klient" || skipped[1].Content != "hej" {
		t.Errorf("skip must leave messages unchanged: %+v", skipped)
	}

	plain := chatMessages(client, "", false)
	if len(plain) != 2 {
		t.Errorf("empty prompt must not add a message: %+v", plain)
	}
}
