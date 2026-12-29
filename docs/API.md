# OpenTokenizer API reference

Base URL: `http://<host>:8080` (default listen address `127.0.0.1:8080`).

All `/v1/...` endpoints require authentication unless `auth.mode: open` is set
in the config:

```
Authorization: Bearer <token>
```

Two kinds of bearer tokens exist:

- **API keys** (`otk_...`) — created with the CLI, the admin API or an account
  session; used for chat, models, catalog and all admin endpoints. They carry
  scopes: `chat` (chat completions), `models:read` (models and catalog) and
  `admin` (custom models and account/billing administration). A key bound to a
  disabled account is rejected with `403 account_disabled`.
- **Account session tokens** (`ots_...`) — returned by
  `POST /v1/tokenizer/auth/register` and `POST /v1/tokenizer/auth/login`; used
  for `POST /v1/tokenizer/auth/logout` and `/v1/tokenizer/account/*`.

Public endpoints (no authentication): `GET /v1/tokenizer/billing/methods`,
`GET /v1/tokenizer/plans`, `POST /v1/tokenizer/auth/register`,
`POST /v1/tokenizer/auth/login`, `GET /healthz` and `GET /readyz`.

A missing key returns `401` with code `missing_api_key`; an unknown or revoked
key returns `401` with `invalid_api_key`; a missing scope returns `403` with
`insufficient_scope`; a missing, unknown, expired or revoked session token
returns `401` with `invalid_session`; a disabled account returns `403` with
`account_disabled`.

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

Account and billing codes:

| HTTP | Type | Code | Meaning |
|---|---|---|---|
| 400 | `invalid_request_error` | `invalid_email` | e-mail address is not valid |
| 400 | `invalid_request_error` | `weak_password` | password shorter than 8 characters (or longer than 72 bytes) |
| 400 | `invalid_request_error` | `billing_method_not_allowed` | method unknown, disabled, not self-service, or invalid override |
| 400 | `invalid_request_error` | `invalid_amount` | malformed, negative or zero amount/allowance |
| 400 | `invalid_request_error` | `invalid_plan` | invalid plan definition |
| 400 | `invalid_request_error` | `plan_archived` | cannot subscribe to or switch to an archived plan |
| 401 | `invalid_request_error` | `invalid_credentials` | wrong e-mail or password |
| 401 | `invalid_request_error` | `invalid_session` | missing/expired/revoked session token |
| 402 | `billing_error` | `insufficient_credits` | credits method and the available balance does not cover the request estimate |
| 402 | `billing_error` | `quota_exceeded` | active subscription allowance exhausted with `overage: block` |
| 402 | `billing_error` | `credit_limit_exceeded` | request would exceed `billing.limits.max_unpaid_balance` |
| 400 | `invalid_request_error` | `payments_disabled`, `invalid_payment_event` | payments are disabled on the server / webhook body is not a valid normalized event |
| 401 | `invalid_request_error` | `invalid_signature` | payment webhook signature verification failed |
| 403 | `permission_error` | `registration_disabled` | self-registration is disabled |
| 403 | `permission_error` | `account_disabled` | account (or its API key/session) is disabled |
| 404 | `invalid_request_error` | `account_not_found`, `group_not_found`, `plan_not_found`, `subscription_not_found`, `key_not_found`, `invoice_not_found`, `order_not_found`, `payment_provider_not_found` | resource does not exist |
| 409 | `invalid_request_error` | `email_exists`, `group_name_exists`, `plan_slug_exists` | unique value already used |
| 409 | `invalid_request_error` | `plan_in_use`, `subscription_exists`, `subscription_not_active` | plan has subscriptions / account already has an active subscription / subscription is not active |
| 409 | `invalid_request_error` | `invoice_exists`, `invalid_order_status` | invoice for this account and period already exists / order is not pending |
| 502 | `server_error` | `payment_provider_error` | payment plugin could not create a checkout |
| 500 | `server_error` | `payment_processing_failed` | core could not apply a normalized payment event |

## Billing on chat requests

