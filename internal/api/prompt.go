package api

import (
	"strings"
	"time"

	"github.com/UNITRONIX/OpenTokenizer/internal/config"
	"github.com/UNITRONIX/OpenTokenizer/internal/provider"
)

// buildInjectedPrompt combines the global and model system prompts that apply
// to a model, expanding {{...}} placeholders for the given request time.
func buildInjectedPrompt(globalPrompt string, model config.ModelConfig, now time.Time) string {
	var parts []string
	if model.InheritSystemPrompt == nil || *model.InheritSystemPrompt {
		if p := strings.TrimSpace(globalPrompt); p != "" {
			parts = append(parts, expandPromptTemplate(p, model, now))
		}
	}
	if model.SystemPrompt != nil {
		if p := strings.TrimSpace(*model.SystemPrompt); p != "" {
			parts = append(parts, expandPromptTemplate(p, model, now))
		}
	}
	return strings.Join(parts, "\n\n")
}

func expandPromptTemplate(text string, model config.ModelConfig, now time.Time) string {
	return strings.NewReplacer(
		"{{model_id}}", model.ID,
		"{{display_name}}", model.DisplayName,
		"{{date}}", now.Format("2006-01-02"),
		"{{time}}", now.Format("15:04"),
	).Replace(text)
}

// chatMessages converts client messages for the provider and, unless skipped,
// prepends the injected system prompt as a single leading system message.
func chatMessages(client []chatMessage, injectedPrompt string, skip bool) []provider.Message {
	msgs := make([]provider.Message, 0, len(client)+1)
	if !skip && injectedPrompt != "" {
		msgs = append(msgs, provider.Message{Role: "system", Content: injectedPrompt})
	}
	for _, m := range client {
		pm := provider.Message{
			Role:       m.Role,
			Content:    m.Content,
			ToolCallID: m.ToolCallID,
			Name:       m.Name,
		}
		for _, tc := range m.ToolCalls {
			pm.ToolCalls = append(pm.ToolCalls, provider.ToolCall{
				ID:        tc.ID,
				Name:      tc.Function.Name,
				Arguments: tc.Function.Arguments,
			})
		}
		msgs = append(msgs, pm)
	}
	return msgs
}
