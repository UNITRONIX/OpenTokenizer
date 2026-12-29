# OpenTokenizer roadmap

This document is the living plan for OpenTokenizer. It records what is done
and specifies the upcoming milestones, including model customization, system
prompts and MCP tool servers.

## Status

| Milestone | Scope | Status |
|---|---|---|
| M1 — API core | Catalog, OpenAI-compatible chat, Ollama / llama.cpp / plugin providers, API keys, usage accounting, CLI, Docker | **Done** |
| M2 — Custom models | Derived models on top of published models, generation defaults, runtime management | **Done** |
| M3 — System prompts | Global and per-model system prompts | **Done** |
| M4 — MCP tool servers | Global and per-model MCP servers, tool-calling loop | **Done** |
| M5a — Accounts, credits & billing core | Accounts, groups, billing methods, credits ledger, plans and subscriptions in PostgreSQL | **Done** |
| M5b — Billing follow-ups | Invoices, usage history exports, quota reservations, background renewal | **Done** |
| M6 — Payments | Payment plugin contract, signed webhooks, Stripe + P24 reference plugins, automatic top-up and subscription fulfillment | **Done** |
| M7 — Web panel | Browser UI for operators | Planned |
| M8 — Central hub | Optional hosted catalog and partner billing (hybrid mode) | Planned |
| M9 — Integrations | Discord bot, game mods, SDKs | Planned |

---

## M2 — Custom models (derived models)

**Goal:** an operator can take any published model (for example `gpt-oss`) and
create a new model on top of it — named freely, for example `Cactus XT` — with
its own defaults, thinking modes, system prompt and tool set. Several custom
models can share one engine model, each behaving differently.

### Config-based (phase A)

```yaml
models:
  - id: gpt-oss
    display_name: GPT-OSS 20B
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
    based_on: gpt-oss          # inherits provider, upstream_model, context_window,
                               # capabilities, thinking, mcp (unless overridden)
    display_name: Cactus XT
    system_prompt: "Jesteś Cactus XT — pomocny asystent..."
    generation:                # defaults applied when the client omits a parameter
      temperature: 0.6
      top_p: 0.9
      max_tokens: 2048
    thinking:                  # optional: narrow or replace the modes
      default: high
      modes:
        off:  { param: think, value: false }
        high: { param: think, value: high }
    mcp: [web-browse]          # optional, see M4
```

**Inheritance rules**

- A derived model inherits every field of its base: `provider`,
  `upstream_model`, `context_window`, `max_output_tokens`, `capabilities`,
  `thinking`, `generation`, `system_prompt`, `mcp`.
- Any inherited field may be overridden on the derived model. `id` and
  `display_name` are its own.
- `based_on` may chain (derived on derived); cycles and unknown references are
  rejected by `config validate` and at load time.
- Derived models are not published on their own; the base must exist.
- The catalog exposes `based_on` and resolved metadata (context window,
  capabilities, thinking), so integrators see a complete model entry.

**Generation defaults:** `generation.temperature`, `generation.top_p`,
`generation.max_tokens` are used when the request does not set the matching
field. Explicit request values always win. `finish_reason`, limits and usage
work as for base models.

### Runtime management (phase B)

Operators can create and edit derived models without editing the config file:

- CLI:
  - `openetokenizer models create --based-on gpt-oss --id cactus-xt --display-name "Cactus XT"`
    (flags for `--system-prompt`, `--temperature`, etc. or `--from-file`)
  - `openetokenizer models update <id> ...`
  - `openetokenizer models delete <id>`
- Admin API, with a new API key scope `admin` (keys CLI gains `admin` among
  valid scopes):
  - `POST /v1/tokenizer/models` — create a derived model (`{id, display_name, based_on, ...overrides}`)
  - `PATCH /v1/tokenizer/models/{id}` — update overrides
  - `DELETE /v1/tokenizer/models/{id}` — delete a derived model
- Storage: new SQLite table `custom_models` (id, base, spec JSON, timestamps).
  Models from the config file and from the database are merged into the
  catalog; an id collision with a config model is rejected on write.
- Validation on every write: `based_on` exists, no cycle, thinking default is
  a defined mode, `max_output_tokens <= context_window`.

**Acceptance criteria**

- `config validate` reports unknown `based_on`, cycles, and colliding ids.
- Chatting with `cactus-xt` reaches the base provider with the base
  `upstream_model`, and applies the derived model's generation defaults and
  thinking mode (verified on the captured upstream request body).
