# Shim**mer, an LLM Gateway**

<p align="center">
  <img src="docs/screenshots/dashboard-tour.gif" alt="Shimmer Gateway dashboard tour" width="1200">
</p>

**Shim**mer is an LLM gateway for easily switching between providers. I built it
because many coding harnesses don’t let you save multiple configurations for
the same provider. They can also make it difficult to see what’s actually being
sent to and received from an LLM.

Shimmer includes a few tools to make this easier:

- browse chat sessions and inspect raw API requests and responses for each message
- use the MCP inspect tool to let your agent look back at previous LLM requests and responses
- track cost/token usage over time

Cost estimates are approximate and may vary between providers.

## Setup
[![CI](https://img.shields.io/github/actions/workflow/status/amirzamli/shimmer-llmgateway/ci.yml?branch=main&label=CI)](https://github.com/amirzamli/shimmer-llmgateway/actions/workflows/ci.yml)  [![Go 1.26](https://img.shields.io/badge/go-1.26-00ADD8?logo=go&logoColor=white)](https://go.dev) [![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)


Clone the repository:

```bash
git clone https://github.com/amirzamli/shimmer-llmgateway.git
cd shimmer-llmgateway
```

Provider API keys can be supplied in either of two ways: set the corresponding
environment variable, or add the key through the dashboard. You do not need to
set any provider environment variables to get started—skip this step and add
your provider keys from the dashboard after launching the gateway.

If you prefer environment variables, the built-in providers and their variable
names are summarized in [`gateway.toml.example`](gateway.toml.example). For
custom or overridden providers, use the `api_key_env` field. If you add the key
through the dashboard instead, you do not need to set or look up an environment
variable. For example:

```bash
export MISTRAL_API_KEY="your-provider-key"
# Optional, but recommended if you use UI-managed provider keys:
export SHIMMER_MASTER_KEY="$(openssl rand -base64 32)"
```

`SHIMMER_MASTER_KEY` is optional. If it is omitted, the gateway generates a key
on first run; set and keep the displayed key if you want UI-managed keys to
survive restarts.

### Running the gateway (without `just`)

```bash
cp gateway.toml.example gateway.toml
go run ./cmd/gateway -config gateway.toml
```

### Running the gateway with `just`
Utilizing the justfile is optional, it's my personal preference for collecting useful commands in one place.

```bash
just init
just run
```

No build step is required for either setup: `go run` and `just run` compile the
gateway as needed. The bare `just` target is a development aggregate that does
include a build. Use `go build` or `just build` only when you want reusable
binaries in `bin/` (including `inspect-mcp`); `just build` disables CGO.

## Use the gateway

The dashboard is at <http://127.0.0.1:8787>. Set an OpenAI-compatible client's
base URL to:

```text
http://127.0.0.1:8787/v1
```

Client API keys are not required; provider credentials stay inside the
gateway. A quick smoke test:

```bash
curl http://127.0.0.1:8787/v1/chat/completions \
  -H 'Content-Type: application/json' \
  -d '{"model":"mistral/mistral-large-latest","messages":[{"role":"user","content":"Hello"}]}'
```

Configure providers and instances in `gateway.toml` or from the dashboard.
[`gateway.toml.example`](gateway.toml.example) contains a minimal configuration
you can use as a starting point.

For clients such as Commonplace with a separate typed decisions or **Decider
endpoint** setting, use the full Shimmer URL, for example:

```text
http://127.0.0.1:8787/v1/decisions
```

Shimmer accepts typed decisions at `POST /v1/decisions`. Keep the ordinary
OpenAI-compatible base URL at `http://127.0.0.1:8787/v1`. The OpenRouter path
`/api/alpha/decisions` is used only for Shimmer's upstream forwarding; it is
not a client-facing Shimmer route.

### OpenCode Harness

The OpenCode harness does not automatically detect models exposed by the gateway. When
using Shimmer with OpenCode, the
[opencode-models-discovery](https://github.com/yuhp/opencode-models-discovery)
plugin is recommended for discovering available models.

## LLM API providers

Built-in templates are available for `openai`, `anthropic`, `ollama`, `groq`,
`vllm`, `lite_llm`, `openrouter`, `deepseek`, `gemini`, `mistral`, `kimi`,
`zai`, `opencode_zen`, `opencode_go`, and `commandcode`.

For your own endpoint, use `custom_openai` for an OpenAI-compatible Chat
Completions API or `custom_anthropic` for an Anthropic Messages API.

## ChatGPT Plus/Pro OAuth

The `chatgpt` template connects a ChatGPT Plus/Pro account with device-code
OAuth. Add an instance from the dashboard and choose **Sign in with code**; no
API key is required. Credentials are stored encrypted and refreshed
automatically. Available models depend on the account and provider rollout.

## API compatibility

Clients use Shimmer's OpenAI-compatible `/v1` interface. Provider templates can
target OpenAI Chat Completions, OpenAI Responses, or Anthropic Messages APIs;
Shimmer translates between these formats where needed. Add instances from the
dashboard or configure them in `gateway.toml`; see
[`gateway.toml.example`](gateway.toml.example) for the configuration shape.

## MCP inspector (optional)

Inspect captures from the same SQLite store with:

```bash
go run ./cmd/inspect-mcp -db gateway.db
```

The equivalent Just command is `just mcp db=gateway.db`. For streamable HTTP,
add `-http 127.0.0.1:9876` (or use `just mcp-http`); keep that endpoint on a
trusted network because it has no authentication.

Captures are stored in `gateway.db`. UI-managed keys are stored encrypted in
`gateway.db.secrets.json`; keep `SHIMMER_MASTER_KEY` safe. Shimmer is intended
for local development and trusted tailnets, not as a public service.

## Development

```bash
go test ./...
```

With `just`, common commands are `just fmt`, `just vet`, `just test`, and
`just run-test`.

## License

MIT — see [`LICENSE`](LICENSE).

### Decision models

Shimmer exposes `POST /v1/decisions` for direct TypeSafe/Jev, OpenRouter,
and hosted or local providers implementing either compatible protocol.
It forwards structured decisions; callers own thresholds and subsequent actions.

Enable the built-in direct provider in your config:

```toml
[[instances]]
alias = "typesafe"
template = "typesafe"
# Set TYPESAFE_API_KEY in the environment, or save a key for this instance in the UI.
```

Then call Shimmer (use your configured gateway port):

```sh
curl http://localhost:8787/v1/decisions \
  -H 'Content-Type: application/json' \
  -d '{
    "model": "typesafe/jev-latest",
    "state": "The customer was charged twice.",
    "questions": {
      "billing": {"type": "noul", "instructions": "Is this a billing issue?"}
    }
  }'
```

The portable question types are `noul` (yes probability), `choice` (a
`criteria` object with at least two named options), and `score` (a
`criteria` array with at least two ordered rubric levels). Requests require
a string, object, or array `state` and a non-empty `questions` object.
Streaming and other question types are rejected. Provider/model-specific
limits and media formats are validated upstream; media payloads are not
converted between providers.

With an enabled `openrouter` instance, select
`openrouter/perplexity/pplx-decider-v1.3:free` or another supported decision
model. The built-in template sends decisions to `/api/alpha/decisions` on
the same origin, while chat continues to use its existing endpoint.

Other compatible providers need configuration only:

```toml
[providers.local_decisions]
base_url = "http://localhost:9000/v1"
style = "systemone" # appends /systemone; "decisions" appends /decisions
models = ["my-decision-model"]
# api_key_env = "LOCAL_DECISION_API_KEY" # optional for a keyless local server
# decision_path = "/custom/decide" # optional absolute path on the same origin

[[instances]]
alias = "local"
template = "local_decisions"
model_aliases = { fast = "my-decision-model" }
```

Select `local/fast` through the same Shimmer endpoint. A provider with a
different request/response contract needs an additional protocol adapter.
Custom templates can also be created through `POST /api/templates` using
`style` and optional `decision_path`; both survive config write-back.
Per-model `model_styles` can select a decision protocol on a mixed provider.
A non-empty `decision_path` enables decision access on an existing chat
template without changing its chat protocol. OAuth templates cannot enable it.

Responses retain the native `model`, named `answers`, probability
distributions, `usage`, and extra provider fields. Captures preserve client
and upstream requests, structured responses, and upstream errors.
`X-Session-Id`, model aliases, instance disabling, and capture opt-out work
as for LLM traffic. Traces display state, questions, and answers; the inspection
API/MCP can read their raw JSON. The model list includes `endpoints` metadata
based on configured protocol capabilities; mixed-provider metadata does not
guarantee that every upstream model supports every endpoint.

Configured `redact` and `simple-redact` plugins apply to decisions.
Chat-only `sanitize_tools` and `fill_reasoning_content` are skipped.
Original unfiltered payloads remain in captures, as with chat traffic.
Decision token usage is recorded from `input_tokens`/`output_tokens`.
A nonnegative provider `usage.cost`, including zero, is stored as the
reported total with no invented input/output cost breakdown. Otherwise normal
price estimation applies, and unknown prices remain marked unpriced.

Protocol references: [TypeSafe System One](https://docs.typesafe.ai/api/system-one)
and [OpenRouter Decisions](https://openrouter.ai/docs/guides/features/decisions).

Decision model discovery uses the same five-minute cache as the provider model
picker. OpenRouter's default catalog is merged with
`/models?output_modalities=decisions`, while direct TypeSafe catalogs accept
`models[].name` as well as compatible providers' `data[].id`.
The dashboard labels decision models in the target picker and shows their count.
Use **Refresh models** to bypass the cache.

`GET /v1/models` also discovers decision-capable providers, shares this cache,
and accepts `?refresh=1`. An explicit instance `models` list remains a narrowing
override for that endpoint. Discovered decision models advertise
`endpoints: ["/v1/decisions"]`; configured aliases inherit that capability.
Discovery does not rewrite the configured model list. If the supplemental
OpenRouter decision catalog is unavailable, the ordinary catalog remains available
and the failure is logged.
