# External provider plugins

OpenTokenizer is modular at its edges. Engines are attached in two ways:

- **Built-in adapters** (`type: ollama`, `type: openai-compatible`) run inside
  the OpenTokenizer binary.
- **External plugins** (`type: external`) run as separate processes and talk
  to OpenTokenizer over HTTP. They can be written in any language, need no SDK
  and can be restarted or replaced independently of the core.

Payment providers follow the same out-of-process philosophy — see
[Payment plugins](#payment-plugins) at the end of this document.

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

---

# Payment plugins

Payment plugins are separate HTTP services (any language, no SDK) that wrap one
payment provider — Stripe, Przelewy24 (P24), or any other — behind a normalized
contract. OpenTokenizer creates pending orders, asks the plugin for a checkout
URL, and receives signed normalized events when the provider reports a
payment result. The core then applies the result to the order: credit top-ups,
subscription activation/renewal, or closing the order as failed/canceled/expired.

Configure plugins under `payments:` (see [CONFIG.md](CONFIG.md#payments)):

```yaml
payments:
  enabled: true
  public_url: https://api.example.com   # used to build the core webhook URL sent to plugins
  providers:
    - name: stripe
      title: Card payments
      type: external
      url: http://127.0.0.1:9100
      api_key: "${PLUGIN_TOKEN}"        # optional bearer token sent to the plugin
      headers: {}                       # optional extra headers sent to the plugin
      webhook_secret: "${CORE_WEBHOOK_SECRET}"  # shared secret for signing normalized events
      currency: PLN
      credits_per_unit: "1"             # top-up credits granted per 1.00 currency unit
    - name: p24
      title: Przelewy24
      type: external
      url: http://127.0.0.1:9101
      api_key: "${PLUGIN_TOKEN}"
      webhook_secret: "${CORE_WEBHOOK_SECRET}"
      currency: PLN
      credits_per_unit: "1"
```

Secrets (`api_key`, `headers`, `webhook_secret`) are never exposed by the API.

## Plugin endpoints

Every plugin implements (rooted at the configured `url`):

```
GET  {url}/v1/health
POST {url}/v1/checkouts
```

`api_key` (when set) is sent as `Authorization: Bearer <api_key>` and `headers`
are added to every request from the core to the plugin.

### `GET {url}/v1/health`

Returns `200` with `{"status": "ok"}`. Used by
`GET /v1/tokenizer/payments/health` and `openetokenizer payments health`.

### `POST {url}/v1/checkouts`

Request body:

```json
{
  "order_id": 12,
  "kind": "topup",
  "account_id": 1,
  "amount_cents": 1000,
  "currency": "PLN",
  "description": "Top up 10 Credits (order #12)",
  "customer_email": "user@example.com",
  "plan_slug": "pro",
  "success_url": "https://shop.example.com/ok",
  "cancel_url": "https://shop.example.com/cancel",
  "metadata": {
    "order_id": "12",
    "account_id": "1",
    "kind": "topup",
    "provider": "stripe",
    "credits_micros": "10000000",
    "plan_slug": ""
  },
  "webhook_url": "https://api.example.com/v1/tokenizer/payments/webhook/stripe",
  "idempotency_key": "order-12"
}
```

- `kind` is `topup` (one-off credit purchase) or `subscription` (plan
  checkout). `plan_slug` is set for subscriptions.
- `amount_cents` is in the smallest currency unit (grosze, cents).
- `metadata` contains the reserved core keys plus any operator metadata sent
  with the checkout; plugins may add provider-specific keys such as `price_id`
  and must echo `order_id` back in normalized events.
- `webhook_url` is the core webhook endpoint the plugin must deliver normalized
  events to (it may prefer this over a statically configured URL).
- `idempotency_key` (`order-<id>`) should be forwarded to the provider where
  supported.

Response `200`:

```json
{
  "checkout_url": "https://checkout.provider.example/session/abc",
  "provider_ref": "cs_test_abc"
}
```

`checkout_url` is where the browser is redirected; `provider_ref` is stored on
the order. Non-2xx responses must use the error envelope
`{"error": {"message": "why it failed"}}`; the core maps them to
`502 payment_provider_error`.

## Normalized payment events

When the payment provider notifies the plugin (its own webhook URL, registered
at the provider), the plugin verifies the provider signature, translates the
notification into a normalized event and forwards it to `webhook_url`:

```json
{
  "id": "evt_123",
  "type": "payment.paid",
  "order_id": 12,
  "provider": "stripe",
  "provider_ref": "cs_test_abc",
  "amount_cents": 1000,
  "currency": "PLN",
  "metadata": {},
  "created_at": "2026-12-29T10:00:00Z"
}
```

Event types:

| Type | Meaning |
|---|---|
| `payment.paid` | payment succeeded; top-up credits are added or the subscription is activated/renewed |
| `payment.failed` | payment failed; a pending order becomes `failed` |
| `payment.canceled` | payment canceled; a pending order becomes `canceled` |
| `payment.expired` | checkout expired; a pending order becomes `expired` |

### Signature

The plugin signs the exact JSON body with the shared `webhook_secret`:

```
X-OpenTokenizer-Signature: t=<unix>,v1=<hex>
```

`v1 = hex(HMAC-SHA256(webhook_secret, "<unix>." + rawBody))`, identical to
Stripe's signature format. The core accepts timestamps within ±5 minutes,
compares in constant time and answers `401 invalid_signature` otherwise.

### Delivery and idempotency

Core endpoint: `POST /v1/tokenizer/payments/webhook/{provider}` (no API key;
authentication is the signature).

- `(provider, event id)` is the idempotency key. Duplicate deliveries answer
  `200 {"status": "duplicate", "applied": false}` and change nothing.
- Events for unknown or non-pending orders are recorded as `ignored` and answer
  `200`; the core never applies a payment twice.
- On `payment.paid`, the order must have been created through a checkout
  (`meta.credits_micros` is required for top-up orders) or by the admin/CLI
  order flow with the same metadata. Subscription orders activate a new
  subscription when none is active, extend the current period by one period
  when the active subscription uses the same plan, and cancel + replace the
  active subscription when the plan differs.
- If the core answers non-2xx (for example the database is unavailable), the
  plugin must return a non-2xx status to the payment provider so the provider
  retries the notification.

## Reference plugins

Two ready-made plugin binaries ship with the repository.

### Stripe (`cmd/ot-payment-stripe`)

Flags (or environment variables):

| Flag | Environment | Meaning |
|---|---|---|
| `--listen` | `OT_STRIPE_LISTEN` | listen address (default `127.0.0.1:9100`) |
| `--api-base` | `OT_STRIPE_API_BASE` | Stripe API base (default `https://api.stripe.com`) |
| `--secret-key` | `OT_STRIPE_SECRET_KEY` | Stripe secret key (`sk_...`) |
| `--webhook-secret` | `OT_STRIPE_WEBHOOK_SECRET` | Stripe webhook signing secret (`whsec_...`) |
| `--core-webhook-secret` | `OT_STRIPE_CORE_WEBHOOK_SECRET` | shared secret for signing normalized events |
| `--core-webhook-url` | `OT_STRIPE_CORE_WEBHOOK_URL` | default core webhook URL |

Register the plugin's `POST /v1/webhooks/stripe` URL in the Stripe dashboard.
The plugin creates Checkout Sessions (`mode=payment` with inline `price_data`
for top-ups; `mode=subscription` with `line_items[0][price]` when the checkout
metadata contains `price_id`), verifies `Stripe-Signature`, maps
`checkout.session.completed` / `async_payment_succeeded` to `payment.paid`,
`async_payment_failed` to `payment.failed` and `checkout.session.expired` to
`payment.expired`, then forwards the signed normalized event.

### Przelewy24 (`cmd/ot-payment-p24`)

Flags (or environment variables):

| Flag | Environment | Meaning |
|---|---|---|
| `--listen` | `OT_P24_LISTEN` | listen address (default `127.0.0.1:9101`) |
| `--api-base` | `OT_P24_API_BASE` | P24 API base (default `https://secure.przelewy24.pl`) |
| `--merchant-id` | `OT_P24_MERCHANT_ID` | P24 `merchantId` |
| `--pos-id` | `OT_P24_POS_ID` | P24 `posId` (defaults to merchant id) |
| `--api-key` | `OT_P24_API_KEY` | P24 API key (Basic auth password and default CRC) |
| `--crc` | `OT_P24_CRC` | CRC key for signatures (defaults to api key) |
| `--public-url` | `OT_P24_PUBLIC_URL` | plugin base URL used for P24 `urlStatus` |
| `--core-webhook-secret` | `OT_P24_CORE_WEBHOOK_SECRET` | shared secret for signing normalized events |
| `--core-webhook-url` | `OT_P24_CORE_WEBHOOK_URL` | default core webhook URL |

The plugin registers transactions (`POST /api/v1/transaction/register`) with
`sessionId` `ot-<order_id>-<unixnano>`, signs payloads with SHA-384 of the
compact JSON including the `crc` field (P24 v1 sign scheme), verifies
notifications via `POST /api/v1/transaction/verify` before forwarding
`payment.paid`, and answers `{"status": "OK"}` to P24. P24 transactions are
one-off: subscriptions are paid period by period with a new subscription order
and checkout for each renewal.

Run both plugins next to the core as separate processes (they are stateless
apart from the in-memory P24 session map; configure `--core-webhook-url` so
notifications keep working after a plugin restart).

## Adding other providers

Any provider can be supported by implementing the three plugin endpoints above:
verify the provider's webhook, map its payment events to the normalized types
and forward the signed event. Additional provider plugins (PayU, Tpay, PayPal,
…) plug in without changing the core.
