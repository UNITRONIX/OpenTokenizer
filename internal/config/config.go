package config

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

const (
	DefaultListen              = "127.0.0.1:8080"
	DefaultRequestTimeout      = 180 * time.Second
	DefaultAuthMode            = "keys"
	DefaultStorageDriver       = "postgres"
	DefaultMaxOpenConns        = 10
	DefaultMCPToolTimeout      = 30 * time.Second
	DefaultMaxToolIterations   = 8
	DefaultSessionTTL          = 720 * time.Hour
	DefaultBcryptCost          = 10
	DefaultBillingUnitSingular = "Credit"
	DefaultBillingMethod       = "free"
	DefaultBillingWorkerEvery  = time.Minute
	DefaultAlertUsagePercent   = 80
	DefaultReservationTTL      = 2 * time.Minute
	PriceScale                 = 1_000_000
	MaxPriceUnits              = 1_000_000
	MaxPriceMicros             = MaxPriceUnits * PriceScale
)

// Price is an exact monetary amount in millionths of a billing unit
// (1 unit = 1_000_000 micros). Prices are configured per million tokens.
type Price int64

// ParsePrice parses a non-negative decimal with at most 6 fractional digits
// into micro-units, without going through float64.
func ParsePrice(s string) (Price, error) {
	raw := strings.TrimSpace(s)
	if raw == "" {
		return 0, fmt.Errorf("price is empty")
	}
	if strings.HasPrefix(raw, "-") {
		return 0, fmt.Errorf("price %q must not be negative", s)
	}
	raw = strings.TrimPrefix(raw, "+")
	parts := strings.Split(raw, ".")
	if len(parts) > 2 {
		return 0, fmt.Errorf("price %q is not a valid decimal", s)
	}
	wholePart := parts[0]
	fracPart := ""
	if len(parts) == 2 {
		fracPart = parts[1]
	}
	if wholePart == "" && fracPart == "" {
		return 0, fmt.Errorf("price %q is not a valid decimal", s)
	}
	if len(fracPart) > 6 {
		return 0, fmt.Errorf("price %q has more than 6 decimal places", s)
	}
	if wholePart != "" && !allDigits(wholePart) {
		return 0, fmt.Errorf("price %q is not a valid decimal", s)
	}
	if fracPart != "" && !allDigits(fracPart) {
		return 0, fmt.Errorf("price %q is not a valid decimal", s)
	}
	var whole int64
	if wholePart != "" {
		v, err := strconv.ParseInt(wholePart, 10, 64)
		if err != nil {
			return 0, fmt.Errorf("price %q is out of range", s)
		}
		whole = v
	}
	fracPart += strings.Repeat("0", 6-len(fracPart))
	var frac int64
	if fracPart != "" {
		frac, _ = strconv.ParseInt(fracPart, 10, 64)
	}
	micros := whole*PriceScale + frac
	if micros < 0 || micros > MaxPriceMicros {
		return 0, fmt.Errorf("price %q exceeds the maximum of %d units per 1M tokens", s, MaxPriceUnits)
	}
	return Price(micros), nil
}

func allDigits(s string) bool {
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func (p Price) String() string {
	v := int64(p)
	neg := v < 0
	if neg {
		v = -v
	}
	whole := v / PriceScale
	frac := v % PriceScale
	out := strconv.FormatInt(whole, 10)
	if frac != 0 {
		fs := strings.TrimRight(fmt.Sprintf("%06d", frac), "0")
		out += "." + fs
	}
	if neg {
		out = "-" + out
	}
	return out
}

func (p Price) MarshalJSON() ([]byte, error) {
	return json.Marshal(p.String())
}

func (p *Price) UnmarshalJSON(data []byte) error {
	raw := strings.TrimSpace(string(data))
	if raw == "null" {
		return nil
	}
	raw = strings.Trim(raw, `"`)
	v, err := ParsePrice(raw)
	if err != nil {
		return err
	}
	*p = v
	return nil
}

func (p *Price) UnmarshalYAML(value *yaml.Node) error {
	if value.Kind != yaml.ScalarNode {
		return fmt.Errorf("price must be a number or decimal string")
	}
	v, err := ParsePrice(value.Value)
	if err != nil {
		return err
	}
	*p = v
	return nil
}

func boolPtr(v bool) *bool { return &v }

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
	Accounts          AccountsConfig    `yaml:"accounts"`
	Billing           BillingConfig     `yaml:"billing"`
	Payments          PaymentsConfig    `yaml:"payments"`
	SystemPrompt      string            `yaml:"system_prompt"`
	MaxToolIterations int               `yaml:"max_tool_iterations"`
	MCPServers        []MCPServerConfig `yaml:"mcp_servers"`
	Providers         []ProviderConfig  `yaml:"providers"`
	Models            []ModelConfig     `yaml:"models"`
}

