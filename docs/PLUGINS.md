# External provider plugins

OpenTokenizer is modular at its edges. Engines are attached in two ways:

- **Built-in adapters** (`type: ollama`, `type: openai-compatible`) run inside
  the OpenTokenizer binary.
- **External plugins** (`type: external`) run as separate processes and talk
  to OpenTokenizer over HTTP. They can be written in any language, need no SDK
  and can be restarted or replaced independently of the core.

Future modules (payment providers, billing methods) follow the same
out-of-process philosophy.

## Plugin contract

A plugin is an HTTP server implementing two OpenAI-compatible endpoints,
rooted at the configured `url`:

```
GET  {url}/v1/models
POST {url}/v1/chat/completions
```

### `GET {url}/v1/models`

Used by `openetokenizer models detect`, `/readyz` and provider health checks.
Must return `200` with the OpenAI list shape:

```json
{
  "object": "list",
  "data": [
    { "id": "my-model" }
  ]
}
```

### `POST {url}/v1/chat/completions`

OpenTokenizer sends a JSON body shaped like an OpenAI chat completion request:

```json
{
  "model": "my-model",
  "messages": [
    { "role": "system", "content": "..." },
    { "role": "user", "content": "..." }
  ],
  "stream": true,
  "stream_options": { "include_usage": true },
  "temperature": 0.7,
  "top_p": 0.9,
  "max_tokens": 512,
  "reasoning_effort": "high"
}
```

- `model` is the `upstream_model` from the OpenTokenizer model entry.
- Thinking mode parameters from the model config are added at the top level of
  the body (for example `reasoning_effort` or `enable_thinking`), exactly as
  the operator mapped them in YAML.
- `stream` is always `true`; OpenTokenizer assembles non-streaming answers
  itself.
- When tools are used, the body may also carry OpenAI-style `tools` definitions
  and history messages with `tool_calls` / `role: "tool"` + `tool_call_id`.
  Plugins that want tool calling should implement the standard OpenAI tool
  format; plugins that ignore tools still work for plain chat.

The response is a Server-Sent Events stream (`Content-Type: text/event-stream`):

```
data: {"choices":[{"delta":{"reasoning_content":"thinking..."},"finish_reason":null}]}

data: {"choices":[{"delta":{"content":"Hello"},"finish_reason":null}]}

data: {"choices":[{"delta":{},"finish_reason":"stop"}]}

data: {"choices":[],"usage":{"prompt_tokens":5,"completion_tokens":3,"total_tokens":8}}

data: [DONE]
```

- `delta.content` — answer text.
- `delta.reasoning_content` — optional reasoning text (OpenTokenizer also
  accepts `delta.reasoning`).
- `finish_reason` — `stop`, `length` or `tool_calls`.
- `delta.tool_calls` — optional OpenAI-style tool call deltas (accumulated by
  OpenTokenizer into complete calls).
- `usage` — optional but recommended; prompt/completion counts feed the usage
  log. `completion_tokens_details.reasoning_tokens` is recorded too.
- A plain JSON response (no `text/event-stream` content type) is also
  accepted: OpenTokenizer falls back to reading a single OpenAI
  `chat.completion` object.

If the plugin returns a non-200 status, send an OpenAI-style error body:

```json
{ "error": { "message": "why it failed" } }
```

OpenTokenizer maps plugin statuses to its own errors: `404` becomes
`model_not_found`, `429` becomes `rate_limited`, `400`/`422` become
`upstream_bad_request`, anything else becomes `upstream_error`.

## Configuring a plugin

The `api_key` and `headers` fields are optional; when present, OpenTokenizer
sends them on every request to the plugin (`Authorization: Bearer <api_key>`
and the given headers).

```yaml
providers:
  - name: my-plugin
    type: external
    url: http://127.0.0.1:9000
    api_key: ""
    headers: {}

models:
  - id: plugin-model
    display_name: My Plugin Model
    provider: my-plugin
    upstream_model: my-model
    context_window: 8192
    max_output_tokens: 2048
    capabilities: [chat]
    thinking:
      default: high
      modes:
        high: { param: reasoning_effort, value: high }
        off:  { param: reasoning_effort, value: none }
```

## Minimal plugin example (Python, standard library only)

```python
import json
from http.server import BaseHTTPRequestHandler, HTTPServer


class Plugin(BaseHTTPRequestHandler):
    def do_GET(self):
        if self.path != "/v1/models":
            self.send_response(404)
            self.end_headers()
            return
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.end_headers()
        self.wfile.write(json.dumps({
            "object": "list",
            "data": [{"id": "my-model"}],
        }).encode())

    def do_POST(self):
        if self.path != "/v1/chat/completions":
            self.send_response(404)
            self.end_headers()
            return
        length = int(self.headers.get("Content-Length", 0))
        request = json.loads(self.rfile.read(length))

        self.send_response(200)
        self.send_header("Content-Type", "text/event-stream")
        self.end_headers()

        def send(obj):
            self.wfile.write(("data: " + json.dumps(obj) + "\n\n").encode())
            self.wfile.flush()

        send({"choices": [{"delta": {"reasoning_content": "thinking..."}, "finish_reason": None}]})
        send({"choices": [{"delta": {"content": "Hello from plugin!"}, "finish_reason": "stop"}]})
        send({"choices": [], "usage": {"prompt_tokens": 5, "completion_tokens": 3, "total_tokens": 8}})
        self.wfile.write(b"data: [DONE]\n\n")
        self.wfile.flush()


HTTPServer(("127.0.0.1", 9000), Plugin).serve_forever()
```

Run it, add the provider and model shown above to `config.yaml`, then verify:

```bash
openetokenizer models detect --config config.yaml
```

The output should list `my-model` as published as `plugin-model`.

> **Note:** if your backend already speaks OpenAI chat completions, use
> `type: openai-compatible` instead of `type: external` — plugins are for
> custom backends that wrap some other engine behind this contract.
