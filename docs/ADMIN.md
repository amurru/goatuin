# Administration

Status: **P4 live (v1).** The SQLite store, admin authentication, dashboard,
request/turn inspector, config editor, SIGHUP reload, chat playground, and
usage charts are implemented and tested. This page is the operator guide for
that surface. `docs/DEPLOYMENT.md` covers images, compose, and releases.

## Bootstrap: create the first admin user

There is deliberately no web setup wizard. Accounts are created from the CLI,
so the credential ceremony never crosses the HTTP surface:

```sh
goatuin admin adduser -db <path> -user <name>
goatuin admin passwd  -db <path> -user <name>
```

Exact usage lines (pinned by `cmd/goatuin/admincli_test.go`):

- `usage: goatuin admin adduser -db <path> -user <name>`
- `goatuin admin passwd  -db <path> -user <name>`

Behavior (pinned by `cmd/goatuin/admincli.go`,
`cmd/goatuin/admincli_test.go`):

- Both subcommands require `-db` and `-user`; missing flags exit 2 with
  `-db and -user are required`.
- The password is read from stdin with the prompt `Password: ` on stderr.
  On a terminal, echo is disabled while typing; on a pipe or file, one
  plain line is read, which keeps the command scriptable. The password never
  appears in argv, so it cannot leak through the process list or shell
  history.
- An empty password is rejected: `password must not be empty` (exit 1).
- `adduser` inserts the account and prints `admin user "<name>" created`;
  `passwd` re-keys an existing account and prints
  `password updated for admin user "<name>"`.
- Passwords are hashed with Argon2id before storage (see Authentication
  below). The CLI never writes a plaintext password anywhere.

The `-db` path must be the same SQLite file the server opens via `db_path`.
When `db_path` is empty the server runs with `NoopStore` (CLI-only mode);
every admin page then renders the `Store not configured` 503 page:

- Title: `Store not configured`
- Body: `The admin interface is disabled: this deployment has no database. Set db_path in the configuration and restart.`

Pinned by `internal/admin/app.go` (`renderStoreNotConfigured`) and
`internal/admin/app_test.go` (`store not configured` assertion).

## Login, sessions, and CSRF (operator view)

Routes (mounted at `admin.prefix`, default `/admin`):

- `GET /login` renders the sign-in form.
- `POST /login` verifies the password.
- `POST /logout` deletes the session.
- `GET /` is the dashboard; `GET /requests`, `GET /requests/{id}`,
  `GET /config`, `POST /config`, `GET /playground`,
  `POST /playground/chat`, `POST /playground/delete`, `GET /usage` are the
  feature pages. Every page except `GET /login` requires an admin session
  and redirects unauthenticated browsers to the login page.

Password hashing (P3-03, D9; pinned by `internal/admin/auth.go`,
`internal/admin/auth_test.go`):

- Argon2id with `t=1`, `m=65536` (64 MiB), `p=4`, 32-byte key.
- Stored in PHC string form:
  `$argon2id$v=19$m=65536,t=1,p=4$<salt>$<hash>`
  with a per-user random salt.
- Verification is parameter-agile (a record with different params still
  verifies) and constant-time over the derived key. A wrong password and an
  unknown username both render the same failure:
  `Invalid username or password.`
  (pinned by `internal/admin/app.go` and `internal/admin/app_test.go`).
  Login rotates the session token, so fixation across the login boundary is
  impossible (pinned by `internal/admin/sessions_test.go`).

Sessions (pinned by `internal/admin/sessions.go`,
`internal/admin/sessions_test.go`):

- On success the server generates a 256-bit random token, stores only its
  SHA-256 hash with an expiry, and sets two cookies:
  `goatuin_session` (the bearer, `HttpOnly`) and `goatuin_csrf` (the
  double-submit token, readable by the page so forms can echo it).
- Cookie flags: `Path=/`, `SameSite=Lax` on both; `HttpOnly` on the session
  cookie only; `Secure` when the request arrived over TLS or when the
  `SecureCookies` app option is set (reverse-proxy TLS termination). Without
  either, `Secure` is absent so plain-LAN deployments keep working.
- Lifetime: `admin.session_ttl_hours` (default 168 h, sliding refresh on
  use). Expired sessions are rejected; `POST /logout` deletes the server
  row and expires the cookies.
- `SecureCookies` is an application wiring option, not a TOML key. There is
  no `secure_cookies` key in `[admin]`; `docs/CONFIG.md` records the live
  `[admin]` keys.