type AccountsConfig struct {
	RegistrationEnabled bool     `yaml:"registration_enabled" json:"registration_enabled"`
	SessionTTL          Duration `yaml:"session_ttl" json:"session_ttl"`
	BcryptCost          int      `yaml:"bcrypt_cost" json:"bcrypt_cost"`
}

type BillingUnit struct {
	Singular string `yaml:"singular" json:"singular"`
	Plural   string `yaml:"plural" json:"plural"`
	Symbol   string `yaml:"symbol" json:"symbol,omitempty"`
}

type BillingRegistrationConfig struct {
	AllowMethodChoice bool `yaml:"allow_method_choice" json:"allow_method_choice"`
}

type MethodConfig struct {
	Enabled              *bool  `yaml:"enabled" json:"enabled,omitempty"`
	SelfService          *bool  `yaml:"self_service" json:"self_service,omitempty"`
	Title                string `yaml:"title" json:"title,omitempty"`
	Description          string `yaml:"description" json:"description,omitempty"`
	AllowNegativeBalance *bool  `yaml:"allow_negative_balance" json:"allow_negative_balance,omitempty"`
}

func (m MethodConfig) IsEnabled() bool     { return m.Enabled != nil && *m.Enabled }
func (m MethodConfig) IsSelfService() bool { return m.SelfService != nil && *m.SelfService }
func (m MethodConfig) NegativeAllowed() bool {
	return m.AllowNegativeBalance != nil && *m.AllowNegativeBalance
}

// PriceConfig holds per-million-token prices in billing units. A nil field
// means "not set" (falls back to a lower layer); zero means free.
type PriceConfig struct {
	Prompt     *Price `yaml:"prompt" json:"prompt,omitempty"`
	Completion *Price `yaml:"completion" json:"completion,omitempty"`
	Thinking   *Price `yaml:"thinking" json:"thinking,omitempty"`
}

// PriceOverride adds per-model prices on top of the generic ones; it is used
// by group and account billing overrides.
type PriceOverride struct {
	Prompt     *Price                 `yaml:"prompt" json:"prompt,omitempty"`
	Completion *Price                 `yaml:"completion" json:"completion,omitempty"`
	Thinking   *Price                 `yaml:"thinking" json:"thinking,omitempty"`
	Models     map[string]PriceConfig `yaml:"models" json:"models,omitempty"`
}

// BillingOverride carries per-group or per-account billing settings. Fields
// left unset inherit from the next lower layer.
type BillingOverride struct {
	BillingMethod        *string        `yaml:"billing_method" json:"billing_method,omitempty"`
	AllowNegativeBalance *bool          `yaml:"allow_negative_balance" json:"allow_negative_balance,omitempty"`
	Pricing              *PriceOverride `yaml:"pricing" json:"pricing,omitempty"`
}

type BillingConfig struct {
	Unit          BillingUnit               `yaml:"unit" json:"unit"`
	DefaultMethod string                    `yaml:"default_method" json:"default_method"`
	Registration  BillingRegistrationConfig `yaml:"registration" json:"registration"`
	Methods       map[string]MethodConfig   `yaml:"methods" json:"methods"`
	DefaultPrices PriceConfig               `yaml:"default_prices" json:"default_prices"`
	CreditLots    CreditLotsConfig          `yaml:"credit_lots" json:"credit_lots"`
	Limits        BillingLimitsConfig       `yaml:"limits" json:"limits"`
	Alerts        BillingAlertsConfig       `yaml:"alerts" json:"alerts"`
	Worker        BillingWorkerConfig       `yaml:"worker" json:"worker"`
}

