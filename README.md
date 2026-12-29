# OpenTokenizer

[![Go 1.26+](https://img.shields.io/badge/Go-1.26%2B-00ADD8?logo=go&logoColor=white)](go.mod)
[![License: GPL-3.0](https://img.shields.io/badge/License-GPL--3.0-blue)](LICENSE)
[![Docker ready](https://img.shields.io/badge/Docker-ready-2496ED?logo=docker&logoColor=white)](docker-compose.yml)

**Self-hosted, OpenAI-compatible AI gateway for Ollama, llama.cpp and other local
LLM engines.** OpenTokenizer puts one modular API in front of your models: a
publishable model catalog, custom models, system prompts, MCP tool servers, API
keys and usage accounting — all in a single Go binary.

Operators install OpenTokenizer next to their models and publish chosen models
with rich metadata: context window, output limits, capabilities and selectable
**thinking modes**. Integrators (Discord bots, game mods, desktop apps, agents)
connect to a single endpoint instead of learning every inference engine
separately.

The project is at the MVP stage: a working API core with API keys, token usage
accounting, custom models, system prompts, MCP tool servers, and user
accounts with credits, plans and billing. Payment plugins are the next
milestone.

## Table of contents

- [Why OpenTokenizer?](#why-opentokenizer)
- [Features](#features)
- [Architecture](#architecture)
- [Requirements](#requirements)
- [Quick start (native)](#quick-start-native)
- [Quick start (Docker)](#quick-start-docker)
- [CLI](#cli)
- [API at a glance](#api-at-a-glance)
- [Configuration](#configuration)
- [MCP tool servers](#mcp-tool-servers)
- [Documentation](#documentation)
- [Roadmap](#roadmap)
- [License](#license)

## Why OpenTokenizer?

Running local AI usually means juggling several engines, model names and
parameters. OpenTokenizer gives you **one OpenAI-compatible endpoint** for all
of them, plus things plain OpenAI endpoints cannot express:

- publish a curated catalog of your local models with capabilities and
  thinking modes;
- create derived **custom models** (`based_on`) with their own name, defaults,
  prompt and tools — several virtual models can share one underlying engine model;
- inject **global and per-model system prompts** with template variables;
- let models call external tools through **Model Context Protocol (MCP)**
  servers while OpenTokenizer runs the tool-calling loop;
- protect the API with scoped **API keys** and audit **token usage** in
  PostgreSQL;
- run **user accounts** with login sessions, prepaid **credits**, pay-per-token
  metering and database-backed **subscription plans**, with operator-defined
  unit names ("Credits", "Kredyty AI", "Tokens", …) and per-group/account
  billing overrides.

It is a good fit for home labs, self-hosted AI servers, game mods, chat bots and
internal tooling that need a stable, vendor-neutral interface to local models.

## Features

- **Model catalog** described in YAML with metadata and thinking modes; engines
  are queried to verify the published models.
- **OpenAI-compatible chat API**: `POST /v1/chat/completions` (streaming SSE and
  regular JSON) and `GET /v1/models`.
- **Rich catalog API**: `GET /v1/tokenizer/catalog` returns model
  metadata that plain OpenAI endpoints cannot express.
- **Providers**: Ollama (native API), llama.cpp and other OpenAI-compatible
  servers, plus external plugins as separate processes over HTTP.
- **Custom models**: derive new models (`based_on`) from published ones with
  their own name, generation defaults, thinking modes and prompt; manage them
  in the config file, via CLI or the admin API at runtime.
- **System prompts**: a global prompt plus per-model prompts with template
  variables (`{{model_id}}`, `{{date}}`, …), inherited by derived models and
  skippable per request.
- **MCP tool servers**: attach Model Context Protocol servers (global or per
  model, stdio or HTTP) so models can use external tools; OpenTokenizer runs
  the tool-calling loop, streams tool events, and audits calls in the database.
- **API keys** with scopes (`chat`, `models:read`, `admin`).
- **Usage accounting**: every request is recorded in the database (tokens,
  latency, status, cost).
- **Accounts, credits and billing**: e-mail/password accounts with login
  sessions and self-registration toggle; account-bound API keys; billing
  methods `free`, `credits` (prepaid balance, top-ups, ledger) and
  `pay_per_token`; account groups and per-account/group price overrides;
  database-stored subscription plans (token quota or credit allowance,
  monthly/yearly, block or fallback overage); HTTP `402` responses when quota
  or credits run out; custom display unit names.
- **Single binary** for Windows, Linux and macOS, Docker image included.

## Architecture

```
                   OpenAI-compatible clients (bots, apps, mods, agents)
                                        │
                                        ▼
                       ┌─────────────────────────────────┐
                       │          OpenTokenizer          │
                       │  /v1/chat/completions           │
                       │  /v1/models, /v1/tokenizer/*    │
                       │  auth + scopes, catalog,        │
                       │  system prompts, MCP tool loop  │
                       └───────┬─────────────────┬───────┘
                               │                 │
                ┌──────────────┼──────────┐      │  MCP (stdio / HTTP)
                ▼              ▼          ▼      ▼
             Ollama     OpenAI-compatible  External   MCP tool servers
            (native)   (llama.cpp, etc.)  plugins   (web search, etc.)
                               │
                               ▼
                     PostgreSQL (accounts, keys, usage, billing, custom models)
```

All components are reached through one binary (`openetokenizer`), driven by one
YAML config file (or environment overrides). See
[docs/ROADMAP.md](docs/ROADMAP.md) for the detailed design.

## Requirements

- Go 1.26+ (native build) or Docker with Docker Compose (container build).
- PostgreSQL 14+ for the database (included automatically in
  `docker-compose.yml`; SQLite is used only by the test suite).
- A running AI engine, for example [Ollama](https://ollama.com/) on
  `http://127.0.0.1:11434`.

## Quick start (native)

Start PostgreSQL first (or point `storage.dsn` in `config.yaml` at an existing
database):

```bash
docker run -d --name ot-postgres -p 5432:5432 \
  -e POSTGRES_USER=openetokenizer -e POSTGRES_PASSWORD=openetokenizer \
  -e POSTGRES_DB=openetokenizer postgres:17-alpine
```

Then build, configure and run OpenTokenizer:

```bash
go build -o bin/openetokenizer ./cmd/openetokenizer
cp configs/openetokenizer.example.yaml config.yaml
# edit config.yaml so the models match what your engine serves
bin/openetokenizer config validate --config config.yaml
bin/openetokenizer models detect --config config.yaml
bin/openetokenizer keys create --config config.yaml --name my-app
bin/openetokenizer serve --config config.yaml
```

The key is printed once — store it safely. Then:

```bash
curl http://127.0.0.1:8080/v1/tokenizer/catalog -H "Authorization: Bearer otk_..."
```

You can also use `make build`, `make test` and `make run` (see the `Makefile`).

## Quick start (Docker)

```bash
docker compose up --build -d
docker compose exec openetokenizer /usr/local/bin/openetokenizer \
  keys create --config /etc/openetokenizer/config.yaml --name my-app
curl http://127.0.0.1:8080/v1/tokenizer/catalog -H "Authorization: Bearer otk_..."
```

`docker-compose.yml` mounts `configs/docker.yaml` read-only at
`/etc/openetokenizer/config.yaml` and runs a PostgreSQL 17 service whose data
lives on the `openetokenizer-pgdata` volume (the app waits for the database
health check). Ollama on the host is reachable as
`http://host.docker.internal:11434` (already configured in `configs/docker.yaml`).

If port 8080 is already taken on your machine, pick another host port without
editing the compose file:

```bash
OT_PORT=18080 docker compose up --build -d
```

## CLI

```
openetokenizer serve [--config config.yaml]
openetokenizer config validate [--config config.yaml]
openetokenizer models list [--config config.yaml]
openetokenizer models detect [--config config.yaml]
openetokenizer models create --based-on gpt-oss --id cactus-xt --display-name "Cactus XT"
openetokenizer models update <id> [--temperature 0.6]
openetokenizer models delete <id>
openetokenizer keys create --name discord-bot [--scopes chat,models:read] [--account <id>]
openetokenizer keys list
openetokenizer keys revoke <id>
openetokenizer usage summary [--since 24h]
openetokenizer usage report [--by model|day] [--since 24h] [--format table|csv] [--account <id>]
openetokenizer mcp list [--json]
openetokenizer accounts create --email user@example.com --password '...' [--group 1]
openetokenizer accounts list | show <id> | update <id> | disable <id> | enable <id>
openetokenizer accounts topup <id> <amount> | adjust <id> <signed-amount> | ledger <id> | lots <id>
openetokenizer groups create --name partners [--method pay_per_token --prompt-price 0.10]
openetokenizer groups list | update <id> | delete <id>
openetokenizer plans create --slug starter --name "Starter" --period monthly --basis tokens --token-quota 1000000
openetokenizer plans list | update <id> | archive <id> | delete <id>
openetokenizer subscriptions assign <account-id> <plan-slug> [--auto-renew]
openetokenizer subscriptions list | show <account-id> | cancel <id>
openetokenizer invoices create <account-id> --period 2026-12
openetokenizer invoices list [--account <id>] [--format csv] | show <id> [--format csv]
openetokenizer orders create --account <id> --kind topup --amount-cents 1000 [--currency PLN]
openetokenizer orders create --account <id> --kind subscription --plan pro
openetokenizer orders list [--account <id>] [--status pending] | show <id>
openetokenizer orders update <id> --status paid [--provider-ref ref]
openetokenizer alerts list [--account <id>]
openetokenizer billing maintenance [--json]
openetokenizer payments providers [--json]
openetokenizer payments checkout <order-id> [--provider stripe] [--success-url ...] [--cancel-url ...]
openetokenizer payments events [--order <id>] [--limit 100] [--json]
openetokenizer payments health [--json]
```

`--config` defaults to `config.yaml` and can be set with the `OT_CONFIG`
environment variable.

## API at a glance

| Method | Path | Scope | Purpose |
|---|---|---|---|
| `POST` | `/v1/chat/completions` | `chat` | OpenAI-compatible chat (stream and non-stream) |
| `GET` | `/v1/models` | `models:read` | OpenAI-style model list |
| `GET` | `/v1/tokenizer/catalog` | `models:read` | Models with full metadata |
| `GET` | `/v1/tokenizer/catalog/{id}` | `models:read` | One model with full metadata |
| `POST` | `/v1/tokenizer/models` | `admin` | Create a custom model |
| `PATCH` | `/v1/tokenizer/models/{id}` | `admin` | Update a custom model |
| `DELETE` | `/v1/tokenizer/models/{id}` | `admin` | Delete a custom model |
| `GET` | `/v1/tokenizer/billing/methods` | none | Public billing methods and unit names |
| `GET` | `/v1/tokenizer/plans` | none | Public active subscription plans |
| `GET` | `/v1/tokenizer/payments/providers` | none | Enabled payment providers for checkout switchers |
| `POST` | `/v1/tokenizer/payments/webhook/{provider}` | signature | Normalized signed payment events from plugins |
| `POST` | `/v1/tokenizer/auth/register` | none | Self-register an account (if enabled) |
| `POST` | `/v1/tokenizer/auth/login` | none | Log in and receive a session token |
| `GET/POST` | `/v1/tokenizer/account/*` | session | Account profile, billing, ledger, API keys, usage, invoices, orders, alerts, credit lots, checkout |
| `GET/POST/PATCH/DELETE` | `/v1/tokenizer/accounts...`, `/v1/tokenizer/account-groups...`, `/v1/tokenizer/plans...`, `/v1/tokenizer/subscriptions...` | `admin` | Manage accounts, groups, credits, plans and subscriptions |
| `GET/POST/PATCH` | `/v1/tokenizer/invoices...`, `/v1/tokenizer/orders...`, `/v1/tokenizer/alerts`, `/v1/tokenizer/usage`, `/v1/tokenizer/billing/maintenance`, `/v1/tokenizer/payments/events`, `/v1/tokenizer/payments/health` | `admin` | Invoices, payment orders and checkouts, payment events/plugin health, billing alerts, usage reports and maintenance |
| `GET` | `/healthz` | none | Liveness |
| `GET` | `/readyz` | none | Database and provider readiness |

See [docs/API.md](docs/API.md) for request/response examples and
[docs/INTEGRATOR.md](docs/INTEGRATOR.md) for an integrator walkthrough.

## Configuration

A single YAML file defines the server, database, providers, published models,
system prompts, MCP servers, accounts and billing defaults. Environment
variables such as `OT_CONFIG`, `OT_SERVER_LISTEN`, `OT_AUTH_MODE`,
`OT_STORAGE_DRIVER`, `OT_STORAGE_DSN` and `OT_STORAGE_PATH` override selected
settings. Full reference: [docs/CONFIG.md](docs/CONFIG.md).

Example model with a derived custom model:

```yaml
providers:
  - name: local-ollama
    type: ollama
    url: http://127.0.0.1:11434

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
    based_on: gpt-oss
    display_name: Cactus XT
    system_prompt: "You are Cactus XT, a helpful assistant."
    generation:
      temperature: 0.6
      top_p: 0.9
      max_tokens: 2048
```

## MCP tool servers

Attach [Model Context Protocol](https://modelcontextprotocol.io/) servers so
models can call external tools (for example web search). Servers can use the
`stdio` transport (spawn a local process) or `http` (Streamable HTTP endpoint).
Global servers apply to every model; a model can narrow or disable them with
`mcp: [...]` / `mcp: []`.

```yaml
mcp_servers:
  - name: web-browse
    description: Web browsing tools
    transport: stdio
    command: npx
    args: ["-y", "@modelcontextprotocol/server-brave-search"]
    env: { BRAVE_API_KEY: "..." }
    timeout: 30s
    tools: ["*"]
```

OpenTokenizer offers the server tools as `mcp__<server>__<tool>` to models that
declare the `tools` capability, executes tool calls, and returns the final
answer. Streaming clients can request tool events with
`"stream_options": {"include_tool_events": true}`. Tool calls are audited in the
`tool_calls` database table. See [docs/CONFIG.md](docs/CONFIG.md) and
[docs/API.md](docs/API.md).

## Payments

Payment providers run as out-of-process HTTP plugins configured under
`payments:` (see [docs/CONFIG.md](docs/CONFIG.md) and
[docs/PLUGINS.md](docs/PLUGINS.md)). The core creates pending orders, requests a
checkout URL from the selected plugin and applies signed webhook events:
`payment.paid` adds credit top-up lots or activates/renews/switches a
subscription; `failed`/`canceled`/`expired` close the order. Duplicate events
are ignored via `(provider, event_id)` idempotency.

Two reference plugin binaries are included:

```bash
go build -o bin/ot-payment-stripe ./cmd/ot-payment-stripe
go build -o bin/ot-payment-p24 ./cmd/ot-payment-p24
```

Other providers (PayU, Tpay, PayPal, ...) can be added by implementing the same
plugin contract without changing the core.

## Documentation

- [docs/CONFIG.md](docs/CONFIG.md) — configuration reference
- [docs/API.md](docs/API.md) — HTTP API reference
- [docs/INTEGRATOR.md](docs/INTEGRATOR.md) — building integrations (curl, Python)
- [docs/PLUGINS.md](docs/PLUGINS.md) — writing external provider and payment plugins
- [docs/ROADMAP.md](docs/ROADMAP.md) — full milestone plan

## Roadmap

The detailed plan lives in [docs/ROADMAP.md](docs/ROADMAP.md):

1. ~~Custom (derived) models~~ — done. Build a new model on top of a published
   one, with its own name, defaults, thinking modes and prompt.
2. ~~Global and per-model system prompts~~ — done. A global prompt plus
   per-model prompts with template variables, skippable per request.
3. ~~MCP tool servers~~ — done. Global or per-model MCP servers (stdio and
   HTTP), tool-calling loop, streaming tool events and call audit.
4. ~~Accounts, credits and billing core~~ — done. Accounts and sessions,
   account groups, free/credits/pay-per-token methods with overrides, exact
   per-token prices, a credit ledger, and database-stored subscription plans
   with token or credit allowances and block/fallback overage.
5. ~~Billing follow-ups and payments~~ — done. Invoices, usage reports/CSV,
   quota reservations, credit lots and alerts; out-of-process payment plugins
   with signed webhooks, idempotent fulfillment, Stripe and P24 reference
   plugins; top-ups and subscription checkouts.
6. **Next:** web admin panel, optional central hub (hybrid mode), ready-made
   integrations (Discord bot, game mods, SDKs).

## License

GPL-3.0 — see [LICENSE](LICENSE).
