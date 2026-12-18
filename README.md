<p align="center">
  <img src="assets/goatuin.png" alt="goatuin mascot: a green goat carrying a blue gem" width="240">
</p>

<h1 align="center">goatuin</h1>

<p align="center">
  A Go port of the Atuin AI server and its shell agent: a single static
  server binary that speaks the <code>atuin-ai</code> client protocol, plus
  the <code>atuin-ai</code> client itself, with an embedded web management
  interface.
</p>

**Status: P4 live - v1 complete, plus the completed `atuin-ai` client port
(C0-C6).** The protocol core, the live server and engine completion,
persistence, the admin UI, and packaging are implemented, reviewed, and
tested end to end. The client half - the shell agent Atuin removed from its
CLI in 18.25 - is ported too: the inline TUI, the six client tools behind
permission rules, history search, skills, session resume and the shell
widgets, with a pty-driven end-to-end test. The server was validated against
the real Atuin client of its day (`atuin ai inline --api-endpoint
http://localhost:8080` in Atuin 18.24; the agent is now the standalone
`atuin-ai`), streaming turns from a local Ollama model through goatuin.
Multiturn continuation, safety escalation, hostile-stream robustness, fixture
replay, the Responses adapter, live web tools, SQLite storage, admin
authentication with dashboard/inspector/config editor/playground, `/metrics`
(admin-session-gated), and the container/release pipeline (Dockerfile,
compose, multi-arch GHCR images, linux binaries for both executables) are
shipped.

## Credit

