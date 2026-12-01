---
name: shimmer-llmgateway
description: Project reference for developing and debugging Shimmer's Go LLM gateway, provider translation, capture store, embedded dashboard, and inspection MCP server.
---

# Shimmer LLM Gateway — Project Skill

Capture-only LLM gateway in a single static Go binary. It proxies OpenAI-compatible
`/v1/chat/completions` **and** the OpenAI Responses API (stream + non-stream) to
configured upstreams, recording every request/response full-fidelity to SQLite. An
embedded UI (single HTML file) manages providers/instances/traces, and a separate MCP
server (`inspect-mcp`) exposes captured traffic to agents. **It never answers prompts
itself — it records what passes through it.**

Read [AGENTS.md](AGENTS.md) first for working rules, isolated development, and verification.
This file provides additional architecture and API reference.

Authoritative references: `README.md` (usage), `web/index.html` (UI), the
implementation and tests, and the `justfile`.

## Core concepts (read before touching anything)

- **Templates vs instances.** `[providers.<name>]` = templates (built-ins: openai,
  anthropic, ollama, groq, vllm, lite_llm, opencode_go, …). `[[instances]]` = concrete
  accounts of a template, each with an `alias` (`openai`, `openai-2`, …). Aliases match
  `[A-Za-z0-9_.-]+` (single interior spaces allowed for display).
- **Alias routing.** A model id `alias/model` routes to that instance. Unprefixed names
  resolve via `settings.default_alias`, then the first enabled instance (lowest
  positive `priority` first, then instances with no explicit priority) listing the model.
  `model_aliases` per instance map friendly names → concrete models (`small = 'gpt-4o-mini'`); single-level expansion only.
- **Capture-only.** The gateway injects real upstream API keys, so **clients send no
  auth**. Captures are stored in SQLite (`gateway.db` by default); UI + MCP query
  the SQLite store directly (with on-demand JSONL export).
- **Secrets never live in `gateway.toml`.** Keys come from `api_key_env` env vars or the
  secrets file `<store>.secrets.json` (mode 0600, AES-256-GCM under `SHIMMER_MASTER_KEY`
  — a base64-encoded 32-byte key). Run `just init-key` to generate `SHIMMER_MASTER_KEY`
  into `.env`. An existing encrypted secrets file requires its original key; losing that
  key makes its contents unrecoverable.
- **ChatGPT OAuth.** The `chatgpt` template uses device-code login instead of an API
  key. `internal/oauth/` implements login, token refresh, and lifecycle management;
  `internal/api/oauth.go` exposes the UI endpoints and `internal/gateway/oauth.go`
  resolves upstream credentials. OAuth credentials also use the encrypted secrets store.
  Preserve the fixed OAuth endpoint and keep tokens out of logs and errors.
- **Hot config write-back.** UI/REST config edits rewrite `gateway.toml` wholesale
  (comments lost) and apply atomically to the next request — no restart.
- **Plugins.** Per-instance `plugins` list overrides `settings.request_plugins` /
  `settings.response_plugins` (absent → global, empty = off). Built-ins:
  `redact`, `simple-redact` (request-only: literal `strings` from `[plugins.simple-redact]`;
  `on_match = "redact"` replaces matches with a visible marker, `on_match = "block"`
  refuses the request with HTTP 400 BLOCKED before forwarding), `sanitize_tools`
  (request-only), `fill_reasoning_content` (request-only). Check `internal/plugins/` for
  the current registry.
- **Session-requiring upstreams.** Templates may declare a `session_header` (e.g.
  `opencode_go` → `x-opencode-session`); the gateway sends the client's `X-Session-Id`
  or a generated UUID (echoed as `X-Gateway-Session-Id`) in that header.
- **Security posture.** Binds only loopback / CGNAT (`100.64.0.0/10`) / ULA — refuses
  wildcard/LAN. `/api/*` + UI check `Host`/`Origin`. A localhost dev tool, not multi-user.

## Repository map

```
cmd/gateway/        gateway main (-config gateway.toml)
cmd/inspect-mcp/    MCP inspection server (-db <store> [-session <id>] [-http <addr>])
cmd/genpricing/     regenerates internal/pricing/models.json from models.dev
internal/config/    TOML parsing/validation, providers.json built-ins, config manager
internal/gateway/   HTTP server: proxy, streaming (SSE), capture, redaction, responses shim
internal/store/     SQLite schema (sessions, requests, tool_calls) + capture/query
internal/mcp/       MCP tool registry, replay, views, analysis (validate/classify)
internal/api/       REST API (instances, secrets, sessions, usage, quota, plugins…)
internal/plugins/   redact, sanitize_tools (request-only), fill_reasoning_content (request-only)
internal/quota/     per-instance token/cost quotas
internal/pricing/   cost estimation (models.json, generated, NOT tracked in git)
internal/secrets/   master-key encryption of stored API keys
internal/oauth/     ChatGPT device-code login, refresh, account and lifecycle handling
internal/logging/   structured logging
internal/netutil/   bindable-host policy
web/index.html      the entire UI, no build step (embedded at build; served live from
                    the working dir when present)
scripts/run-test.sh per-worktree isolated test gateway; scripts/mockprovider = fake upstream
docs/                 current documentation and dashboard screenshots
```

