package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeTempConfig(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

const validConfig = `
server:
  listen: 127.0.0.1:9090
  request_timeout: 90s
auth:
  mode: keys
storage:
  driver: sqlite
  path: test.db
providers:
  - name: local-ollama
    type: ollama
    url: http://127.0.0.1:11434
models:
  - id: qwen3-30b
    display_name: Qwen3 30B
    provider: local-ollama
    upstream_model: qwen3:30b
    context_window: 32768
    max_output_tokens: 8192
    capabilities: [chat]
    thinking:
      default: medium
      modes:
        off: { param: think, value: false }
        medium: { param: think, value: medium }
`

func TestLoadValid(t *testing.T) {
	cfg, err := Load(writeTempConfig(t, validConfig))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Server.Listen != "127.0.0.1:9090" {
		t.Errorf("listen = %q", cfg.Server.Listen)
	}
	if cfg.Server.RequestTimeout.Duration.String() != "1m30s" {
		t.Errorf("request_timeout = %v", cfg.Server.RequestTimeout.Duration)
	}
	m := cfg.Models[0]
	if m.UpstreamModel != "qwen3:30b" || m.DisplayName != "Qwen3 30B" {
		t.Errorf("unexpected model: %+v", m)
	}
	if m.Thinking.Modes["off"].Value != false {
		t.Errorf("thinking off value = %#v, want false", m.Thinking.Modes["off"].Value)
	}
	if m.Thinking.Modes["medium"].Value != "medium" {
		t.Errorf("thinking medium value = %#v, want \"medium\"", m.Thinking.Modes["medium"].Value)
	}
}

func TestLoadDefaults(t *testing.T) {
	cfg, err := Load(writeTempConfig(t, `
storage:
  dsn: postgres://localhost/openetokenizer
providers:
  - name: p
    type: ollama
    url: http://127.0.0.1:11434
models:
  - id: my-model
    provider: p
    context_window: 4096
`))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Server.Listen != DefaultListen {
		t.Errorf("default listen = %q", cfg.Server.Listen)
	}
	if cfg.Auth.Mode != "keys" {
		t.Errorf("default auth mode = %q", cfg.Auth.Mode)
	}
	if cfg.Storage.Driver != DefaultStorageDriver || cfg.Storage.MaxOpenConns != DefaultMaxOpenConns {
		t.Errorf("default storage = %+v", cfg.Storage)
	}
	m := cfg.Models[0]
	if m.UpstreamModel != "my-model" {
		t.Errorf("upstream_model should default to id, got %q", m.UpstreamModel)
	}
	if m.DisplayName != "my-model" {
		t.Errorf("display_name should default to id, got %q", m.DisplayName)
	}
	if m.Capabilities == nil {
		t.Error("capabilities should default to an empty list")
	}
}

func TestLoadEnvOverrides(t *testing.T) {
	t.Setenv("OT_SERVER_LISTEN", "0.0.0.0:7777")
	t.Setenv("OT_AUTH_MODE", "open")
	t.Setenv("OT_STORAGE_DRIVER", "postgres")
	t.Setenv("OT_STORAGE_DSN", "postgres://db.example/openetokenizer")
	t.Setenv("OT_STORAGE_PATH", "/tmp/custom.db")

	cfg, err := Load(writeTempConfig(t, validConfig))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Server.Listen != "0.0.0.0:7777" || cfg.Auth.Mode != "open" ||
		cfg.Storage.Driver != "postgres" || cfg.Storage.DSN != "postgres://db.example/openetokenizer" ||
		cfg.Storage.Path != "/tmp/custom.db" {
		t.Errorf("env overrides not applied: %+v", cfg)
	}
}

func TestLoadInvalidStorage(t *testing.T) {
	cases := []struct {
		name    string
		storage string
		wantErr string
	}{
		{"postgres without dsn", "driver: postgres", "storage.dsn: is required for the postgres driver"},
		{"sqlite without path", "driver: sqlite", "storage.path: is required for the sqlite driver"},
		{"unknown driver", "driver: mysql\n  dsn: x", `storage.driver: must be "postgres" or "sqlite"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Load(writeTempConfig(t, "storage:\n  "+tc.storage+"\n"))
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err = %v, want it to contain %q", err, tc.wantErr)
			}
		})
	}
}

func TestLoadDerivedModel(t *testing.T) {
	cfg, err := Load(writeTempConfig(t, validConfig+`
  - id: cactus-xt
    based_on: qwen3-30b
    display_name: Cactus XT
    system_prompt: "Jesteś Cactus XT."
    generation:
      temperature: 0.6
      top_p: 0.9
      max_tokens: 2048
    thinking:
      default: high
      modes:
        off: { param: think, value: false }
        high: { param: think, value: high }
  - id: cactus-mini
    based_on: cactus-xt
    generation:
      temperature: 0.2
`))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	models, err := cfg.ResolveModels()
	if err != nil {
		t.Fatalf("ResolveModels: %v", err)
	}
	if len(models) != 3 {
		t.Fatalf("resolved %d models, want 3", len(models))
	}

	derived := models[1]
	if derived.ID != "cactus-xt" || derived.BasedOn != "qwen3-30b" || derived.DisplayName != "Cactus XT" {
		t.Errorf("unexpected identity: %+v", derived)
	}
	if derived.Provider != "local-ollama" || derived.UpstreamModel != "qwen3:30b" ||
		derived.ContextWindow != 32768 || derived.MaxOutputTokens != 8192 {
		t.Errorf("inherited core fields wrong: %+v", derived)
	}
	if len(derived.Capabilities) != 1 || derived.Capabilities[0] != "chat" {
		t.Errorf("inherited capabilities = %v", derived.Capabilities)
	}
	if derived.Thinking == nil || derived.Thinking.Default != "high" || len(derived.Thinking.Modes) != 2 {
		t.Errorf("overridden thinking = %+v", derived.Thinking)
	}
	if derived.Generation == nil || *derived.Generation.Temperature != 0.6 ||
		*derived.Generation.TopP != 0.9 || *derived.Generation.MaxTokens != 2048 {
		t.Errorf("generation defaults = %+v", derived.Generation)
	}
	if derived.SystemPrompt == nil || *derived.SystemPrompt != "Jesteś Cactus XT." {
		t.Errorf("system_prompt = %v", derived.SystemPrompt)
	}

	chained := models[2]
	if chained.Provider != "local-ollama" || chained.UpstreamModel != "qwen3:30b" {
		t.Errorf("chained model did not inherit from derived base: %+v", chained)
	}
	if chained.DisplayName != "cactus-mini" {
		t.Errorf("chained display_name = %q, want own id", chained.DisplayName)
	}
	if chained.Thinking == nil || chained.Thinking.Default != "high" {
		t.Errorf("chained thinking = %+v", chained.Thinking)
	}
	if chained.Generation == nil || *chained.Generation.Temperature != 0.2 ||
		*chained.Generation.TopP != 0.9 || *chained.Generation.MaxTokens != 2048 {
		t.Errorf("chained generation should merge field-wise: %+v", chained.Generation)
	}
	if chained.SystemPrompt == nil || *chained.SystemPrompt != "Jesteś Cactus XT." {
		t.Errorf("chained system_prompt = %v", chained.SystemPrompt)
	}
}

func TestLoadSystemPrompts(t *testing.T) {
	cfg, err := Load(writeTempConfig(t, `
storage: { driver: sqlite, path: test.db }
system_prompt: |
  Jesteś asystentem {{model_id}}.
providers:
  - name: p
    type: ollama
    url: http://127.0.0.1:11434
models:
  - id: base
    provider: p
    context_window: 4096
    inherit_system_prompt: false
  - id: child
    based_on: base
  - id: grandchild
    based_on: child
    inherit_system_prompt: true
    system_prompt: "Własny prompt."
`))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.SystemPrompt != "Jesteś asystentem {{model_id}}.\n" {
		t.Errorf("global system_prompt = %q", cfg.SystemPrompt)
	}
	models, err := cfg.ResolveModels()
	if err != nil {
		t.Fatalf("ResolveModels: %v", err)
	}
	if len(models) != 3 {
		t.Fatalf("resolved %d models, want 3", len(models))
	}

	base := models[0]
	if base.InheritSystemPrompt == nil || *base.InheritSystemPrompt {
		t.Errorf("base inherit_system_prompt = %v, want false", base.InheritSystemPrompt)
	}
	if base.SystemPrompt != nil {
		t.Errorf("base system_prompt = %v, want nil", base.SystemPrompt)
	}

	child := models[1]
	if child.InheritSystemPrompt == nil || *child.InheritSystemPrompt {
		t.Errorf("child should inherit inherit_system_prompt: %v", child.InheritSystemPrompt)
	}

	grandchild := models[2]
	if grandchild.InheritSystemPrompt == nil || !*grandchild.InheritSystemPrompt {
		t.Errorf("grandchild inherit_system_prompt override = %v, want true", grandchild.InheritSystemPrompt)
	}
	if grandchild.SystemPrompt == nil || *grandchild.SystemPrompt != "Własny prompt." {
		t.Errorf("grandchild system_prompt = %v", grandchild.SystemPrompt)
	}
}

func TestLoadInvalid(t *testing.T) {
	cases := []struct {
		name    string
		config  string
		wantErr string
	}{
		{
			name: "unknown provider reference",
			config: `
providers:
  - name: a
    type: ollama
    url: http://127.0.0.1:11434
models:
  - id: m
    provider: missing
    context_window: 1000
`,
			wantErr: `unknown provider "missing"`,
		},
		{
			name: "duplicate model id",
			config: `
providers:
  - name: a
    type: ollama
    url: http://127.0.0.1:11434
models:
  - id: m
    provider: a
    context_window: 1000
  - id: m
    provider: a
    context_window: 1000
`,
			wantErr: `duplicate model id "m"`,
		},
		{
			name: "default thinking mode not defined",
			config: `
providers:
  - name: a
    type: ollama
    url: http://127.0.0.1:11434
models:
  - id: m
    provider: a
    context_window: 1000
    thinking:
      default: high
      modes:
        low: { param: think, value: low }
`,
			wantErr: `thinking.default "high" is not defined`,
		},
		{
			name: "missing context window",
			config: `
providers:
  - name: a
    type: ollama
    url: http://127.0.0.1:11434
models:
  - id: m
    provider: a
`,
			wantErr: "context_window must be greater than 0",
		},
		{
			name: "unknown provider type",
			config: `
providers:
  - name: a
    type: magic
    url: http://127.0.0.1:11434
`,
			wantErr: `type must be one of`,
		},
		{
			name: "invalid provider url",
			config: `
providers:
  - name: a
    type: ollama
    url: localhost:11434
`,
			wantErr: `url must be a valid`,
		},
		{
			name: "unknown yaml field",
			config: `
server:
  listen: 127.0.0.1:8080
  bogs: true
`,
			wantErr: "field bogs not found",
		},
		{
			name: "invalid auth mode",
			config: `
auth:
  mode: magic
`,
			wantErr: `auth.mode: must be one of`,
		},
		{
			name: "unknown based_on",
			config: `
providers:
  - name: a
    type: ollama
    url: http://127.0.0.1:11434
models:
  - id: x
    based_on: nope
`,
			wantErr: `based_on references unknown model "nope"`,
		},
		{
			name: "based_on cycle",
			config: `
providers:
  - name: a
    type: ollama
    url: http://127.0.0.1:11434
models:
  - id: alpha
    based_on: beta
  - id: beta
    based_on: alpha
`,
			wantErr: "based_on cycle detected",
		},
		{
			name: "generation temperature out of range",
			config: `
providers:
  - name: a
    type: ollama
    url: http://127.0.0.1:11434
models:
  - id: m
    provider: a
    context_window: 1000
    generation:
      temperature: 3
`,
			wantErr: "generation.temperature must be between 0 and 2",
		},
		{
			name: "derived max_output_tokens exceeds overridden context_window",
			config: `
providers:
  - name: a
    type: ollama
    url: http://127.0.0.1:11434
models:
  - id: base
    provider: a
    context_window: 8192
    max_output_tokens: 8192
  - id: small
    based_on: base
    context_window: 4096
`,
			wantErr: "max_output_tokens (8192) cannot exceed context_window (4096)",
		},
		{
			name: "derived thinking default not defined",
			config: `
providers:
  - name: a
    type: ollama
    url: http://127.0.0.1:11434
models:
  - id: base
    provider: a
    context_window: 1000
  - id: derived
    based_on: base
    thinking:
      default: high
      modes:
        low: { param: think, value: low }
`,
			wantErr: `thinking.default "high" is not defined`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Load(writeTempConfig(t, tc.config))
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.wantErr)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error = %q, want it to contain %q", err.Error(), tc.wantErr)
			}
		})
	}
}

const mcpConfig = `
storage: { driver: sqlite, path: test.db }
max_tool_iterations: 5
mcp_servers:
  - name: web-browse
    description: Web browsing tools
    transport: stdio
    command: npx
    args: ["-y", "server-everything"]
    env: { BRAVE_API_KEY: "secret" }
    timeout: 10s
    tools: ["search"]
  - name: remote-http
    transport: http
    url: http://127.0.0.1:8765/mcp
providers:
  - name: p
    type: ollama
    url: http://127.0.0.1:11434
models:
  - id: base
    provider: p
    context_window: 4096
    capabilities: [chat, tools]
    mcp: [web-browse]
  - id: inherits
    based_on: base
  - id: disabled
    based_on: base
    mcp: []
  - id: subset
    based_on: base
    mcp: [remote-http]
  - id: all
    provider: p
    context_window: 4096
`

func TestLoadMCPServers(t *testing.T) {
	cfg, err := Load(writeTempConfig(t, mcpConfig))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.MaxToolIterations != 5 {
		t.Errorf("max_tool_iterations = %d, want 5", cfg.MaxToolIterations)
	}
	if len(cfg.MCPServers) != 2 {
		t.Fatalf("servers = %d, want 2", len(cfg.MCPServers))
	}
	stdio := cfg.MCPServers[0]
	if stdio.Timeout.Duration.String() != "10s" || len(stdio.Tools) != 1 || stdio.Tools[0] != "search" {
		t.Errorf("stdio server = %+v", stdio)
	}
	httpSrv := cfg.MCPServers[1]
	if httpSrv.Timeout.Duration != DefaultMCPToolTimeout {
		t.Errorf("default timeout = %v, want %v", httpSrv.Timeout.Duration, DefaultMCPToolTimeout)
	}
	if len(httpSrv.Tools) != 1 || httpSrv.Tools[0] != "*" {
		t.Errorf("default tools = %v, want [*]", httpSrv.Tools)
	}

	if cfg.Models[0].MCP == nil || len(cfg.Models[0].MCP) != 1 {
		t.Errorf("base mcp = %#v", cfg.Models[0].MCP)
	}
	if cfg.Models[1].MCP != nil {
		t.Errorf("unset mcp should stay nil, got %#v", cfg.Models[1].MCP)
	}
	if cfg.Models[2].MCP == nil || len(cfg.Models[2].MCP) != 0 {
		t.Errorf("mcp: [] should be a non-nil empty list, got %#v", cfg.Models[2].MCP)
	}
	if cfg.Models[4].MCP != nil {
		t.Errorf("absent mcp should be nil, got %#v", cfg.Models[4].MCP)
	}

	models, err := cfg.ResolveModels()
	if err != nil {
		t.Fatalf("ResolveModels: %v", err)
	}
	byID := map[string]ModelConfig{}
	for _, m := range models {
		byID[m.ID] = m
	}
	if got := byID["inherits"].MCP; got == nil || len(got) != 1 || got[0] != "web-browse" {
		t.Errorf("inherits mcp = %#v", got)
	}
	if got := byID["disabled"].MCP; got == nil || len(got) != 0 {
		t.Errorf("disabled mcp = %#v, want non-nil empty", got)
	}
	if got := byID["subset"].MCP; got == nil || len(got) != 1 || got[0] != "remote-http" {
		t.Errorf("subset mcp = %#v", got)
	}
}

func TestModelMCPJSONRoundTrip(t *testing.T) {
	cases := []struct {
		name string
		spec string
		want bool // expect non-nil empty vs nil
	}{
		{"absent", `{"id":"m","based_on":"b"}`, false},
		{"null", `{"id":"m","based_on":"b","mcp":null}`, false},
		{"empty", `{"id":"m","based_on":"b","mcp":[]}`, true},
		{"list", `{"id":"m","based_on":"b","mcp":["a"]}`, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var spec ModelConfig
			if err := json.Unmarshal([]byte(tc.spec), &spec); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			if (spec.MCP != nil) != tc.want {
				t.Fatalf("MCP = %#v, non-nil = %v, want %v", spec.MCP, spec.MCP != nil, tc.want)
			}
			payload, err := json.Marshal(spec)
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			var back ModelConfig
			if err := json.Unmarshal(payload, &back); err != nil {
				t.Fatalf("unmarshal back: %v", err)
			}
			if (back.MCP != nil) != tc.want || len(back.MCP) != len(spec.MCP) {
				t.Fatalf("round trip MCP = %#v, want %#v", back.MCP, spec.MCP)
			}
		})
	}
}

func TestParsePrice(t *testing.T) {
	valid := map[string]Price{
		"0":        0,
		"0.15":     150000,
		"1.5":      1500000,
		"10":       10000000,
		"0.000001": 1,
		"1000000":  MaxPriceMicros,
		"+2.25":    2250000,
	}
	for in, want := range valid {
		got, err := ParsePrice(in)
		if err != nil {
			t.Errorf("ParsePrice(%q): %v", in, err)
			continue
		}
		if got != want {
			t.Errorf("ParsePrice(%q) = %d, want %d", in, got, want)
		}
	}
	invalid := []string{"", "-1", "1.1234567", "abc", "1,5", "1000000.1", "1.2.3", "."}
	for _, in := range invalid {
		if got, err := ParsePrice(in); err == nil {
			t.Errorf("ParsePrice(%q) = %d, want error", in, got)
		}
	}
	if s := Price(1500000).String(); s != "1.5" {
		t.Errorf("String() = %q, want 1.5", s)
	}
	if s := Price(1).String(); s != "0.000001" {
		t.Errorf("String() = %q, want 0.000001", s)
	}
	if s := Price(0).String(); s != "0" {
		t.Errorf("String() = %q, want 0", s)
	}
	data, err := json.Marshal(Price(1500000))
	if err != nil || string(data) != `"1.5"` {
		t.Errorf("MarshalJSON = %s, %v; want \"1.5\"", data, err)
	}
	var back Price
	if err := json.Unmarshal([]byte(`"0.25"`), &back); err != nil || back != 250000 {
		t.Errorf("UnmarshalJSON = %d, %v; want 250000", back, err)
	}
}

func TestLoadBillingConfig(t *testing.T) {
	cfg, err := Load(writeTempConfig(t, `
storage: { driver: sqlite, path: test.db }
accounts:
  registration_enabled: true
  session_ttl: 24h
  bcrypt_cost: 4
billing:
  unit: { singular: Kredyt, plural: Kredyty, symbol: "K" }
  default_method: credits
  registration: { allow_method_choice: true }
  methods:
    credits:
      enabled: true
      self_service: true
      allow_negative_balance: true
  default_prices:
    prompt: 0.15
    completion: 0.6
providers:
  - name: p
    type: ollama
    url: http://127.0.0.1:11434
models:
  - id: base
    provider: p
    context_window: 4096
    pricing:
      prompt: 0.10
      completion: 0.40
  - id: derived
    based_on: base
    pricing:
      completion: 0.25
`))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Accounts.BcryptCost != 4 || cfg.Accounts.SessionTTL.Duration != 24*time.Hour || !cfg.Accounts.RegistrationEnabled {
		t.Errorf("accounts = %+v", cfg.Accounts)
	}
	if cfg.Billing.Unit.Singular != "Kredyt" || cfg.Billing.Unit.Plural != "Kredyty" || cfg.Billing.Unit.Symbol != "K" {
		t.Errorf("unit = %+v", cfg.Billing.Unit)
	}
	credits := cfg.Billing.Methods["credits"]
	if !credits.IsEnabled() || !credits.IsSelfService() || !credits.NegativeAllowed() || credits.Title != "Credits" {
		t.Errorf("credits method = %+v", credits)
	}
	free := cfg.Billing.Methods["free"]
	if !free.IsEnabled() || !free.IsSelfService() {
		t.Errorf("free defaults = %+v", free)
	}
	if cfg.Billing.Methods["pay_per_token"].IsEnabled() {
		t.Error("pay_per_token should default to disabled")
	}
	if cfg.Billing.DefaultPrices.Prompt == nil || *cfg.Billing.DefaultPrices.Prompt != 150000 {
		t.Errorf("default prompt price = %v", cfg.Billing.DefaultPrices.Prompt)
	}

	models, err := cfg.ResolveModels()
	if err != nil {
		t.Fatalf("ResolveModels: %v", err)
	}
	derived := models[1]
	if derived.Pricing == nil || derived.Pricing.Prompt == nil || *derived.Pricing.Prompt != 100000 ||
		derived.Pricing.Completion == nil || *derived.Pricing.Completion != 250000 || derived.Pricing.Thinking != nil {
		t.Errorf("derived pricing = %+v", derived.Pricing)
	}
}

func TestLoadBillingDefaults(t *testing.T) {
	cfg, err := Load(writeTempConfig(t, `
storage: { dsn: postgres://localhost/db }
`))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Accounts.SessionTTL.Duration != DefaultSessionTTL || cfg.Accounts.BcryptCost != DefaultBcryptCost {
		t.Errorf("account defaults = %+v", cfg.Accounts)
	}
	if cfg.Billing.Unit.Singular != DefaultBillingUnitSingular || cfg.Billing.Unit.Plural != "Credits" {
		t.Errorf("unit defaults = %+v", cfg.Billing.Unit)
	}
	if cfg.Billing.DefaultMethod != DefaultBillingMethod {
		t.Errorf("default method = %q", cfg.Billing.DefaultMethod)
	}
	if !cfg.Billing.Methods["free"].IsEnabled() || cfg.Billing.Methods["credits"].IsEnabled() {
		t.Errorf("method defaults = %+v", cfg.Billing.Methods)
	}
}

func TestLoadBillingFollowupConfig(t *testing.T) {
	cfg, err := Load(writeTempConfig(t, `
storage: { driver: sqlite, path: test.db }
billing:
  credit_lots: { expiry: 720h }
  limits: { max_unpaid_balance: 2.5 }
  alerts:
    enabled: true
    low_balance: 1
    subscription_usage_percent: 75
  worker:
    enabled: true
    interval: 30s
`))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Billing.CreditLots.Expiry.Duration != 720*time.Hour {
		t.Errorf("credit lot expiry = %v", cfg.Billing.CreditLots.Expiry.Duration)
	}
	if got := cfg.Billing.Limits.MaxUnpaidMicros(); got != 2_500_000 {
		t.Errorf("max unpaid micros = %d, want 2500000", got)
	}
	if !cfg.Billing.Alerts.Enabled || cfg.Billing.Alerts.LowBalance == nil || *cfg.Billing.Alerts.LowBalance != 1_000_000 ||
		cfg.Billing.Alerts.SubscriptionUsagePercent != 75 {
		t.Errorf("alerts = %+v", cfg.Billing.Alerts)
	}
	if !cfg.Billing.Worker.Enabled || cfg.Billing.Worker.Interval.Duration != 30*time.Second {
		t.Errorf("worker = %+v", cfg.Billing.Worker)
	}

	// Defaults: alerts percent 80 when alerts are enabled without a percentage,
	// and a 1-minute worker interval.
	cfg, err = Load(writeTempConfig(t, `
storage: { driver: sqlite, path: test.db }
billing:
  alerts: { enabled: true }
  worker: { enabled: true }
`))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Billing.Alerts.SubscriptionUsagePercent != DefaultAlertUsagePercent {
		t.Errorf("alerts percent default = %d", cfg.Billing.Alerts.SubscriptionUsagePercent)
	}
	if cfg.Billing.Worker.Interval.Duration != DefaultBillingWorkerEvery {
		t.Errorf("worker interval default = %v", cfg.Billing.Worker.Interval.Duration)
	}
	if cfg.Billing.CreditLots.Expiry.Duration != 0 || cfg.Billing.Limits.MaxUnpaidBalance != nil {
		t.Errorf("credit lots / limits should default to zero: %+v %+v", cfg.Billing.CreditLots, cfg.Billing.Limits)
	}

	invalid := []struct {
		name    string
		extra   string
		wantErr string
	}{
		{"negative lot expiry", "billing:\n  credit_lots: { expiry: -1h }\n", "billing.credit_lots.expiry: must not be negative"},
		{"negative unpaid limit", "billing:\n  limits: { max_unpaid_balance: -1 }\n", "must not be negative"},
		{"usage percent too high", "billing:\n  alerts:\n    subscription_usage_percent: 101\n", "billing.alerts.subscription_usage_percent: must be between 0 and 100"},
		{"negative worker interval", "billing:\n  worker: { interval: -5s }\n", "billing.worker.interval: must not be negative"},
	}
	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Load(writeTempConfig(t, "storage: { driver: sqlite, path: test.db }\n"+tc.extra))
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err = %v, want it to contain %q", err, tc.wantErr)
			}
		})
	}
}

func TestLoadPaymentsConfig(t *testing.T) {
	cfg, err := Load(writeTempConfig(t, `
storage: { driver: sqlite, path: test.db }
payments:
  enabled: true
  public_url: https://api.example.com
  providers:
    - name: stripe
      url: http://127.0.0.1:9100
      webhook_secret: whsec_secret
      currency: PLN
      credits_per_unit: "1.5"
      api_key: sk_test
      headers: { X-Extra: "1" }
    - name: p24
      url: http://127.0.0.1:9101
      webhook_secret: whsec_p24
      enabled: false
`))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !cfg.Payments.Enabled || cfg.Payments.PublicURL != "https://api.example.com" || len(cfg.Payments.Providers) != 2 {
		t.Fatalf("payments = %+v", cfg.Payments)
	}
	stripe := cfg.Payments.Providers[0]
	if stripe.Type != "external" || stripe.Title != "stripe" || !stripe.IsEnabled() ||
		stripe.CreditRateMicros() != 1_500_000 || stripe.APIKey != "sk_test" || stripe.Headers["X-Extra"] != "1" {
		t.Errorf("stripe provider = %+v", stripe)
	}
	p24 := cfg.Payments.Providers[1]
	if p24.IsEnabled() || p24.Type != "external" || p24.Title != "p24" {
		t.Errorf("p24 provider = %+v", p24)
	}

	invalid := []struct {
		name    string
		extra   string
		wantErr string
	}{
		{"bad public url", "payments:\n  public_url: ftp://x\n", "payments.public_url: must be a valid"},
		{"bad provider url", "payments:\n  providers:\n    - name: p\n      url: not-a-url\n      webhook_secret: s\n", "url must be a valid"},
		{"missing webhook secret", "payments:\n  providers:\n    - name: p\n      url: http://127.0.0.1:9000\n", "webhook_secret is required"},
		{"bad type", "payments:\n  providers:\n    - name: p\n      type: stripe\n      url: http://127.0.0.1:9000\n      webhook_secret: s\n", `type must be "external"`},
		{"duplicate name", "payments:\n  providers:\n    - name: p\n      url: http://127.0.0.1:9000\n      webhook_secret: s\n    - name: p\n      url: http://127.0.0.1:9001\n      webhook_secret: s\n", `duplicate payment provider name "p"`},
		{"missing name", "payments:\n  providers:\n    - url: http://127.0.0.1:9000\n      webhook_secret: s\n", "name is required"},
	}
	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Load(writeTempConfig(t, "storage: { driver: sqlite, path: test.db }\n"+tc.extra))
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err = %v, want it to contain %q", err, tc.wantErr)
			}
		})
	}
	// A disabled provider does not need a webhook secret.
	if _, err := Load(writeTempConfig(t, `
storage: { driver: sqlite, path: test.db }
payments:
  providers:
    - name: p
      url: http://127.0.0.1:9000
      enabled: false
`)); err != nil {
		t.Errorf("disabled provider without secret: %v", err)
	}
}

func TestLoadInvalidBilling(t *testing.T) {
	cases := []struct {
		name    string
		extra   string
		wantErr string
	}{
		{"default method disabled", "billing:\n  default_method: credits\n", `method "credits" must be enabled`},
		{"unknown default method", "billing:\n  default_method: magic\n", `unknown method "magic"`},
		{"unknown method key", "billing:\n  methods:\n    barter: { enabled: true }\n", `unknown method "barter"`},
		{"method choice without self service", "billing:\n  registration: { allow_method_choice: true }\n  methods:\n    free: { self_service: false }\n", "requires at least one enabled method with self_service: true"},
		{"bcrypt cost too low", "accounts:\n  bcrypt_cost: 2\n", "accounts.bcrypt_cost: must be between 4 and 31"},
		{"negative price", "billing:\n  default_prices:\n    prompt: -1\n", "must not be negative"},
		{"price too large", "billing:\n  default_prices:\n    prompt: 1000001\n", "exceeds the maximum"},
		{"too many decimals", "billing:\n  default_prices:\n    prompt: 0.1234567\n", "more than 6 decimal places"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Load(writeTempConfig(t, "storage: { driver: sqlite, path: test.db }\n"+tc.extra))
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err = %v, want it to contain %q", err, tc.wantErr)
			}
		})
	}
}

func TestLoadInvalidMCP(t *testing.T) {
	cases := []struct {
		name    string
		config  string
		wantErr string
	}{
		{
			name: "missing transport",
			config: `
mcp_servers:
  - name: s
    command: npx
`,
			wantErr: `transport must be "stdio" or "http"`,
		},
		{
			name: "stdio without command",
			config: `
mcp_servers:
  - name: s
    transport: stdio
`,
			wantErr: "command is required for the stdio transport",
		},
		{
			name: "http without valid url",
			config: `
mcp_servers:
  - name: s
    transport: http
    url: 127.0.0.1:8765
`,
			wantErr: "url must be a valid",
		},
		{
			name: "duplicate server name",
			config: `
mcp_servers:
  - name: s
    transport: stdio
    command: a
  - name: s
    transport: stdio
    command: b
`,
			wantErr: `duplicate mcp server name "s"`,
		},
		{
			name: "bad server name",
			config: `
mcp_servers:
  - name: "bad name"
    transport: stdio
    command: a
`,
			wantErr: "may only contain letters, digits",
		},
		{
			name: "negative timeout",
			config: `
mcp_servers:
  - name: s
    transport: stdio
    command: a
    timeout: -1s
`,
			wantErr: "timeout must not be negative",
		},
		{
			name: "unknown model mcp server",
			config: `
providers:
  - name: p
    type: ollama
    url: http://127.0.0.1:11434
models:
  - id: m
    provider: p
    context_window: 1000
    mcp: [missing]
`,
			wantErr: `mcp references unknown server "missing"`,
		},
		{
			name: "negative max_tool_iterations",
			config: `
max_tool_iterations: -1
`,
			wantErr: "max_tool_iterations: must not be negative",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Load(writeTempConfig(t, tc.config))
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.wantErr)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error = %q, want it to contain %q", err.Error(), tc.wantErr)
			}
		})
	}
}
