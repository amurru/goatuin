# goatuin - requirements brief

Status: decisions confirmed with the operator. This is input to Engineering Planning, not a blueprint.

## 1. Goal

A Go reimplementation of the Atuin AI server: a single static binary that is a drop-in
replacement for `atuinsh/atuin-ai`'s Elixir server, backed by OpenAI-compatible and
OpenAI Responses upstreams, plus an embedded web management interface.

The original is three things:

| Component | Language | Where | What matters |
|---|---|---|---|
| `client/` | Rust | `atuinsh/atuin-ai` | The `atuin-ai` TUI. Defines the wire contract. |
| `server/` | Elixir (Plug + Bandit) | `atuinsh/atuin-ai`, `server/` | ~150 LOC of routing, TOML config, bearer auth. |
| engine | Gleam | `atuinsh/atuin-ai-core`, tag `v0.4.0` | Prompt, tools, provider adapters, SSE encoding, tool loop, safety. |

Parity target is the **standalone** deployment path of the engine (the Elixir server's
`Instance` composition: stateless, no limits, no recording, inline tool results, no billing).

Source of truth for behavior, in priority order:

1. `atuinsh/atuin-ai-core` @ `v0.4.0` (Gleam sources, tests, fixtures)
2. `atuinsh/atuin-ai` @ `main` (Elixir router/config/tests, Rust client)
3. This brief

Reference files to read, not guess:

- `server/lib/atuin_ai/server/{router,config,instance,state,application}.ex`, `server/config.example.toml`, `server/test/atuin_ai_server_test.exs`
- `client/src/{stream,models,context,session,settings}.rs`, `client/src/fsm/mod.rs`, `client/src/tui/state.rs`, `client/src/context_window.rs`
- core: `src/atuin_ai_core/http/{controller,request,streaming,driver,web_tools,web_transport}.gleam`, `engine/{loop,stream,turn}.gleam`, `domain/{prompt,tools,capabilities,config,safety,usage,models,upgrades}.gleam`, `llm/{openai_compat,openai_compat/stream,openai_endpoint}.gleam`, `json_schema.gleam`
- core tests and `test/fixtures/openrouter/**` captures

## 2. Confirmed decisions

| Topic | Decision |
|---|---|
| Fidelity | Full behavioral parity: system prompt, tool schemas, capability gating, skills injection, safety scan, usage shape. Not just wire-compatible. |
| Legacy request shapes | Keep. Union top-level `capabilities` with `config.capabilities`; normalize top-level assistant `tool_calls` into `tool_use` blocks. |
| Client surfaces | `read_file`, `edit_file`, `write_file`, `execute_shell_command`, `atuin_history`, `atuin_output`, `load_skill`, `suggest_command`/`invocations`. All executed client-side; server only emits `tool_call` and consumes results in later turns. |
| Server-side tools | `web_search` (Brave) and `web_scrape` (Firecrawl), enabled per configured key, same prompt registration order. |
| `credits` | Omit always. No billing backend. Usage object emitted in full. |
| Upstreams | OpenAI-compatible `/v1/chat/completions` and OpenAI `/v1/responses`, selected per model. |
| Config | Enhanced: TOML stays source of truth; per-model provider overrides; SIGHUP hot reload; atomic write from UI. |
| DB | SQLite only in v1 (pure Go, no cgo) behind a repository interface. Stores UI users, UI sessions, request/turn log, usage events, playground conversations. |
| DB is not config | TOML remains authoritative for server/model/auth config. |
| CLI auth | Unchanged: optional `Authorization: Bearer $AUTH_TOKEN`. Timing-safe compare. DB users are UI-only. |
| UI auth | DB users, Argon2id, HttpOnly session cookie, CSRF protection. |
| Web UI | Dashboard + model catalog, request/turn inspector, config editor with validation + atomic write + reload, browser chat playground with persisted sessions, usage metrics/charts. |
| Deployment | Multi-stage Dockerfile (no cgo), docker-compose with config mount + healthcheck, GHCR multi-arch images, cross-compiled binaries on GitHub releases with checksums. |
| Tests | Unit/integration only. No Docker or Elixir in CI. No capture from the original server; expectations derive from ported Gleam tests and source. |
| Keepalive | SSE `: keepalive` comment every ~15s while awaiting upstream. Documented as a goatuin improvement. |
| Deps | Stdlib plus small stable libs. No framework, no cgo. |
| Module | `github.com/amurru/goatuin`, binary `goatuin`, Apache-2.0, NOTICE crediting atuinsh for ported prompt/tool text. |

