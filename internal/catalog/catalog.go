package catalog

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"

	"github.com/UNITRONIX/OpenTokenizer/internal/config"
)

var (
	ErrModelExists   = errors.New("model already exists")
	ErrModelNotFound = errors.New("model not found")
	ErrNotCustom     = errors.New("model is defined in the configuration file and cannot be changed at runtime")
	ErrModelInUse    = errors.New("model is used as a base by another custom model")
)

type Catalog struct {
	mu     sync.RWMutex
	cfg    *config.Config
	base   []config.ModelConfig
	custom map[string]config.ModelConfig
	models map[string]config.ModelConfig
	order  []string
}

// New builds a catalog from the configured models plus runtime custom models
// (base + custom are resolved together so inheritance works across both).
func New(cfg *config.Config, custom []config.ModelConfig) (*Catalog, error) {
	c := &Catalog{
		cfg:    cfg,
		base:   append([]config.ModelConfig(nil), cfg.Models...),
		custom: make(map[string]config.ModelConfig, len(custom)),
	}
	for _, m := range custom {
		c.custom[m.ID] = m
	}
	if err := c.reloadLocked(); err != nil {
		return nil, err
	}
	return c, nil
}

// reloadLocked resolves base + custom models and swaps the state on success.
// The caller must hold c.mu (or own the catalog during construction).
func (c *Catalog) reloadLocked() error {
	merged := make([]config.ModelConfig, 0, len(c.base)+len(c.custom))
	merged = append(merged, c.base...)
	customIDs := make([]string, 0, len(c.custom))
	for id := range c.custom {
		customIDs = append(customIDs, id)
	}
	sort.Strings(customIDs)
	for _, id := range customIDs {
		merged = append(merged, c.custom[id])
	}
	resolved, err := c.cfg.ValidateModels(merged)
	if err != nil {
		return err
	}
	models := make(map[string]config.ModelConfig, len(resolved))
	order := make([]string, 0, len(resolved))
	for _, m := range resolved {
		models[m.ID] = m
		order = append(order, m.ID)
	}
	c.models = models
	c.order = order
	return nil
}

// CreateCustom validates and adds a derived model, returning the resolved entry.
func (c *Catalog) CreateCustom(spec config.ModelConfig) (config.ModelConfig, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if spec.BasedOn == "" {
		return config.ModelConfig{}, fmt.Errorf("based_on is required for a custom model")
	}
	if _, exists := c.models[spec.ID]; exists {
		return config.ModelConfig{}, fmt.Errorf("%w: %q", ErrModelExists, spec.ID)
	}
	c.custom[spec.ID] = spec
	if err := c.reloadLocked(); err != nil {
		delete(c.custom, spec.ID)
		return config.ModelConfig{}, err
	}
	return c.models[spec.ID], nil
}

// UpdateCustom replaces the overrides of an existing custom model.
func (c *Catalog) UpdateCustom(id string, spec config.ModelConfig) (config.ModelConfig, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	old, ok := c.custom[id]
	if !ok {
		if _, isBase := c.models[id]; isBase {
			return config.ModelConfig{}, fmt.Errorf("%w: %q", ErrNotCustom, id)
		}
		return config.ModelConfig{}, fmt.Errorf("%w: %q", ErrModelNotFound, id)
	}
	if spec.BasedOn == "" {
		return config.ModelConfig{}, fmt.Errorf("based_on is required for a custom model")
	}
	spec.ID = id
	c.custom[id] = spec
	if err := c.reloadLocked(); err != nil {
		c.custom[id] = old
		return config.ModelConfig{}, err
	}
	return c.models[id], nil
}

