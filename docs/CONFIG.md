# OpenTokenizer configuration reference

OpenTokenizer reads a single YAML file (`--config`, default `config.yaml`).
Unknown fields are rejected, so typos are caught at startup. Use
`openetokenizer config validate --config config.yaml` to check a file before
starting the server.

## Top-level sections

```yaml
server:
  listen: 127.0.0.1:8080        # default 127.0.0.1:8080
  request_timeout: 180s        # total time limit for one chat request (default 180s)

auth:
  mode: keys                   # keys | open (default keys)

storage:
  driver: postgres             # postgres (default); sqlite is for tests only (see below)
  dsn: postgres://openetokenizer:openetokenizer@127.0.0.1:5432/openetokenizer?sslmode=disable
  max_open_conns: 10           # database connection pool size (default 10)

accounts:
  registration_enabled: false  # allow public self-registration (default false)
  session_ttl: 720h            # login session lifetime (default 720h)
  bcrypt_cost: 10              # password hash cost, 4..31 (default 10)

billing:
  unit:
    singular: Credit           # display name for one billing unit (default Credit)
    plural: Credits            # display name for many units (default <singular>s)
    # symbol: cr               # optional short symbol shown by UIs
  default_method: free         # free | credits | pay_per_token (default free)
  registration:
    allow_method_choice: false # let self-registration pick a self_service method
  methods:
    free:
      enabled: true
      self_service: true
      title: Free
      description: No charges
    credits:
      enabled: false
      self_service: false
      title: Credits
      description: Prepaid credits
      allow_negative_balance: false
    pay_per_token:
      enabled: false
      self_service: false
      title: Pay per token
      description: Usage billed after the fact (postpaid)
  default_prices:              # optional fallback prices per 1M tokens (in billing units)
    prompt: "0"
    completion: "0"
  credit_lots:                 # optional lifetime of purchased credits
    expiry: 0                  # e.g. 720h; 0 or omitted = credits never expire
  limits:                      # optional postpaid guardrails
    max_unpaid_balance: 0      # max negative balance for postpaid/overdraft (0 = unlimited)
  alerts:                      # optional billing alerts (recorded and logged)
    enabled: false
    low_balance: 0             # alert when balance <= this amount
    subscription_usage_percent: 80  # alert at this % of the period allowance (default 80)
  worker:                      # optional background maintenance in `serve`
    enabled: false
    interval: 60s              # maintenance period (default 60s)

payments:                      # optional payment plugins (see Payments below)
  enabled: false
  public_url: https://api.example.com   # builds webhook URLs sent to plugins
  providers: []                # named external payment plugin endpoints

system_prompt: |               # optional global prompt applied to every model
  Jesteś asystentem API OpenTokenizer.
  Odpowiadaj w języku użytkownika. Dzisiejsza data: {{date}}.

max_tool_iterations: 8         # max engine calls in the MCP tool loop (default 8)

mcp_servers:                   # optional MCP tool servers (see below)
  - name: web-browse
    description: Web browsing tools
    transport: stdio
    command: npx
    args: ["-y", "@modelcontextprotocol/server-everything"]
    tools: ["*"]               # optional tool allow-list (default ["*"])
    timeout: 30s               # per tool call (default 30s)

providers:
  - name: local-ollama
    type: ollama
    url: http://127.0.0.1:11434
    api_key: ""                # optional, sent as Authorization: Bearer
    headers: {}                # optional extra HTTP headers

models:
  - id: qwen3-30b
    display_name: Qwen3 30B
    provider: local-ollama
    upstream_model: qwen3:30b
    context_window: 32768
    max_output_tokens: 8192
    capabilities: [chat, tools]
    mcp: [web-browse]          # optional, see below
    thinking:
      default: medium
      modes:
        off:    { param: think, value: false }
        medium: { param: think, value: medium }
```

## Environment overrides

