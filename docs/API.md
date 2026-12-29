# OpenTokenizer API reference

Base URL: `http://<host>:8080` (default listen address `127.0.0.1:8080`).

All `/v1/...` endpoints require authentication unless `auth.mode: open` is set
in the config:

```
Authorization: Bearer <api-key>
```

Keys carry scopes: `chat` (chat completions), `models:read` (models and
catalog) and `admin` (custom model management). A missing key returns `401`
with code `missing_api_key`; an unknown or revoked key returns `401` with
`invalid_api_key`; a missing scope returns `403` with `insufficient_scope`.

## Error format

Errors use the OpenAI envelope:

```json
{
  "error": {
    "message": "The model \"nope\" does not exist in the catalog",
    "type": "invalid_request_error",
    "param": null,
    "code": "model_not_found"
  }
}
```

Common codes: `invalid_request`, `invalid_body`, `invalid_thinking_mode`,
`model_not_found`, `missing_api_key`, `invalid_api_key`, `insufficient_scope`,
`provider_unavailable`, `upstream_timeout`, `upstream_error`,
`upstream_bad_request`, `rate_limited`, `tool_iteration_limit`, `not_found`,
`invalid_model`, `model_exists`, `not_custom_model`, `model_in_use`.

## `POST /v1/chat/completions`

OpenAI-compatible chat completions. Scope: `chat`.

### Request body

| Field | Type | Meaning |
|---|---|---|
| `model` | string, required | model `id` from the catalog |
| `messages` | array, required | chat messages, see below |
| `stream` | bool | return Server-Sent Events instead of one JSON body |
| `stream_options.include_usage` | bool | in streaming mode, append a final chunk with `usage` |
| `stream_options.include_tool_events` | bool | in streaming mode, emit `tokenizer.tool_event` chunks for MCP tool execution (extension) |
| `tools` | array | OpenAI-style tool definitions provided by the client (passed through to the engine) |
| `temperature` | number | forwarded to the engine; falls back to the model's `generation.temperature` |
| `top_p` | number | forwarded to the engine; falls back to the model's `generation.top_p` |
| `max_tokens` | int | maximum generated tokens; falls back to the model's `generation.max_tokens` |
| `max_completion_tokens` | int | alias of `max_tokens` (takes precedence) |
| `thinking` | string | thinking mode name from the catalog (extension) |
| `reasoning_effort` | string | accepted as an alias of `thinking`; must match a configured mode name |
| `skip_default_system_prompt` | bool | skip the injected global/model system prompt for this request (extension) |

`messages[].role` may be `system`, `user`, `assistant` or `tool`. Assistant
messages may carry `tool_calls` (`[{id, type: "function", function: {name, arguments}}]`);
`tool` messages must include `tool_call_id` and contain the tool result in
`content`. `tool` messages are used when the client executes its own tools and
sends the results back on the next request.

**Tools:** `tools` from the request are forwarded to the engine together with
the tools of the model's attached MCP servers (see below). Tools are offered
only when the model declares the `tools` capability; without it both client
tools and MCP tools are ignored. MCP tools are exposed to the model as
`mcp__<server>__<tool>` (sanitized, max 64 characters).

**Thinking mode resolution:** `thinking` → `reasoning_effort` → the model's
`thinking.default`. An unknown mode returns `400 invalid_thinking_mode` with
the list of available modes.

**System prompt injection:** unless `skip_default_system_prompt` is `true`,
OpenTokenizer prepends the model's effective system prompt (global prompt plus
the model's own prompt, see [CONFIG.md](CONFIG.md)) as a single leading
`system` message. Client messages, including their own `system` messages, stay
after it in their original order. `skip_default_system_prompt: true` sends the
messages to the engine unchanged.

Message `content` must be a string. Unknown request fields are ignored.

### Non-streaming response

```json
{
  "id": "chatcmpl-5f1c0e2a9b7d4c3e8a1b2c3d",
  "object": "chat.completion",
  "created": 1770000000,
  "model": "qwen3-30b",
  "choices": [
    {
      "index": 0,
      "message": {
        "role": "assistant",
        "content": "Cześć!",
        "reasoning_content": "Użytkownik się wita, odpowiem..."
      },
      "finish_reason": "stop"
    }
  ],
  "usage": {
    "prompt_tokens": 11,
    "completion_tokens": 7,
    "total_tokens": 18,
    "completion_tokens_details": { "reasoning_tokens": 3 }
  }
}
```