- Catalog shows both models with `based_on` and resolved metadata.
- Creating, updating and deleting a derived model via CLI/API works and is
  persisted across server restarts.

---

## M3 — System prompts

**Goal:** define a prompt that applies to every model in the configuration,
and optionally a per-model prompt on top of it.

### Config

```yaml
system_prompt: |
  Jesteś asystentem API OpenTokenizer.
  Odpowiadaj w języku użytkownika. Dzisiejsza data: {{date}}.

providers: ...

models:
  - id: gpt-0ss
    # ...
    system_prompt: "Preferuj zwięzłe odpowiedzi z przykładami kodu."
```

- Top-level `system_prompt` is the **global default**: it applies to every
  model in the config (including models without their own prompt).
- Per-model `system_prompt` adds to the global one; both are combined in this
  order: global → model → client's own system message(s).
- `inherit_system_prompt: false` on a model excludes the global prompt for
  that model.
- Derived models (M2) inherit the base model's prompt unless overridden.

### Assembly rules

- Injected prompts become system message(s) prepended to `messages` sent to
  the engine; client system messages stay in their original order after them.
- Templates: `{{model_id}}`, `{{display_name}}`, `{{date}}` (YYYY-MM-DD),
  `{{time}}` (HH:MM) are expanded per request.
- Integrators can opt out of injected defaults for one request with
  `"skip_default_system_prompt": true` (OpenTokenizer extension).
- In the catalog each model exposes `has_system_prompt: true|false` (the text
  itself stays private) so integrators know a default prompt is active.

**Acceptance criteria**

- Captured upstream requests contain the combined prompt first, then client
  system messages, in the documented order for a global-only setup, a
  global+model setup, a model with `inherit_system_prompt: false`, and a
  derived model.
- `skip_default_system_prompt: true` sends messages unchanged.
- Template placeholders are expanded (date/time/model fields).

---

## M4 — MCP tool servers

**Goal:** attach Model Context Protocol (MCP) servers to models so any model
can use external tools — for example a global web-browsing server available to
every model in the configuration.

### Config

```yaml
mcp_servers:
  - name: web-browse
    description: Web browsing tools
    transport: stdio            # stdio | http
    command: npx                # stdio transport
    args: ["-y", "@modelcontextprotocol/server-brave-search"]
    env: { BRAVE_API_KEY: "..." }
    # url: http://127.0.0.1:8765/mcp   # http transport instead of command/args
    # headers: {}
    timeout: 30s                # per tool call
    tools: ["*"]                # optional allow-list of tool names

models:
  - id: gpt-oss
    # ...
    mcp: [web-browse]           # explicit selection; omitted = all global servers;
                                # mcp: [] disables MCP for this model
```

- Servers under `mcp_servers:` are **global**: attached to every model in the
  configuration by default.
- A model may narrow the set with `mcp: [...]` or opt out with `mcp: []`.
  Derived models (M2) inherit the base model's selection unless overridden.
- Transports: `stdio` (spawn a local process, JSON-RPC over stdin/stdout) and
  `http` (Streamable HTTP MCP endpoint). The official Go MCP SDK is used when
  suitable; otherwise a minimal JSON-RPC client is implemented.
- Connection lifecycle: connect lazily on first use, cache `tools/list`
  results, reconnect with back-off, report server health in `/readyz` and in
  `GET /v1/tokenizer/catalog/{id}` (`mcp_servers` with status).

### Tool-calling loop

OpenTokenizer acts as the MCP host and tool-calling orchestrator:

1. Build the tools list: client-provided `tools` (OpenAI format, passed
   through) plus tools of the model's attached MCP servers (filtered by the
   server allow-list). Tools are offered only when the model declares the
   `tools` capability.
2. Send the request to the engine with tools (OpenAI-compatible `tools` /
   Ollama `tools`).
3. If the model answers with tool calls, execute each call through the MCP
   client (`tools/call`), append the assistant tool-call message and the tool
   result message, and repeat.
4. Keep looping until the model produces a final answer, up to
   `max_tool_iterations` (global config, default 8). On the limit, return the
   last text answer or an `upstream_error` explaining the limit was reached.
5. Client disconnect or request timeout cancels all pending tool calls.

### Streaming and API surface

- Standard OpenAI chunks: `delta.tool_calls` is emitted for tool calls, so
  existing OpenAI clients see normal tool-calling behaviour.
- Extension events, enabled with
  `"stream_options": {"include_tool_events": true}`:
  `{"object": "tokenizer.tool_event", "type": "tool_call_start|tool_result|tool_error", "server": "", "tool": "", "arguments": {}, ...}` —
  useful for UIs showing "searching the web...".
