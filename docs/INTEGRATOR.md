# Integrator guide

This guide shows how to connect an application (bot, game mod, script) to an
OpenTokenizer instance. You need two things from the operator:

1. the **base URL** (for example `http://127.0.0.1:8080`),
2. an **API key** (`otk_...`) with the scopes you need: `chat` for
   conversations, `models:read` to list models.

## 1. Check that the server is up

```bash
curl http://127.0.0.1:8080/healthz
# {"status":"ok"}
```

## 2. Discover models and their capabilities

```bash
curl http://127.0.0.1:8080/v1/tokenizer/catalog \
  -H "Authorization: Bearer $OT_KEY"
```

Each entry tells you:

- `id` — pass this as `model` in chat requests,
- `context_window` — the real context size you can budget for,
- `max_output_tokens` — the output limit,
- `thinking.modes` and `thinking.default` — selectable thinking modes,
- `has_system_prompt` — `true` when the operator configured a prompt that is
  injected automatically (the text itself is not exposed),
- `status` — `available` means the engine currently answers health checks.

If you only need an OpenAI-style list, `GET /v1/models` works too.

## 3. Chat without streaming

```bash
curl http://127.0.0.1:8080/v1/chat/completions \
  -H "Authorization: Bearer $OT_KEY" \
  -H "Content-Type: application/json" \
  -d '{
    "model": "qwen3-30b",
    "messages": [
      {"role": "system", "content": "Jesteś pomocnym asystentem."},
      {"role": "user", "content": "Cześć!"}
    ],
    "thinking": "high"
  }'
```

The answer is in `choices[0].message.content`. When the model thinks, its
reasoning is returned separately in `choices[0].message.reasoning_content` —
show `content` to users and keep `reasoning_content` only if you want to
inspect the thought process.

If the operator configured system prompts (see `has_system_prompt` in the
catalog), OpenTokenizer prepends them as a leading `system` message before
your own messages. Send `"skip_default_system_prompt": true` in the request
when you want full control over the messages the model sees.

## 4. Chat with streaming

Set `"stream": true` to receive Server-Sent Events. Add
`"stream_options": {"include_usage": true}` to get token counts in the last
chunk:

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

Read lines starting with `data:`. Each chunk is a JSON object with
`choices[0].delta.content` and/or `choices[0].delta.reasoning_content`. The
stream ends with `data: [DONE]`. If something fails after the stream started,
you receive `data: {"error": {...}}` followed by `data: [DONE]`.

## 5. Python (official OpenAI client)

Any OpenAI client works — change the base URL and API key. The `thinking`
field is an OpenTokenizer extension, passed with `extra_body`:

```python
from openai import OpenAI

client = OpenAI(
    base_url="http://127.0.0.1:8080/v1",
    api_key="otk_your_key_here",
)

# Non-streaming, with an explicit thinking mode
response = client.chat.completions.create(
    model="qwen3-30b",
    messages=[{"role": "user", "content": "Cześć!"}],
    extra_body={"thinking": "high"},
)
message = response.choices[0].message
print(message.content)
print(getattr(message, "reasoning_content", None))

# Streaming
stream = client.chat.completions.create(
    model="qwen3-30b",
    messages=[{"role": "user", "content": "Opowiedz krótko o Krakowie."}],
    stream=True,
    extra_body={"thinking": "low"},
)
for chunk in stream:
    if not chunk.choices:
        continue
    delta = chunk.choices[0].delta
    if getattr(delta, "reasoning_content", None):
        print(delta.reasoning_content, end="", flush=True)
    if delta.content:
        print(delta.content, end="", flush=True)
```

JavaScript/TypeScript (`openai` npm package) works the same way with
`baseURL: "http://127.0.0.1:8080/v1"` and `thinking` passed as an extra body
field.

## 6. Choosing a thinking mode

- Send `"thinking": "<mode>"` with a name from `thinking.modes` in the catalog.
- Or send `"reasoning_effort": "<mode>"` — accepted as an alias.
- Omit both to use the model's `thinking.default`.
- An unknown mode returns `400` with code `invalid_thinking_mode` and the list
  of available modes.

## 7. Error handling

Errors always have the shape `{"error": {"message", "type", "code"}}`. Handle
at least:

| HTTP | code | What to do |
|---|---|---|
| 400 | `invalid_request`, `invalid_body`, `invalid_thinking_mode` | fix the request |
| 401 | `missing_api_key`, `invalid_api_key` | check the key / create a new one |
| 403 | `insufficient_scope` | ask the operator for the missing scope |
| 404 | `model_not_found` | re-read the catalog, the model was removed |
| 429 | `rate_limited` | back off and retry |
| 502 | `upstream_error`, `tool_iteration_limit` | engine/plugin error, or the MCP tool loop hit `max_tool_iterations` |
| 503 | `provider_unavailable` | engine is down; retry later |
| 504 | `upstream_timeout` | request exceeded `request_timeout`; retry or shorten output |

## 8. Tools and MCP

- Check `capabilities` in the catalog for `tools` — only those models can use
  tools. `mcp_servers` in a catalog entry lists the MCP servers (and their
  tools) attached to that model; the operator configures them in
  `mcp_servers:` in the config file.
- Client-provided tools: send `tools` in OpenAI format. When the model calls
  one, the response has `message.tool_calls` and `finish_reason: "tool_calls"`
  (streaming: `delta.tool_calls`). Execute it yourself and send the result back
  as a message with `"role": "tool"`, `"tool_call_id"` and `"content"`.
- MCP tools are executed by OpenTokenizer automatically; the answer already
  contains the tool output. Non-streaming responses list executed calls in
  `tool_results`; streaming clients can request progress chunks with
  `"stream_options": {"include_tool_events": true}` (`tokenizer.tool_event`
  chunks with types `tool_call_start`, `tool_result`, `tool_error`).

## 9. Configuration checklist for operators

- Publish only the models you want to expose (listed under `models:` in the
  config file).
- Run `openetokenizer models detect --config config.yaml` after changing
  engine models — it warns about configured models the engine does not report.
- Describe models with real values (`context_window`, `max_output_tokens`,
  thinking modes) — integrators budget requests from the catalog.