// DeleteCustom removes a custom model unless another custom model derives from it.
func (c *Catalog) DeleteCustom(id string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	old, ok := c.custom[id]
	if !ok {
		if _, isBase := c.models[id]; isBase {
			return fmt.Errorf("%w: %q", ErrNotCustom, id)
		}
		return fmt.Errorf("%w: %q", ErrModelNotFound, id)
	}
	for otherID, other := range c.custom {
		if otherID != id && other.BasedOn == id {
			return fmt.Errorf("%w: %q is required by %q", ErrModelInUse, id, otherID)
		}
	}
	delete(c.custom, id)
	if err := c.reloadLocked(); err != nil {
		c.custom[id] = old
		return err
	}
	return nil
}

func (c *Catalog) Get(id string) (config.ModelConfig, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	m, ok := c.models[id]
	return m, ok
}

func (c *Catalog) List() []config.ModelConfig {
	c.mu.RLock()
	defer c.mu.RUnlock()
	out := make([]config.ModelConfig, 0, len(c.order))
	for _, id := range c.order {
		out = append(out, c.models[id])
	}
	return out
}

func (c *Catalog) Len() int {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return len(c.order)
}

// ModeNames returns the configured thinking modes with "off" first and the
// remaining modes sorted alphabetically, so API output is deterministic.
func ModeNames(t *config.ThinkingConfig) []string {
	if t == nil || len(t.Modes) == 0 {
		return nil
	}
	names := make([]string, 0, len(t.Modes))
	for name := range t.Modes {
		names = append(names, name)
	}
	sort.Slice(names, func(i, j int) bool {
		if names[i] == "off" {
			return true
		}
		if names[j] == "off" {
			return false
		}
		return names[i] < names[j]
	})
	return names
}

type ThinkingInfo struct {
	Default string   `json:"default"`
	Modes   []string `json:"modes"`
}

type PricingInfo struct {
	Prompt     string `json:"prompt"`
	Completion string `json:"completion"`
	Thinking   string `json:"thinking"`
}

type Info struct {
	ID              string          `json:"id"`
	Object          string          `json:"object"`
	BasedOn         string          `json:"based_on,omitempty"`
	DisplayName     string          `json:"display_name"`
	Provider        string          `json:"provider"`
	ContextWindow   int             `json:"context_window"`
	MaxOutputTokens int             `json:"max_output_tokens,omitempty"`
	Capabilities    []string        `json:"capabilities"`
	Thinking        *ThinkingInfo   `json:"thinking,omitempty"`
	HasSystemPrompt bool            `json:"has_system_prompt"`
	MCPServers      []MCPServerInfo `json:"mcp_servers,omitempty"`
	Pricing         *PricingInfo    `json:"pricing,omitempty"`
	Status          string          `json:"status"`
}

type MCPServerInfo struct {
	Name        string        `json:"name"`
	Description string        `json:"description,omitempty"`
	Status      string        `json:"status"`
	Tools       []MCPToolInfo `json:"tools"`
}

type MCPToolInfo struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

// HasSystemPrompt reports whether a request to this model would get an
// injected system prompt (the global one, the model's own, or both).
func HasSystemPrompt(m config.ModelConfig, globalPrompt string) bool {
	if m.SystemPrompt != nil && strings.TrimSpace(*m.SystemPrompt) != "" {
		return true
	}
	if m.InheritSystemPrompt != nil && !*m.InheritSystemPrompt {
		return false
	}
	return strings.TrimSpace(globalPrompt) != ""
}

func InfoFor(m config.ModelConfig, status, globalPrompt string) Info {
	info := Info{
		ID:              m.ID,
		Object:          "tokenizer.model",
		BasedOn:         m.BasedOn,
		DisplayName:     m.DisplayName,
		Provider:        m.Provider,
		ContextWindow:   m.ContextWindow,
		MaxOutputTokens: m.MaxOutputTokens,
		Capabilities:    m.Capabilities,
		HasSystemPrompt: HasSystemPrompt(m, globalPrompt),
		Status:          status,
	}
	if info.Capabilities == nil {
		info.Capabilities = []string{}
	}
	if m.Thinking != nil {
		info.Thinking = &ThinkingInfo{
			Default: m.Thinking.Default,
			Modes:   ModeNames(m.Thinking),
		}
	}
	return info
}