- Non-streaming responses return the final assistant message; the resolved
  tool calls are listed in the extension field `tool_results`.
- Catalog detail (`GET /v1/tokenizer/catalog/{id}`) lists attached MCP servers
  and their available tools (`name`, `description`, `server`).

### Safety and limits

- Server-level tool allow-list (`tools:`); no unlisted tool is ever offered
  to a model.
- Per-tool-call timeout (`timeout`), result size cap (truncated with a note),
  and iteration cap.
- Tool executions are audited in a new SQLite table `tool_calls` (ts, key,
  model, server, tool, duration, status) and counted in `usage_events`.
- MCP credentials (`env`, `headers`) come from the config file and are never
  returned by the API.

**Acceptance criteria**

- A mock MCP server (test fixture) exposes a tool; a model call that triggers
  the tool yields a final answer built from the tool result, for both `stdio`
  and `http` transports (verified in tests and manually with a real
  web-browsing server).
- Global server tools appear for every model in the catalog; `mcp: []` removes
  them; a model-level selection works.
- Streaming emits `tool_calls` deltas and, when requested, `tool_event`
  chunks.
- Iteration cap, tool allow-list, timeout, audit table and disconnect
  cancellation are covered by tests.

---

## M5a — Accounts, credits and billing core (done)

**Goal:** the operator chooses how the API is monetized — prepaid credits,
pay-per-token metering, subscriptions or a free tier — per account, per account
group or by default, and names the billing unit however they want ("Credits",
"Kredyty AI", "Tokens", …).

- **Storage**: production database is **PostgreSQL** (pgx driver); SQLite is
  used only by the test suite. Tables: `accounts`, `sessions`, `account_groups`,
  `plans`, `subscriptions`, `billing_ledger`, plus `api_keys.account_id` and
  `usage_events.cost_micros`.
- **Accounts and sessions**: e-mail + password (bcrypt, 8–72 chars), opaque
  session tokens (`ots_`, stored hashed), self-registration toggle, login,
  logout, account disable (revokes sessions and blocks bound API keys).
  Account-bound API keys (`otk_`) created via CLI, admin API or account API.
- **Configurable billing methods** (`billing:` in YAML):
  - `free`, `credits` and `pay_per_token`, each with `enabled`,
    `self_service`, `title`, `description`, and `allow_negative_balance` for
    credits; built-in defaults keep only `free` enabled.
  - `billing.default_method`; precedence of method and flag settings is
    account override → group override → config default.
  - `billing.registration.allow_method_choice` plus a public
    `GET /v1/tokenizer/billing/methods` list so any frontend can place payment
    switchers wherever it wants.
  - Account groups (for example "partners") carry shared overrides; accounts
    inherit group settings and may override them.
- **Pricing**: per 1,000,000 prompt/completion/thinking tokens in billing
  units, parsed without floats into exact micro-units (6 decimals).
  `billing.default_prices` → `models[].pricing` → group generic →
  group model → account generic → account model; thinking falls back to
  completion. Cost is computed per component with half-up rounding.
- **Credits and ledger**: balance, atomic usage + charge transaction, ledger
  kinds `topup`, `refund`, `adjustment`, `usage_charge`, `usage_consume`,
  `plan_usage`; admin top-ups/adjustments via CLI and API; HTTP `402
  insufficient_credits` pre-check when credits are exhausted.
- **Subscription plans and subscriptions stored in the database** (not YAML):
  - Basis `tokens` (token quota per period) or `credits` (credit allowance per
    period); periods `monthly`/`yearly`; `overage`: `block` (`402
    quota_exceeded`) or `fallback` (continue with the account billing method).
  - One active subscription per account, lazy renewal/expiry
    (`RefreshSubscription`: auto-renew advances the period; non-renewing
    expires), archived plans still usable by existing subscriptions.
  - Managed via CLI (`plans`, `subscriptions`) and admin API
    (`/v1/tokenizer/plans`, `/v1/tokenizer/subscriptions`).
- **API surface**: public methods/plans/auth endpoints; account session
  endpoints (`/me`, billing with effective tariffs, ledger, keys); admin
  endpoints for groups, accounts, credits, keys, plans and subscriptions.
  Chat pre-check and usage recording cover account-bound non-admin keys; the
  catalog exposes `billing` metadata and per-model default `pricing`.
- **CLI**: `accounts create|list|show|update|disable|enable|topup|adjust|ledger`,
  `groups create|list|update|delete`, `plans create|list|update|archive|delete`,
  `subscriptions assign|list|show|cancel`, `keys create --account <id>`.