## Development setup

Use the isolated mock-provider workflow and verification commands in
[AGENTS.md](AGENTS.md). For intentional real-provider setup, see [README.md](README.md)
and [gateway.toml.example](gateway.toml.example); use an isolated config and store
when developing. Requests to real providers can incur charges.

## Inspecting captured traffic (the MCP server)

`bin/inspect-mcp -db <isolated-store>` opens the specified SQLite store directly;
the gateway needn't run. `.pi/mcp.json` is ignored machine-local configuration:
do not assume it exists or that an MCP connection is available. Explicitly select
the intended store; use mock captures for development.

Tools return JSON with application errors as `{errorCode, message}`:

- `list_sessions` — newest first; filters alias/model/status/since/until/limit
- `get_conversation` — ordered replay of one session (`include_full` embeds raw payloads)
- `get_request` — raw request/response JSON by `session_id` + `seq`
- `list_tool_calls` — filter by session/tool_name/verdict
- `export_session` — canonical JSONL eval-fixture format
- `gateway_status` — store path, counts, retention, aliases
- `search_conversations` — LIKE text search over payloads with snippets

Also `-session <id>` scopes all tools to one session; `-http <addr>` serves
streamable-http (POST /mcp) with no CORS instead of stdio.

## UI / REST surface

- UI: single page at `/` — Traces, Trace detail, Sessions, Usage tabs, provider/instance
  management, secrets, plugins (enable/disable **and** per-plugin config with a
  file picker), quota. `web/index.html` edits appear on browser refresh
  (served from cwd when present; otherwise the build-time embedded copy).
- REST: unauthenticated `/api/*` (instances, templates, secrets, sessions, usage,
  settings, quota, status, plugins, and `GET /api/fs/list?dir=` — the settings
  UI's server-side file picker: entry names only, never file contents), `GET /healthz`, `GET /v1/models` (5-min cache, `?refresh=1`),
  `PATCH/DELETE` on instances invalidates the cache. Config mutations write back to
  `gateway.toml`.
- `POST /v1/responses` is a **stateless** Responses shim over the chat pipeline:
  `previous_response_id` → 400, `GET /v1/responses/{id}` → 404, `store`/`include` are
  accepted and ignored; typed SSE events on stream; only function tools forwarded.

## Common tasks

- `just fmt` / `just vet` / `just test` (or `go test ./...`) / `just race` / `just build`.
- `just update-prices` — regenerate the untracked pricing table (needs network).
- `just mcp <store>` / `just mcp-http <store> <addr>` — run the inspector ad hoc.

## Gotchas & conventions

- Use the Go version required by `go.mod` (currently **1.26.2**). Production builds
  disable CGO with modernc.org/sqlite; race tests require CGO and a C compiler.
  Keep production builds free of CGO dependencies.
- Config file is rewritten wholesale on UI changes — don't rely on comments/formatting
  surviving; but do keep `gateway.toml` free of real keys.
- `.run-test/` (isolated gateway state per branch), `bin/`, runtime databases and sidecars, and
  `internal/pricing/models.json` are not tracked — don't commit them.
- The gateway serves `web/index.html` from the working directory when present — that is
  intentional for live UI editing, not a bug.
- Code comments cite spec sections (`§4.2`, `§7.1`…) — when behavior is unclear, read
  the relevant implementation and tests first.
- Retention: payloads older than `retention_days` get purged (catch-up at startup, then
  daily); metadata rows stay, expired sessions flagged `expired`.

## Decision model access

`POST /v1/decisions` proxies state plus named questions (`noul`, `choice`,
`score`) and returns native structured answers without chat conversion.
`internal/gateway/decisions.go` validates the portable envelope and uses the
shared non-stream capture pipeline. The `typesafe` template uses
`style = "systemone"` with `TYPESAFE_API_KEY`; compatible custom providers
can use `systemone` or `decisions`. Optional `decision_path` overrides
the path on the same base URL origin, and enables decisions on mixed chat
providers (built-in OpenRouter: `/api/alpha/decisions`). Model aliases,
instance disabling, secrets, sessions, and capture opt-out are shared with chat.
Chat and Responses endpoints reject models configured or discovered with a decision style.
See README's Decision models section for config and requests. The mock provider
supports `/v1/systemone`, `/v1/decisions`, and `/api/alpha/decisions`.

Decision-capable provider discovery is shared between the dashboard's
`/api/instances/{alias}/models` and `/v1/models` via
`internal/api/model_fetch.go`. OpenRouter merges the default catalog with
`?output_modalities=decisions`; native TypeSafe lists use `models[].name`.
Both surfaces cache for five minutes and accept `?refresh=1`. The dashboard
response includes `decision_models`, and gateway models expose decision-only
endpoint metadata for discovered decisions. Explicit instance model subsets
still narrow the gateway list; discovery never rewrites configuration.
