# Wire Protocol

Status: **P4 live (v1).** The server shell (`internal/httpapi`),
controller (`ServeChat`), goroutine driver, keepalive policy, retry policy,
health probes, the end-to-end suite, the `/v1/responses` upstream adapter
(P2-01/P2-02), live web-tool transport (P2-03), fixture replay integration
(P2-04), `/metrics` (P2-05, unlocked by P3 admin sessions), and the multiturn/robustness e2e suites
(P2-06/P2-07) are implemented. Everything on this page is active behavior,
pinned by tests. P3 added no wire-visible change to the CLI contract; the
admin surface lives under its own prefix and the inspector only labels
stored rows.

The protocol is the `atuin-ai-core` v0.4.0 standalone contract consumed by the
`atuin-ai` client. See `docs/COMPATIBILITY.md` for the supported version and
the parity labels.

## Endpoints

| Method | Path | Purpose | Status |
|---|---|---|---|
| `POST` | `/api/cli/chat` | Chat turn, SSE response | Live (P1-05/P1-06) |
| `GET` | `/api/cli/models` | Model catalog | Live (P1-04) |
| `GET` | `/healthz` | Liveness, unauthenticated | Live (P1-10) |
| `GET` | `/readyz` | Readiness, unauthenticated | Live (P1-10) |
| `GET` | `/metrics` | Prometheus exposition, admin-session-only | Live (P2-05) |
| any | admin prefix (default `/admin`) | Management UI | Live (P3-04) |

Route constants live in `internal/httpapi/server.go`
(`RouteChat`, `RouteModels`, `RouteHealthz`, `RouteReadyz`, `RouteMetrics`).
P2-05 mounts `RouteMetrics`; unauthenticated scrapes get a 302 to
`/admin/login` (deny by default, P3 supplies the allow-checker).

### D4: no 405s

Everything unmatched outside the admin prefix returns the CLI-style 404 JSON,
**including wrong-method requests**. Go 1.22+ `ServeMux` auto-emits 405 (with
`Allow`) when a path matches under another method, so each CLI route also
registers a method-less fallback pattern (`mux.HandleFunc("/api/cli/chat",
...)`), which the more-specific method pattern beats on the correct verb.
Wrong verbs fall through to the fallback. Result, byte-exact:

```json
{"error":"not_found","message":"No such route"}
```

Status 404, `Content-Type: application/json`, no trailing newline, no `Allow`
header. Unknown admin paths render an admin-styled 404 page instead;
the CLI JSON shape never leaks into admin and vice versa. See ADR 0010 for
the boundary that keeps this mux the only routing surface.

Pinned by: `internal/httpapi/server_test.go`
(`TestUnknownAndWrongMethodRoutesReturn404` asserting
`{"error":"not_found","message":"No such route"}`, `TestRoutesDispatchToHandlers`,
`TestRouteMetricsRequiresAdminSession`), `internal/httpapi/auth_test.go` (404 body
constant), and the P1-11 end-to-end 404 case (`internal/httpapi/e2e_test.go`).

### Models response