| Variable | Overrides |
|---|---|
| `OT_CONFIG` | path to the config file (when `--config` is not passed) |
| `OT_SERVER_LISTEN` | `server.listen` |
| `OT_AUTH_MODE` | `auth.mode` |
| `OT_STORAGE_DRIVER` | `storage.driver` |
| `OT_STORAGE_DSN` | `storage.dsn` |
| `OT_STORAGE_PATH` | `storage.path` (SQLite tests only) |

## `auth.mode`

- `keys` — every API request needs `Authorization: Bearer <key>`. Keys are
  generated with prefix `otk_`, stored only as SHA-256 hashes and carry scopes:
  - `chat` — use `POST /v1/chat/completions`
  - `models:read` — read `/v1/models` and `/v1/tokenizer/catalog`
  - `admin` — create, update and delete custom models at runtime
    (`POST/PATCH/DELETE /v1/tokenizer/models`) and manage accounts, groups,
    plans and subscriptions (`/v1/tokenizer/accounts...`, `/v1/tokenizer/plans...`,
    `/v1/tokenizer/subscriptions...`, `/v1/tokenizer/account-groups...`)
- `open` — no authentication; for local development only. Usage is still
  recorded (without a key).

A key can be bound to a user account (`keys create --account <id>`, the admin
API or the account session API). Only account-bound keys without the `admin`
scope are billed — see [`billing`](#billing). Keys of a disabled account are
rejected with `403 account_disabled`.

Account login sessions use separate opaque tokens with prefix `ots_`, issued
by `POST /v1/tokenizer/auth/register` and `POST /v1/tokenizer/auth/login` and
accepted only by the `/v1/tokenizer/auth/logout` and `/v1/tokenizer/account/*`
endpoints.

## `storage`

Production deployments use **PostgreSQL** (14 or newer). Tables, indexes and
additive column migrations are created automatically on startup.

```yaml
storage:
  driver: postgres             # default postgres
  dsn: postgres://openetokenizer:openetokenizer@127.0.0.1:5432/openetokenizer?sslmode=disable
  max_open_conns: 10           # default 10
```

- `driver: postgres` requires a non-empty `dsn`; `dsn` is any libpq/URL
  connection string accepted by `pgx`.
- `driver: sqlite` with `path: <file>` is supported only by the test suite.
  The SQLite driver (`modernc.org/sqlite`) is imported only in `*_test.go`
  files and is not linked into release builds, so production binaries fail at
  startup with `driver: sqlite` — do not use SQLite in production.
- `max_open_conns` sets the connection pool limit; `0` means the default `10`.
- Environment overrides: `OT_STORAGE_DRIVER`, `OT_STORAGE_DSN`,
  `OT_STORAGE_PATH`.

## `accounts`

```yaml
accounts:
  registration_enabled: false  # default false
  session_ttl: 720h            # default 720h (30 days)
  bcrypt_cost: 10              # 4..31, default 10
```

- `registration_enabled: true` allows account creation through
  `POST /v1/tokenizer/auth/register`. When `false`, accounts are created by an
  operator with the CLI (`openetokenizer accounts create`) or the admin API.
- Passwords must be at least 8 characters and at most 72 bytes (bcrypt limit);
  they are stored only as bcrypt hashes.
- A successful registration or login returns an opaque session token (`ots_`)
  valid for `session_ttl`; only its SHA-256 hash is stored in the database.
- Disabling an account (`openetokenizer accounts disable <id>` or
  `PATCH /v1/tokenizer/accounts/{id}` with `{"status": "disabled"}`) rejects
  new logins, invalidates its sessions immediately and blocks its API keys
  with `403 account_disabled`.

## `billing`

Billing is configured globally in YAML, then refined per account group and per
account. Subscription **plans** and **subscriptions** live in the database and
are managed with the CLI or the admin API (see [Plans and
subscriptions](#plans-and-subscriptions-database)).

### Display unit

The operator chooses how the internal unit is displayed in the API, CLI and
error messages:

```yaml
billing:
  unit:
    singular: Credit    # default Credit
    plural: Credits     # default <singular>s
    symbol: cr          # optional
```

Both internal and display values are stored as exact **micro-units**
(1 unit = 1,000,000 micros) and rendered as decimal strings in API responses.

### Methods

Three methods are built in:

| Method | Behaviour | Built-in defaults |
|---|---|---|
| `free` | no charges; usage is recorded only | `enabled: true`, `self_service: true` |
| `credits` | prepaid balance; each request deducts its cost from the balance | `enabled: false`, `self_service: false`, `allow_negative_balance: false` |
| `pay_per_token` | postpaid metering; each request records its cost in the ledger without deducting the balance | `enabled: false`, `self_service: false` |

```yaml
billing:
  default_method: free
  registration:
    allow_method_choice: false
  methods:
    free:
      enabled: true
      self_service: true
      title: Free
      description: No charges
    credits:
      enabled: true
      self_service: true
      title: Credits
      description: Prepaid credits
      allow_negative_balance: false
    pay_per_token:
      enabled: true
      self_service: false
      title: Pay per token
      description: Usage billed after the fact (postpaid)
```

- `default_method` must be enabled; unknown method names are rejected.
- `enabled` — the method can be assigned to accounts/groups.
- `self_service` — together with `enabled: true` and
  `billing.registration.allow_method_choice: true`, the method may be chosen
  by the user during self-registration (and appears in the public
  `GET /v1/tokenizer/billing/methods` list). This lets a frontend render a
  payment-switcher wherever it wants.
- `title` and `description` are shown in the public methods list.
- `allow_negative_balance` (credits) — when `false`, a request is rejected
  with `402 insufficient_credits` while the balance is at or below zero and
  the model tariff is non-zero. When `true`, requests continue and the balance
  may become negative.

### Prices

Prices are given **per 1,000,000 tokens** in billing units, as decimal strings
or numbers with at most 6 fractional digits (for example `"0.15"`). They are
parsed without floating point into micro-units. The maximum is 1,000,000 units
per 1M tokens. An explicit `0` means free.

```yaml
billing:
  default_prices:
    prompt: "0.15"
    completion: "0.6"
    thinking: "0.6"      # optional; falls back to completion

models:
  - id: qwen3-30b
    # ...
    pricing:
      prompt: "0.1"
      completion: "0.4"
```

Cost per request is computed separately for prompt, completion and thinking
tokens, each rounded half-up to whole micro-units (`tokens * price / 1e6`),
and summed. A `thinking` price left unset in every layer falls back to the
effective `completion` price.

**Price precedence** (higher wins; unset fields inherit):

1. `billing.default_prices.prompt/completion/thinking`
2. `models[].pricing.prompt/completion/thinking`
3. group `pricing.prompt/completion/thinking`
4. group `pricing.models.<model-id>.prompt/completion/thinking`
5. account `pricing.prompt/completion/thinking`
6. account `pricing.models.<model-id>.prompt/completion/thinking`

Derived models (`based_on`) inherit the base model's `pricing` unless they
override it (`merge` field by field).

### Group and account overrides

Billing settings of an account are resolved as **account override → group
override → global config defaults** (`billing.default_method` and the method
flags). Overrides are stored in the database as JSON in the account/group
record and can be set with the CLI or the admin API:

```yaml
# YAML accepted by --billing-from-file and the admin API "billing" object
billing_method: credits            # free | credits | pay_per_token
allow_negative_balance: false
pricing:
  prompt: "0.1"                    # generic prices for this group/account
  completion: "0.4"
  models:
    qwen3-30b:                     # model-specific prices win over generic
      prompt: "0.05"
      completion: "0.2"
```

CLI equivalents are flags `--method`, `--allow-negative-balance`,
`--prompt-price`, `--completion-price`, `--thinking-price` and
`--billing-from-file` on `accounts create|update` and `groups create|update`:

```bash
openetokenizer groups create --name partners --method pay_per_token \
  --prompt-price 0.10 --completion-price 0.40
openetokenizer accounts create --email partner@example.com --password '...' \
  --group 1
openetokenizer accounts update 2 --method credits --prompt-price 0.05
```

An override replaces the stored override object as a whole when updated.

### Billing evaluation order

Billing applies only to requests made with an API key that is bound to an
account and does **not** carry the `admin` scope. Unbound keys (plain
`keys create`) and `auth.mode: open` are never charged.

For each billable request:

1. **Active subscription** — if the account has an active subscription, usage
   is counted against the plan's current period (tokens basis: total tokens;
   credits basis: summed cost in micro-units).
   - Within the allowance: the request is covered by the subscription and the
     ledger gets a `plan_usage` entry (no balance change, `note` = plan slug).
   - Allowance exhausted and `overage: block`: the request is rejected with
     `402 quota_exceeded`.
   - Allowance exhausted and `overage: fallback`: billing falls through to the
     account's method below.
2. **Account method** — `free` records usage only; `credits` pre-checks the
   balance (see `allow_negative_balance`) and deducts the cost as
   `usage_consume`; `pay_per_token` records the cost as `usage_charge` without
   touching the balance.

Ledger `kind` values: `topup`, `refund`, `adjustment`, `usage_charge`,
`usage_consume`, `plan_usage`, `expiration`. Every entry stores the cost, token
counts and the resulting balance (`balance_after_micros`).

### Pre-request estimate, reservations and unpaid limit

Before calling the engine, requests are checked against the account's method
using a **cost estimate** derived from the request: prompt tokens are estimated
from message and tool text (about 4 characters per token plus per-message
overhead), output tokens from the requested `max_tokens` /
`max_completion_tokens` or, when omitted, the model's
`generation.max_tokens`/`max_output_tokens`. The estimate is priced with the
effective tariff (prompt at the prompt price, output at the higher of the
completion and thinking prices). Tiny estimates are rounded to whole micro-units.

- `billing.methods.credits` with `allow_negative_balance: false`: the
  **available** balance (ledger balance minus active reservations) must cover
  the estimate, otherwise the request fails with `402 insufficient_credits`.
  A positive balance that is too small for the request is rejected before the
  provider is called.
- While the request is in flight, the estimate is reserved in the database
  (`credit_reservations`), so concurrent requests cannot overspend the balance.
  Reservations expire automatically (request timeout + 30s, at least 1 minute)
  and are released when the request finishes.
- `billing.limits.max_unpaid_balance` (in billing units) caps negative balances
  for `pay_per_token` and for `credits` with `allow_negative_balance: true`.
  When the available balance minus the estimate would drop below
  `-max_unpaid_balance`, the request fails with `402 credit_limit_exceeded`.
  A zero or omitted value means no limit.
- Subscription-covered requests (`used < limit` in the current period) skip the
  credit check and reservation; `overage: fallback` requests past the allowance
  follow the account method and its limits.

### Credit lots and expiry

Every top-up creates a **credit lot** (`credit_lots` table) recording the
purchased amount, the remaining amount and an optional expiry
(`created_at + billing.credit_lots.expiry`). Admin top-ups may override the
expiry per operation with `expires_in` (duration) or `expires_at` (RFC3339).
Lots are visible through the API and `openetokenizer accounts lots <id>`.

When a lot expires with credits remaining, maintenance writes a negative
`expiration` ledger entry for the remaining amount (balance stays the sum of
the ledger) and zeroes the lot. Balances always remain the sum of
`billing_ledger`, so expiry only affects credits that were not spent in time.

### Billing alerts and background worker

With `billing.alerts.enabled: true` the maintenance pass evaluates alerts and
stores them in `billing_alerts` (also logged):

- `low_balance` — account balance is at or below `billing.alerts.low_balance`
  (including zero/negative). One alert per account; it is cleared when the
  balance rises above the threshold.
- `subscription_usage` — an active subscription used at least
  `billing.alerts.subscription_usage_percent` percent of its period allowance.
  One alert per account and subscription period.

The maintenance pass (`RunMaintenance`) also renews/expires due subscriptions
and expires credit lots. It runs automatically in `openetokenizer serve` when
`billing.worker.enabled: true` (immediately at startup, then every
`billing.worker.interval`), can be triggered manually with
`openetokenizer billing maintenance` or `POST /v1/tokenizer/billing/maintenance`,
and is idempotent, so running it often is safe.

## Plans and subscriptions (database)

Subscription plans and assigned subscriptions are **not** stored in YAML;
they live in the database (`plans`, `subscriptions` tables) and are managed
with the CLI or the admin API:

```bash
openetokenizer plans create --slug starter --name "Starter" \
  --period monthly --basis tokens --token-quota 1000000 --overage block
openetokenizer plans create --slug pro --name "Pro" \
  --period monthly --basis credits --credit-allowance 50 --overage fallback
openetokenizer subscriptions assign <account-id> <plan-slug> --auto-renew
openetokenizer subscriptions show <account-id>
```

- `period`: `monthly` or `yearly` (calendar months/years, day clamped).
- `basis`: `tokens` (quota is a raw token count) or `credits` (allowance is an
  amount in billing units, e.g. `50`).
- `overage`: `block` (`402 quota_exceeded`) or `fallback` (continue with the
  account billing method after the allowance is used up).
- `status`: `active` or `archived`. Archived plans cannot be assigned to new
  subscriptions; existing subscriptions keep working. A plan with
  subscriptions cannot be deleted (`409 plan_in_use`) — archive it instead.
- An account can have only one active subscription
  (`409 subscription_exists`).
- Plan fields `price_cents` and `currency` are informational placeholders for
  upcoming payment plugins (M6); they are copied into subscription/top-up
  orders (`orders` CLI/API) but no charges are made for them.
- Renewal is lazy: whenever billing or account endpoints touch an active
  subscription, the period advances automatically (`auto_renew: true`) until it
  covers the current time; with `auto_renew: false` the subscription becomes
  `expired` at the end of its period. Cancelling is immediate.
- Period usage is computed from `usage_events` recorded for the account inside
  the current period window.

## `payments`

Payment plugins (M6) are external HTTP services implementing the contract in
[PLUGINS.md](PLUGINS.md#payment-plugins). Each configured provider maps to one
plugin process; the core never talks to Stripe/P24 directly.

```yaml
payments:
  enabled: true
  public_url: https://api.example.com   # base URL used for webhook_url
  providers:
    - name: stripe                    # unique name, also used in webhook URLs
      title: Card payments            # display name (defaults to name)
      type: external                  # only "external" is supported
      url: http://127.0.0.1:9100      # plugin base URL
      api_key: ""                     # optional Bearer token sent to the plugin
      headers: {}                     # optional extra headers sent to the plugin
      webhook_secret: "whsec_shared"  # required when enabled; verifies normalized events
      currency: PLN                   # default checkout currency
      credits_per_unit: "1"           # top-up credits per 1.00 currency unit
      enabled: true                   # default true
```

| Field | Meaning |
|---|---|
| `payments.enabled` | master switch; when false no checkouts or webhooks are served (`payments_disabled`) |
| `payments.public_url` | optional; when set, the core sends `webhook_url = <public_url>/v1/tokenizer/payments/webhook/<provider>` to plugins |
| `providers[].name` | unique provider name (`[A-Za-z0-9][A-Za-z0-9._-]*`); used as `{provider}` in webhook routes |
| `providers[].title` | display name shown in `GET /v1/tokenizer/payments/providers` |
| `providers[].type` | must be `external` |
| `providers[].url` | plugin base URL (http/https), validated at startup |
| `providers[].api_key` / `headers` | sent to the plugin on every request; never returned by the API |
| `providers[].webhook_secret` | shared secret used to verify `X-OpenTokenizer-Signature` on normalized events; required for enabled providers, never returned by the API |
| `providers[].currency` | default currency for top-up checkouts when the request omits it |
| `providers[].credits_per_unit` | billing units granted per 1.00 currency unit for top-ups; omitted means the checkout request must send `credits` explicitly |
| `providers[].enabled` | default true; disabled providers are hidden and cannot be used |

Top-up credit calculation: `credits_micros = round(amount_cents * credits_per_unit_micros / 100)`.
The computed amount is stored in the order metadata (`credits_micros`) and
credited when a signed `payment.paid` event arrives. Subscription checkouts
default `amount_cents`/`currency` to the plan's `price_cents`/`currency`.

Payments are driven by the order state machine from M5b: checkout creates a
`pending` order, a paid event fulfils it and sets `paid`, failure events set
`failed`/`canceled`/`expired`. Creating a checkout or receiving an event is
idempotent per order/event id (`payment_events` table). Provider-specific
webhook URLs are registered in the provider's dashboard and point to the
plugin; the plugin forwards normalized events to the core.

## `providers[]`

| Field | Meaning |
|---|---|
| `name` | unique provider name referenced by models |
| `type` | `ollama`, `openai-compatible` or `external` |
| `url` | engine address. `ollama`: base URL of Ollama (without `/api`). `openai-compatible`: base URL including `/v1`, e.g. `http://127.0.0.1:8081/v1`. `external`: plugin root URL (OpenTokenizer calls `<url>/v1/...`) |
| `api_key` | optional bearer token for the engine or plugin |
| `headers` | optional extra HTTP headers for the engine or plugin |

### Provider types

- **`ollama`** — talks to Ollama's native API (`/api/chat`, `/api/tags`).
  Thinking modes are mapped to Ollama's top-level `think` parameter (or to
  `options` when `in_options: true`). Usage comes from `prompt_eval_count` and
  `eval_count`.
- **`openai-compatible`** — any server implementing OpenAI chat completions
  with SSE streaming, for example the `llama.cpp` server (`llama-server`).
  Usage comes from the `usage` object when the server reports it.
- **`external`** — a separate plugin process implementing the OpenAI-compatible
  contract described in [PLUGINS.md](PLUGINS.md).

## `models[]`

Only models listed here are published. Auto-detection (`models detect`) is a
convenience for operators: it shows what each engine actually serves, flags
models that are not published yet and models that are configured but missing
from the engine.

| Field | Required | Meaning |
|---|---|---|
| `id` | yes | model identifier used by integrators in the `model` field. Letters, digits and `. _ : -` |
| `based_on` | no | id of an existing model (config or custom) to derive from, see below |
| `display_name` | no | human readable name (defaults to `id`) |
| `provider` | yes, unless derived | name of a provider defined above |
| `upstream_model` | no | model name on the engine (defaults to `id`) |
| `context_window` | yes, unless derived | real context window your hardware sustains |
| `max_output_tokens` | no | maximum output tokens, must not exceed `context_window` |
| `capabilities` | no | list such as `[chat]`; add `tools` to let the model use tools |
| `thinking` | no | thinking mode mapping, see below |
| `generation` | no | default generation parameters, see below |
| `system_prompt` | no | prompt stored with the model, adds to the global prompt |
| `inherit_system_prompt` | no | `false` excludes the global prompt for this model (default `true`) |
| `mcp` | no | MCP server selection, see [MCP tool servers](#mcp-tool-servers) |
| `pricing` | no | per-million-token prices for this model, see [`billing`](#billing) |

> **Tip:** put measured values in `context_window`, not the model card maximum.
> Integrators rely on this number to budget their requests.

### Custom models (`based_on`)

A derived model is built on top of any published model and can override its
settings, so several models named differently can share one engine model:

```yaml
models:
  - id: gpt-oss
    provider: local-ollama
    upstream_model: gpt-oss:20b
    context_window: 32768
    capabilities: [chat, tools]
    thinking:
      default: medium
      modes:
        off:    { param: think, value: false }
        medium: { param: think, value: medium }
        high:   { param: think, value: high }

  - id: cactus-xt
    based_on: gpt-oss
    display_name: Cactus XT
    system_prompt: "Jesteś Cactus XT — pomocny asystent..."
    generation:
      temperature: 0.6
      top_p: 0.9
      max_tokens: 2048
    thinking:
      default: high
      modes:
        off:  { param: think, value: false }
        high: { param: think, value: high }
```

Inheritance rules:

- A derived model inherits every field of its base: `provider`,
  `upstream_model`, `context_window`, `max_output_tokens`, `capabilities`,
  `thinking`, `generation`, `system_prompt`, `inherit_system_prompt`, `mcp`
  and `pricing`. `id` and `display_name` are its own.
- Any inherited field may be overridden. `generation` is merged field by field
  (overriding only `temperature` keeps the base `top_p` and `max_tokens`);
  `thinking` and `capabilities` are replaced as a whole; `pricing` is merged
  field by field.
- `based_on` may chain (a derived model of a derived model). Cycles, unknown
  references and colliding ids are rejected by `config validate` and at startup.
- The catalog exposes `based_on` and the resolved metadata (context window,
  capabilities, thinking) so integrators see a complete model entry.
- `config validate` checks the resolved model: `provider` must exist,
  `context_window` > 0, `max_output_tokens` ≤ `context_window`, and
  `thinking.default` must be a defined mode.

`generation` sets defaults used only when the request omits the matching
field; explicit request values always win:

| Field | Meaning |
|---|---|
| `temperature` | 0 to 2 |
| `top_p` | greater than 0, at most 1 |
| `max_tokens` | greater than 0 |

### Runtime management (`custom_models` table)

Derived models can also be created and edited without touching the config
file. They are stored in the database table `custom_models` (id, base, spec
JSON, timestamps) and merged with config models in the catalog; an id
collision with a config model is rejected.

- CLI (connects to the configured database from the config file):
  - `openetokenizer models create --based-on gpt-oss --id cactus-xt --display-name "Cactus XT"`
    with optional `--system-prompt`, `--temperature`, `--top-p`, `--max-tokens`,
    `--mcp server1,server2` or `--no-mcp`, or `--from-file model.yaml`
    (a YAML/JSON file with the model definition)
  - `openetokenizer models update <id>` — same override flags plus
    `--clear-system-prompt`
  - `openetokenizer models delete <id>`
  - A running server picks up CLI changes after a restart; changes made through
    the admin API apply immediately.
- Admin API (scope `admin`), see [API.md](API.md): `POST /v1/tokenizer/models`,
  `PATCH /v1/tokenizer/models/{id}`, `DELETE /v1/tokenizer/models/{id}`.
- A config model cannot be updated or deleted as a custom model, and a custom
  model cannot be deleted while another custom model is `based_on` it.

### Thinking modes

`thinking` maps mode names to request parameters sent to the engine:

```yaml
thinking:
  default: medium        # must be one of the defined modes
  modes:
    off:    { param: think, value: false }
    low:    { param: think, value: low }
    medium: { param: think, value: medium }
    high:   { param: think, value: high }
```

- `param` and `value` are merged into the top level of the upstream request
  body (for example `"think": "high"` for Ollama or
  `"reasoning_effort": "high"` for llama.cpp).
- Set `in_options: true` to place the pair in Ollama's `options` object
  instead.
- A mode may also set a structured value, for example
  `{ param: chat_template_kwargs, value: { enable_thinking: false } }`.
- Integrators select a mode with the `thinking` field or `reasoning_effort` in
  `POST /v1/chat/completions`. Without either field the `default` mode is used.
- Modes are listed in the catalog: `off` first, the rest alphabetically.

## System prompts

The top-level `system_prompt` is the **global default**: it applies to every
model in the config. A model's own `system_prompt` **adds** to it. Both are
sent to the engine as a single leading system message, in this order:

1. the global prompt (unless the model sets `inherit_system_prompt: false`),
2. the model's own prompt,
3. the client's messages, including its own system messages, in their original
   order.

- `inherit_system_prompt: false` on a model excludes the global prompt for that
  model; its own `system_prompt` still applies.
- Derived models inherit the base model's `system_prompt` and
  `inherit_system_prompt` setting unless they override them.
- Placeholders are expanded on every request using the server's local time:
  `{{model_id}}`, `{{display_name}}`, `{{date}}` (YYYY-MM-DD), `{{time}}`
  (HH:MM). Unknown placeholders stay as written.
- Integrators can skip the injected prompt for one request with
  `"skip_default_system_prompt": true` in `POST /v1/chat/completions`; the
  messages are then sent to the engine unchanged.
- The catalog exposes `has_system_prompt: true|false`; the prompt text itself is
  never returned by the API.

## MCP tool servers

`mcp_servers` defines global [Model Context Protocol](https://modelcontextprotocol.io)
servers whose tools can be offered to models. OpenTokenizer connects as an MCP
client, executes tool calls and feeds the results back to the model.

```yaml
mcp_servers:
  - name: web-browse             # unique, letters/digits and . _ -
    description: Web browsing tools
    transport: stdio             # stdio | http
    command: npx                 # stdio only
    args: ["-y", "@modelcontextprotocol/server-everything"]
    env: { BRAVE_API_KEY: "..." } # stdio only, passed to the process
    timeout: 30s                 # per tool call (default 30s)
    tools: ["search", "fetch"]   # allow-list; ["*"] (default) offers all tools

  - name: remote
    transport: http
    url: http://127.0.0.1:8765/mcp
    headers: { Authorization: "Bearer ..." }  # optional HTTP headers
    tools: ["*"]
```

| Field | Required | Meaning |
|---|---|---|
| `name` | yes | unique server name; also used in exposed tool names |
| `description` | no | shown in the catalog and `mcp list` |
| `transport` | yes | `stdio` (local process, JSON-RPC over stdin/stdout) or `http` (Streamable HTTP) |
| `command`, `args`, `env` | stdio | command to spawn; `env` entries are added to the inherited environment |
| `url`, `headers` | http | Streamable HTTP endpoint and optional request headers |
| `timeout` | no | per-tool-call timeout, default `30s` |
| `tools` | no | allow-list of tool names offered to models; `["*"]` (default) offers everything |

**Model selection (`mcp` on a model):**

- field omitted — the model gets **all** global servers;
- `mcp: []` — MCP is disabled for that model;
- `mcp: [web-browse, remote]` — only the listed servers are attached.

Derived models inherit the base model's `mcp` selection unless they set their
own. Unknown server names are rejected by `config validate` and at startup.

**Behaviour:**

- Tools are offered to the engine only when the model declares the `tools`
  capability in `capabilities`.
- MCP tool names are exposed to the model as `mcp__<server>__<tool>`
  (sanitized to letters, digits, `_`, `-`; length capped at 64 characters).
  The original server and tool names appear in tool events and catalog output.
- The tool allow-list is enforced: a tool not listed in `tools` is never
  offered to a model, even if the server exposes it.
- Connections are opened lazily on first use and cached; a failed server is
  retried with back-off (1 s, doubling up to 30 s). An unreachable server is
  skipped for the request and reported as `unavailable` in `/readyz` and the
  catalog.
- Tool results larger than 64 KiB are truncated with a `[truncated]` note.
  Tool errors and timeouts are returned to the model as an error tool result so
  it can recover; they never abort the chat request.
- `max_tool_iterations` (default 8) caps the number of engine calls in the
  tool-calling loop. When the model still asks for tools after the last
  allowed call, OpenTokenizer returns the last text answer or an
  `upstream_error` with code `tool_iteration_limit`.
- `env` and `headers` are secrets: they are never returned by the API or CLI.
- `openetokenizer mcp list` shows configured servers, their status and tools.