- `reasoning_content` (present when the model produced thinking) carries the
  model's reasoning; `content` stays the clean answer. Engines report this
  differently (Ollama `message.thinking`, OpenAI-compatible
  `reasoning_content`/`reasoning`) — OpenTokenizer normalizes it.
- `usage` is filled from engine counters. `completion_tokens_details` appears
  only when the engine reports reasoning tokens separately.
- `finish_reason` is `stop`, `length` or `tool_calls` (when the model asked for
  client-provided tools that the client must execute).
- When the model called client-provided tools, `message.tool_calls` carries them
  (`[{id, type, function: {name, arguments}}]`) and OpenTokenizer does not
  execute them; the client runs them and sends the results back as `tool`
  messages in the next request.
- MCP tool calls are executed by OpenTokenizer itself and are **not** returned
  in `message.tool_calls`. The executed calls are listed in the extension field
  `tool_results`:

```json
"tool_results": [
  {
    "server": "web-browse",
    "tool": "search",
    "arguments": {"q": "koty"},
    "status": "ok",
    "duration_ms": 210,
    "result": "..."
  }
]
```

  `status` is `ok`, `error` or `timeout`; failed calls carry `error` instead of
  `result`. Usage (`usage`) is summed across all engine calls in the loop.
  A turn that requests both client tools and MCP tools is passed to the client
  unchanged (nothing is executed server-side).

### Streaming response (`"stream": true`)

`Content-Type: text/event-stream`, one `data: <json>` line per chunk:

```
data: {"id":"chatcmpl-...","object":"chat.completion.chunk","created":1770000000,"model":"qwen3-30b","choices":[{"index":0,"delta":{"role":"assistant"},"finish_reason":null}]}

data: {"id":"chatcmpl-...","object":"chat.completion.chunk","created":1770000000,"model":"qwen3-30b","choices":[{"index":0,"delta":{"reasoning_content":"Użytkownik"},"finish_reason":null}]}

data: {"id":"chatcmpl-...","object":"chat.completion.chunk","created":1770000000,"model":"qwen3-30b","choices":[{"index":0,"delta":{"content":"Cześć!"},"finish_reason":null}]}

data: {"id":"chatcmpl-...","object":"chat.completion.chunk","created":1770000000,"model":"qwen3-30b","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}

data: {"id":"chatcmpl-...","object":"chat.completion.chunk","created":1770000000,"model":"qwen3-30b","choices":[],"usage":{"prompt_tokens":11,"completion_tokens":7,"total_tokens":18}}

data: [DONE]
```

- Deltas carry either `content`, `reasoning_content`, or both.
- For client-provided tool calls the stream ends with a chunk carrying
  `delta.tool_calls` (`[{index, id, type: "function", function: {name, arguments}}]`)
  and `finish_reason: "tool_calls"`. MCP tool calls are internal and are not
  emitted as `delta.tool_calls`.
- With `"stream_options": {"include_tool_events": true}`, MCP tool execution is
  reported with extension chunks (same SSE stream):

```
data: {"object":"tokenizer.tool_event","type":"tool_call_start","server":"web-browse","tool":"search","arguments":{"q":"koty"}}
data: {"object":"tokenizer.tool_event","type":"tool_result","server":"web-browse","tool":"search","arguments":{"q":"koty"},"result":"...","duration_ms":210}
```

  Types are `tool_call_start`, `tool_result` and `tool_error` (the latter carries
  `error`). Without the option these chunks are omitted.
- The `usage` chunk is sent only when `stream_options.include_usage` is `true`.
- If an error happens **before** the first chunk, a normal JSON error with the
  proper HTTP status is returned.
- If an error happens **after** streaming started, an in-band error is sent:
  `data: {"error": {...}}` followed by `data: [DONE]`.
- If the client disconnects, the upstream request is cancelled and the event
  is recorded with status `cancelled`.

### Examples

```bash
curl http://127.0.0.1:8080/v1/chat/completions \
  -H "Authorization: Bearer $OT_KEY" \
  -H "Content-Type: application/json" \
  -d '{
    "model": "qwen3-30b",
    "messages": [{"role": "user", "content": "Cześć!"}],
    "thinking": "high"
  }'
```

Streaming:

```bash
curl -N http://127.0.0.1:8080/v1/chat/completions \
  -H "Authorization: Bearer $OT_KEY" \
  -H "Content-Type: application/json" \
  -d '{
    "model": "qwen3-30b",
    "messages": [{"role": "user", "content": "Cześć!"}],
    "stream": true,
    "stream_options": {"include_usage": true}
  }'
```

## `GET /v1/models`

OpenAI-style list of published models. Scope: `models:read`.

