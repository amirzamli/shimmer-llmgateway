# Working on Shimmer LLM Gateway

Shimmer proxies LLM traffic, captures requests and responses, and serves an embedded
vanilla HTML/JS dashboard. It also provides a separate inspection MCP server.
Read [SKILL.md](SKILL.md) for the architecture and API reference relevant to your task.
Use implementation and tests to resolve discrepancies; update guidance when behavior changes.

## Working boundaries

- Start with `git status --short`. Preserve pre-existing changes and keep edits scoped
  to the requested task. Do not reset or reformat unrelated files.
- Use the mock provider and isolated `.run-test/` state for development by default.
  Do not start `just run`, use the root `gateway.toml`, or send real-provider requests
  merely to verify a code change. Real requests can incur charges.
- `.env`, `gateway.toml`, runtime databases, capture JSONL, secrets files, and logs may
  contain live credentials or private conversations. Read or modify them only when
  needed for the user's task; never copy their contents into commits, fixtures, or reports.
  Starting a gateway can mutate its store, retention data, secrets, and config.
- Do not stop existing gateway processes or clean existing runtime state as routine
  setup. Stop only processes you started for this task. Clean isolated test state only
  when it is disposable and no process is using it.
- Keep generated binaries, `.run-test/`, runtime data, local config, and generated
  `internal/pricing/models.json` out of commits. Check `.gitignore` for actual patterns;
  arbitrary database filenames are not necessarily ignored.

## Commands

Run from the repository root. Use the Go toolchain required by `go.mod` (currently
Go 1.26.2). `just` is optional. Production builds use pure-Go SQLite with CGO disabled;
`go test -race` requires CGO enabled and a working C compiler.
If Go is installed at `/usr/local/go/bin` but missing from PATH, add that directory
to PATH (the justfile already does this).

| Task | With just | Without just |
| --- | --- | --- |
| Check Go formatting | `just fmt` | `gofmt -l .` (must print nothing) |
| Static analysis | `just vet` | `go vet ./...` |
| Tests | `just test` | `go test ./...` |
| Race tests | `just race` | `CGO_ENABLED=1 go test -race ./...` |
| Gateway binary | `just build` (also builds inspector) | `CGO_ENABLED=0 go build -o bin/gateway ./cmd/gateway` |
| Inspector binary | `just build` | `CGO_ENABLED=0 go build -o bin/inspect-mcp ./cmd/inspect-mcp` |
| Isolated mock gateway | `just run-test` | `bash scripts/run-test.sh` |
| Reseed mock captures | `just run-test-seed` | `bash scripts/run-test.sh seed` |

Format changed Go files with `gofmt -w <changed-files>`; `just fix` formats the whole
repository. Bare `just` runs formatting checks, vet, build, and tests.

The mock workflow needs Bash, Go, Python 3, and curl. It builds its own binaries,
allocates ports, and stores configuration and dummy captures under
`.run-test/<branch>/` in this worktree. Use the URL it prints. It can also bind a
detected Tailscale address, exposing the test UI/API to that tailnet. It runs in the
foreground; Ctrl-C stops it. No provider credentials are needed.

## Implementation invariants

- Preserve alias routing, provider API translation, streaming behavior, and capture
  fidelity. Check the corresponding config, gateway, and store tests before changing them.
- Preserve bind restrictions, Host/Origin checks, and credential redaction. The UI/API
  is unauthenticated and intended for local or trusted tailnet use.
- UI/API configuration edits rewrite the configured TOML file and apply without a
  restart. Never point development mutations at the live configuration by accident.
- API keys and ChatGPT OAuth credentials belong in environment variables or the
  encrypted secrets store, never TOML or source. A generated master key must be saved
  and supplied on subsequent starts to reopen the encrypted store.
- `web/index.html` is the whole dashboard, with no frontend build step. It is served
  from the working directory when present, otherwise from the embedded build copy.
- Keep production builds compatible with `CGO_ENABLED=0`.

## Verification before finishing

For Go changes, format changed files, check formatting, run `go vet ./...`, and run
`go test ./...`. Run race tests for changes to shared state, locking, goroutines, or
request lifecycle behavior; CI runs them for every PR. Build affected commands when
changing entry points or build/embedding behavior. Add regression coverage for changed
behavior where it adds value.

For dashboard changes, exercise the affected flow against the isolated mock gateway;
check browser errors and the relevant API behavior. For documentation-only changes,
verify paths, commands, and claims against the source; Go tests are unnecessary.

Review the final diff for unrelated changes and sensitive/generated files. Report what
changed, which checks passed, and any checks that could not run with the reason. Do not
claim verification that was not performed.