CSRF (pinned by `internal/admin/csrf.go`,
`internal/admin/csrf_test.go`, `internal/admin/app_test.go`):

- Per-session token delivered twice: as the `goatuin_csrf` cookie and as a
  hidden form field. Every non-GET admin route requires both and compares
  them constant-time; login and logout included. The login form carries a
  pre-login (anonymous-session) token.
- Missing or mismatched pair: 403. A body-cap rejection (`413`) is never
  misreported as CSRF: the cap is checked first.

Login DoS guards (D19; pinned by `internal/admin/guard.go`,
`internal/admin/guard_test.go`, `internal/admin/app_test.go`).
All three are checked before any Argon2id work; rate state keys on client
IP plus username, so rotating cookies cannot bypass it:

- 5 failed attempts per (IP, username) per 15-minute sliding window: the
  6th attempt, even with the correct password, is 429 with a `Retry-After`
  header (seconds remaining). Successful logins do not count.
- 20 login POSTs per minute per IP regardless of outcome (username-spray
  cap): the 21st is 429 with `Retry-After`.
- At most 2 Argon2id verifications in flight process-wide (counted
  semaphore): excess requests get 503 with `Retry-After: 2` and perform
  zero derivation.
- `POST /login` bodies are capped at 4 KiB (DEV-3): a `Content-Length` over
  the cap is rejected with an admin-styled 413 before any rate-state or
  derivation work; a 5 KiB POST is 413 with zero Argon2id derivations
  performed, while a normal-size login is unaffected.

## Dashboard

`GET /` shows version and build identity, process uptime, the active
configuration generation (source path plus load time), a redacted
configuration summary, the model catalog with resolved endpoints and
reachability, today's request/failure counts from the store, and the
restart-required indicator.

Redaction (DEV-4/D15; pinned by `internal/admin/dashboard.go`,
`internal/admin/dashboard_test.go`):

- Every secret renders only as its origin: `set (env:VAR)`, `set (cmd)`,
  `set (inline)`, or `unset`. Values never appear in HTML or JSON.
- Every `[request.headers]` value renders as its name plus `set`/`unset`
  only. A literal credential planted in a non-template header value never
  appears (the D15 hole test plants one and greps for it).

Catalog rows list alias, display name, protocol, base URL (non-secret),
resolved key state, and a live reachability probe (lightweight request,
2-second timeout, result cached 60 seconds; up/down against fake
endpoints in tests). A refused restart-only change lights the indicator
naming the pending keys (for example `port` after a refused SIGHUP port
change; pinned by `internal/admin/dashboard_test.go`).

## Requests inspector: filters and detail timeline

`GET /requests` is the paginated list; `GET /requests/{id}` is the detail
view. The inspector consumes the 3.11 `TurnRecorder` contract: the
in-memory ring (last 200 requests, full detail) fills synchronously on the
turn path, and the DB leg runs through a bounded 1024-slot queue with
drop-oldest overflow. Every drop increments
`goatuin_inspector_dropped_total` and queue depth is published as
`goatuin_inspector_queue_depth` (P2-05 families; pinned by
`internal/store/recorder_test.go`, `internal/httpapi/e2e_test.go`,
`internal/observability` tests, and `internal/admin/requests_test.go`).

- List filters: `session_id`, model, outcome, error code; paginated.
  A stalled fake store proves the bound: the turn still completes while
  queued records drop and `goatuin_inspector_dropped_total` increments,
  and the ring still shows the turn.
- Payload capture honors `inspector.content`: `full` stores
  request/response message payloads truncated to `max_payload_bytes`
  (default 4096) with secrets redacted via the shared DEV-4 scrubber;
  `off` stores metadata only (zero payload bytes).
- Client identifiers are stored sanitized per DEV-5
  (single-line-escaped; originals never persisted).
- Detail view: the frame timeline from `Frame` events (status, text,
  tool_call, tool_result, error, with timestamps; frames muted by a
  disconnect are marked undelivered), per-`LlmCall` TTFT/duration/usage,
  the ordered server-tool sequence, terminal outcome, error code, and the
  redacted error detail. Upstream error bodies appear in `error_detail`
  but never in client-facing payloads; a poisoned `Authorization` header
  value never appears in stored payloads.
- Recorder failures never fail the request (fault-injection tests cover
  both the ring and the queue legs).

The stored `route` label distinguishes the producing surface:

- `POST /api/cli/chat` for CLI turns.
- `playground` for playground turns.