- **Display unit**: `billing.unit.singular/plural/symbol` used by the API, CLI
  and error messages.

**Acceptance criteria (met)**

- Register/login with sessions and create account-bound keys; disabled
  account blocks login, sessions and keys.
- Credits method: `402 insufficient_credits` at zero balance, top-up, usage
  deducted in the ledger; `pay_per_token` records cost without balance change.
- Group/account overrides win over defaults and change effective method and
  prices in catalog/account billing.
- Tokens and credits plans block with `402 quota_exceeded` or fall back to the
  account method; lazy renewal and expiry work; plans/subscriptions persist in
  PostgreSQL across restarts.
- Tests cover SQLite (unit/integration) and an optional PostgreSQL integration
  test (`OT_TEST_POSTGRES_DSN`).

## M5b — Billing follow-ups (done)

- **Invoices**: `billing_invoices` table; `Engine.BuildInvoice` creates an
  invoice per account and period from recorded usage (one line per model) plus
  an informational top-up line. Managed via CLI (`invoices create|list|show`),
  admin API (`POST/GET /v1/tokenizer/invoices`, `GET .../{id}`) and account API
  (`GET /v1/tokenizer/account/invoices[/{id}]`), with `?format=csv` exports.
  Duplicate period invoices are rejected (`409 invoice_exists`).
- **Richer usage reports and exports**: `Store.UsageReport` aggregates usage by
  model or day with account and time filters (`since`/`until`), exposed at
  `GET /v1/tokenizer/account/usage`, `GET /v1/tokenizer/accounts/{id}/usage`,
  `GET /v1/tokenizer/usage` and CLI `usage report [--by model|day] [--format
  table|csv]`. Ledger exports: `?format=csv` on account/admin ledger endpoints
  and CLI `invoices list|show --format csv`.
- **Quota reservations and stricter pre-checks**: `credit_reservations` table;
  `Engine.PrecheckAndReserve` prices a request estimate (prompt tokens from
  messages/tools, output tokens from `max_tokens`/model defaults at the higher
  of completion/thinking price), requires the available balance (ledger minus
  active reservations) to cover it for non-overdraft credits accounts, and
  reserves the estimate while the request is in flight (released on completion,
  auto-expires after request timeout + 30s). `billing.limits.max_unpaid_balance`
  caps negative balances for postpaid usage with `402 credit_limit_exceeded`.
- **Credit lots with expiry**: every top-up (CLI, admin API) records a lot in
  `credit_lots`; `billing.credit_lots.expiry` sets the default lifetime and
  admin top-ups may override per operation with `expires_in`/`expires_at`.
  Expired lots are written off with a negative `expiration` ledger entry.
  Lots are visible via `accounts lots`, account/admin `credit-lots` endpoints.
- **Background renewal/expiry worker and alerts**: `Engine.RunMaintenance`
  renews/expires due subscriptions, expires credit lots and evaluates
  `billing_alerts` (`low_balance` with auto-clear after top-up,
  `subscription_usage` per period at `subscription_usage_percent`, default 80).
  Started by `serve` when `billing.worker.enabled: true` (interval
  `billing.worker.interval`, default 60s), runnable on demand via
  `billing maintenance` CLI and `POST /v1/tokenizer/billing/maintenance`;
  alerts readable via CLI `alerts list` and account/admin `/alerts` endpoints.
- **Orders / payment intents for M6**: `billing_orders` table with kinds
  `topup` and `subscription`, lifecycle `pending → paid|failed|canceled|expired`,
  provider reference and JSON metadata; managed via CLI `orders
  create|list|show|update`, admin `/v1/tokenizer/orders` endpoints and account
  `GET /v1/tokenizer/account/orders`. Creating an order does not move money yet;
  M6 plugins will drive the transitions.

**Acceptance criteria (met)**

- Pre-check rejects requests whose estimated cost exceeds the available balance
  (even with a positive balance) with `402 insufficient_credits`; parallel
  requests cannot overspend because estimates are reserved and released.
- `max_unpaid_balance` blocks postpaid requests with `402 credit_limit_exceeded`
  and allows requests within the limit.
- Credit lots expire via maintenance with an `expiration` ledger entry and the
  balance stays equal to the ledger sum.
- Invoices generate from usage and top-ups, reject duplicates, and export as
  CSV; usage reports work by model and day with time filters and CSV export.
- Maintenance renews/expires subscriptions, expires lots, creates/dedupes/clears
  alerts and is idempotent; the worker runs it in `serve`.