goatuin is a clean-room behavioral port of the [Atuin](https://atuin.sh) AI
server and its shell agent. The system prompt text, tool definitions and
schemas, wire protocol, routing, and configuration shape are derived from the
original work:

- [`atuinsh/atuin-ai-core@v0.4.0`](https://github.com/atuinsh/atuin-ai-core) -
  the Gleam engine: prompt, tools, capabilities, engine FSMs, provider
  encoding, and the recorded OpenRouter fixtures (copied verbatim as the
  decoder oracle).
- [`atuinsh/atuin-ai`](https://github.com/atuinsh/atuin-ai) - the Elixir
  server (routes, TOML shape, boot validation) and the Rust client, which is
  the shell agent ported to Go here (see `docs/CLIENT.md`).

Upstream copyright and license terms are retained; see [`NOTICE`](NOTICE).
goatuin itself is Apache-2.0 ([`LICENSE`](LICENSE)). Where the reference is
unsafe, goatuin hardens by default and documents the divergence - see
[Go additions](#go-additions-over-the-reference) and
[`docs/adr/0002-safe-by-default-over-parity.md`](docs/adr/0002-safe-by-default-over-parity.md).

**Parity scope.** goatuin is proven equivalent to the *transcribed upstream sources*
- the ported Gleam behavior plus the recorded fixtures replayed in
tests - **not differentially tested against the running original**. The
`/v1/responses` adapter is *documented-shape conformance* (the reference has
no such adapter and no captures exist), and the web tools have
*canned-fixture coverage* (live Brave/Firecrawl drift is out of scope). The
client port uses the same labels, with its own divergences listed in the same
document. The
labels are defined in [`docs/COMPATIBILITY.md`](docs/COMPATIBILITY.md).

## Quickstart

You need an OpenAI-compatible upstream. Local Ollama works with no API key:

```sh
ollama pull qwen2.5:7b
```

Build and configure goatuin:

```sh
go build -o ./goatuin ./cmd/goatuin
```

```toml
# goatuin.toml
port = 8080
endpoint = "http://127.0.0.1:11434/v1"
default_model = "local"

[[models]]
alias = "local"
name = "Local Ollama"
description = "Ollama qwen2.5"
model = "qwen2.5:7b"
```

Run it (keep this terminal open), then point the client at it:

```sh
./goatuin -config goatuin.toml
curl -s http://localhost:8080/healthz            # -> ok
atuin-ai inline --api-endpoint http://localhost:8080
```

The old `atuin ai` subcommand was removed from Atuin in 18.25; `atuin-ai` is
the standalone agent (built from this tree below, or upstream's Rust client).

Or make it permanent in `~/.atuin/ai.toml` (top-level keys, no header; the
legacy `~/.config/atuin/ai.toml` is also read when it exists):

```toml
endpoint = "http://localhost:8080"
```

For a hosted upstream, set `endpoint` and `api_key` (inline, `{ env = ... }`,
or `{ cmd = ... }`) in the server config instead. Full key reference:
[`docs/CONFIG.md`](docs/CONFIG.md).

The agent also builds from this tree as its own binary:

```sh
make build-client                                  # bin/atuin-ai
atuin-ai inline --api-endpoint http://localhost:8080
```

`atuin-ai` is the shell agent Atuin removed from its CLI in 18.25, ported
from the standalone Rust client. Configure it in `~/.atuin/ai.toml`:

```toml
endpoint = "http://localhost:8080"
```

See [`docs/CLIENT.md`](docs/CLIENT.md) for the full client guide (shell
widgets, permissions, skills, sessions, and the differences from upstream).

Or run the server in a container - the compose example config is a minimal valid file
(edit its `endpoint` for your engine; see [`docs/DEPLOYMENT.md`](docs/DEPLOYMENT.md)
for volumes, admin bootstrap, and the GHCR image):

```sh
cp compose.config.example.toml config.toml
docker compose up -d                              # build locally
# or start from the published image (no source tree needed):
docker compose -f docker-compose.ghcr.yml up -d
curl -s http://127.0.0.1:8080/healthz
```

## What works today (server: P0-P4; client: C0-C6)

- **Wire parity** - chat turns, tool calls/results, streaming SSE, session
  IDs, capabilities, model catalog, and the complete pre-stream error table,
  byte-checked against goldens and recorded fixtures; 11 fixture files
  across 7 scenarios replay without structural failure (P2-04).
- **Live server** - `goatuin -config <toml>` boots and serves: TOML config
  with per-model overrides, inline/env/cmd secrets, CLI bearer auth, health
  probes (`/healthz`, `/readyz`), and graceful shutdown.
- **Turn engine** - goroutine driver over the ported loop FSM: parallel
  server tools, per-model timeouts/retries, 60s inactivity watchdog, TTFT and
  usage observations, disconnect drain; multiturn continuation and
  hostile-stream robustness covered e2e (P2-06/P2-07).
- **Upstream adapters** - chat-completions plus `/v1/responses` (per-model
  `protocol` field, same `/api/cli/chat` route; `store: false` explicit,
  `previous_response_id` never sent; documented-shape conformance, R3).
- **Live web tools** - `web_search`/`web_scrape` registered per configured
  key and executed over the live HTTP transport (P2-03); DEV-6 caps enforced
  before any outbound call.
- **Observability** - `/metrics` Prometheus exposition (admin-session-gated:
  unauthenticated scrapes get 302 to `/admin/login`; P3 admin sessions supply
  the allow-checker; ADR 0012), plus `-dump-prompt` and structured slog with a shared secret
  scrubber on every record.
- **Mechanical guardrails** - `net/http` allowlist and exec-confinement
  checks run under plain `go test` and `make lint`.
- **Shell agent (`atuin-ai`)** - the second binary: the inline TUI and a
  `--plain` line mode, the six client tools gated by `permissions.ai.toml`
  rule files, read-only Atuin history search, skills with `$ARGUMENTS` and
  `!`command`` interpolation, session resume with branch metadata,
  zsh/bash/fish `?` widgets, daily-rotating private logs, and pty-driven
  end-to-end tests. See [`docs/CLIENT.md`](docs/CLIENT.md).
- **Packaging and release** - multi-stage static Dockerfile (scratch,
  non-root, no shell, healthcheck helper), docker-compose with an optional
  Ollama profile, CI (vet/test/race/lint/changelog/build of both binaries),
  and tag releases: linux amd64/arm64 binaries for `goatuin` and `atuin-ai`
  with sha256 checksums, a multi-arch GHCR image, and release notes generated
  from the CHANGELOG (D23, P4).

## Go additions over the reference

These are deliberate, documented, and tested - not parity gaps:

| Addition | State |
|---|---|
| SSE keepalives (`: keepalive`) for proxy idle timeouts | ✅ shipped (P1-07) |
| Pre-stream retry (429/5xx + backoff + `Retry-After`) | ✅ shipped (P1-08) |
| Dial-time egress guard (resolve → validate → pin → re-check) | ✅ shipped (P1-12, ADR 0009) |
| Hardened advisory safety scanner (6 detection classes) | ✅ shipped (P0-06, DEV-1) |
| Link-local/metadata endpoint rejection at config time | ✅ shipped (P0-18, DEV-2) |
| Opt-in concise prompt flag (`prompt_fn`) | ✅ shipped (D18) |
| Per-model `temperature` / `max_tokens` applied to the wire | ✅ shipped (review H2) |
| Mechanical package-boundary + exec-confinement checks | ✅ shipped (P1-13/14, ADR 0010) |
| Fault-isolated turn recorder seam (inspector-ready events) | ✅ shipped (P1-05, 3.11) |
| `/v1/responses` protocol adapter | ✅ shipped (P2-01/P2-02, ADR 0011; documented-shape conformance) |
| Live Brave/Firecrawl web-tool transport | ✅ shipped (P2-03; canned-fixture shaping + fake-server transport e2e) |
| Configurable `web_search` provider (brave/firecrawl/searxng/exa/tavily/duckduckgo, smart discovery) | ✅ shipped |
| Multiturn continuation + safety-escalation e2e | ✅ shipped (P2-06) |
| Hostile-stream robustness e2e | ✅ shipped (P2-07) |
| Fixture replay integration (11 files / 7 scenarios) | ✅ shipped (P2-04) |
| Admin UI (dashboard, inspector, config editor, playground) | ✅ shipped (P3-03..P3-10, ADRs 0013..0016) |
| SQLite store + retention | ✅ shipped (P3-01/P3-02, ADR 0016) |
| `/metrics` (admin-session-only) | ✅ shipped, fully unlocked by P3 admin sessions (P2-05 deny by default, ADR 0012) |
| Docker Compose + multi-arch releases | ✅ shipped (P4, D23) |

Keepalives exist because a turn's only timeouts are the engine's 60s
inactivity watchdog and proxy idle timeouts - the client protocol has no
client-side deadline, so a long tool round would otherwise trip an idle proxy.

Known divergences from the reference (16 MiB/400 body cap, models key order,
no 405s, decode-error wording) are labeled in
[`docs/COMPATIBILITY.md`](docs/COMPATIBILITY.md) and pinned by tests - never
silent.

## Security notes

Short version; the full trust model, audit scope, and deviation register are
in [`docs/SECURITY.md`](docs/SECURITY.md).

- **Auth.** `/api/cli/*` takes an optional CLI bearer token (`auth_token`;
  empty leaves the surface open). The admin UI has its own accounts -
  Argon2id passwords, HttpOnly session cookie, CSRF tokens, per-IP and
  per-(IP, username) login limits, 4 KiB login body cap. `/metrics` is
  admin-session-gated by default: there is no open-by-default residual and no
  configuration caveat.
- **Secrets.** `api_key`, `auth_token`, and the web-tool keys may be inline,
  `{ env = ... }`, or `{ cmd = ... }`; one shared scrubber redacts them from
  logs, the inspector, the dashboard, and config-editor warnings.
- **SSRF.** Endpoints are validated at config time and re-checked at dial
  time; link-local and cloud-metadata addresses are rejected while loopback
  and RFC1918 stay allowed (D14, DEV-2). Upstream error bodies are redacted
  before they reach the client.
- **Admin trust.** An admin session can edit the config and spend upstream
  tokens on any catalog model through the playground.
- **Memory and drain.** A turn accumulates its full response text in memory -
  parity forbids capping it - so set a per-model `max_tokens` for long-running
  deployments. A disconnected turn drains for up to 300 seconds.

## Documentation

- [`docs/PROTOCOL.md`](docs/PROTOCOL.md) - wire contract: routes, shapes, SSE
  frames, error codes, keepalives, retry policy.
- [`docs/COMPATIBILITY.md`](docs/COMPATIBILITY.md) - parity labels, known
  divergences, tolerance policy.
- [`docs/SECURITY.md`](docs/SECURITY.md) - trust model, deviation register,
  scanner bypass classes, SSRF policy, secret handling, execution-safety
  policy with the container recipe.
- [`docs/CONFIG.md`](docs/CONFIG.md) - every configuration key.
- [`docs/ADMIN.md`](docs/ADMIN.md) - admin operator guide: bootstrap,
  sessions/CSRF, dashboard, inspector, config editor, playground, usage.
- [`docs/CLIENT.md`](docs/CLIENT.md) - the `atuin-ai` shell agent: build,
  configuration, TUI keys, permissions, skills, sessions, upstream
  differences.
- [`docs/DEPLOYMENT.md`](docs/DEPLOYMENT.md) - Docker/compose quickstart,
  GHCR image, release binaries and procedure, upgrade/migration, health.

Architecture decision records:

- [`docs/adr/0001`](docs/adr/0001-record-architecture-decisions.md),
  [`0002`](docs/adr/0002-safe-by-default-over-parity.md) (D26/DEV-1),
  [`0003`](docs/adr/0003-sse-encoder-boundary.md) (D27),
  [`0004`](docs/adr/0004-grapheme-cluster-semantics.md) (D28),
  [`0005`](docs/adr/0005-concise-prompt-flag.md) (D18),
  [`0006`](docs/adr/0006-wire-contract-parity-stance.md),
  [`0007`](docs/adr/0007-link-local-metadata-ssrf-policy.md) (DEV-2),
  [`0008`](docs/adr/0008-web-tool-transport-boundary.md),
  [`0009`](docs/adr/0009-dial-time-egress-guard.md) (D30),
  [`0010`](docs/adr/0010-mechanical-package-boundaries.md),
  [`0011`](docs/adr/0011-responses-adapter-layout.md) (P2-01/P2-02),
  [`0012`](docs/adr/0012-metrics-deny-by-default.md) (P2-05),
  [`0013`](docs/adr/0013-admin-session-csrf-model.md) (P3-03/P3-04),
  [`0014`](docs/adr/0014-inspector-bounded-queue.md) (P3-06),
  [`0015`](docs/adr/0015-config-editor-mask-restore.md) (P3-07),
  [`0016`](docs/adr/0016-noopstore-mode.md) (P3-01/P3-02),
  [`0017`](docs/adr/0017-client-port-module-layout.md) (client port),
  [`0018`](docs/adr/0018-tui-stack.md) (TUI stack),
  [`0019`](docs/adr/0019-shell-parser-for-permissions.md) (shell parser),
  [`0020`](docs/adr/0020-client-process-execution.md) (client execution)

Planning and review:

- [`docs/BRIEF.md`](docs/BRIEF.md), [`docs/BLUEPRINT.md`](docs/BLUEPRINT.md)
- [`reviews/P0-code-review.md`](reviews/P0-code-review.md),
  [`reviews/P0-fix-review.md`](reviews/P0-fix-review.md),
  [`reviews/P0-qa-report.md`](reviews/P0-qa-report.md),
  [`reviews/P1-code-review.md`](reviews/P1-code-review.md),
  [`reviews/P1-fix-review.md`](reviews/P1-fix-review.md),
  [`reviews/P1-qa-report.md`](reviews/P1-qa-report.md),
  [`reviews/P2-code-review.md`](reviews/P2-code-review.md),
  [`reviews/P2-fix-review.md`](reviews/P2-fix-review.md),
  [`reviews/P2-qa-report.md`](reviews/P2-qa-report.md),
  [`reviews/P3-code-review.md`](reviews/P3-code-review.md),
  [`reviews/P3-fix-review.md`](reviews/P3-fix-review.md),
  [`reviews/P3-qa-report.md`](reviews/P3-qa-report.md)

## Development

```sh
make build            # CGO_ENABLED=0 build of ./cmd/goatuin into bin/goatuin
make build-client     # CGO_ENABLED=0 build of ./cmd/atuin-ai into bin/atuin-ai
make test             # go test ./...
make lint             # changelog + check-exec + check-boundary + gofmt + go vet
```

`goatuin -dump-prompt <request.json>` prints the system prompt and
turn-context block for a request file, byte-identical to the prompt goldens.

## License

Apache-2.0. See [`LICENSE`](LICENSE) and [`NOTICE`](NOTICE) for attribution to
`atuinsh/atuin-ai-core@v0.4.0` and `atuinsh/atuin-ai`.