// CreditLotsConfig controls how long topped-up credits stay usable. A zero
// expiry means purchased credits never expire.
type CreditLotsConfig struct {
	Expiry Duration `yaml:"expiry" json:"expiry"`
}

// BillingLimitsConfig caps how far an account balance may go negative for
// postpaid usage (pay_per_token, or credits with allow_negative_balance).
type BillingLimitsConfig struct {
	MaxUnpaidBalance *Price `yaml:"max_unpaid_balance" json:"max_unpaid_balance,omitempty"`
}

func (l BillingLimitsConfig) MaxUnpaidMicros() int64 {
	if l.MaxUnpaidBalance == nil {
		return 0
	}
	return int64(*l.MaxUnpaidBalance)
}

type BillingAlertsConfig struct {
	Enabled                  bool   `yaml:"enabled" json:"enabled"`
	LowBalance               *Price `yaml:"low_balance" json:"low_balance,omitempty"`
	SubscriptionUsagePercent int    `yaml:"subscription_usage_percent" json:"subscription_usage_percent"`
}

// BillingWorkerConfig runs periodic maintenance (subscription renewal/expiry,
// credit lot expiration and alert evaluation) in the serve process.
type BillingWorkerConfig struct {
	Enabled  bool     `yaml:"enabled" json:"enabled"`
	Interval Duration `yaml:"interval" json:"interval"`
}

// PaymentsConfig configures out-of-process payment plugins (M6). Each plugin
// runs as a separate HTTP service implementing the payment plugin contract
// (see docs/PLUGINS.md) and signs normalized webhook events with its
// WebhookSecret.
type PaymentsConfig struct {
	Enabled   bool                    `yaml:"enabled" json:"enabled"`
	PublicURL string                  `yaml:"public_url" json:"public_url"`
	Providers []PaymentProviderConfig `yaml:"providers" json:"providers"`
}

type PaymentProviderConfig struct {
	Name          string            `yaml:"name" json:"name"`
	Title         string            `yaml:"title" json:"title"`
	Type          string            `yaml:"type" json:"type"`
	URL           string            `yaml:"url" json:"url"`
	APIKey        string            `yaml:"api_key" json:"api_key"`
	Headers       map[string]string `yaml:"headers" json:"headers"`
	WebhookSecret string            `yaml:"webhook_secret" json:"webhook_secret"`
	Currency      string            `yaml:"currency" json:"currency"`
	// CreditRate is the number of billing units granted per 1.00 currency
	// unit for top-up checkouts (e.g. "1" => 100 cents buys 1 Credit).
	CreditRate *Price `yaml:"credits_per_unit" json:"credits_per_unit,omitempty"`
	Enabled    *bool  `yaml:"enabled" json:"enabled,omitempty"`
}

func (p PaymentProviderConfig) IsEnabled() bool {
	return p.Enabled == nil || *p.Enabled
}