- Order lifecycle transitions work via CLI/API and reject invalid transitions.
- Tests cover SQLite (store/billing/API) and the optional PostgreSQL
  integration test (`OT_TEST_POSTGRES_DSN`).

## M6 — Payments (done)

- **Payment providers config**: `payments.enabled`, `payments.public_url` and
  `payments.providers[]` (`name`, `title`, `type: external`, `url`, `api_key`,
  `headers`, `webhook_secret`, `currency`, `credits_per_unit`, `enabled`).
  Secrets are never returned by the API.
- **Out-of-process plugin contract** (`docs/PLUGINS.md`): each plugin is an
  HTTP service with `GET /v1/health` and `POST /v1/checkouts`; the core sends
  the order, amount, metadata, `webhook_url` and `idempotency_key`, and receives
  `checkout_url` + `provider_ref`.
- **Checkout flow**: `POST /v1/tokenizer/account/checkout` creates a pending
  `topup` or `subscription` order and starts a checkout through the selected
  plugin (`topup`: amount + optional explicit `credits`, otherwise
  `amount_cents * credits_per_unit / 100`; `subscription`: `plan_id`/`plan_slug`
  with the plan's price/currency). Admin endpoint
  `POST /v1/tokenizer/orders/{id}/checkout` starts a checkout for an existing
  pending order. Plugin failures return `502 payment_provider_error` and mark
  the order `failed`. Customers poll `GET /v1/tokenizer/account/orders/{id}`.
- **Normalized signed webhooks**: `POST /v1/tokenizer/payments/webhook/{provider}`
  accepts `payment.paid|failed|canceled|expired` events signed with
  `X-OpenTokenizer-Signature: t=<unix>,v1=<hex HMAC-SHA256(webhook_secret,
  "<unix>." + body)>` (±5 min tolerance, `401 invalid_signature` on failure).
  Events are stored in `payment_events` with `(provider, event_id)` uniqueness
  for idempotency (`processed|duplicate|ignored|failed`); audit log at
  `GET /v1/tokenizer/payments/events`.
- **Atomic fulfillment**: `payment.paid` for a top-up order adds
  `metadata.credits_micros` via a credit lot (expiry from
  `billing.credit_lots.expiry`) in the same transaction as the order/event
  update; subscription payments activate, renew (same plan extends one period)
  or switch (cancel old + start new) the subscription. `failed/canceled/expired`
  close a pending order. Fulfillment never runs twice for a duplicate event.
- **Reference plugin binaries**:
  - `cmd/ot-payment-stripe` — Stripe Checkout Sessions (`mode=payment` with
    inline price data for top-ups, `mode=subscription` when metadata carries
    `price_id`), `Stripe-Signature` verification, normalized event forwarding.
  - `cmd/ot-payment-p24` — Przelewy24 transaction register with SHA-384
    signing, notification verification via `/api/v1/transaction/verify`, `OK`
    response to P24, normalized event forwarding.
- **API/CLI**: public `GET /v1/tokenizer/payments/providers`; admin
  `GET /v1/tokenizer/payments/health`; CLI `payments providers|checkout|
  events|health`. PayU, Tpay, PayPal and others plug in through the documented
  contract without core changes.

**Acceptance criteria (met)**

- A fake payment plugin creates a checkout for a top-up and subscription order;
  a signed `payment.paid` webhook credits the credits lot or activates/renews/
  switches the subscription; duplicate deliveries change nothing; invalid
  signatures are rejected; failed/canceled/expired events close pending orders.
- Stripe and P24 plugin handlers are tested against fake upstream APIs
  (checkout creation, signature verification, event mapping, forwarding,
  upstream failure handling).
- `payments.enabled: false` hides providers and rejects checkouts/webhooks
  with documented errors.
- Tests cover SQLite (payment service, plugins, API) and the optional
  PostgreSQL integration test (`OT_TEST_POSTGRES_DSN`).

## M7 — Web panel

- Operator dashboard: catalog, custom models (M2), system prompts (M3), MCP
  servers (M4), API keys, usage charts, payment settings (M6).

## M8 — Central hub (hybrid)

- Optional hosted service on top of the self-hosted core: public catalog of
  operators, partner billing, license-aware catalog source. The catalog API
  already carries a `source` field reserved for this.

## M9 — Integrations

- Ready-made Discord bot integration (slash commands, model picker, credits).
- Game mod integrations and an integration guide.
- Client SDKs (Python, TypeScript) generated from the API reference.