`POST /v1/chat/completions` is billed for **account-bound API keys without
the `admin` scope** (unbound keys and `auth.mode: open` are never charged).
Before calling the engine, OpenTokenizer checks the account's active
subscription and prepaid balance using a **cost estimate** of the request
(estimated prompt tokens plus the requested or default maximum output tokens,
priced with the effective tariff). The estimated amount is reserved while the
request is in flight so concurrent requests cannot overspend the balance; the
reservation is released when the request finishes and expires automatically
after the request timeout plus 30 seconds.

If the request is not allowed, it returns `402` with type `billing_error`:

```json
{
  "error": {
    "message": "insufficient Credits: top up your account balance",
    "type": "billing_error",
    "param": null,
    "code": "insufficient_credits"
  }
}
```

- `quota_exceeded` — the active subscription's period allowance is used up and
  the plan's `overage` is `block`.
- `insufficient_credits` — the account uses the `credits` method,
  `allow_negative_balance` is `false`, the model has a non-zero tariff and the
  available balance (ledger balance minus active reservations) is less than the
  request estimate (or at or below zero when the estimate is not positive).
  Passing a smaller `max_tokens` lowers the estimate.
- `credit_limit_exceeded` — `billing.limits.max_unpaid_balance` is set and the
  available balance minus the estimate would drop below the allowed negative
  balance (`pay_per_token`, or `credits` with `allow_negative_balance: true`).