## 3. Wire contract (must match)

### 3.1 `GET /api/cli/models`

```
{"default":"<alias>","models":[{"alias":"...","name":"...","description":"..."}]}
```

All catalog entries in the standalone path are visible. Unknown route: `404` with
`{"error":"not_found","message":"No such route"}`.

### 3.2 `POST /api/cli/chat`

Request (all top-level keys optional except a non-empty `messages`):

```json
{
  "messages": [ {"role":"user","content":"..."},
                {"role":"assistant","content":[{"type":"text","text":"..."},
                                               {"type":"tool_use","id":"...","name":"...","input":{}}]},
                {"role":"user","content":[{"type":"tool_result","tool_use_id":"...","content":"...","is_error":false}]} ],
  "context": {"os":"linux","shell":"zsh","pwd":"/x","distro":"...","last_command":"..."},
  "config": {"capabilities":["client_invocations","client_v1_read_file"],
             "run_preference":"auto|suggest|run",
             "model":"<alias>",
             "prompt_fn":"default|concise",
             "user_contexts":[{"file_path":"...","content":"..."}],
             "skills":[{"name":"...","description":"..."}],
             "skills_overflow":"..."},
  "invocation_id": "<uuid>",
  "session_id": "<uuid, optional>"
}
```

Rules:

- `session_id` absent/empty -> generate UUIDv7; present but not a UUID -> `400 invalid_request`
  ("Invalid session_id format - must be a valid UUID").
- `messages` missing/empty -> `400 invalid_request`.
- Estimated tokens (`len(chars)/4`, tool input counted as JSON, remote results by
  `content_length`) > 180000 -> `400 conversation_too_large`.
- Unknown model alias decays to default (not an error). Unknown `run_preference` -> auto.
  Unknown `prompt_fn` -> none. Malformed config decays to defaults.
- Legacy top-level `capabilities` unioned with nested list.
- Legacy assistant `tool_calls` array normalized to `tool_use` blocks; content string becomes
  a leading text block.
- `tool_result` with `remote:true` is hydrated via stored results; the standalone store always
  declines, so all results are inline. Still decode the remote shape.

Response:

```
content-type: text/event-stream
cache-control: no-cache
x-accel-buffering: no
x-atuin-ai-session-id: <uuid>
```

Ordered events:

```
event: status
data: {"state":"processing"}

event: text
data: {"content":"..."}

event: tool_call
data: {"id":"...","name":"...","input":{...}}   // suggest_command input passes safety escalation

event: tool_result                             // server-side tools only
data: {"tool_use_id":"...","content":"...","is_error":false}
      // or {"tool_use_id":"...","remote":true,"content_length":N,"is_error":false}

event: done
data: {"session_id":"...","usage":{"input_tokens":N,"output_tokens":N,"total_tokens":N,
       "cached_tokens":N,"cache_creation_tokens":N,"input_cost":null,"output_cost":null,
       "total_cost":null,"provider_cost":null}}

event: error
data: {"message":"...","code":"llm_rate_limit|llm_unavailable|generation_failed|upstream_error|internal_error"}
```

Client-visible error messages are generic; upstream status/body is operator-only (logs).
Client enforces a 60s stream inactivity deadline, hence keepalives.

Client sends `User-Agent: atuin/<atuin version> atuin-ai/<client version>`. The server parses
the `atuin/<version>` token and tailors the system prompt to that release. No token means
"unknown/outdated Atuin" wording.

### 3.3 Multi-turn behavior

Fully stateless per HTTP request. After executing client-side tools, the client rebuilds the
whole conversation and POSTs again with the same `session_id` (a continuation turn). No
server-side session storage for the CLI path.

## 4. Engine behavior to port