`GET /api/cli/models` returns 200 with this key order (D7: `models` then
`default`, matching the Gleam encoder rather than the brief's example):

```json
{"models":[{"alias":"...","name":"...","description":"..."}],"default":"<alias>"}
```

Entry key order is `alias`, `name`, `description` (struct order in
`internal/httpapi/models.go`). `DisplayName` maps to `name`. Every catalog
entry is served (`visible_in_cli` is always true in the standalone
composition); invisible entries, if any, are filtered in catalog order. HTML
is literal (`SetEscapeHTML(false)`), so `<`, `>`, `&` are never escaped.
No trailing newline (`Encoder` output is trimmed). `Content-Type:
application/json`.

Byte-exact example (the Elixir mirror catalog):

```json
{"models":[{"alias":"canned","name":"Canned Model","description":"The fake upstream"},{"alias":"missing","name":"Missing Model","description":"The upstream 404s this one"}],"default":"canned"}
```

Pinned by: `internal/httpapi/models_test.go` (`TestModelsServesCatalog`,
`TestModelsRouteServesCatalog`).

## Chat request body

All top-level keys are optional except a non-empty `messages` array.

```json
{
  "messages": [
    {"role": "user", "content": "list files"},
    {"role": "assistant", "content": [
      {"type": "text", "text": "here is the command"},
      {"type": "tool_use", "id": "call_1", "name": "suggest_command", "input": {}}
    ]},
    {"role": "user", "content": [
      {"type": "tool_result", "tool_use_id": "call_1", "content": "ok", "is_error": false}
    ]}
  ],
  "context": {
    "os": "linux",
    "distro": "arch",
    "shell": "zsh",
    "preferred_language": "go",
    "pwd": "/home/user/project",
    "last_command": "git status"
  },
  "config": {
    "capabilities": ["client_invocations", "client_v1_read_file"],
    "run_preference": "auto",
    "model": "<alias>",
    "prompt_fn": "default",
    "user_contexts": [{"path": "TERMINAL.md", "data": "..."}],
    "skills": [{"name": "deploy", "description": "Ship the service"}],
    "skills_overflow": "..."
  },
  "invocation_id": "<uuid>",
  "session_id": "<uuid, optional>"
}
```

Notes on shapes:

- `run_preference` is `auto`, `suggest`, or `run`; anything else decays to
  `auto`.
- `model` is a catalog alias. An unknown alias decays to the default model; it
  is not an error (the turn completes as a 200 stream).
- `prompt_fn` is `default` or `concise`; anything else decays to absent. The
  concise variant is only selectable when the operator enables the
  `prompt_fn = "concise"` key (see `docs/CONFIG.md` and
  `docs/COMPATIBILITY.md`).
- `user_contexts` entries use `path` and `data` in the pinned decoder. The
  brief's older `file_path`/`content` example is not the wire shape goatuin
  reads. At most 10 raw entries are considered; invalid entries are dropped;
  `path` truncates at 150 graphemes and `data` at 10,000, with the suffix
  `"... (truncated due to length)"`.
- `skills` takes at most 50 raw entries. `name` truncates at 64 graphemes,
  `description` at 1,024; `skills_overflow` at 500. The truncation suffix is
  the source's trailing `"... "`.
- A legacy top-level `capabilities` array is unioned with
  `config.capabilities`.
- Legacy assistant `tool_calls` (`[{"id","name","input"}]`) normalize into
  tool-use blocks after any text content; string content becomes a leading text
  block.
- `tool_result` with `"remote": true` and `content_length` is decoded, but the
  standalone store always declines, so the result degrades to the inline
  placeholder `[Tool result no longer available]`.

### Decode strictness

The decoder is strict where the reference is strict and lenient elsewhere:

- Non-list `messages`, a non-map message, a missing or non-string `role`, a
  role other than `user` or `assistant`, missing `content` on a non-assistant
  message, an unknown content block `type`, a `tool_result` without inline
  content when `remote` is not true, and a non-boolean `is_error` or `remote`
  fail the decode. These drive the 400 `invalid_request` path.
- A non-object top-level body is a decode error
  (`expected a JSON object`). A present-but-non-string `session_id` is a
  decode error (`session_id must be a string`). The reference also rejects it
  (`decode.optional(decode.string)` yields a `DecodeError` for any non-null
  non-string value); only the decode-error wording differs (documented in
  `docs/COMPATIBILITY.md`). A non-string `invocation_id` is rejected the same
  way (`invocation_id must be a string`).
- A non-map `config` decays the whole config to defaults; wrong-shaped
  optional fields decay individually; a non-map `context` decays to an empty
  context (the single shared `prompt.DecodeContext`; no second decoder exists
  - ADR 0010, single-source rule).
- Decode-error wording divergence: the reference renders
  `expected <expected>, got <found> at path <path>`; goatuin keeps the stable
  prefix `Failed to decode request parameters: ` plus the P0-02 decoder's
  human-readable `Reason` (e.g. `messages must be a list`). Pinned by
  `internal/httpapi/errors_test.go` (`TestDecodeReasonUsesProtocolReason`).

## Capability strings

| Wire string | Enables |
|---|---|
| `client_v1_read_file` | `read_file` |
| `client_v1_edit_file` | `edit_file` |
| `client_v1_write_file` | `write_file` |
| `client_v1_execute_shell_command` | `execute_shell_command` |
| `client_v1_atuin_history` | `atuin_history` |
| `client_v1_atuin_output` | `atuin_output` |
| `client_v1_load_skill` | `load_skill` |
| `client_invocations` | Invocation-ID protocol feature, not a tool |

Enabled client tools are emitted in this stable order: `read_file`,
`edit_file`, `write_file`, `atuin_history`, `atuin_output`,
`execute_shell_command`, `load_skill`. Unknown capability strings are dropped.
The full tool list is `suggest_command`, then registered server tools in
registration order (`web_search`, then `web_scrape`), then the enabled client
tools.

## Session IDs and identifiers

- Absent or empty `session_id` means "generate one". goatuin generates an RFC
  9562 UUIDv7 in lowercase canonical form.
- A present `session_id` must be an RFC 4122-shaped UUID: 36 characters,
  dashes at positions 8, 13, 18, and 23, hex in all five chunks, either case.
  Version and variant are not checked, so v4 client IDs are accepted. A
  non-string `session_id` is a decode error; the reference also rejects it via
  `decode.optional(decode.string)`, so only the wording differs (see above).
- An invalid `session_id` returns 400 `invalid_request`:
  `Invalid session_id format - must be a valid UUID`.
- The resolved session ID is returned in the `x-atuin-ai-session-id` response
  header and in the terminal `done` event.
- `invocation_id` is echoed only into logs and the inspector, after
  single-line sanitization (control characters/newlines escaped). It is not
  validated as a UUID, and the upstream request carries the original value
  untouched (DEV-5).

Pinned by: `internal/httpapi/errors_test.go` (`TestDescribeErrorTable` /
invalid session id), `internal/httpapi/controller_test.go`
(`TestServeChat...SessionID...`, `x-atuin-ai-session-id` assertions).

## Authentication

Bearer auth is scoped to `/api/cli/*` **by path prefix** (`cliPathPrefix` in
`internal/httpapi/server.go`). Health probes are never gated; admin uses a
separate session/cookie scheme (P3) and the CLI bearer token never unlocks
admin or `/metrics` (3.9).

- No `auth_token` configured: the surface is open.
- `auth_token` configured: the request must carry exactly
  `Authorization: Bearer <token>`; anything else - missing header, wrong
  scheme, wrong token, double space, trailing whitespace - is 401:

```json
{"error":"unauthorized","message":"Invalid or missing bearer token"}
```

Comparison is constant-time: both sides are SHA-256-hashed first so
`subtle.ConstantTimeCompare` always sees equal-length inputs
(`tokensEqual` in `internal/httpapi/auth.go`).

Ordering note: auth runs before dispatch (the reference plug order), so a
wrong-method request under `/api/cli/*` without a token is 401, not 404.

Pinned by: `internal/httpapi/auth_test.go` (`TestTokensEqual`,
`TestBearerTokenMatches`, 401 body constants), `internal/httpapi/e2e_test.go`
(401 wire shape), `internal/httpapi/health_test.go`
(`TestHealthEndpointsUnauthenticated`).

## Body limits

CLI routes cap request bodies at `request_body_limit_mb` (default 16, i.e.
16 MiB; see `docs/CONFIG.md`). Enforcement is two-layer: a `Content-Length`
precheck plus `http.MaxBytesReader` for chunked/lying bodies. Both mappings
are deliberate divergences from the reference's framework default (8 MiB /
413): goatuin admits longer conversations and answers 400, because the client
surfaces any non-2xx as an error string either way (D6).