Pinned by `internal/store/migrations/0003_request_log_route.sql`,
`internal/store/sqlite/log.go`, `internal/httpapi/server_test.go`
(`TestScopeValues`: `Route` equals
`POST /api/cli/chat`), and `internal/admin/playground_test.go`
(`Route` equals `playground`). See `docs/PROTOCOL.md` for the wire note.

## Config editor

`GET /config` shows the masked TOML document plus the D15 header warnings;
`POST /config` validates and atomically saves it, then runs the same
reload path as SIGHUP (P3-08) and reports the result.

The save writes next to the config file and renames over it, so the config
file (and its directory) must be writable by the server process. In the
container quickstart the config is mounted read-only - the editor cannot
save there; edit the file on the host and send SIGHUP instead
([`DEPLOYMENT.md`](DEPLOYMENT.md)).

Masking (D15; pinned by `internal/config/mask.go`,
`internal/config/mask_test.go`, `internal/admin/configeditor_test.go`):

- The editor loads the raw TOML text and masks every inline secret value
  (`api_key`, `auth_token`, `[web_tools]` keys, per-model `api_key`, and any
  header value embedding a resolved key) as `«secret:N»` placeholders keyed
  to exact byte spans (`PlaceholderOpen` `«secret:`, `PlaceholderClose`
  `»`). Comments, unknown keys, and ordering survive byte-for-byte.
- Untouched placeholders restore the original bytes exactly on save: a
  round-trip without touching the masked region leaves the on-disk file
  byte-identical to the original.
- An edited placeholder must become an `{ env = "..." }` or `{ cmd = ... }`
  reference. A literal replacement, or any new inline secret string, is
  rejected with exactly:
  `secrets must be configured as env or cmd references`
- Validation is the full P1-01 `Load` plus `Validate` against a temp copy
  with secrets resolved from their references. Errors render line-referenced
  when attributable; nothing touches disk on failure (mtime and hash
  asserted unchanged in tests).
- A non-template `[request.headers]` value that looks like a literal
  credential is a warning, never an error (such headers are legal config
  and often harmless). The heuristic flags a value carrying `bearer`,
  `sk-`, `token`, or `key` (case-insensitive) or longer than 24 characters.
  Warnings name the header (`request.headers.<name>`); the value is never
  rendered. Heuristic hits join the shared DEV-4 scrub set at load/reload.
  A benign literal such as `X-Title = "goatuin"` draws no warning.
- The editor submission is bounded to 1 MiB within the admin route's 2 MiB
  cap. Oversize text is rejected with an admin-styled 413:
  `The configuration text is limited to 1 MiB.`
- Save path: write a temp file in the same directory, `fsync`, `rename`
  over the target (atomic), then trigger the reload path. Crash-safety is
  tested: an injected failure between temp write and rename leaves the
  original intact with no temp files left. After a valid save plus reload,
  the dashboard reflects the new catalog without restart.

## Playground

`GET /playground` lists persisted conversations (title from the first user
message, truncated), creates, resumes, and deletes them. Sending a message
runs the same controller as `POST /api/cli/chat` in-process with no
capabilities declared: client tools never appear in the upstream tools
array (asserted), while the operator's server-side web tools stay
advertised. A resumed conversation replays its full stored transcript over
the stateless protocol.

- Model picker: the full catalog is selectable (operator decision 2). There
  is no per-model playground allowlist in v1. A compromised admin session
  can therefore drive upstream spend on any catalog model: an accepted
  admin-trust residual (D24), stated here and in `docs/SECURITY.md`.
- Transport: the browser consumes the SSE stream via `fetch` plus
  `ReadableStream` (EventSource cannot POST) from the static CSP-safe asset
  `internal/admin/static/playground.js`. Frames render as server-escaped
  markdown-ish text (a deliberately small subset: fenced/inline code, bold,
  italic, links) with tool cards (`suggest_command` shows
  command/description/confidence/danger plus the escalated
  `[Server Warning]` note when applicable; web-tool results render
  read-only), spinner states for `status`, and banners for errors. A
  template-injection attempt (conversation content carrying `<script>`)
  renders escaped (asserted).
- Persistence: the user message is stored before the turn and the
  assistant's final text after it, with model and usage, so conversations
  survive restart (DB asserted). The conversation row derives a stable
  session id and `request_log` persists the per-turn invocation id.
- Inspector: playground turns are recorded like CLI ones with
  `route` `playground` (pinned by
  `internal/admin/playground_test.go`).