1. System prompt (`domain/prompt.gleam`, 21KB): base prompt, `concise` variant, capability
   sections, user contexts, skills summary + overflow, version tailoring, run preference,
   date. Byte-identical output is required; port the tests.
2. Tool definitions (`domain/tools.gleam`, 17KB): JSON schemas and descriptions per
   capability, stable ordering, `suggest_command` semantics.
3. Provider adapters: `llm/openai_compat*` (~29KB) and (new) Responses API. Message
   conversion, parallel tool calls, tool-call argument deltas, reasoning, usage extraction,
   finish reasons, error classification.
4. Tool loop (`engine/loop.gleam`): server-side tool execution, iteration cap, event
   emission, partial usage, failure handling.
5. Safety (`domain/safety.gleam`): keyword scan, danger escalation to high, `[Server Warning]`
   notes appended.
6. Usage normalization (`domain/usage.gleam`): field mapping and defaults per provider.
7. Upgrades/version prompt behavior (`domain/upgrades.gleam`) as used by the standalone path.

The Go port must include Go tests that mirror the Gleam test cases and expected strings.

## 5. goatuin additions (not in the original)

- `GET /healthz`, `GET /readyz`, `GET /metrics` (Prometheus text, hand-rolled).
- SSE keepalive comments.
- Per-model overrides: base URL, API key (string/env/cmd), protocol, temperature,
  max_tokens/reasoning, timeout, extra body/headers.
- SIGHUP reload: validated config swap without dropping in-flight turns.
- Structured logging (`log/slog`), levels, request timing, secret redaction.
- Upstream retry/backoff for 429/5xx before first byte; explicit idle timeout mid-stream.
- Web management interface at a configured prefix (default `/admin`):
  - Dashboard: version, uptime, loaded config (secrets redacted), model catalog with resolved
    protocol/base URL, reachability.
  - Request/turn inspector: ring buffer + DB, session id, model, latency/TTFT, usage, error
    code, truncated redacted payloads.
  - Config editor: validate, atomic write, reload; never rewrite comments or unknown keys;
    secrets editable only as env/cmd references.
  - Chat playground: same `/api/cli/chat` protocol internally, persisted conversations,
    no client capabilities by default.
  - Usage metrics: per-model token/cost counters over time + charts.

## 6. Non-goals for v1

- Billing, credits, subscriptions, per-user quotas.
- Hosted multi-tenancy, rate limits by plan, analytics export.
- Postgres or any non-SQLite driver (interface must allow it later).
- Anthropic-native, OpenRouter-specific, Fireworks-specific adapters beyond what an
  OpenAI-compatible endpoint already gives.
- cgo, dynamic linking, or runtime dependency on Elixir/Gleam.
- Differential testing against the original server in CI.

## 7. Defaults the plan may refine

- Go 1.25, `net/http` with method-pattern `ServeMux`.
- Proposed deps: `modernc.org/sqlite`, `github.com/pelletier/go-toml/v2`, `github.com/google/uuid`,
  `golang.org/x/crypto` (argon2), `golang.org/x/sync`. Nothing else without justification.
- Layout: `cmd/goatuin`, `internal/{config,protocol,prompt,tools,provider,engine,httpapi,admin,store,observability}`.
- Retention: request log 10,000 rows or 30 days; usage events aggregated daily, raw kept 90 days.
- Default paths: `/etc/goatuin/config.toml` in the image, `/data/goatuin.db`, overridable.

## 8. Security constraints to design in, not bolt on

- Bearer comparison constant-time; never log tokens.
- Argon2id password hashing; session cookies `HttpOnly`, `SameSite=Lax`, `Secure` when TLS.
- CSRF tokens on all state-changing admin routes.
- No secret values in admin JSON; redact as `set|unset` or `env:VAR`.
- Config editor writes are atomic (temp + rename), validated, and size-bounded.
- SSRF considerations for `web_scrape`/`web_search` and per-model base URLs: decide and
  document whether private/link-local destinations are blocked (original does not block).
- Upstream error bodies stay out of client responses.
- Admin HTML escaped by construction; no inline untrusted HTML.