```json
{
  "object": "list",
  "data": [
    { "id": "qwen3-30b", "object": "model", "created": 1770000000, "owned_by": "local-ollama" }
  ]
}
```

## `GET /v1/tokenizer/catalog`

Models with full metadata. Scope: `models:read`.

```json
{
  "object": "list",
  "source": "local",
  "data": [
    {
      "id": "qwen3-30b",
      "object": "tokenizer.model",
      "display_name": "Qwen3 30B",
      "provider": "local-ollama",
      "context_window": 32768,
      "max_output_tokens": 8192,
      "capabilities": ["chat"],
      "thinking": { "default": "medium", "modes": ["off", "high", "low", "medium"] },
      "has_system_prompt": true,
      "status": "available"
    }
  ]
}
```

- `status` is `available` or `unavailable`, based on a cached (10 s) health
  check of the model's provider.
- `source` is `local` for models loaded from the config file; it leaves room
  for a future central hub.
- `max_output_tokens` is omitted when not configured.
- `based_on` (only on derived models) shows the base model id; the rest of the
  entry already carries the resolved metadata (`context_window`,
  `capabilities`, `thinking`).
- `has_system_prompt` is `true` when a chat request to the model gets an
  injected system prompt (global, model-level, or both; see
  [CONFIG.md](CONFIG.md)). The prompt text itself is never exposed.
- `mcp_servers` (omitted when the model has no attached servers) lists the MCP
  servers attached to the model (see [CONFIG.md](CONFIG.md) for selection
  rules): `name`, `description`, `status` (`available`/`unavailable`) and
  `tools` (`[{name, description}]`). A model with `mcp: []` has no
  `mcp_servers` field. Server `env` and `headers` are never exposed.

## `GET /v1/tokenizer/catalog/{id}`

A single model object (same shape as catalog entries). Scope: `models:read`.
Returns `404 model_not_found` when the id is not in the catalog.

## Custom models (admin)

Runtime management of derived models. All endpoints require scope `admin`.
Changes take effect immediately in the catalog and in chat, and are persisted
in SQLite across restarts. Model definitions follow the same fields and
validation rules as the `models[]` section of the config file
(see [CONFIG.md](CONFIG.md)).

### `POST /v1/tokenizer/models`

Creates a derived model. Body: `{id, display_name, based_on, ...overrides}`
(`provider`, `upstream_model`, `context_window`, `max_output_tokens`,
`capabilities`, `thinking`, `generation`, `system_prompt`,
`inherit_system_prompt`, `mcp` are optional).

```bash
curl http://127.0.0.1:8080/v1/tokenizer/models \
  -H "Authorization: Bearer $OT_ADMIN_KEY" \
  -H "Content-Type: application/json" \
  -d '{
    "id": "cactus-xt",
    "display_name": "Cactus XT",
    "based_on": "gpt-oss",
    "generation": {"temperature": 0.6, "top_p": 0.9, "max_tokens": 2048}
  }'
```

Returns `201` with the catalog entry of the new model (including `based_on`
and resolved metadata).

- `400 invalid_body` — malformed JSON.
- `400 invalid_model` — validation failed (unknown `based_on`, cycle, bad
  `generation` values, `thinking.default` not defined, …).
- `409 model_exists` — the id collides with a config or custom model.
- `403 insufficient_scope` — the key has no `admin` scope.

### `PATCH /v1/tokenizer/models/{id}`

Replaces the overrides of an existing custom model. Body: `based_on` is
required; any other field may be given. Fields omitted from the body are no
longer overridden (they fall back to the base model).

- `200` with the updated catalog entry.
- `400 not_custom_model` — the model is defined in the config file.
- `404 model_not_found` — no such custom model.
- `400 invalid_request` — body `id` differs from the path.

### `DELETE /v1/tokenizer/models/{id}`

Deletes a custom model. Returns `204`.

- `400 not_custom_model` — the model is defined in the config file.
- `404 model_not_found` — no such custom model.
- `409 model_in_use` — another custom model is `based_on` this one.

## `GET /healthz`

Liveness probe. No authentication. Always `200 {"status": "ok"}` when the
process is running.

## `GET /readyz`

Readiness probe. No authentication. Checks the database, every provider and
the configured MCP servers:

```json
{
  "status": "ok",
  "checks": {
    "database": "ok",
    "providers": { "local-ollama": "ok" },
    "mcp_servers": { "web-browse": "available" }
  }
}
```

`mcp_servers` is present only when MCP servers are configured. Returns `503`
with `"status": "degraded"` when the database, any provider or any MCP server
is unavailable.