## Usage page

`GET /usage` renders per-model token and cost history from `usage_events`
and the daily rollup (`DailyAggregate`), so days whose raw events were
pruned still count:

- Range picker: 7, 30, or 90 days.
- Stacked per-day token chart rendered as inline server SVG (CSP-safe: no
  client chart library, no inline scripts or style attributes).
- Per-model table: request count, input/output/cached/cache-creation/total
  tokens with active days, per-day averages, and an all-models row.
- Cost column appears only when a provider reported cost; unreported rows
  render as `-`.
- Empty state renders when no events exist in range.

Pinned by `internal/admin/usage_test.go` (totals against SQL sums,
rollup survival, empty state) and `internal/store/aggregate_test.go`.

## Body caps and CSP

- Every admin route enforces the 2 MiB cap (D21): `BodyLimit` in
  `internal/admin/app.go`. A `Content-Length` over the cap, or a chunked
  body over the cap, is rejected with an admin-styled 413 page before
  routing. The single exception is `POST /login` at 4 KiB (DEV-3).
- The editor text inside the admin cap is separately bounded to 1 MiB
  (see Config editor above).
- Security headers ride every admin response (pinned by
  `internal/admin/app_test.go` and `internal/admin/middleware.go`):
  `Content-Security-Policy: default-src 'self'; style-src 'self'; script-src 'self'; img-src 'self'`
  (no inline scripts or styles; charts are server-rendered SVG or a static
  asset), `Cache-Control: no-store` on pages, plus the login/logout session
  cookie flags above.
- Templates are `html/template` with contextual autoescaping. No template
  may use `template.HTML` and no element may carry an inline handler
  (`onerror=` and friends), enforced by grep test
  (`internal/admin/templates_test.go`: no `template.HTML`, no inline
  handlers). Unknown paths inside the prefix render the admin-styled 404
  `No such admin page.` (no 405s); panics render the admin-styled 500
  `The admin interface hit an internal error.` without logging the panic
  value.

## Pinning tests for the strings on this page

| String | Test |
|---|---|
| `usage: goatuin admin adduser -db <path> -user <name>`, `goatuin admin passwd  -db <path> -user <name>`, `-db and -user are required`, `password must not be empty`, `Password: `, `admin user "<name>" created`, `password updated for admin user "<name>"` | `cmd/goatuin/admincli_test.go` |
| `$argon2id$v=19$m=65536,t=1,p=4$<salt>$<hash>`, `Invalid username or password.` | `internal/admin/auth_test.go`, `internal/admin/app_test.go` |
| `goatuin_session`, `goatuin_csrf`, `HttpOnly`/`SameSite=Lax`/`Secure` matrix, 168 h default | `internal/admin/sessions_test.go`, `internal/admin/csrf_test.go` |
| 429 `Retry-After`, 503 `Retry-After: 2`, 5 KiB login 413 with zero derivations | `internal/admin/guard_test.go`, `internal/admin/app_test.go` |
| `Store not configured`, `The admin interface is disabled: this deployment has no database. Set db_path in the configuration and restart.` | `internal/admin/app.go`, `internal/admin/app_test.go` |
| `set (env:VAR)`, `set (cmd)`, `set (inline)`, `unset`, header `set`/`unset` names only | `internal/admin/dashboard_test.go` |
| `POST /api/cli/chat`, `playground` route labels | `internal/httpapi/server_test.go`, `internal/admin/playground_test.go` |
| `«secret:N»` (`«secret:`/`»`), `secrets must be configured as env or cmd references`, `request.headers.<name>` warnings, `The configuration text is limited to 1 MiB.` | `internal/config/mask_test.go`, `internal/admin/configeditor_test.go` |
| `restart-only key "<key>" changed but was not applied; restart required` | `internal/config/reload_test.go` |
| `default-src 'self'; style-src 'self'; script-src 'self'; img-src 'self'`, `No such admin page.`, `The admin interface hit an internal error.`, no `template.HTML` | `internal/admin/app_test.go`, `internal/admin/middleware.go`, `internal/admin/templates_test.go` |
| Inspector bound (1024, drop-oldest, `goatuin_inspector_dropped_total`, `goatuin_inspector_queue_depth`), `off` stores zero payload bytes | `internal/store/recorder_test.go`, `internal/admin/requests_test.go` |
| Usage `-` null-cost rendering, rollup totals, empty state | `internal/admin/usage_test.go`, `internal/store/aggregate_test.go` |
