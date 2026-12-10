<p align="center">
  <img src="assets/goatuin.png" alt="goatuin mascot: a green goat carrying a blue gem" width="240">
</p>

<h1 align="center">goatuin</h1>

<p align="center">
  A Go port of the Atuin AI server: a single static binary that speaks the
  <code>atuin-ai</code> client protocol, with an embedded web management
  interface on the roadmap.
</p>

**Status: P3 live.** The protocol core, the live server and engine
completion, persistence, the admin UI, and usage charts are implemented,
reviewed, and tested end to end — including
against the real `atuin` CLI (`atuin ai inline --api-endpoint
http://localhost:8080` streams turns from a local Ollama model through
goatuin). Multiturn continuation, safety escalation, hostile-stream
robustness, fixture replay, the Responses adapter, live web tools,
SQLite storage, admin authentication with dashboard/inspector/config
editor/playground, and `/metrics` (admin-session-gated) are shipped.
Packaging is the later phase (see [Roadmap](#roadmap)).

## Credit

goatuin is a clean-room behavioral port of the [Atuin](https://atuin.sh) AI
server. The system prompt text, tool definitions and schemas, wire protocol,
routing, and configuration shape are derived from the original work:

- [`atuinsh/atuin-ai-core@v0.4.0`](https://github.com/atuinsh/atuin-ai-core) —
  the Gleam engine: prompt, tools, capabilities, engine FSMs, provider
  encoding, and the recorded OpenRouter fixtures (copied verbatim as the
  decoder oracle).
- [`atuinsh/atuin-ai`](https://github.com/atuinsh/atuin-ai) — the Elixir
  server (routes, TOML shape, boot validation) and the Rust client wire
  consumption.

Upstream copyright and license terms are retained; see [`NOTICE`](NOTICE).
goatuin itself is Apache-2.0 ([`LICENSE`](LICENSE)). Where the reference is
unsafe, goatuin hardens by default and documents the divergence — see
[Go additions](#go-additions-over-the-reference) and
[`docs/adr/0002-safe-by-default-over-parity.md`](docs/adr/0002-safe-by-default-over-parity.md).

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
atuin ai inline --api-endpoint http://localhost:8080
```

Or make it permanent in `~/.config/atuin/ai.toml` (top-level keys, no header):

```toml
endpoint = "http://localhost:8080"
```

For a hosted upstream, set `endpoint` and `api_key` (inline, `{ env = ... }`,
or `{ cmd = ... }`) in the server config instead. Full key reference:
[`docs/CONFIG.md`](docs/CONFIG.md).

## What works today (shipped: P0 + P1 + P2 + P3)

- **Wire parity** — chat turns, tool calls/results, streaming SSE, session
  IDs, capabilities, model catalog, and the complete pre-stream error table,
  byte-checked against goldens and recorded fixtures; 11 fixture files
  across 7 scenarios replay without structural failure (P2-04).
- **Live server** — `goatuin -config <toml>` boots and serves: TOML config
  with per-model overrides, inline/env/cmd secrets, CLI bearer auth, health
  probes (`/healthz`, `/readyz`), and graceful shutdown.
- **Turn engine** — goroutine driver over the ported loop FSM: parallel
  server tools, per-model timeouts/retries, 60s inactivity watchdog, TTFT and
  usage observations, disconnect drain; multiturn continuation and
  hostile-stream robustness covered e2e (P2-06/P2-07).
- **Upstream adapters** — chat-completions plus `/v1/responses` (per-model
  `protocol` field, same `/api/cli/chat` route; `store: false` explicit,
  `previous_response_id` never sent; documented-shape conformance, R3).
- **Live web tools** — `web_search`/`web_scrape` registered per configured
  key and executed over the live HTTP transport (P2-03); DEV-6 caps enforced
  before any outbound call.
- **Observability** — `/metrics` Prometheus exposition (admin-session-gated:
  unauthenticated scrapes get 302 to `/admin/login`; P3 admin sessions supply
  the allow-checker; ADR 0012), plus `-dump-prompt` and structured slog with a shared secret
  scrubber on every record.
- **Mechanical guardrails** — `net/http` allowlist and exec-confinement
  checks run under plain `go test` and `make lint`.

## Go additions over the reference

These are deliberate, documented, and tested — not parity gaps:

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
| Multiturn continuation + safety-escalation e2e | ✅ shipped (P2-06) |
| Hostile-stream robustness e2e | ✅ shipped (P2-07) |
| Fixture replay integration (11 files / 7 scenarios) | ✅ shipped (P2-04) |
| Admin UI (dashboard, inspector, config editor, playground) | ✅ shipped (P3-03..P3-10, ADRs 0013..0016) |
| SQLite store + retention | ✅ shipped (P3-01/P3-02, ADR 0016) |
| `/metrics` (admin-session-only) | ✅ shipped, fully unlocked by P3 admin sessions (P2-05 deny by default, ADR 0012) |
| Docker Compose + multi-arch releases | 🔲 P4 |

Known divergences from the reference (16 MiB/400 body cap, models key order,
no 405s, decode-error wording) are labeled in
[`docs/COMPATIBILITY.md`](docs/COMPATIBILITY.md) and pinned by tests — never
silent.

## Documentation

- [`docs/PROTOCOL.md`](docs/PROTOCOL.md) — wire contract: routes, shapes, SSE
  frames, error codes, keepalives, retry policy.
- [`docs/COMPATIBILITY.md`](docs/COMPATIBILITY.md) — parity labels, known
  divergences, tolerance policy.
- [`docs/SECURITY.md`](docs/SECURITY.md) — trust model, deviation register,
  scanner bypass classes, SSRF policy, secret handling, execution-safety
  policy with the container recipe.
- [`docs/CONFIG.md`](docs/CONFIG.md) — every configuration key.
- [`docs/ADMIN.md`](docs/ADMIN.md) / [`docs/DEPLOYMENT.md`](docs/DEPLOYMENT.md)
  — admin operator guide (P3 live) / deployment and packaging
  (P4 stub, marked as such).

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
  [`0016`](docs/adr/0016-noopstore-mode.md) (P3-01/P3-02)

Planning and review:

- [`docs/BRIEF.md`](docs/BRIEF.md), [`docs/BLUEPRINT.md`](docs/BLUEPRINT.md)
- [`reviews/P0-code-review.md`](reviews/P0-code-review.md),
  [`reviews/P0-fix-review.md`](reviews/P0-fix-review.md),
  [`reviews/P0-qa-report.md`](reviews/P0-qa-report.md),
  [`reviews/P1-code-review.md`](reviews/P1-code-review.md),
  [`reviews/P1-fix-review.md`](reviews/P1-fix-review.md),
  [`reviews/P1-qa-report.md`](reviews/P1-qa-report.md)

## Development

```sh
make build            # CGO_ENABLED=0 build of ./cmd/goatuin into bin/goatuin
make test             # go test ./...
make lint             # changelog + check-exec + check-boundary + gofmt + go vet
```

`goatuin -dump-prompt <request.json>` prints the system prompt and
turn-context block for a request file, byte-identical to the prompt goldens.

## License

Apache-2.0. See [`LICENSE`](LICENSE) and [`NOTICE`](NOTICE) for attribution to
`atuinsh/atuin-ai-core@v0.4.0` and `atuinsh/atuin-ai`.
