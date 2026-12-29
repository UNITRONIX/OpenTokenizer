package catalog

import (
	"errors"
	"reflect"
	"testing"

	"github.com/UNITRONIX/OpenTokenizer/internal/config"
)

func testConfig() *config.Config {
	return &config.Config{
		Providers: []config.ProviderConfig{
			{Name: "p", Type: "ollama", URL: "http://127.0.0.1:11434"},
		},
		Models: []config.ModelConfig{
			{
				ID:            "first",
				DisplayName:   "First",
				Provider:      "p",
				ContextWindow: 8192,
				Capabilities:  []string{"chat"},
				Thinking: &config.ThinkingConfig{
					Default: "medium",
					Modes: map[string]config.ThinkingMode{
						"high":   {Param: "think", Value: "high"},
						"off":    {Param: "think", Value: false},
						"medium": {Param: "think", Value: "medium"},
						"low":    {Param: "think", Value: "low"},
					},
				},
			},
			{ID: "second", DisplayName: "Second", Provider: "p", ContextWindow: 4096, Capabilities: []string{}},
		},
	}
}

func newTestCatalog(t *testing.T, cfg *config.Config) *Catalog {
	t.Helper()
	c, err := New(cfg, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return c
}

func TestListPreservesOrder(t *testing.T) {
	c := newTestCatalog(t, testConfig())
	list := c.List()
	if len(list) != 2 || list[0].ID != "first" || list[1].ID != "second" {
		t.Fatalf("unexpected list order: %+v", list)
	}
	if _, ok := c.Get("second"); !ok {
		t.Error("Get(second) should succeed")
	}
	if _, ok := c.Get("nope"); ok {
		t.Error("Get(nope) should fail")
	}
}

func TestModeNamesOrder(t *testing.T) {
	cfg := testConfig()
	got := ModeNames(cfg.Models[0].Thinking)
	want := []string{"off", "high", "low", "medium"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ModeNames = %v, want %v", got, want)
	}
	if ModeNames(nil) != nil {
		t.Error("ModeNames(nil) should be nil")
	}
}

func TestInfoFor(t *testing.T) {
	cfg := testConfig()
	info := InfoFor(cfg.Models[0], "available", "")
	if info.Object != "tokenizer.model" || info.Status != "available" {
		t.Errorf("unexpected info: %+v", info)
	}
	if info.Thinking == nil || info.Thinking.Default != "medium" || len(info.Thinking.Modes) != 4 {
		t.Errorf("unexpected thinking info: %+v", info.Thinking)
	}
	plain := InfoFor(cfg.Models[1], "unavailable", "")
	if plain.Thinking != nil {
		t.Error("model without thinking config should not expose thinking info")
	}
	if plain.Capabilities == nil {
		t.Error("capabilities must serialize as [] rather than null")
	}
	if info.HasSystemPrompt || plain.HasSystemPrompt {
		t.Errorf("no system prompt configured, got has_system_prompt: %+v %+v", info, plain)
	}
}

func TestHasSystemPrompt(t *testing.T) {
	trueVal, falseVal := true, false
	own := "Jesteś pomocny."
	cases := []struct {
		name         string
		model        config.ModelConfig
		globalPrompt string
		want         bool
	}{
		{name: "none", model: config.ModelConfig{ID: "m"}, want: false},
		{name: "global only", model: config.ModelConfig{ID: "m"}, globalPrompt: "Globalny.", want: true},
		{name: "whitespace global", model: config.ModelConfig{ID: "m"}, globalPrompt: "  \n ", want: false},
		{name: "own only", model: config.ModelConfig{ID: "m", SystemPrompt: &own}, want: true},
		{name: "own and no global", model: config.ModelConfig{ID: "m", SystemPrompt: &own}, globalPrompt: "Globalny.", want: true},
		{name: "inherit disabled with global", model: config.ModelConfig{ID: "m", InheritSystemPrompt: &falseVal}, globalPrompt: "Globalny.", want: false},
		{name: "inherit disabled with own", model: config.ModelConfig{ID: "m", SystemPrompt: &own, InheritSystemPrompt: &falseVal}, globalPrompt: "Globalny.", want: true},
		{name: "inherit enabled", model: config.ModelConfig{ID: "m", InheritSystemPrompt: &trueVal}, globalPrompt: "Globalny.", want: true},
		{name: "empty own prompt", model: config.ModelConfig{ID: "m", SystemPrompt: new(string)}, globalPrompt: "Globalny.", want: true},
		{name: "empty own prompt, no global", model: config.ModelConfig{ID: "m", SystemPrompt: new(string)}, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := HasSystemPrompt(tc.model, tc.globalPrompt); got != tc.want {
				t.Errorf("HasSystemPrompt = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestCustomModelLifecycle(t *testing.T) {
	c := newTestCatalog(t, testConfig())

	if err := c.DeleteCustom("first"); !errors.Is(err, ErrNotCustom) {
		t.Errorf("DeleteCustom(config model) = %v, want ErrNotCustom", err)
	}
	if _, err := c.UpdateCustom("first", config.ModelConfig{BasedOn: "second"}); !errors.Is(err, ErrNotCustom) {
		t.Errorf("UpdateCustom(config model) = %v, want ErrNotCustom", err)
	}

	temp := 0.6
	spec := config.ModelConfig{
		ID:          "cactus-xt",
		BasedOn:     "first",
		DisplayName: "Cactus XT",
		Generation:  &config.GenerationConfig{Temperature: &temp},
	}
	resolved, err := c.CreateCustom(spec)
	if err != nil {
		t.Fatalf("CreateCustom: %v", err)
	}
	if resolved.Provider != "p" || resolved.UpstreamModel != "first" ||
		resolved.ContextWindow != 8192 || resolved.MaxOutputTokens != 0 {
		t.Errorf("derived model did not inherit base fields: %+v", resolved)
	}
	if resolved.Thinking == nil || resolved.Thinking.Default != "medium" {
		t.Errorf("derived model did not inherit thinking: %+v", resolved.Thinking)
	}
	if resolved.Generation == nil || resolved.Generation.Temperature == nil || *resolved.Generation.Temperature != 0.6 {
		t.Errorf("generation defaults = %+v", resolved.Generation)
	}
	info := InfoFor(resolved, "available", "")
	if info.BasedOn != "first" || info.ContextWindow != 8192 {
		t.Errorf("unexpected info: %+v", info)
	}

	if _, err := c.CreateCustom(config.ModelConfig{ID: "first", BasedOn: "second"}); !errors.Is(err, ErrModelExists) {
		t.Errorf("config id collision = %v, want ErrModelExists", err)
	}
	if _, err := c.CreateCustom(config.ModelConfig{ID: "cactus-xt", BasedOn: "first"}); !errors.Is(err, ErrModelExists) {
		t.Errorf("custom id collision = %v, want ErrModelExists", err)
	}
	if _, err := c.CreateCustom(config.ModelConfig{ID: "bad", BasedOn: "missing"}); err == nil {
		t.Error("unknown based_on should fail")
	}
	if _, err := c.CreateCustom(config.ModelConfig{ID: "bad"}); err == nil {
		t.Error("missing based_on should fail")
	}
	if c.Len() != 3 {
		t.Errorf("failed writes must not change the catalog: len = %d", c.Len())
	}

	if _, err := c.CreateCustom(config.ModelConfig{ID: "child", BasedOn: "cactus-xt"}); err != nil {
		t.Fatalf("chained custom model: %v", err)
	}
	if err := c.DeleteCustom("cactus-xt"); !errors.Is(err, ErrModelInUse) {
		t.Errorf("DeleteCustom(in use) = %v, want ErrModelInUse", err)
	}

	narrowed := config.ModelConfig{
		ID:      "cactus-xt",
		BasedOn: "first",
		Thinking: &config.ThinkingConfig{
			Default: "high",
			Modes:   map[string]config.ThinkingMode{"high": {Param: "think", Value: "high"}},
		},
	}
	updated, err := c.UpdateCustom("cactus-xt", narrowed)
	if err != nil {
		t.Fatalf("UpdateCustom: %v", err)
	}
	if updated.Thinking == nil || updated.Thinking.Default != "high" || len(updated.Thinking.Modes) != 1 {
		t.Errorf("thinking override not replaced: %+v", updated.Thinking)
	}
	if updated.Generation != nil && updated.Generation.Temperature != nil {
		t.Errorf("removed generation defaults should not linger: %+v", updated.Generation)
	}
	child, _ := c.Get("child")
	if child.Thinking == nil || child.Thinking.Default != "high" {
		t.Errorf("child should pick up updated base: %+v", child.Thinking)
	}

	if err := c.DeleteCustom("child"); err != nil {
		t.Fatalf("DeleteCustom(child): %v", err)
	}
	if err := c.DeleteCustom("cactus-xt"); err != nil {
		t.Fatalf("DeleteCustom(cactus-xt): %v", err)
	}
	if _, ok := c.Get("cactus-xt"); ok {
		t.Error("deleted model is still in the catalog")
	}
	if err := c.DeleteCustom("cactus-xt"); !errors.Is(err, ErrModelNotFound) {
		t.Errorf("DeleteCustom(missing) = %v, want ErrModelNotFound", err)
	}
}
