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
  path: openetokenizer.db      # SQLite database file (default openetokenizer.db)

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
| `OT_STORAGE_PATH` | `storage.path` |

## `auth.mode`

- `keys` — every API request needs `Authorization: Bearer <key>`. Keys are
  created with `openetokenizer keys create`, stored only as SHA-256 hashes and
  carry scopes:
  - `chat` — use `POST /v1/chat/completions`
  - `models:read` — read `/v1/models` and `/v1/tokenizer/catalog`
  - `admin` — create, update and delete custom models at runtime
    (`POST/PATCH/DELETE /v1/tokenizer/models`)
- `open` — no authentication; for local development only. Usage is still
  recorded (without a key).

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
  `thinking`, `generation`, `system_prompt`, `inherit_system_prompt`, `mcp`.
  `id` and `display_name` are its own.
- Any inherited field may be overridden. `generation` is merged field by field
  (overriding only `temperature` keeps the base `top_p` and `max_tokens`);
  `thinking` and `capabilities` are replaced as a whole.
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
file. They are stored in the SQLite table `custom_models` (id, base, spec JSON,
timestamps) and merged with config models in the catalog; an id collision with
a config model is rejected.

- CLI (works directly on the database from `storage.path`):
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
