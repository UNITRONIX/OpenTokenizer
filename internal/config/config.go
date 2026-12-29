package config

import (
	"bytes"
	"fmt"
	"net"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

const (
	DefaultListen            = "127.0.0.1:8080"
	DefaultRequestTimeout    = 180 * time.Second
	DefaultAuthMode          = "keys"
	DefaultStoragePath       = "openetokenizer.db"
	DefaultMCPToolTimeout    = 30 * time.Second
	DefaultMaxToolIterations = 8
)

type Duration struct {
	time.Duration
}

func (d *Duration) UnmarshalYAML(value *yaml.Node) error {
	var s string
	if err := value.Decode(&s); err != nil {
		return fmt.Errorf("duration must be a string such as \"30s\"")
	}
	parsed, err := time.ParseDuration(s)
	if err != nil {
		return fmt.Errorf("invalid duration %q", s)
	}
	d.Duration = parsed
	return nil
}

type Config struct {
	Server            ServerConfig      `yaml:"server"`
	Auth              AuthConfig        `yaml:"auth"`
	Storage           StorageConfig     `yaml:"storage"`
	SystemPrompt      string            `yaml:"system_prompt"`
	MaxToolIterations int               `yaml:"max_tool_iterations"`
	MCPServers        []MCPServerConfig `yaml:"mcp_servers"`
	Providers         []ProviderConfig  `yaml:"providers"`
	Models            []ModelConfig     `yaml:"models"`
}

type MCPServerConfig struct {
	Name        string            `yaml:"name"`
	Description string            `yaml:"description"`
	Transport   string            `yaml:"transport"`
	Command     string            `yaml:"command"`
	Args        []string          `yaml:"args"`
	Env         map[string]string `yaml:"env"`
	URL         string            `yaml:"url"`
	Headers     map[string]string `yaml:"headers"`
	Timeout     Duration          `yaml:"timeout"`
	Tools       []string          `yaml:"tools"`
}

type ServerConfig struct {
	Listen         string   `yaml:"listen"`
	RequestTimeout Duration `yaml:"request_timeout"`
}

type AuthConfig struct {
	Mode string `yaml:"mode"`
}

type StorageConfig struct {
	Path string `yaml:"path"`
}

type ProviderConfig struct {
	Name    string            `yaml:"name"`
	Type    string            `yaml:"type"`
	URL     string            `yaml:"url"`
	APIKey  string            `yaml:"api_key"`
	Headers map[string]string `yaml:"headers"`
}

type ModelConfig struct {
	ID                  string            `yaml:"id" json:"id"`
	BasedOn             string            `yaml:"based_on" json:"based_on,omitempty"`
	DisplayName         string            `yaml:"display_name" json:"display_name,omitempty"`
	Provider            string            `yaml:"provider" json:"provider,omitempty"`
	UpstreamModel       string            `yaml:"upstream_model" json:"upstream_model,omitempty"`
	ContextWindow       int               `yaml:"context_window" json:"context_window,omitempty"`
	MaxOutputTokens     int               `yaml:"max_output_tokens" json:"max_output_tokens,omitempty"`
	Capabilities        []string          `yaml:"capabilities" json:"capabilities,omitempty"`
	Thinking            *ThinkingConfig   `yaml:"thinking" json:"thinking,omitempty"`
	Generation          *GenerationConfig `yaml:"generation" json:"generation,omitempty"`
	SystemPrompt        *string           `yaml:"system_prompt" json:"system_prompt,omitempty"`
	InheritSystemPrompt *bool             `yaml:"inherit_system_prompt" json:"inherit_system_prompt,omitempty"`
	MCP                 []string          `yaml:"mcp" json:"mcp"`
}

type GenerationConfig struct {
	Temperature *float64 `yaml:"temperature" json:"temperature,omitempty"`
	TopP        *float64 `yaml:"top_p" json:"top_p,omitempty"`
	MaxTokens   *int     `yaml:"max_tokens" json:"max_tokens,omitempty"`
}

type ThinkingConfig struct {
	Default string                  `yaml:"default" json:"default"`
	Modes   map[string]ThinkingMode `yaml:"modes" json:"modes"`
}

type ThinkingMode struct {
	Param     string `yaml:"param" json:"param"`
	Value     any    `yaml:"value" json:"value"`
	InOptions bool   `yaml:"in_options" json:"in_options,omitempty"`
}

var (
	validProviderTypes = map[string]bool{
		"ollama":            true,
		"openai-compatible": true,
		"external":          true,
	}
	validAuthModes = map[string]bool{
		"keys": true,
		"open": true,
	}
	validMCPTransports = map[string]bool{
		"stdio": true,
		"http":  true,
	}
	modelIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]*$`)
	mcpNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
)

func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config: %w", err)
	}
	cfg := &Config{}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(cfg); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	cfg.applyEnv()
	cfg.applyDefaults()
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return cfg, nil
}

func (c *Config) applyEnv() {
	if v := os.Getenv("OT_SERVER_LISTEN"); v != "" {
		c.Server.Listen = v
	}
	if v := os.Getenv("OT_AUTH_MODE"); v != "" {
		c.Auth.Mode = v
	}
	if v := os.Getenv("OT_STORAGE_PATH"); v != "" {
		c.Storage.Path = v
	}
}

func (c *Config) applyDefaults() {
	if c.Server.Listen == "" {
		c.Server.Listen = DefaultListen
	}
	if c.Server.RequestTimeout.Duration == 0 {
		c.Server.RequestTimeout.Duration = DefaultRequestTimeout
	}
	if c.Auth.Mode == "" {
		c.Auth.Mode = DefaultAuthMode
	}
	if c.Storage.Path == "" {
		c.Storage.Path = DefaultStoragePath
	}
	if c.MaxToolIterations == 0 {
		c.MaxToolIterations = DefaultMaxToolIterations
	}
	for i := range c.MCPServers {
		s := &c.MCPServers[i]
		if s.Timeout.Duration == 0 {
			s.Timeout.Duration = DefaultMCPToolTimeout
		}
		if s.Tools == nil {
			s.Tools = []string{"*"}
		}
	}
	for i := range c.Models {
		m := &c.Models[i]
		if m.BasedOn != "" {
			continue
		}
		if m.UpstreamModel == "" {
			m.UpstreamModel = m.ID
		}
		if m.DisplayName == "" {
			m.DisplayName = m.ID
		}
		if m.Capabilities == nil {
			m.Capabilities = []string{}
		}
	}
}

// ParseModelSpec decodes a single model definition (YAML or JSON) with strict
// field checking, for use with model override files.
func ParseModelSpec(data []byte) (ModelConfig, error) {
	var m ModelConfig
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&m); err != nil {
		return ModelConfig{}, fmt.Errorf("parse model spec: %w", err)
	}
	return m, nil
}

// ResolveModels returns the effective models with based_on inheritance applied.
func (c *Config) ResolveModels() ([]ModelConfig, error) {
	resolved, errs := resolveModels(c.Models)
	if len(errs) > 0 {
		return nil, fmt.Errorf("invalid models:\n  - %s", strings.Join(errs, "\n  - "))
	}
	return resolved, nil
}

// ValidateModels validates the given model list (including based_on
// inheritance) against the configured providers and returns resolved models.
func (c *Config) ValidateModels(models []ModelConfig) ([]ModelConfig, error) {
	providerNames := make(map[string]bool, len(c.Providers))
	for _, p := range c.Providers {
		providerNames[p.Name] = true
	}
	mcpNames := make(map[string]bool, len(c.MCPServers))
	for _, s := range c.MCPServers {
		mcpNames[s.Name] = true
	}
	resolved, errs := validateModelSet(models, providerNames, mcpNames)
	if len(errs) > 0 {
		return nil, fmt.Errorf("invalid models:\n  - %s", strings.Join(errs, "\n  - "))
	}
	return resolved, nil
}

func resolveModels(models []ModelConfig) ([]ModelConfig, []string) {
	byID := make(map[string]ModelConfig, len(models))
	for _, m := range models {
		byID[m.ID] = m
	}
	memo := make(map[string]ModelConfig, len(models))
	failed := make(map[string]bool)
	var errs []string
	var resolve func(id string, stack []string) (ModelConfig, bool)
	resolve = func(id string, stack []string) (ModelConfig, bool) {
		if r, ok := memo[id]; ok {
			return cloneModel(r), true
		}
		if failed[id] {
			return ModelConfig{}, false
		}
		for _, s := range stack {
			if s == id {
				chain := append(append([]string(nil), stack...), id)
				errs = append(errs, fmt.Sprintf("models: based_on cycle detected: %s", strings.Join(chain, " -> ")))
				failed[id] = true
				return ModelConfig{}, false
			}
		}
		m, ok := byID[id]
		if !ok {
			return ModelConfig{}, false
		}
		if m.BasedOn == "" {
			base := normalizeBase(m)
			memo[id] = base
			return cloneModel(base), true
		}
		if _, exists := byID[m.BasedOn]; !exists {
			errs = append(errs, fmt.Sprintf("model %q: based_on references unknown model %q", id, m.BasedOn))
			failed[id] = true
			return ModelConfig{}, false
		}
		next := append(append([]string(nil), stack...), id)
		base, ok := resolve(m.BasedOn, next)
		if !ok {
			failed[id] = true
			return ModelConfig{}, false
		}
		r := mergeDerived(base, m)
		memo[id] = r
		return cloneModel(r), true
	}
	out := make([]ModelConfig, 0, len(models))
	for _, m := range models {
		if r, ok := resolve(m.ID, nil); ok {
			out = append(out, r)
		}
	}
	return out, errs
}

func normalizeBase(m ModelConfig) ModelConfig {
	if m.UpstreamModel == "" {
		m.UpstreamModel = m.ID
	}
	if m.DisplayName == "" {
		m.DisplayName = m.ID
	}
	if m.Capabilities == nil {
		m.Capabilities = []string{}
	} else {
		m.Capabilities = append([]string(nil), m.Capabilities...)
	}
	return m
}

func mergeDerived(base, m ModelConfig) ModelConfig {
	r := base
	r.ID = m.ID
	r.BasedOn = m.BasedOn
	r.DisplayName = m.DisplayName
	if r.DisplayName == "" {
		r.DisplayName = m.ID
	}
	if m.Provider != "" {
		r.Provider = m.Provider
	}
	if m.UpstreamModel != "" {
		r.UpstreamModel = m.UpstreamModel
	}
	if m.ContextWindow > 0 {
		r.ContextWindow = m.ContextWindow
	}
	if m.MaxOutputTokens > 0 {
		r.MaxOutputTokens = m.MaxOutputTokens
	}
	if m.Capabilities != nil {
		r.Capabilities = append([]string(nil), m.Capabilities...)
	}
	if m.Thinking != nil {
		r.Thinking = m.Thinking
	}
	if m.Generation != nil {
		r.Generation = mergeGeneration(base.Generation, m.Generation)
	}
	if m.SystemPrompt != nil {
		p := *m.SystemPrompt
		r.SystemPrompt = &p
	}
	if m.InheritSystemPrompt != nil {
		v := *m.InheritSystemPrompt
		r.InheritSystemPrompt = &v
	}
	if m.MCP != nil {
		r.MCP = cloneStrings(m.MCP)
	} else {
		r.MCP = cloneStrings(base.MCP)
	}
	return r
}

func mergeGeneration(base, over *GenerationConfig) *GenerationConfig {
	g := &GenerationConfig{}
	if base != nil {
		g.Temperature = base.Temperature
		g.TopP = base.TopP
		g.MaxTokens = base.MaxTokens
	}
	if over != nil {
		if over.Temperature != nil {
			g.Temperature = over.Temperature
		}
		if over.TopP != nil {
			g.TopP = over.TopP
		}
		if over.MaxTokens != nil {
			g.MaxTokens = over.MaxTokens
		}
	}
	return g
}

func cloneModel(m ModelConfig) ModelConfig {
	m.Capabilities = cloneStrings(m.Capabilities)
	m.MCP = cloneStrings(m.MCP)
	return m
}

func (m ModelConfig) HasCapability(name string) bool {
	for _, c := range m.Capabilities {
		if c == name {
			return true
		}
	}
	return false
}

// MCPServerSelection returns the MCP servers attached to the model: no mcp
// field means all configured servers, an empty list disables MCP, and an
// explicit list narrows the selection.
func (m ModelConfig) MCPServerSelection(all []MCPServerConfig) []string {
	if m.MCP == nil {
		names := make([]string, 0, len(all))
		for _, s := range all {
			names = append(names, s.Name)
		}
		return names
	}
	return append([]string(nil), m.MCP...)
}

func cloneStrings(s []string) []string {
	if s == nil {
		return nil
	}
	out := make([]string, len(s))
	copy(out, s)
	return out
}

func validateModelSet(models []ModelConfig, providerNames, mcpNames map[string]bool) ([]ModelConfig, []string) {
	var errs []string
	add := func(format string, args ...any) {
		errs = append(errs, fmt.Sprintf(format, args...))
	}

	ids := make(map[string]bool, len(models))
	canResolve := true
	for i, m := range models {
		prefix := fmt.Sprintf("models[%d]", i)
		if m.ID == "" {
			add("%s: id is required", prefix)
			canResolve = false
		} else if !modelIDPattern.MatchString(m.ID) {
			add("%s: id %q may only contain letters, digits and . _ : -", prefix, m.ID)
			canResolve = false
		} else if ids[m.ID] {
			add("%s: duplicate model id %q", prefix, m.ID)
			canResolve = false
		} else {
			ids[m.ID] = true
		}
		if m.MaxOutputTokens < 0 {
			add("%s (%s): max_output_tokens must not be negative", prefix, m.ID)
		}
		if m.Generation != nil {
			if m.Generation.Temperature != nil && (*m.Generation.Temperature < 0 || *m.Generation.Temperature > 2) {
				add("%s (%s): generation.temperature must be between 0 and 2", prefix, m.ID)
			}
			if m.Generation.TopP != nil && (*m.Generation.TopP <= 0 || *m.Generation.TopP > 1) {
				add("%s (%s): generation.top_p must be greater than 0 and at most 1", prefix, m.ID)
			}
			if m.Generation.MaxTokens != nil && *m.Generation.MaxTokens <= 0 {
				add("%s (%s): generation.max_tokens must be greater than 0", prefix, m.ID)
			}
		}
	}
	if !canResolve {
		return nil, errs
	}

	resolved, resolveErrs := resolveModels(models)
	errs = append(errs, resolveErrs...)
	if len(resolveErrs) > 0 {
		return nil, errs
	}

	for i, m := range resolved {
		prefix := fmt.Sprintf("models[%d] (%s)", i, m.ID)
		if m.Provider == "" {
			add("%s: provider is required", prefix)
		} else if !providerNames[m.Provider] {
			add("%s: references unknown provider %q", prefix, m.Provider)
		}
		if m.ContextWindow <= 0 {
			add("%s: context_window must be greater than 0", prefix)
		}
		if m.MaxOutputTokens > 0 && m.ContextWindow > 0 && m.MaxOutputTokens > m.ContextWindow {
			add("%s: max_output_tokens (%d) cannot exceed context_window (%d)", prefix, m.MaxOutputTokens, m.ContextWindow)
		}
		for _, server := range m.MCP {
			if !mcpNames[server] {
				add("%s: mcp references unknown server %q", prefix, server)
			}
		}
		if m.Thinking != nil {
			if len(m.Thinking.Modes) == 0 {
				add("%s: thinking.modes must define at least one mode", prefix)
			}
			if m.Thinking.Default == "" {
				add("%s: thinking.default is required when thinking.modes are defined", prefix)
			} else if _, ok := m.Thinking.Modes[m.Thinking.Default]; !ok {
				add("%s: thinking.default %q is not defined in thinking.modes", prefix, m.Thinking.Default)
			}
			for name, mode := range m.Thinking.Modes {
				if name == "" {
					add("%s: thinking mode name must not be empty", prefix)
				}
				if mode.Param == "" {
					add("%s: thinking mode %q must define param", prefix, name)
				}
				if mode.Value == nil {
					add("%s: thinking mode %q must define value", prefix, name)
				}
			}
		}
	}
	return resolved, errs
}

func (c *Config) Validate() error {
	var errs []string
	add := func(format string, args ...any) {
		errs = append(errs, fmt.Sprintf(format, args...))
	}

	if !validAuthModes[c.Auth.Mode] {
		add("auth.mode: must be one of \"keys\" or \"open\", got %q", c.Auth.Mode)
	}
	if c.Server.Listen != "" {
		if _, _, err := net.SplitHostPort(c.Server.Listen); err != nil {
			add("server.listen: invalid address %q: %v", c.Server.Listen, err)
		}
	}
	if c.Server.RequestTimeout.Duration < 0 {
		add("server.request_timeout: must not be negative")
	}
	if c.MaxToolIterations < 0 {
		add("max_tool_iterations: must not be negative")
	}

	mcpNames := map[string]bool{}
	for i, s := range c.MCPServers {
		prefix := fmt.Sprintf("mcp_servers[%d]", i)
		if s.Name == "" {
			add("%s: name is required", prefix)
		} else if !mcpNamePattern.MatchString(s.Name) {
			add("%s: name %q may only contain letters, digits and . _ -", prefix, s.Name)
		} else if mcpNames[s.Name] {
			add("%s: duplicate mcp server name %q", prefix, s.Name)
		} else {
			mcpNames[s.Name] = true
		}
		if !validMCPTransports[s.Transport] {
			add("%s (%s): transport must be \"stdio\" or \"http\", got %q", prefix, s.Name, s.Transport)
		}
		if s.Transport == "stdio" && s.Command == "" {
			add("%s (%s): command is required for the stdio transport", prefix, s.Name)
		}
		if s.Transport == "http" {
			u, err := url.Parse(s.URL)
			if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
				add("%s (%s): url must be a valid http:// or https:// address, got %q", prefix, s.Name, s.URL)
			}
		}
		if s.Timeout.Duration < 0 {
			add("%s (%s): timeout must not be negative", prefix, s.Name)
		}
		for _, tool := range s.Tools {
			if tool == "" {
				add("%s (%s): tools entries must not be empty", prefix, s.Name)
			}
		}
	}

	providerNames := map[string]bool{}
	for i, p := range c.Providers {
		prefix := fmt.Sprintf("providers[%d]", i)
		if p.Name == "" {
			add("%s: name is required", prefix)
		} else if providerNames[p.Name] {
			add("%s: duplicate provider name %q", prefix, p.Name)
		} else {
			providerNames[p.Name] = true
		}
		if !validProviderTypes[p.Type] {
			add("%s: type must be one of \"ollama\", \"openai-compatible\" or \"external\", got %q", prefix, p.Type)
		}
		u, err := url.Parse(p.URL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			add("%s (%s): url must be a valid http:// or https:// address, got %q", prefix, p.Name, p.URL)
		}
	}

	_, modelErrs := validateModelSet(c.Models, providerNames, mcpNames)
	errs = append(errs, modelErrs...)

	if len(errs) > 0 {
		return fmt.Errorf("invalid config:\n  - %s", strings.Join(errs, "\n  - "))
	}
	return nil
}