When a request completes, its cost and billing effect are stored atomically in
the ledger (see [Billing, accounts and plans](#billing-accounts-and-plans)).
Evaluation rules and price precedence are described in
[CONFIG.md](CONFIG.md#billing).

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
  "billing": {
    "unit": { "singular": "Credit", "plural": "Credits", "symbol": "cr" },
    "default_method": "free",
    "methods": [
      { "name": "free", "title": "Free", "description": "No charges", "self_service": true, "enabled": true }
    ]
  },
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
      "status": "available",
      "pricing": { "prompt": "0.15", "completion": "0.6", "thinking": "0.6" }
    }
  ]
}
```

- `status` is `available` or `unavailable`, based on a cached (10 s) health
  check of the model's provider.
- `source` is `local` for models loaded from the config file; it leaves room
  for a future central hub.
- `billing` carries the configured display unit, default method and all
  configured methods (enabled flag included) so frontends can render billing
  information.
- `pricing` (omitted when the model's global tariff is zero) shows the default
  prices per 1M tokens in billing units; the per-account view with overrides is
  available at `GET /v1/tokenizer/account/billing`.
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
in the database across restarts. Model definitions follow the same fields and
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

## Billing, accounts and plans

Billing has three layers: **accounts** (users with prepaid credits),
**account groups** (shared overrides, e.g. partners) and **subscription plans
and subscriptions** stored in the database. Global configuration (methods,
display unit, default prices, registration choices) lives in YAML — see
[CONFIG.md](CONFIG.md#billing).

Monetary values are returned in two forms: decimal strings in the configured
display unit (`balance`, `amount`, `cost`, `credit_allowance`, ...) and exact
integer `_micros` values (1 unit = 1,000,000 micros). Ledger entries contain
`amount` (balance change), `cost` (usage cost) and `balance` (balance after
the entry).

### Public endpoints

#### `GET /v1/tokenizer/billing/methods`

No authentication. Lists the billing methods available for self-service
registration (enabled + `self_service: true`) plus the unit and default
method, so frontends can build payment switchers in any place:

```json
{
  "object": "list",
  "default_method": "free",
  "allow_method_choice": true,
  "unit": { "singular": "Credit", "plural": "Credits", "symbol": "cr" },
  "methods": [
    { "name": "free", "title": "Free", "description": "No charges", "self_service": true, "enabled": true },
    { "name": "credits", "title": "Credits", "description": "Prepaid credits", "self_service": true, "enabled": true }
  ]
}
```

#### `GET /v1/tokenizer/plans`

No authentication. Lists `active` subscription plans
(`{"object": "list", "data": [...]}`). Add `?include_archived=true` to include
archived plans; this requires an API key with the `admin` scope (`403
insufficient_scope` otherwise).

A plan object:

```json
{
  "id": 1,
  "slug": "starter",
  "name": "Starter",
  "description": "For small projects",
  "status": "active",
  "period": "monthly",
  "basis": "tokens",
  "overage": "block",
  "token_quota": 1000000,
  "price_cents": 1900,
  "currency": "PLN",
  "created_at": "2026-01-01T10:00:00Z",
  "updated_at": "2026-01-01T10:00:00Z"
}
```

- `period`: `monthly` | `yearly`.
- `basis`: `tokens` (uses `token_quota`, raw tokens per period) or `credits`
  (uses `credit_allowance` / `credit_allowance_micros` in billing units).
- `overage`: `block` (`402 quota_exceeded` after the allowance) or `fallback`
  (continue with the account billing method).
- `price_cents` and `currency` are the default amount and currency of
  subscription checkout orders.

#### Payments (public)

##### `GET /v1/tokenizer/payments/providers`

No authentication. Lists enabled payment providers so frontends can render a
payment switcher. Secrets (`api_key`, `headers`, `webhook_secret`, plugin URL)
are never returned:

```json
{
  "object": "list",
  "payments_enabled": true,
  "providers": [
    { "name": "stripe", "title": "Card payments", "currency": "PLN", "credits_per_unit": "1" }
  ]
}
```

When `payments.enabled` is false, `providers` is empty.

##### `POST /v1/tokenizer/payments/webhook/{provider}`

No API key. Webhook endpoint for normalized events delivered by a payment
plugin. Authentication is the signature header
`X-OpenTokenizer-Signature: t=<unix>,v1=<hex>` where `v1` is
`HMAC-SHA256(webhook_secret, "<unix>." + rawBody)`; timestamps within ±5
minutes are accepted. The event body is documented in
[PLUGINS.md](PLUGINS.md#normalized-payment-events).

- `200 {"status": "processed", "applied": true, "order_id": 12}` — event
  applied (order paid / top-up credited / subscription activated or renewed, or
  order closed as failed/canceled/expired).
- `200 {"status": "duplicate", "applied": false}` — event id already processed
  for this provider; nothing changed.
- `200 {"status": "ignored", "applied": false, "message": "..."}` — unknown or
  non-pending order, unsupported event type, etc.; recorded for auditing.
- `401 invalid_signature`, `404 payment_provider_not_found`,
  `400 invalid_payment_event`, `500 payment_processing_failed` (plugin should
  return non-2xx to the provider so it retries).

A `payment.paid` event for a `topup` order adds `metadata.credits_micros` to
the account as a new credit lot (expiry from `billing.credit_lots.expiry`). For
a `subscription` order it activates a new subscription, extends the current
period by one period when the active subscription uses the same plan, or
cancels the active subscription and starts the new plan.

#### `POST /v1/tokenizer/auth/register`

No authentication (requires `accounts.registration_enabled: true`).

Body:

```json
{
  "email": "user@example.com",
  "password": "at-least-8-characters",
  "display_name": "Anna",
  "billing_method": "credits"
}
```

`display_name` and `billing_method` are optional. `billing_method` may only be
a method that is enabled and `self_service: true` with
`billing.registration.allow_method_choice: true`; omit it to use the server
default method. Returns `201`:

```json
{
  "account": {
    "id": 1,
    "email": "user@example.com",
    "display_name": "Anna",
    "status": "active",
    "created_at": "2026-01-01T10:00:00Z",
    "updated_at": "2026-01-01T10:00:00Z",
    "balance": "0",
    "balance_micros": 0
  },
  "token": "ots_...",
  "expires_at": "2026-01-31T10:00:00Z"
}
```

Errors: `403 registration_disabled`, `400 invalid_email`, `400 weak_password`
(min 8 characters, max 72 bytes), `400 billing_method_not_allowed`,
`409 email_exists`.

#### `POST /v1/tokenizer/auth/login`

No authentication. Body `{"email": "...", "password": "..."}`. Returns `200`
with the same `{account, token, expires_at}` shape as registration. Errors:
`401 invalid_credentials`, `403 account_disabled`.

### Account endpoints (session token `ots_`)

Send `Authorization: Bearer ots_...`. Sessions expire after
`accounts.session_ttl`.

#### `POST /v1/tokenizer/auth/logout`

Revokes the current session. Returns `204`.

#### `GET /v1/tokenizer/account/me`

```json
{
  "account": { "id": 1, "email": "user@example.com", "display_name": "Anna", "status": "active", "balance": "5", "balance_micros": 5000000, "...": "..." },
  "group": { "id": 2, "name": "partners", "...": "..." },
  "billing": {
    "method": "credits",
    "allow_negative_balance": false,
    "unit": { "singular": "Credit", "plural": "Credits" },
    "balance": "5",
    "balance_micros": 5000000,
    "subscription": null
  },
  "key_count": 1
}
```

`group` is omitted when the account has no group; `subscription` is `null` or
the active subscription status object described below.

#### `GET /v1/tokenizer/account/billing`

Effective billing settings and the resolved per-model tariffs for this
account (including group and account price overrides):

```json
{
  "method": "credits",
  "allow_negative_balance": false,
  "unit": { "singular": "Credit", "plural": "Credits" },
  "subscription": null,
  "tariffs": [
    { "model_id": "qwen3-30b", "prompt": "0.1", "completion": "0.4", "thinking": "0.4" }
  ]
}
```

#### `GET /v1/tokenizer/account/ledger`

Query: `limit` (default 50) and `before` (entry id cursor, exclusive).
Returns `{"object": "list", "unit": {...}, "data": [...]}` with entries newest
first:

```json
{
  "id": 12,
  "account_id": 1,
  "ts": "2026-01-01T10:05:00Z",
  "kind": "usage_consume",
  "amount": "-0.000025",
  "amount_micros": -25,
  "cost": "0.000025",
  "cost_micros": 25,
  "balance": "4.999975",
  "balance_micros": 4999975,
  "usage_event_id": 34,
  "model_id": "qwen3-30b",
  "prompt_tokens": 11,
  "completion_tokens": 7,
  "note": "",
  "created_by": "usage"
}
```

`kind` is one of `topup`, `refund`, `adjustment`, `usage_charge` (pay-per-token
metering, no balance change), `usage_consume` (credits deduction),
`plan_usage` (covered by a subscription, `note` is the plan slug) or
`expiration` (unspent credit lot written off at expiry, negative amount).

Append `?format=csv` to export the same entries as a `text/csv` attachment
(`billing-history.csv`) instead of JSON.

#### `GET /v1/tokenizer/account/usage`

Richer usage report for the logged-in account. Query parameters:

- `since` — duration (`24h`), `YYYY-MM-DD` or RFC3339 timestamp;
- `until` — `YYYY-MM-DD` or RFC3339 timestamp (exclusive);
- `by` — `model` (default) or `day`;
- `format` — `json` (default) or `csv`.

```json
{
  "object": "list",
  "unit": { "singular": "Credit", "plural": "Credits" },
  "by": "model",
  "data": [
    {
      "account_id": 1,
      "model_id": "qwen3-30b",
      "provider": "local-ollama",
      "requests": 12,
      "errors": 0,
      "prompt_tokens": 900,
      "completion_tokens": 300,
      "thinking_tokens": 0,
      "tool_calls": 0,
      "cost": "0.00105",
      "cost_micros": 1050
    }
  ],
  "totals": {
    "requests": 12, "errors": 0,
    "prompt_tokens": 900, "completion_tokens": 300, "thinking_tokens": 0, "tool_calls": 0,
    "cost": "0.00105", "cost_micros": 1050
  }
}
```

With `by=day` rows also carry `day` (`YYYY-MM-DD`) and are ordered by day.
With `format=csv` the delimiter-separated rows contain the same fields.

#### `GET /v1/tokenizer/account/invoices` and `GET /v1/tokenizer/account/invoices/{id}`

Invoices of the logged-in account (newest last). `{id}` returns one invoice;
another account's invoice returns `404 invoice_not_found`. Both accept
`?format=csv`: the list exports `invoices.csv`, a single invoice exports
`<number>.csv` with its lines (`description, model_id, quantity, unit, amount,
amount_micros`). An invoice object:

```json
{
  "id": 1,
  "account_id": 1,
  "number": "INV-1-20261201-20270101",
  "period_start": "2026-12-01T00:00:00Z",
  "period_end": "2027-01-01T00:00:00Z",
  "total": "0.000025",
  "total_micros": 25,
  "lines": [
    { "description": "Usage: qwen3-30b", "model_id": "qwen3-30b", "quantity": 18, "unit": "tokens", "amount": "0.000025", "amount_micros": 25 },
    { "description": "Credit top-ups", "unit": "credits", "amount": "5", "amount_micros": 5000000 }
  ],
  "status": "issued",
  "created_at": "2026-12-29T10:00:00Z"
}
```

`total_micros` sums the usage lines; top-up lines are informational.

#### `GET /v1/tokenizer/account/orders`

Payment orders of the account, newest last. Optional `status` filter
(`pending`, `paid`, `failed`, `canceled`, `expired`). See
[Orders](#orders-admin) for the object shape.

#### `GET /v1/tokenizer/account/alerts`

Active billing alerts of the account (`low_balance`,
`subscription_usage`):

```json
{
  "object": "list",
  "data": [
    {
      "id": 1,
      "account_id": 1,
      "kind": "low_balance",
      "message": "balance 0.5 Credits is at or below the low-balance threshold of 5 Credits",
      "ts": "2026-12-29T10:00:00Z"
    }
  ]
}
```

#### `GET /v1/tokenizer/account/credit-lots`

Credit purchase lots of the account:

```json
{
  "object": "list",
  "unit": { "singular": "Credit", "plural": "Credits" },
  "data": [
    {
      "id": 1,
      "account_id": 1,
      "amount": "5",
      "amount_micros": 5000000,
      "remaining": "5",
      "remaining_micros": 5000000,
      "expires_at": "2027-01-28T10:00:00Z",
      "expired": false,
      "note": "promo",
      "created_at": "2026-12-29T10:00:00Z"
    }
  ]
}
```

`expires_at` is omitted for lots without expiry; `expired` is `true` once the
expiry passed (remaining credits are written off by maintenance).

#### `POST /v1/tokenizer/account/checkout`

Creates a pending order and starts a payment checkout through an enabled
payment plugin. Body:

```json
{
  "provider": "stripe",
  "kind": "topup",
  "amount_cents": 1000,
  "currency": "PLN",
  "credits": "10",
  "success_url": "https://shop.example.com/ok",
  "cancel_url": "https://shop.example.com/cancel",
  "metadata": { "cart_id": "abc" }
}
```

- `kind: "topup"`: `amount_cents` required; `credits` is the amount in billing
  units (decimal string). When `credits` is omitted the provider's
  `credits_per_unit` rate computes it (`amount_cents * rate / 100`). `currency`
  defaults to `providers[].currency`.
- `kind: "subscription"`: send `plan_id` or `plan_slug`; `amount_cents` and
  `currency` default to the plan's `price_cents` and `currency`.
- `success_url` / `cancel_url` are passed to the plugin; `metadata` is optional
  and forwarded to the plugin alongside the reserved keys.

Returns `201`:

```json
{
  "order": { "id": 12, "kind": "topup", "status": "pending", "amount_cents": 1000, "currency": "PLN", "...": "..." },
  "checkout_url": "https://checkout.provider.example/session/abc"
}
```

Redirect the customer to `checkout_url`; poll the order status at
`GET /v1/tokenizer/account/orders/{id}`. Errors: `400 payments_disabled`,
`400 invalid_request`, `404 payment_provider_not_found`,
`404 plan_not_found`, `502 payment_provider_error` (the order is marked
`failed` when the plugin cannot start a checkout).

#### `GET /v1/tokenizer/account/orders/{id}`

One order of the logged-in account (another account's order returns
`404 order_not_found`). Same object shape as the admin order endpoints.

#### `GET /v1/tokenizer/account/keys`

Lists the account's API keys (without the secret): `id`, `name`, `prefix`,
`scopes`, `account_id`, `created_at`, `revoked_at` (when revoked).

#### `POST /v1/tokenizer/account/keys`

Body `{"name": "my-app"}`. Creates an API key bound to the account with fixed
scopes `["chat", "models:read"]`. Returns `201`; the `key` field (`otk_...`) is
shown only once:

```json
{
  "id": 5,
  "name": "my-app",
  "prefix": "otk_ab12cd",
  "scopes": ["chat", "models:read"],
  "account_id": 1,
  "created_at": "2026-01-01T10:00:00Z",
  "key": "otk_..."
}
```

#### `DELETE /v1/tokenizer/account/keys/{id}`

Revokes one of the account's keys. Returns `204`; `400 invalid_request` for a
bad id; `404 key_not_found` when the key does not exist, belongs to another
account or is already revoked.

### Admin endpoints (API key with scope `admin`)

All routes below live under `/v1/tokenizer` and require `Authorization: Bearer
otk_...` with the `admin` scope.

#### Account groups

- `GET /v1/tokenizer/account-groups` — list groups with `account_count`.
- `POST /v1/tokenizer/account-groups` — body
  `{"name": "partners", "description": "...", "billing": {...}}`; returns `201`.
- `GET /v1/tokenizer/account-groups/{id}` — one group.
- `PATCH /v1/tokenizer/account-groups/{id}` — partial update (`name`,
  `description`, `billing`). Sending `billing: {}` clears the override.
- `DELETE /v1/tokenizer/account-groups/{id}` — `204`; members are detached.

A group object:

```json
{
  "id": 1,
  "name": "partners",
  "description": "Partner accounts",
  "billing": {
    "billing_method": "pay_per_token",
    "allow_negative_balance": false,
    "pricing": { "prompt": "0.1", "completion": "0.4", "models": {} }
  },
  "account_count": 3,
  "created_at": "2026-01-01T10:00:00Z",
  "updated_at": "2026-01-01T10:00:00Z"
}
```

`billing` is omitted when the group has no overrides. Unknown/disabled
`billing_method` returns `400 billing_method_not_allowed`; duplicate names
return `409 group_name_exists`.

#### Accounts

- `GET /v1/tokenizer/accounts` — list of account objects (with balances).
- `POST /v1/tokenizer/accounts` — body
  `{"email", "password", "display_name", "group_id", "billing"}` (`password`
  optional — without it the account cannot log in until a password is set).
  Returns `201` with the account detail below.
- `GET /v1/tokenizer/accounts/{id}` — account detail:

  ```json
  {
    "account": { "id": 1, "email": "user@example.com", "balance": "5", "...": "..." },
    "group": { "id": 1, "name": "partners", "...": "..." },
    "billing_overrides": { "billing_method": "credits" },
    "effective_billing": {
      "method": "credits",
      "allow_negative_balance": false,
      "unit": { "singular": "Credit", "plural": "Credits" },
      "subscription": null
    }
  }
  ```

  `group` is omitted when unset; `billing_overrides` is omitted when empty.
- `PATCH /v1/tokenizer/accounts/{id}` — partial update of `display_name`,
  `status` (`active` | `disabled`), `password`, `group_id` (`0` detaches from
  the group) and `billing` (`{}` clears overrides). Disabling an account also
  revokes its sessions. Returns the updated account detail.
- `POST /v1/tokenizer/accounts/{id}/credits` — manual balance change:

  ```json
  { "kind": "topup", "amount": "10", "note": "manual top-up" }
  ```

  `kind`: `topup` or `refund` (amount must be > 0) or `adjustment` (signed,
  non-zero; negative amounts allowed). `amount` is a decimal string in billing
  units with at most 6 fractional digits. Top-ups record a credit lot whose
  expiry comes from `billing.credit_lots.expiry`; override it per request with
  `"expires_in": "720h"` or `"expires_at": "2027-01-01T00:00:00Z"` (must be in
  the future). Returns `201`:

  ```json
  {
    "entry": { "id": 3, "kind": "topup", "amount": "10", "balance": "10", "...": "..." },
    "balance": "10",
    "balance_micros": 10000000,
    "expires_at": "2027-01-28T10:00:00Z"
  }
  ```

  `expires_at` is an empty string when the lot never expires.
  Errors: `400 invalid_amount`, `400 invalid_request`, `404 account_not_found`.
- `GET /v1/tokenizer/accounts/{id}/ledger` — same shape as the account ledger
  (`limit`, `before`, `format=csv` query parameters supported), including
  `account_id`.
- `GET /v1/tokenizer/accounts/{id}/usage` — usage report of one account
  (`since`, `until`, `by`, `format=csv`); same shape as the account usage
  endpoint.
- `GET /v1/tokenizer/usage?account_id=` — usage report across accounts
  (`account_id` optional; same query parameters and shape). Rows include
  `account_id`; ordering puts day (when `by=day`), model and provider first.
- `GET /v1/tokenizer/accounts/{id}/credit-lots` — credit lots of one account.
- `GET /v1/tokenizer/accounts/{id}/keys` — account's API keys.
- `POST /v1/tokenizer/accounts/{id}/keys` — body `{"name": "...", "scopes": [...]}`
  (`scopes` defaults to `["chat", "models:read"]`, any valid scopes accepted).
  Returns `201` with the one-time `key`. The key is bound to the account and
  billed according to its method unless it has the `admin` scope.

#### Plans

- `POST /v1/tokenizer/plans` — body:

  ```json
  {
    "slug": "starter",
    "name": "Starter",
    "description": "For small projects",
    "status": "active",
    "period": "monthly",
    "basis": "tokens",
    "overage": "block",
    "token_quota": 1000000,
    "credit_allowance": null,
    "price_cents": 1900,
    "currency": "PLN"
  }
  ```

  `status` defaults to `active`, `overage` to `block`. For `basis: "credits"`
  set `credit_allowance` (decimal string, e.g. `"50"`) and omit `token_quota`;
  for `basis: "tokens"` set `token_quota`. Returns `201` with the plan object.
  Errors: `400 invalid_plan`, `400 invalid_amount`, `409 plan_slug_exists`.
- `GET /v1/tokenizer/plans/{id}` — one plan (including archived).
- `PATCH /v1/tokenizer/plans/{id}` — partial update of any plan field; the
  merged plan is re-validated. Returns the updated plan.
- `DELETE /v1/tokenizer/plans/{id}` — `204`; `409 plan_in_use` when the plan
  has subscriptions (archive it instead).

#### Subscriptions

A subscription status object (returned by create/get/update and inside lists):

```json
{
  "id": 2,
  "plan_id": 1,
  "plan_slug": "starter",
  "plan_name": "Starter",
  "status": "active",
  "basis": "tokens",
  "period": "monthly",
  "overage": "block",
  "current_period_start": "2026-01-01T10:00:00Z",
  "current_period_end": "2026-02-01T10:00:00Z",
  "auto_renew": true,
  "tokens_used": 18,
  "token_quota": 1000000,
  "tokens_remaining": 999982
}
```

For a `credits` plan the usage fields are `credits_used`,
`credits_used_micros`, `credits_allowance`, `credits_allowance_micros`,
`credits_remaining`, `credits_remaining_micros`. Usage fields are omitted when
the subscription is not active. Reading an active subscription refreshes its
period lazily (auto-renew advances the period until it covers now; without
auto-renew it becomes `expired` at the end of the period).

- `GET /v1/tokenizer/subscriptions?account_id=&status=` — list; `status` is
  `active`, `canceled` or `expired`.
- `POST /v1/tokenizer/subscriptions` — body
  `{"account_id": 1, "plan_id": 1, "auto_renew": true}` (`auto_renew` default
  `true`). Returns `201` with the subscription status object. Errors:
  `400 plan_archived`, `409 subscription_exists` (one active subscription per
  account), `404 account_not_found`, `404 plan_not_found`.
- `GET /v1/tokenizer/subscriptions/{id}` — one subscription.
- `PATCH /v1/tokenizer/subscriptions/{id}` — body `{"plan_id": 2, "auto_renew": false}`
  (both optional; switching to an archived plan returns `400 plan_archived`).
- `DELETE /v1/tokenizer/subscriptions/{id}` — cancels the active subscription
  immediately and returns `204`; `409 subscription_not_active` when it is not
  active.

#### Invoices (admin)

- `POST /v1/tokenizer/invoices` — generate an invoice from recorded usage and
  top-ups for a period. Body:

  ```json
  { "account_id": 1, "period": "2026-12" }
  ```

  or `{"account_id": 1, "period_start": "2026-12-01", "period_end": "2027-01-01"}`
  (`YYYY-MM-DD` or RFC3339; end is exclusive). The invoice number is
  `INV-<account>-<start>-<end>`. Returns `201` with the invoice object;
  generating the same account and period again returns `409 invoice_exists`.
- `GET /v1/tokenizer/invoices?account_id=&format=csv` — list invoices (all
  accounts when `account_id` is omitted); `format=csv` exports `invoices.csv`.
- `GET /v1/tokenizer/invoices/{id}` — one invoice; `?format=csv` exports its
  lines.

#### Orders (admin)

Orders are payment intents for one-off credit top-ups and subscription
checkouts. Creating an order with `POST /v1/tokenizer/orders` does **not** move
money or change balances; start a checkout with a payment plugin via
`POST /v1/tokenizer/orders/{id}/checkout` (or the account endpoint
`POST /v1/tokenizer/account/checkout`). Paid/failed/canceled/expired
transitions are then applied automatically by signed webhook events; the manual
`PATCH` endpoint remains for back-office corrections.

- `POST /v1/tokenizer/orders` — body:

  ```json
  { "account_id": 1, "kind": "topup", "amount_cents": 1000, "currency": "PLN", "provider": "stub", "metadata": {} }
  ```

  or for a plan checkout:
  `{"account_id": 1, "kind": "subscription", "plan_slug": "pro"}`
  (`plan_id` also accepted; `amount_cents`/`currency` default to the plan's
  `price_cents`/`currency`). Returns `201` with `status: "pending"`. Errors:
  `400 invalid_request`, `404 account_not_found`, `404 plan_not_found`,
  `400 plan_archived`. For top-ups paid through a checkout, include
  `metadata.credits_micros` (or pass `credits` in `account/checkout`).
- `GET /v1/tokenizer/orders?account_id=&status=` — list orders; `status` is
  `pending`, `paid`, `failed`, `canceled` or `expired`.
- `GET /v1/tokenizer/orders/{id}` — one order:

  ```json
  {
    "id": 1,
    "account_id": 1,
    "kind": "subscription",
    "plan_id": 2,
    "amount_cents": 1999,
    "currency": "PLN",
    "status": "pending",
    "provider": "stub",
    "provider_ref": "pay-123",
    "metadata": { "checkout": "c1" },
    "created_at": "2026-12-29T10:00:00Z",
    "updated_at": "2026-12-29T10:00:05Z",
    "completed_at": "2026-12-29T10:00:05Z"
  }
  ```
- `POST /v1/tokenizer/orders/{id}/checkout` — start a checkout for an existing
  `pending` order through an enabled payment plugin. Body (all optional):
  `{"provider": "stripe", "success_url": "...", "cancel_url": "..."}`. `provider`
  defaults to the order's `provider`; the order must be `pending`. Returns
  `200 {"order": {...}, "checkout_url": "..."}`. Errors: `400 payments_disabled`,
  `400 invalid_request`, `404 order_not_found`, `404 payment_provider_not_found`,
  `409 invalid_order_status`, `502 payment_provider_error`.
- `PATCH /v1/tokenizer/orders/{id}` — body
  `{"status": "paid", "provider_ref": "pay-123", "metadata": {...}}` (all
  optional). Only `pending` orders can change; an unknown status returns
  `400 invalid_request`, a transition of a completed order returns
  `409 invalid_order_status`. Patching to `paid` does **not** fulfill top-ups
  or subscriptions; only payment webhook events do.

#### Payment events and plugin health (admin)

- `GET /v1/tokenizer/payments/events?order_id=&limit=` — audit log of payment
  webhook events (newest first, default limit 100), optionally filtered by
  order:

  ```json
  {
    "object": "list",
    "data": [
      {
        "id": 1,
        "provider": "stripe",
        "event_id": "evt_123",
        "order_id": 12,
        "type": "payment.paid",
        "status": "processed",
        "message": "",
        "payload": "{...}",
        "ts": "2026-12-29T10:00:05Z"
      }
    ]
  }
  ```

  `status` is `processed`, `duplicate`, `ignored` or `failed`.
- `GET /v1/tokenizer/payments/health` — checks every enabled payment plugin's
  `/v1/health`:

  ```json
  { "status": "ok", "payments_enabled": true, "providers": { "stripe": "ok" } }
  ```

  `status` is `degraded` when any plugin is unreachable.

#### Billing alerts and maintenance (admin)

- `GET /v1/tokenizer/alerts?account_id=` — list active billing alerts.
- `POST /v1/tokenizer/billing/maintenance` — run one maintenance pass now
  (subscription renewal/expiry, credit lot expiry, alert evaluation) and return
  its summary:

  ```json
  {
    "subscriptions_refreshed": 0,
    "subscriptions_expired": 0,
    "lots_expired": 0,
    "expired_micros": 0,
    "expired": "0",
    "alerts_created": 1,
    "alerts_cleared": 0
  }
  ```

  The pass is idempotent; `serve` also runs it periodically when
  `billing.worker.enabled` is true.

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