func (p PaymentProviderConfig) CreditRateMicros() int64 {
	if p.CreditRate == nil {
		return 0
	}
	return int64(*p.CreditRate)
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
	Driver       string `yaml:"driver"`
	DSN          string `yaml:"dsn"`
	Path         string `yaml:"path"`
	MaxOpenConns int    `yaml:"max_open_conns"`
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
	Pricing             *PriceConfig      `yaml:"pricing" json:"pricing,omitempty"`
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
	validStorageDrivers = map[string]bool{
		"postgres": true,
		"sqlite":   true,
	}
	validBillingMethods = map[string]bool{
		"free":          true,
		"credits":       true,
		"pay_per_token": true,
	}
	builtinMethodDefaults = map[string]MethodConfig{
		"free": {
			Enabled:     boolPtr(true),
			SelfService: boolPtr(true),
			Title:       "Free",
			Description: "No charges",
		},
		"credits": {
			Enabled:              boolPtr(false),
			SelfService:          boolPtr(false),
			Title:                "Credits",
			Description:          "Prepaid credits",
			AllowNegativeBalance: boolPtr(false),
		},
		"pay_per_token": {
			Enabled:     boolPtr(false),
			SelfService: boolPtr(false),
			Title:       "Pay per token",
			Description: "Usage billed after the fact (postpaid)",
		},
	}
	validMCPTransports = map[string]bool{
		"stdio": true,
		"http":  true,
	}
	modelIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]*$`)
	mcpNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
)

func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path) // #nosec G304 -- config path is provided by the operator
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
	if v := os.Getenv("OT_STORAGE_DRIVER"); v != "" {
		c.Storage.Driver = v
	}
	if v := os.Getenv("OT_STORAGE_DSN"); v != "" {
		c.Storage.DSN = v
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
	if c.Storage.Driver == "" {
		c.Storage.Driver = DefaultStorageDriver
	}
	if c.Storage.MaxOpenConns == 0 {
		c.Storage.MaxOpenConns = DefaultMaxOpenConns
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
	for i := range c.Payments.Providers {
		p := &c.Payments.Providers[i]
		if p.Type == "" {
			p.Type = "external"
		}
		if p.Title == "" {
			p.Title = p.Name
		}
		if p.Enabled == nil {
			enabled := true
			p.Enabled = &enabled
		}
	}
	c.applyAccountAndBillingDefaults()
}

func (c *Config) applyAccountAndBillingDefaults() {
	if c.Accounts.SessionTTL.Duration == 0 {
		c.Accounts.SessionTTL.Duration = DefaultSessionTTL
	}
	if c.Accounts.BcryptCost == 0 {
		c.Accounts.BcryptCost = DefaultBcryptCost
	}
	if c.Billing.Unit.Singular == "" {
		c.Billing.Unit.Singular = DefaultBillingUnitSingular
	}
	if c.Billing.Unit.Plural == "" {
		c.Billing.Unit.Plural = c.Billing.Unit.Singular + "s"
	}
	if c.Billing.DefaultMethod == "" {
		c.Billing.DefaultMethod = DefaultBillingMethod
	}
	if c.Billing.Worker.Interval.Duration == 0 {
		c.Billing.Worker.Interval.Duration = DefaultBillingWorkerEvery
	}
	if c.Billing.Alerts.Enabled && c.Billing.Alerts.SubscriptionUsagePercent == 0 {
		c.Billing.Alerts.SubscriptionUsagePercent = DefaultAlertUsagePercent
	}
	if c.Billing.Methods == nil {
		c.Billing.Methods = map[string]MethodConfig{}
	}
	for name, def := range builtinMethodDefaults {
		m, ok := c.Billing.Methods[name]
		if !ok {
			m = MethodConfig{}
		}
		if m.Enabled == nil {
			m.Enabled = boolPtr(def.IsEnabled())
		}
		if m.SelfService == nil {
			m.SelfService = boolPtr(def.IsSelfService())
		}
		if m.AllowNegativeBalance == nil {
			m.AllowNegativeBalance = boolPtr(def.NegativeAllowed())
		}
		if m.Title == "" {
			m.Title = def.Title
		}
		if m.Description == "" {
			m.Description = def.Description
		}
		c.Billing.Methods[name] = m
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
	r.Pricing = mergePricing(base.Pricing, m.Pricing)
	return r
}

func clonePrice(p *Price) *Price {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func mergePricing(base, over *PriceConfig) *PriceConfig {
	if base == nil && over == nil {
		return nil
	}
	p := &PriceConfig{}
	if base != nil {
		p.Prompt = clonePrice(base.Prompt)
		p.Completion = clonePrice(base.Completion)
		p.Thinking = clonePrice(base.Thinking)
	}
	if over != nil {
		if over.Prompt != nil {
			p.Prompt = clonePrice(over.Prompt)
		}
		if over.Completion != nil {
			p.Completion = clonePrice(over.Completion)
		}
		if over.Thinking != nil {
			p.Thinking = clonePrice(over.Thinking)
		}
	}
	return p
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

func validatePriceConfig(prefix string, p PriceConfig, add func(string, ...any)) {
	for field, v := range map[string]*Price{"prompt": p.Prompt, "completion": p.Completion, "thinking": p.Thinking} {
		if v == nil {
			continue
		}
		if *v < 0 {
			add("%s.%s: must not be negative", prefix, field)
		}
		if int64(*v) > MaxPriceMicros {
			add("%s.%s: must not exceed %d units per 1M tokens", prefix, field, MaxPriceUnits)
		}
	}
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
		if m.Pricing != nil {
			validatePriceConfig(fmt.Sprintf("%s (%s): pricing", prefix, m.ID), *m.Pricing, add)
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
	if !validStorageDrivers[c.Storage.Driver] {
		add("storage.driver: must be \"postgres\" or \"sqlite\", got %q", c.Storage.Driver)
	} else if c.Storage.Driver == "postgres" {
		if strings.TrimSpace(c.Storage.DSN) == "" {
			add("storage.dsn: is required for the postgres driver")
		}
	} else if c.Storage.Driver == "sqlite" {
		if strings.TrimSpace(c.Storage.Path) == "" {
			add("storage.path: is required for the sqlite driver")
		}
	}
	if c.Storage.MaxOpenConns < 0 {
		add("storage.max_open_conns: must not be negative")
	}
	if c.Accounts.BcryptCost < 4 || c.Accounts.BcryptCost > 31 {
		add("accounts.bcrypt_cost: must be between 4 and 31, got %d", c.Accounts.BcryptCost)
	}
	if c.Accounts.SessionTTL.Duration <= 0 {
		add("accounts.session_ttl: must be greater than 0")
	}
	if strings.TrimSpace(c.Billing.Unit.Singular) == "" {
		add("billing.unit.singular: must not be empty")
	}
	if strings.TrimSpace(c.Billing.Unit.Plural) == "" {
		add("billing.unit.plural: must not be empty")
	}
	validatePriceConfig("billing.default_prices", c.Billing.DefaultPrices, add)
	for name := range c.Billing.Methods {
		if !validBillingMethods[name] {
			add("billing.methods: unknown method %q (supported: free, credits, pay_per_token)", name)
		}
	}
	if c.Billing.DefaultMethod != "" {
		if !validBillingMethods[c.Billing.DefaultMethod] {
			add("billing.default_method: unknown method %q", c.Billing.DefaultMethod)
		} else if m, ok := c.Billing.Methods[c.Billing.DefaultMethod]; !ok || !m.IsEnabled() {
			add("billing.default_method: method %q must be enabled", c.Billing.DefaultMethod)
		}
	}
	if c.Billing.Registration.AllowMethodChoice {
		choice := false
		for name, m := range c.Billing.Methods {
			if validBillingMethods[name] && m.IsEnabled() && m.IsSelfService() {
				choice = true
				break
			}
		}
		if !choice {
			add("billing.registration.allow_method_choice: requires at least one enabled method with self_service: true")
		}
	}
	if c.Billing.CreditLots.Expiry.Duration < 0 {
		add("billing.credit_lots.expiry: must not be negative")
	}
	if c.Billing.Limits.MaxUnpaidBalance != nil && *c.Billing.Limits.MaxUnpaidBalance < 0 {
		add("billing.limits.max_unpaid_balance: must not be negative")
	}
	if p := c.Billing.Alerts.SubscriptionUsagePercent; p < 0 || p > 100 {
		add("billing.alerts.subscription_usage_percent: must be between 0 and 100, got %d", p)
	}
	if c.Billing.Worker.Interval.Duration < 0 {
		add("billing.worker.interval: must not be negative")
	}
	if strings.TrimSpace(c.Payments.PublicURL) != "" {
		u, err := url.Parse(c.Payments.PublicURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			add("payments.public_url: must be a valid http:// or https:// address, got %q", c.Payments.PublicURL)
		}
	}
	paymentNames := map[string]bool{}
	for i, p := range c.Payments.Providers {
		prefix := fmt.Sprintf("payments.providers[%d]", i)
		if p.Name == "" {
			add("%s: name is required", prefix)
		} else if !mcpNamePattern.MatchString(p.Name) {
			add("%s: name %q may only contain letters, digits and . _ -", prefix, p.Name)
		} else if paymentNames[p.Name] {
			add("%s: duplicate payment provider name %q", prefix, p.Name)
		} else {
			paymentNames[p.Name] = true
		}
		if p.Type != "" && p.Type != "external" {
			add("%s (%s): type must be \"external\"", prefix, p.Name)
		}
		u, err := url.Parse(p.URL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			add("%s (%s): url must be a valid http:// or https:// address, got %q", prefix, p.Name, p.URL)
		}
		if p.IsEnabled() && strings.TrimSpace(p.WebhookSecret) == "" {
			add("%s (%s): webhook_secret is required for enabled payment providers", prefix, p.Name)
		}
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