| Cause | Status / body (byte-exact) |
|---|---|
| `Content-Length` over the cap, or the chunked body over the cap | `400 {"error":"invalid_request","message":"Request body too large"}` |
| Malformed JSON, trailing garbage after the document | `400 {"error":"invalid_request","message":"Failed to decode request parameters: invalid JSON"}` |

Pinned by: `internal/httpapi/middleware_test.go` (both 400 bodies
byte-exact), `internal/httpapi/server_test.go` (`TestScopeCapturedOncePerRequest`
limit plumbing), `internal/httpapi/e2e_test.go` (oversized-body case).

## SSE response

Response headers (exact, status 200), written by `sse.InitStream`:

```
content-type: text/event-stream
cache-control: no-cache
x-accel-buffering: no
x-atuin-ai-session-id: <uuid>
```

Each event is one frame: `event: <type>\ndata: <compact JSON>\n\n`, encoded
with HTML escaping disabled and pinned struct key order. No `data:` padding,
no `charset` on the content type. One goroutine (the driver) owns all writes
through the serialized sink; every write is flushed.

Pinned by: `internal/httpapi/sse/encode_test.go` (`TestInitStreamHeaders`,
per-frame byte tests), `internal/httpapi/controller_test.go` (header
assertions: `text/event-stream`, `no-cache`, `x-accel-buffering: no`,
`x-atuin-ai-session-id` present and UUID-shaped).

### Event catalog

### `status`

```json
event: status
data: {"state":"processing"}
```

States: `processing` is sent by the controller once the stream opens (a
failed initial write aborts silently - the client is gone); the loop emits
`thinking`, `searching`, and `waiting_for_tools`. A client-tool pause ends
with `status waiting_for_tools` followed by `done`.

Frame shape pinned by: `internal/httpapi/sse/encode_test.go`
(`TestSendStatusFrame`: `event: status\ndata: {"state":"processing"}\n\n`),
`internal/httpapi/e2e_test.go` (ordered `processing` then `thinking` frames).

### `text`

```json
event: text
data: {"content":"..."}
```

Pinned by: `internal/httpapi/sse/encode_test.go` (`TestSendTextFrame`,
`TestSendEventTextFrame`).

### `tool_call`

```json
event: tool_call
data: {"id":"...","name":"...","input":{...}}
```

Tool-call IDs are relayed verbatim from the provider. goatuin never generates
or rewrites them.

For `suggest_command` only, the input passes through the safety scan. If the
command is flagged:

- `danger` is set to `"high"`.
- `danger_notes` is set to `[Server Warning] <messages joined by "; ">` when it
  was empty or missing, or `<existing notes>\n\n[Server Warning] <messages>`
  when notes already existed.
- Every other input key is preserved verbatim.

All other tool calls pass through untouched. A `suggest_command` without a
string `command` passes through untouched.

Pinned by: `internal/httpapi/sse/encode_test.go` (`TestSendToolCallFrame`,
escalation-format tests).

### `tool_result`

```json
event: tool_result
data: {"tool_use_id":"...","content":"...","is_error":false}
```

Only server-side tools produce this event inline (parallel calls each emit
their own frame, resolved by ID). The standalone result store always declines
to persist, so goatuin does not emit the remote form
(`{"remote":true,"content_length":N}`) even though the request decoder accepts
it.

### `done`

```json
event: done
data: {"session_id":"...","usage":{"input_tokens":7,"output_tokens":3,"total_tokens":10,"cached_tokens":0,"cache_creation_tokens":0,"input_cost":null,"output_cost":null,"total_cost":null,"provider_cost":null}}
```

Cost fields are `null` when absent. `provider_cost` is integer microdollars.
`credits` is never emitted: there is no billing backend and the open limiter
never supplies a snapshot. The accounting-only `upstream_cost` is never on the
wire.

Pinned by: `internal/httpapi/sse/encode_test.go` (done-usage shape, key
order, null costs), `internal/httpapi/e2e_test.go` (7/3 usage assertion).

### `error`

```json
event: error
data: {"message":"...","code":"..."}
```

An empty code defaults to `internal_error`. Post-stream versions of the
pre-stream failures become SSE `error` events instead of JSON.

### `: keepalive` comment

While the turn is active and the serialized sink has written no bytes for
`keepalive_seconds` (operator config, default 15), the driver writes the
byte-exact SSE comment frame:

```
: keepalive

```

That is `: keepalive\n\n` (`driver.KeepaliveComment`). Rules: never after
`done`/`error`, never after a failed write, never interleaved mid-event (it
shares the sink's serialized writer), any wire frame postpones the next one.
Keepalives cover silent upstream waits and silent server-tool windows, and
they never reset the 60s upstream-inactivity watchdog (the failure still lands
at ~60s despite keepalive writes in between). Anchors are the engine's own
watchdog and proxy idle timeouts (nginx defaults to 60s) - there is no client
deadline, and the README must not claim one (P1-07 rationale, review item 6).

Pinned by: `internal/engine/driver/keepalive_test.go` (cadence, stop-after-
terminal, exact comment bytes), `internal/httpapi/sink_test.go` (keepalive
wire bytes equal `driver.KeepaliveComment`), `internal/httpapi/e2e_test.go`
(keepalive on a silent upstream, none after `done`).

## Error semantics

### Pre-stream controller errors

JSON body `{"error":"<code>","message":"<message>"}` with the status. The
table is the complete ported `describe_error` table, including the two rows
goatuin cannot emit under the open limiter (unit-tested as unreachable).

| Status | `error` | `message` (exact) | When |
|---|---|---|---|
| 400 | `invalid_request` | `Failed to decode request parameters: <reason>` | Malformed JSON, non-object body, non-string `session_id`/`invocation_id`, decode-shape failure |
| 400 | `invalid_request` | `messages field is required and must be a non-empty array` | Missing/empty messages |
| 400 | `invalid_request` | `Invalid session_id format - must be a valid UUID` | Bad `session_id` |
| 400 | `conversation_too_large` | `Conversation exceeds maximum allowed size of 180,000 tokens` | Estimated tokens > 180,000 |
| 400 | `invalid_request` | `Model not available on this server: <alias>` | Unresolvable alias, or catalog default with no backend |
| 401 | `unauthorized` | `Invalid or missing bearer token` | Bad or missing CLI bearer token (configured deployments) |
| 403 | `feature_disabled` | `CLI chat is disabled for this account` | Ported but unreachable under the open limiter |
| 404 | `not_found` | `No such route` | No matching route, including wrong methods (D4) |
| 429 | `rate_limit_exceeded` | `<noun> limit exceeded` | Ported but unreachable under the open limiter (`input_tokens` -> `input credit`, `output_tokens` -> `output credit`, `requests` -> `request`, else passthrough) |
| 499 | `client_disconnected` | `Client disconnected before response could be sent` | Ported; sends nothing, so unreachable on the wire |
| 500 | `internal_error` | `Internal server error` / `An unknown error occurred` | Scope/wiring failure / catch-all `Unknown` |
| 503 | `unavailable` | `Turn runner not configured` | Internal wiring guard: nil runner (not a taxonomy row) |

Pinned by: `internal/httpapi/errors_test.go` (`TestDescribeErrorTable` -
every row above), `TestOpenLimiterCannotProduceDisabled`,
`internal/httpapi/controller_test.go` (empty-messages 400, bad-session 400,
oversized 400, unknown-alias 200-stream, unresolvable-default 400, nil-runner
503 `{"error":"unavailable","message":"Turn runner not configured"}`),
`internal/httpapi/e2e_test.go` (401/404 wire shapes).

Unknown model aliases decay to the default model and produce a normal 200
stream - they are not an error. The Elixir mirror test accepts `200 or 400`
here; goatuin pins the actual behavior (200 with a full default-model
stream) and the test must not be weakened to match the loose assertion.

### Panic recovery

A panic in any handler renders the fixed 500 JSON
(`internal_error`/`Internal server error`) when no header has escaped; once
the stream has started, recovery writes nothing rather than corrupting a
partial SSE stream or JSON body. The panic value itself is never logged
(request data may be inside it).

### Post-stream SSE errors (loop)

| `code` | `message` (exact) | Cause |
|---|---|---|
| `llm_rate_limit` | `LLM rate limit exceeded, please retry` | Provider 429 |
| `llm_unavailable` | `LLM service temporarily unavailable` | Provider 5xx |
| `generation_failed` | `Failed to generate response` | Generation failure |
| `generation_failed` | `Failed to process LLM response` | Structural stream failure or invalid tool input |
| `generation_failed` | `Max tool execution limit reached` | 50-iteration cap |
| `upstream_error` | `LLM request failed, please retry` | Transport failure not classifiable as 429/5xx (incl. pre-stream non-2xx such as an upstream 404, mid-stream reset, metadata-guard rejection detail) |
| `internal_error` | `Streaming error occurred` | Driver stream crash |
| `usage_limit_exceeded` | `Usage limit exceeded` | Ported budget path, dead code under the open limiter |

Provider bodies and statuses are operator-only `Detail` values (logs and the
inspector). They never appear in a client-visible message; the e2e suite
asserts the 404 body text and `HTTP 404` never reach the stream (P1-06/P1-11
redaction).

Pinned by: `internal/engine/loop/loop_test.go` (classification table),
`internal/engine/driver/*_test.go` (wire `error:<code>:<message>` strings),
`internal/httpapi/e2e_test.go` (upstream-404 redaction assertions).

## Health probes

Both unauthenticated (outside the bearer surface by construction).

- `GET /healthz` -> `200 ok` (`text/plain; charset=utf-8`), always. Touches
  no dependency; it reports liveness, not readiness.
- `GET /readyz` -> `200 ok` when a config snapshot is loaded, at least one
  model's backend options resolve, and every registered probe passes;
  otherwise 503 with a newline-separated stable reason list. Reason phrases
  name the failure class, never its cause (no DSNs, paths, or upstream
  detail leak): `no config loaded`, `no model resolves`, `db unreachable`
  (the P3 store ping), plus one phrase per extra probe. A nil probe function
  fails closed.

Reachability note: invalid configs never reach a serving process (boot
fails; SIGHUP refuses them), so on a live server the only reachable 503
trigger is a failing registered probe such as the store ping - and a
503-on-DB does **not** stop CLI turns (NoopStore mode has no DB at all).

Pinned by: `internal/httpapi/health_test.go` (`TestHealthzAlwaysOK`,
`TestReadyzHealthyConfig`, `TestReadyzNoConfig`, `TestReadyzNoModelResolves`,
`TestReadyzFlipsWithStubCheck`, `TestReadyzDoesNotLeakProbeErrors`,
`TestReadyzReasonsInOrder`, `TestReadyzNilProbeFailsClosed`,
`TestHealthEndpointsUnauthenticated`,
`TestReadyzStalledProbeDoesNotBlockOtherRoutes`).

## Retry policy (summary)

Only failures before any response byte reaches the loop are retried:
connection/dial/resolution errors and pre-stream 429/5xx, up to the per-model
`retries` budget (default 2, `0` disables). Backoff is 500ms * 2^attempt plus
full jitter, capped at 8s, and raised to the provider's `Retry-After`
(seconds) when that is larger - jitter never shortens a provider-requested
wait. A mid-stream failure is never retried. `timeout_seconds` (default 300)
applies per attempt, so the default budget's worst case is ~900s plus backoff
before the client sees an error, covered by keepalives. The controller passes
both knobs from the resolved model (`modelTiming`). Guard references: ADR
0009 (dial-time egress policy, whose fail-closed resolution errors are ordinary
pre-stream connection errors and therefore retriable; redirects are never
followed and proxies are ignored).

Pinned by: `internal/engine/driver/retry_test.go` (429-then-200 completes
with 2 hits, exhausted 5xx -> `llm_unavailable`, mid-stream reset not
retried, connection-refused retried), `internal/httpapi/e2e_test.go`
(429-then-success and exhausted-5xx cases, `retries=0`, mid-stream
non-retry).

## Headers reference

Request (client to goatuin):

- `Authorization: Bearer <token>` - required only when `auth_token` is
  configured; exact shape enforced (see Authentication).
- `User-Agent` - parsed for the `atuin/<version>` token (text after `atuin/`
  up to the next whitespace; empty or absent means unknown/outdated Atuin
  wording, all upgrade notes shown). Example:
  `atuin/18.24.8 atuin-ai/0.4.0` -> AppVersion `18.24.8`. Pinned by
  `internal/httpapi/version_test.go`, `internal/httpapi/server_test.go`
  (`TestScopeValues`: zero-padded date `December 04, 2026` via the single shared
  `prompt.DateLayout` `"January 02, 2006"`).

Response (goatuin to client):

- Chat stream: `Content-Type: text/event-stream`, `Cache-Control: no-cache`,
  `X-Accel-Buffering: no`, `X-Atuin-Ai-Session-Id: <uuid>` (canonical header
  spelling; the encoder sets the lowercase forms).
- JSON errors: `Content-Type: application/json`.
- Health: `Content-Type: text/plain; charset=utf-8` and `Cache-Control:
  no-store` on both probes (one shared `writePlain` helper sets both).

## Responses upstream protocol (P2-01/P2-02)

Route-agnostic: the client wire is unchanged. Both upstream protocols are
served through the same `POST /api/cli/chat` route; the per-model `protocol`
field (`chat_completions` default, `responses`) selects the adapter in
`internal/instance` (`Backend(resolvedModelID, sessionID)`). No new client
route exists, and the SSE event catalog above is identical for both.

Request conversion (`internal/provider/responses/prepare.go`, ADR 0011) —
`POST {base}/v1/responses`:

- Key order is pinned: `tools` (when present, prepended) then `stream`,
  `model`, `instructions` (omitted when there is no system prompt; there
  always is one), `input`, `store`, then per-model parameters
  (`max_output_tokens`, `reasoning`, `temperature`,
  `parallel_tool_calls`), then non-reserved `extraBody` fields last.
- `instructions` carries the system prompt. The turn-context block is
  prepended as the **first** user item (leading layout, consistent with D1).
- `input` items: user text ->
  `{"role":"user","content":[{"type":"input_text","text":...}]}`;
  assistant text -> `{"role":"assistant","content":"..."}` (a plain JSON
  string, the documented `EasyInputMessageParam` replay shape; the content
  list of a plain message item accepts only
  `input_text`/`input_image`/`input_file`, and `output_text` belongs to an
  explicit output-message item, so history text is flattened to one string);
  assistant tool use -> one
  `{"type":"function_call","call_id":<toolUseID>,"name":...,"arguments":<json string>}`
  item per call (blank assistant text with calls emits only the calls);
  tool results ->
  `{"type":"function_call_output","call_id":<toolUseID>,"output":<content string>}`
  items, in order. Blank-assistant-message dropping and the
  `suggest_command` ack injection (`{"success": true}`) reuse the P0-16
  normalization output, projected onto items.
- Tools use the flat Responses shape
  `{"type":"function","name":...,"description":...,"parameters":<schema>}`
  — never the chat-completions `{"type":"function","function":{...}}`
  nesting — in the same order as the chat-completions tool list.
- Per-model options: `max_tokens` -> `max_output_tokens`; `reasoning` ->
  `"reasoning":{"effort":...,"summary":...}` when set; `temperature`
  passthrough; `"parallel_tool_calls":true` is set **only when tools are
  present** (absent otherwise).
- Stateless posture (D3): `"store": false` is sent explicitly on every
  request (OpenAI defaults `store` to true); `store` is on the reserved
  list so `extra_body` cannot re-enable it. `previous_response_id` is
  never sent; the full conversation rides in `input`.
- Reserved `extraBody` keys (rejected by name):
  `stream`, `model`, `input`, `instructions`, `tools`,
  `parallel_tool_calls`, `previous_response_id`, `store`.
- Options validation is the P0-18 family (scheme http/https, host
  required, DEV-2 link-local/metadata rejection, `{{api_key}}`
  templating, `content-type: application/json` ensured); path handling
  appends `/responses` unless already present (a full
  `/chat/completions` base is adapted, not doubled); query string carried
  verbatim. The guarded P1-12 dial-time transport is inherited via the
  driver client.

Byte-exact anchors (each matches a test assertion):

- `{"stream":true,"model":"gpt-x","instructions":"<system>","input":[{"role":"user","content":[{"type":"input_text","text":"<turn_context>pwd</turn_context>"}]},{"role":"user","content":[{"type":"input_text","text":"hi"}]}],"store":false}`
- Flat tools prefix
  `{"tools":[{"type":"function","name":"lookup","description":"Look up a thing.","parameters":`
  and suffix `"store":false,"parallel_tool_calls":true}` (with tools);
  no `parallel_tool_calls` key without tools; `"parallel_tool_calls":true`
  with tools.
- `"store":false` present on every body; no `previous_response_id`
  substring; `instructions` omitted when the system prompt is absent.
- `function_call` / `function_call_output` items carry `call_id` equal to
  the block ids; the ack item output is exactly `{"success": true}`.
- Golden file `internal/provider/responses/testdata/one_user_message.json`.

Pinned by: `internal/provider/responses/responses_test.go`
(`TestGoldenOneUserMessage`, `TestPrepareRequestBodyExactWithoutTools`,
`TestToolUseAndResultProjection`, `TestBlankAssistantTurnIsDropped`,
`TestSuggestCommandAckInjection`, `TestToolsUseFlatResponsesShape`,
`TestParallelToolCallsOnlyWithTools`, `TestStatelessBody`,
`TestInstructionsOmittedWithoutSystem`,
`TestExtraBodyAppendsAfterAdapterFields`, `TestPerModelParameters`,
`TestEndpointURLValidation*`, `TestReservedBodyFieldsAreRejected`).

Stream event mapping (`internal/provider/responses/stream.go`):

| Upstream event | Adapter event |
|---|---|
| `response.output_text.delta` (`delta`) | TextChunk |
| `response.reasoning_summary_text.delta` (`delta`) | ReasoningChunk |
| `response.output_item.added` with `item.type == "function_call"` (`output_index`, `item.call_id`, `item.name`) | ToolCallStartChunk(index = `output_index`, id = `call_id`, name) |
| `response.function_call_arguments.delta` (`output_index`, `delta`) | ToolCallInputChunk(index, delta) |
| `response.function_call_arguments.done` (`output_index`, `arguments`) | ToolCallStopChunk(index); the `done` payload finalizes the accumulated input (authoritative over divergent deltas) |
| `response.completed` (`response.usage`: `input_tokens`, `output_tokens`, `input_tokens_details.cached_tokens`, `input_tokens_details.cache_write_tokens`) | UsageChunk (`input_includes_cached = true`; `present = true` only when `response.usage` is present — a completed event without usage yields a not-present report, matching the chat-completions missing-usage handling) then StreamDone |
| `response.failed` / top-level `error` (`error.code`, `error.message`) | StreamFailed: symbolic `ResponseError` codes `rate_limit_exceeded`/`slow_down` -> RateLimited; `server_error`/`server_is_overloaded` (plus defensive `server_overloaded` alias) -> Unavailable; any other symbolic value -> GenerationFailed; numeric `429`/5xx+ codes remain as a fallback for compatible providers; detail = message |
| `response.incomplete` | Truncated success: deltas that already arrived are kept and the event's `response.usage` is reported when present; a bare incomplete (no deltas, no usage) is a zero-usage StreamDone with a warning log, so the loop's EmptyResponse retry still applies |
| `response.created`, `response.in_progress`, `output_item.done`, `content_part.*`, `output_text.done`, reasoning summary bookkeeping, deltas for other item types | no events (skipped) |
| SSE comment lines | no events |
| `[DONE]` | ignored (never a terminal on this protocol) |
| transport EOF without a terminal event | the driver's "stream ended before the response completed" transport failure |

Malformed JSON decodes to StreamProcessingFailed with detail
`undecodable provider chunk (<N> bytes): <field-path summary>` (field
paths only, never payload text). Unknown event types are skipped without
error (forward compatibility). The five hand-authored fixtures under
`internal/provider/responses/testdata/*.sse` (`text_only`, `tool_call`,
`parallel_tools`, `reasoning`, `error`) assert the exact expected event
sequences.

Pinned by: `internal/provider/responses/stream_test.go`
(`TestTextOnlyStream`, `TestToolCallStream`,
`TestParallelToolCallsStream`, `TestReasoningStream`,
`TestErrorEventRateLimited`,
`TestErrorEventSlowDownIsRateLimited`,
`TestNumericErrorCodesRemainFallback`,
`TestResponseFailedVariantIsGenerationFailed`,
`TestResponseFailedSymbolicServerCodesAreUnavailable`,
`TestUnknownEventIsSkipped`, `TestSSECommentsAreIgnored`,
`TestDoneSentinelIsIgnored`,
`TestEOFWithoutTerminalProducesNoTerminalEvent`,
`TestArgumentsDoneExtendsDeltas`,
`TestArgumentsDoneOverridesDivergentDeltas`,
`TestCompletedClosesOpenToolUsingBufferedDeltas`,
`TestIncompleteAfterDeltasKeepsTextAndReportsUsage`,
`TestBareIncompleteIsEmptyDoneWithNoUsage`,
`TestCompletedWithoutUsageIsNotPresent`,
`TestMalformedChunkFailsTheStream`).

Divergence notes specific to this surface: no Gleam reference
implementation exists (blueprint risk R3) — the label is
**documented-shape conformance** (OpenAI API reference event/field names,
verified during planning and implementation), not transcribed-and-replayed
and not recorded-capture pinned. The `response.incomplete` mapping is a
hand-made goatuin decision, not ported behavior (see P2-02): a truncated
success keeping arrived deltas and reporting the event's usage when present;
only a bare incomplete maps to completed-with-empty so the loop's
EmptyResponse retry applies.

## `/metrics` exposition (P2-05, deny by default)

`GET /metrics` exposes hand-rolled Prometheus text
(`text/plain; version=0.0.4; charset=utf-8`), fed by the observer
vocabulary plus the driver/controller hooks (provider label, retry
attempts, keepalive writes, request outcomes). No client library; nothing
here imports `net/http` (`internal/observability` stays off the P1-13
allowlist). Buckets: `0.005..60` (`HistogramBuckets`).

Families (all carry `# HELP`/`# TYPE`):

- `goatuin_requests_total{route,outcome}` (outcomes: success, paused,
  failed, cancelled, pre-stream error, iteration cap).
- `goatuin_llm_calls_total{model,provider}`;
  `goatuin_llm_failures_total{model,error_type}`;
  `goatuin_tool_calls_total{tool,is_error}` (server tools).
- `goatuin_turn_duration_seconds` and `goatuin_llm_ttft_seconds`
  histograms; `goatuin_llm_tokens_total{model,direction}` (direction in
  `input`, `output`, `cached`, `cache_creation`).
- `goatuin_keepalive_sent_total` (delivered keepalives only);
  `goatuin_upstream_retries_total{model}`.
- Inspector/store leg (pairs with the 3.11 queue bound):
  `goatuin_inspector_dropped_total`, `goatuin_inspector_queue_depth`,
  `goatuin_store_write_seconds`.
- Liveness/runtime: `goatuin_active_turns` (gauge around the driver
  lifetime), `goatuin_go_goroutines`, `goatuin_go_mem_alloc_bytes`
  (hand-rolled via `runtime.ReadMemStats`), and
  `goatuin_build_info{version,goos,goarch}` (constant 1 gauge).

Auth (3.9, OQ-2): admin session required, always — including when no
`auth_token` is configured. The CLI bearer token does not unlock it. Nil
(or false) checker denies by default: unauthenticated requests get 302 to
`/admin/login` (never 401, never an open 200); P3 supplies the
allow-checker via the admin session. Wrong-method hits keep D4's 404 JSON via the method-less
fallback.

Byte-exact anchors:

- `Location: /admin/login` with status 302 on deny.
- `Content-Type: text/plain; version=0.0.4; charset=utf-8` on allow.
- Series lines such as
  `goatuin_requests_total{route="/api/cli/chat",outcome="success"} 1`,
  `goatuin_llm_calls_total{model="gpt-test",provider="chat_completions"} 2`,
  `goatuin_llm_failures_total{model="gpt-test",error_type="upstream_error"} 1`,
  `goatuin_tool_calls_total{tool="web_search",is_error="false"} 1`,
  `goatuin_llm_tokens_total{model="gpt-test",direction="input"} 1200`,
  `goatuin_keepalive_sent_total 1`,
  `goatuin_upstream_retries_total{model="gpt-test"} 1`,
  `goatuin_inspector_dropped_total 1`,
  `goatuin_inspector_queue_depth 7`,
  `goatuin_active_turns 1`,
  `goatuin_build_info{version="v1.2.3",goos="linux",goarch="amd64"} 1`.

Pinned by: `internal/httpapi/metrics_test.go`
(`TestMetricsHandlerDeniesUnauthenticated` — 302 plus
`Location: /admin/login`, explicit-deny parity;
`TestMetricsHandlerServesAllowedExposition` — HELP/TYPE per family plus
the series lines above; `TestMetricsMountedOnServerWithAllowChecker`;
`TestMetricsMountedOnServerDeniesByDefault`;
`TestMetricsSinkCountsOnlyDeliveredKeepalives`),
`internal/httpapi/server_test.go` (`TestRouteMetricsRequiresAdminSession`),
`internal/observability/metrics_test.go`
(`TestMetricsScriptedTurnIncrementsEveryFamily`,
`TestMetricsExpositionIsPrometheusSane`,
`TestRequestOutcomeMapping`,
`TestMetricsEmptyRegistryHasAllFamilies`).
See ADR 0012 for the deny-by-default seam.

## Inspector route labels (P3, no wire change)

P3 made no wire-visible change to the CLI contract: the chat route, the
models route, the SSE event catalog, the error table, and the header
reference above are unchanged. What P3 added is a stored `route` label on
each inspector/request-log row identifying the producing surface:

- `POST /api/cli/chat` for CLI turns.
- `playground` for playground turns.

The label is storage-only (migration
`0003_request_log_route.sql`); it never appears on the wire. Pinned by
`internal/httpapi/server_test.go`
(`TestScopeValues`: `Route` equals
`POST /api/cli/chat`) and `internal/admin/playground_test.go`
(`Route` equals `playground`).

## Divergence notes



- **DEV-1 safety escalation** is visible on `suggest_command` inputs only.
- **Concise prompt flag** is opt-in and default-off; see
  `docs/COMPATIBILITY.md`.
- **DEV-6 web-tool input caps are implemented at P0-20.** A `query` over 2,048
  bytes returns `web_search query exceeds 2048-byte limit`; a `url` over 8,192
  bytes returns `web_scrape url exceeds 8192-byte limit`. Both checks run before
  key lookup and before the transport, so no outbound request is made; the
  model receives an error tool result and the turn continues.
- **Body limit (D6)**: 16 MiB with a 400 `invalid_request` response, versus
  the reference's framework default of 8 MiB with 413.
- **Wrong-method routing (D4)**: wrong-method requests get the 404
  `not_found` JSON, never 405.
- **`/metrics` is admin-session-only** (P2-05, ADR 0012): unauthenticated
  scrapes get 302 to `/admin/login`; the CLI bearer token does not unlock
  it. P3 admin sessions supply the allow-checker. Pinned by `TestMetricsHandlerDeniesUnauthenticated` and
  `TestMetricsMountedOnServerDeniesByDefault`.
- **Session-ID strictness**: a non-string `session_id` is a 400 decode error;
  the reference also rejects it (only the `DecodeError` wording differs).
  Documented in `docs/COMPATIBILITY.md`.
- **Decode-error wording**: goatuin renders the P0-02 `Reason` after the
  stable `Failed to decode request parameters: ` prefix instead of the
  reference's `expected/got/path` triple. Documented in
  `docs/COMPATIBILITY.md`.
- **Redirects and proxies (ADR 0009)**: model endpoints never follow upstream
  redirects (a 3xx is an ordinary non-2xx `TransportFailed`); `HTTP(S)_PROXY`
  variables are ignored. Documented in `docs/CONFIG.md` and
  `docs/SECURITY.md`.

See `docs/COMPATIBILITY.md` for the full divergence table and provability
labels.
