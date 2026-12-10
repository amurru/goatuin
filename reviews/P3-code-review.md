# P3 Code Review: Store, admin surface, inspector, reload, playground

Reviewer: code-reviewer. Read-only review of everything P3 added on top of the
P2 snapshot: `internal/store` (interfaces, sqlite, migrations 0001-0003,
retention, aggregate, recorder), `internal/admin` (auth/sessions/csrf/guard,
shell/middleware/templates/static, dashboard, request pages, config editor,
playground + `static/playground.js`, usage), `internal/config/mask.go` and
`internal/config/reload.go`, `internal/observability/inspector`,
`internal/httpapi` (`snapshot.go` `AtomicSource`/`Server.Apply`, admin mount,
metrics auth seam, route label), `cmd/goatuin` (`serve`, `signal.go`,
`admincli.go`), and the P3 test suites.

Reference contracts: `docs/BLUEPRINT.md` Revision 5 - section 3.2 (boundaries),
3.7 (SQLite/migrations), 3.9 (admin vs CLI middleware, body limits), 3.11
(recorder seam), 3.13 (DEV-3..DEV-6), D8 (inspector content), D9/D19 (Argon2id
and login guard), D12 (retention), D14/DEV-2 (SSRF), D15 (config editor and
header hole), D20 (inspector queue), D21 (admin body cap), D22 (restart-only
keys), D24 (playground models), D25 (cost display), and P3-01..P3-10.
`/tmp/opencode/goatuin-ref` was not needed: P3 has no upstream source to port
(the whole surface is a goatuin addition per the blueprint), so the contract is
the blueprint itself.

Basis labels: **executed** = I ran it in this session; **probe** = executed via
`go test -overlay` with scratch files under `/tmp/opencode/p3probe` (nothing
written into the repo); **read** = verified by reading source/tests only.

## Execution disclosure

Commands run (executed):

- `go build ./...`, `go vet ./...`, `gofmt -l .` - clean.
- `go test -count=1 ./...` - all 37 packages `ok`.
- `go test -race -count=1 ./internal/store/... ./internal/admin/...
  ./internal/observability/... ./internal/httpapi ./internal/config
  ./cmd/goatuin` - all ok (14.7s for admin, 13.4s for sqlite).
- `make lint` - `check-changelog`, `check-exec`, `check-boundary`, `go vet`
  all green.

Overlay probes (executed, repo untouched):

1. Dashboard reachability: a model endpoint that returns `302` to a second
   loopback server produces a request on the redirect target - the default
   probe client follows redirects (contradicts `probeEndpoint`'s comment).
2. `config.MaskSecrets`/`RestoreSecrets` on a commented config with an inline
   key and a header embedding it: placeholders replace the whole quoted value
   (`api_key = «secret:0»`), and the round trip is byte-identical.
3. Retention rollup: four raw usage events, two pruned, `Prune` run twice, then
   `DailyAggregate` - totals sum to the raw total exactly (no double count, no
   loss on a repeated sweep).
4. A direct `http://169.254.169.254/...` model endpoint is rejected at
   `config.LoadBytes` with the DEV-2 message, so the dashboard probe's redirect
   path (probe 1) is the remaining way to reach a metadata address.
5. `admin.parseTimeline` on one stored text frame whose payload contains a
   newline: it parses as three rows, including a forged `error`/`done` frame.

One further probe (inspector queue drop granularity) was written but blocked on
its own gate because the gate itself was the evicted head; that was a probe bug,
not a product defect. I did not rely on it: the drop-oldest behaviour is already
pinned by the passing `TestQueueDropsOldestWhenFull`, and the consequence I
report below (L1) follows from the per-event queue entries plus a separate probe
showing that `LlmCall`/`Outcome` without a preceding `RequestReceived` are
silently ignored.

No repository file was modified to produce this review. The only writes were
the scratch test files under `/tmp/opencode/p3probe` and this review file.

## Findings

Severity summary: **2 High, 4 Medium, 14 Low**.

### `internal/admin` (dashboard, shell, sessions, playground)

**H1. The dashboard reachability probe bypasses the P1-12 dial guard and follows
redirects, re-opening the DEV-2/D14 metadata hole the dial guard exists to
close.** (High)
- Files: `internal/admin/dashboard.go:121-132` (`probeEndpoint` uses
  `client.Do`), `:103-116` (cache), `internal/admin/app.go:193-196`
  (`app.probeClient = &http.Client{Timeout: probeTimeout}`, no `Transport`, no
  `CheckRedirect`).
- Problem: the probe comment says "Redirects are not followed: a 3xx is already
  an answer", but a `http.Client` with a nil `CheckRedirect` follows up to ten
  redirects. Probe 1 confirms a `302` to a second host is fetched. The probe
  also dials with the process-wide default transport rather than the guarded
  P1-12 client (resolve once, reject link-local/metadata, pin the IP, no
  redirects, no env proxies). The config-time check does reject a literal
  metadata endpoint (probe 4), so the live path is exactly the one D30 named: a
  public endpoint that redirects (or rebinds) to `169.254.169.254`. An admin
  dashboard render then performs a blind SSRF request to an arbitrary host from
  the server.
- Impact: the "compromised admin session cannot exfiltrate via metadata" claim
  (DEV-2, 3.13) is false for this web-reachable dial. A model endpoint that
  302s to a link-local address is fetched on every dashboard load (cached 60s),
  and the "up/down" boolean is a reachability oracle.
- Suggested fix: give `AppOptions.ProbeClient` a guarded transport
  (`internal/httpapi/transport.New()`, which `internal/admin` may import) and
  set `CheckRedirect: func(...) error { return http.ErrUseLastResponse }` (or
  probe through the instance's provider). Add a test that a 302 produces zero
  requests on the target and that a link-local redirect is not dialed.
- Basis: probe + read.

**M3. The inspector ring is wired into the admin app but never read, so the
"ring still shows the turn when the store stalls" guarantee has no admin
surface.** (Medium)
- Files: `internal/admin/app.go:69-71` (`AppOptions.Inspector` doc: "the
  process-wide request ring the inspector pages read"), `:139`, `:176`
  (`inspector` stored on `App` and never used), `internal/admin/requests.go:3-13`
  (stale comment: "the in-memory inspector ring is a separate seam the shell
  does not carry yet"), `cmd/goatuin/main.go:220` (passes the ring).
- Problem: `requests.go` renders only the store rows and the
  `request_log.response_payload` text. The ring is created, filled, and handed
  to the app, but no handler calls `Snapshot()`/`Len()`. Consequences: a turn
  that is still running (row inserted asynchronously, `response_payload` only
  written at `Outcome`) has no timeline on the detail page; a turn whose
  persistence events were dropped by the 1024-slot queue is invisible; and the
  P3-06 acceptance "the ring buffer still shows the turn (it filled
  synchronously)" can only be proven against `Ring.Snapshot()` in the unit
  tests, not through the admin app.
- Impact: the ring's read path is dead code in production, and the advertised
  degraded-mode behaviour is unreachable from the UI.
- Suggested fix: render the detail page from the ring when an in-memory entry
  for the request exists (match by trace id), falling back to the stored row;
  or add a "live/recent" section. Either way, delete the unused field or use
  it, and correct the comment.
- Basis: read + grep (`app.inspector` has no reader).

**L4. Sliding session refresh is a DELETE + INSERT, so a transient failure on
the insert logs the user out.** (Low)
- Files: `internal/admin/sessions.go:204-213`.
- Problem: `Authenticate` deletes the row and recreates it to extend
  `expires_at`. If `CreateSession` fails (busy database, disk full) after the
  delete, the session is gone and the admin is redirected to login. A crash
  between the two statements has the same effect. A single `UPDATE
  expires_at` would be atomic and cannot log anyone out.
- Suggested fix: add `TouchSession(ctx, id, expiresAt)` to the store port (or
  reuse an update) and slide with one statement; keep the in-memory `refreshed`
  copy for the cookie.
- Basis: read.

**L5. Unknown usernames skip the Argon2id derivation, giving a timing oracle
for username enumeration.** (Low)
- Files: `internal/admin/app.go:453-461` (`UserByUsername` miss -> 401 with no
  derivation) vs `:464-478` (known user -> 64 MiB Argon2id under the slot).
- Problem: the response body is identical, but latency is not (microseconds vs
  tens of milliseconds). The D19 guard bounds cost but not observability of
  which half of the branch ran.
- Suggested fix: derive against a fixed dummy PHC on the not-found path (inside
  the same concurrency slot), or document the timing disclosure deliberately in
  ADMIN.md/§3.13.
- Basis: read.

**L9. The dashboard's local scrubber omits the D15 heuristic header values, so
DEV-4's "one shared scrub set" is only partly honoured on the page.** (Low)
- Files: `internal/admin/dashboard.go:186` (`NewScrubber(configSecretValues(cfg)...)`),
  `:228-246` (`configSecretValues`), compare `cmd/goatuin/main.go:295-298`
  (`secretValues` = resolved secrets + `HeaderHeuristicValues`).
- Problem: endpoint text is scrubbed with a scrubber that lacks the
  heuristic-hit set that config load and reload add. Today only base URLs flow
  through it, so the practical exposure is small, but the dashboard is not using
  the same scrub set as the logger/inspector as DEV-4 requires.
- Suggested fix: pass the process scrubber (or `appconfig.HeaderHeuristicValues(cfg)`)
  into `NewScrubber`.
- Basis: read.

**L10. The usage chart only has colours for eight series; a ninth model renders
unfilled (black).** (Low)
- Files: `internal/admin/usage.go:156-166` (series index is the model's index
  in the sorted summary), `internal/admin/templates/usage.gohtml` (`class="series-{{.Series}}"`),
  `internal/admin/static/admin.css:185-192` (`.series-0` .. `.series-7`).
- Problem: `D24` lets the operator configure any number of models; beyond eight
  the stack segments lose their fill and the legend swatches go black.
- Suggested fix: cycle the class modulo the palette size
  (`series-{{mod .Series 8}}`) or add more palette entries.
- Basis: read.

**L12. The per-IP login POST budget is not consumed by CSRF-rejected requests,
so "20 login POSTs per minute per IP regardless of outcome" is not literally
enforced.** (Low)
- Files: `internal/admin/app.go:438-451` (CSRF first, then
  `guard.CheckRequest`), `internal/admin/guard.go:191-223`.
- Problem: an attacker can send unlimited `POST /login` without a valid CSRF
  pair; each is a cheap 403 and never touches `attempts[ip]`. There is no
  amplifier (no derivation, no store read beyond none), so this is a
  spec-letter deviation rather than a DoS. A CSRF pair fetched with a GET then
  consumes budget normally.
- Suggested fix: record the IP attempt before/around CSRF validation (count it
  as a login POST), or note the deliberate exception in the P3-03 docs.
- Basis: read.

**L13. `storeDisabled` only matches the value type, not a `*NoopStore`.** (Low)
- Files: `internal/admin/app.go:332-338` (`store.NoopStore` type assertion).
- Problem: `main` passes `store.NewNoop()` (a value), so it works today; a
  future caller passing `&store.NoopStore{}` would bypass the gate and get 500s
  from `ErrNotConfigured` on every page.
- Suggested fix: assert both `store.NoopStore` and `*store.NoopStore`, or add an
  `Enabled() bool`/sentinel check on the port.
- Basis: read.

### `internal/config` (reload classification, mask, editor)

**M4. `log.format` cannot be applied at reload, but `Reload` classifies it as a
live change and the dashboard restart indicator never names it.** (Medium)
- Files: `internal/config/reload.go:150`
  (`record("log", current.Log != next.Log)`; `LogConfig` holds Level + Format),
  `cmd/goatuin/signal.go:96-101` (level applied live, format refused with a log
  warning only), `internal/admin/dashboard.go:194`
  (`RestartRequired = cfg.RestartOnlyChanged`, which only ever lists the four
  D22 keys).
- Problem: D22 says logging is live-reloadable; the handler type cannot change,
  so a format change is refused. The editor then reports "Live changes: log"
  (true only for the level half) and the dashboard shows no restart-required
  indicator, so the two surfaces disagree about the same file change. This is
  the "reload reports success while the behaviour is unchanged" failure D22
  explicitly warns about, just outside the enumerated key set.
- Suggested fix: either make the handler format switchable (a small wrapper that
  swaps JSON/text handlers behind a mutex) or record `log.format` in an
  additional "pending restart" set surfaced by the dashboard/summary. Do not
  report it as a live change while refusing it.
- Basis: read.

**L6. Restart-only comparison uses the raw `admin.prefix`, so a semantically
identical rewrite (`/admin/` -> `/admin`) lights a false restart-required
indicator and refuses nothing.** (Low)
- Files: `internal/config/config.go:251-253`,
  `internal/config/validate.go:283-286` (accepts any prefix starting with "/",
  including a trailing slash), `internal/admin/app.go:157-165`
  (`NormalizePrefix` strips the trailing slash for the mount).
- Problem: the running mount is `NormalizePrefix(prefix)`, but
  `RestartOnlyChanges` compares the raw config strings. Rewriting the file with
  `prefix = "/admin/"` reports `admin.prefix` changed, logs the restart warning,
  and shows "restart required" although the mount is identical.
- Suggested fix: compare normalized prefixes (share `admin.NormalizePrefix`, or
  normalize at load and validate a canonical form).
- Basis: read.

**L8. The playground file-level comment still says the route label cannot be
expressed, contradicting the code right below it.** (Low)
- Files: `internal/admin/playground.go:22-24` vs `:219` (`Route: "playground"`),
  `internal/instance/ports.go:126-129`, migration `0003`.
- Problem: the comment says "A route label (route=playground) is not expressible
  in the current inspector contract: instance.RequestEvent carries no route
  field, and request_log has no route column." Both now exist (P3 added them).
- Suggested fix: delete the stale paragraph.
- Basis: read.

### `internal/store` (recorder mapping, retained data)

**M1. `request_log.request_payload` has no producer, so the blueprint's captured
request payload is always empty and the detail page's "Request payload" section
is permanently "-".** (Medium)
- Files: `internal/store/recorder.go:122-133` (`InsertRequest` with no
  `RequestPayload`), `internal/store/store.go:89-91` (the field's contract:
  "captured request body per the inspector content policy"), `internal/store/sqlite/log.go:30-38`
  (column written), `internal/admin/templates/request.gohtml` (the section),
  `internal/admin/app_test.go:225`, `internal/store/sqlite/log_test.go:51`.
- Problem: every test that asserts `RequestPayload` seeds it directly through
  `InsertRequest`; no production path ever sets it. `instance.RequestEvent`
  (3.11) carries no payload field, so `RequestRecorder.RequestReceived` cannot
  fill it. P3-02 says request payloads are captured, redacted, and truncated;
  P3-06 says `inspector.content = "full"` stores request/response message
  payloads. Only the response half is implemented. The "poisoned request
  payload" acceptance (`Test...NeverStored`) passes vacuously for requests.
- Impact: the operator cannot inspect the request body that produced a turn,
  which is half the inspector's stated purpose.
- Suggested fix: extend the controller's `RequestReceived` emission with the
  redacted/truncated request payload (or a capture callback) and map it in
  `RequestRecorder`; add a recorder test that asserts the stored payload is
  present, redacted, and truncated.
- Basis: read + grep (no producer for the field).

**M2. The persisted frame timeline is an unescaped line-oriented text blob, so
any payload containing a newline corrupts frame boundaries, and model-controlled
text can forge timeline rows.** (Medium)
- Files: `internal/store/recorder.go:270-292` (`renderTimeline` writes
  `type: payload` with the payload verbatim), `internal/admin/requests.go:229-268`
  (`parseTimeline` splits on `\n` and re-parses "HH:MM:SS.mmm type:" prefixes).
- Problem: probe 5: one `text` frame whose payload is
  `"hello\n12:00:00.000 error: ...\n13:00:00.000 done: ..."` parses as three
  rows (a real text row plus two forged `error`/`done` rows). Multi-line model
  output is the common case, so ordinary turns render bogus timeline rows.
  A payload line that is exactly `(N earlier frames dropped)` is consumed as the
  ring-drop marker. Output is still HTML-escaped, so this is integrity/spoofing
  of the operator's forensic view, not XSS.
- Suggested fix: encode each frame (one JSON object per line, or length-prefixed
  fields) and parse that; or at minimum escape `\n`/`\r` in the payload before
  writing and unescape on read. Add a multi-line-payload test.
- Basis: probe + read.

**L2. `internal/store` imports `internal/instance`, inverting the documented
layer position of the persistence seam.** (Low)
- Files: `internal/store/recorder.go:30`.
- Problem: 3.2 places `store` below `admin` and says "nothing outside
  internal/store mentions SQL", but says nothing about store importing the
  composition layer. The store package now depends transitively on
  provider/engine/observability through `instance`, so a future
  `instance -> store` edge (for example, an instance-level store metric) becomes
  an import cycle. The blueprint puts the 3.11 event types in
  `instance` (`internal/httpapi/recorder.go (types in internal/instance)`), so
  this is forced by that choice; the alternative is to host the mapper above the
  seam (e.g. `internal/observability/inspector` or a small `internal/recorder`
  package).
- Suggested fix: either move the mapping adapter above `store` (leaving store
  free of `instance`), or record the layering exception in an ADR the way the
  inspector location is recorded in the P3-06 CHANGELOG entry.
- Basis: read.

**L3. Two frame rings with different bounds (256 in the store recorder, 1024 in
the inspector) and the persisted timeline is truncated as a whole to 4 KiB, so
long turns silently lose their retained frames and tail.** (Low)
- Files: `internal/store/recorder.go:34-38` (`DefaultFrameRingSize = 256`),
  `:256-266` (`appendFrame`), `:211-214` (`truncatePayload(r.renderTimeline(),
  MaxPayloadBytes)`), `internal/observability/inspector/inspector.go:43-46`
  (`DefaultFrameLimit = 1024`).
- Problem: the inspector keeps 1024 frames per request, but the persistence leg
  only keeps the last 256 and then cuts the combined timeline to
  `max_payload_bytes` (4 KiB). P3-06 says payloads are truncated "per payload";
  cutting the aggregate timeline drops the newest frames (and the terminal
  `done`/`error` frame) of a long turn first, and the two caps are neither
  configurable nor equal.
- Suggested fix: choose one frame bound (share a constant or config value),
  truncate per frame, and cap the total with an explicit tail marker; or add the
  numbers to `[inspector]`.
- Basis: read + probe 2 (mask/truncation shapes).

### `internal/observability/inspector` (queue)

**L1. The 1024-slot drop-oldest queue evicts individual events, not requests, so
a stalled store can leave partially persisted request records.** (Low)
- Files: `internal/observability/inspector/inspector.go:543-565`
  (`enqueue` drops `queue.entries[queue.head]` and increments the counter),
  `:504-506` (per-event closures), `internal/store/recorder.go:109-139`
  (`RequestReceived` is the only event that creates the row).
- Problem: each recorder event is a separate queue entry, so head eviction cuts
  across request boundaries. If `RequestReceived` is evicted, the rest of that
  request's events are silently no-ops (probe: `LlmCall` returns early on
  `requestID == 0`, `Outcome` skips the usage row because `modelAlias` is
  empty) - the whole request vanishes while the drop counter increments once per
  evicted event. If the eviction lands inside a request, the row is persisted
  with missing turns or never finalized, and the list page shows an empty
  outcome forever. The blueprint describes dropped *records*; the implementation
  degrades to dropped *events*.
- Suggested fix: enqueue requests as units (a per-request event slice finalized
  at `Outcome`), or have the ring track "request start dropped" and suppress the
  remaining events for that request while counting the drop once. Document the
  chosen semantics in ADR 0014.
- Basis: read + probe (the silent no-op when `RequestReceived` is absent).

### `cmd/goatuin` + `internal/httpapi`

**H2. `admin.session_ttl_hours` is reported as a live reload change but is never
applied, so an operator shortening the TTL during an incident keeps the old
session lifetime.** (High)
- Files: `internal/config/reload.go:148`
  (`record("admin.session_ttl_hours", ...)` puts it in `Summary.LiveChanges`),
  `internal/admin/app.go:198-202` (`NewApp` fixes
  `SessionManager{TTL: options.SessionTTL}` once), `cmd/goatuin/main.go:216`
  (TTL read from the boot config), `cmd/goatuin/signal.go:87-105` (reload swaps
  only `Config` + `Instance`; the admin app is not rebuilt),
  `internal/admin/configeditor.go:236-242` (the config page displays the *new*
  value from the live config).
- Problem: the key is not in the D22 restart-only set, so `Reload` treats it as
  live and the editor renders "Live changes: admin.session_ttl_hours"; the
  session manager keeps the boot TTL for cookie `MaxAge`, the sliding-refresh
  threshold, and expiry. The config page then shows a TTL that is not in force.
  This is the exact "reported applied while unchanged" class D22 forbids, and it
  is security-relevant for an operator who shortens TTLs in response to a
  suspected session theft.
- Suggested fix: make the TTL a live value (a `func() time.Duration` or an
  atomic in `SessionManager`, refreshed on reload), or add
  `admin.session_ttl_hours` to the restart-only set (with a D22 amendment and
  the dashboard indicator). Add a reload test that changes only the TTL and
  asserts `manager.TTL()` and the cookie `Max-Age`.
- Basis: read.

**L7. `admin` uses the deprecated `golang.org/x/crypto/ssh/terminal` although
`golang.org/x/term` is already in the module graph.** (Low)
- Files: `cmd/goatuin/admincli.go:24,125-131`; `go.mod` already lists
  `golang.org/x/term v0.47.0` (indirect).
- Problem: `x/crypto/ssh/terminal` is deprecated in favour of `x/term`; the
  dependency is already present.
- Suggested fix: import `golang.org/x/term` and `term.IsTerminal` /
  `term.ReadPassword`.
- Basis: read.

**L11. Reload mutates the log level and the scrubber before `Server.Apply` can
fail, so the error message "keeping the running configuration" can be untrue.**
(Low)
- Files: `cmd/goatuin/signal.go:88-105`.
- Problem: `scrubber.SetSecrets`, `logger.SetLevel` and the format warning run
  before `r.server.Apply(...)`. If `Apply` errors (a non-swappable source, a
  wiring regression), the function logs "config reload could not be applied;
  keeping the running configuration" although the level and scrub set already
  changed. Production uses `AtomicSource`, so this is latent, but the ordering
  makes the message a lie on the only path that can return it.
- Suggested fix: validate/swap first, then update the scrubber/level (or revert
  them on failure). The scrubber update can stay early only if `Apply` is proven
  infallible for the mounted source.
- Basis: read.

**L14. The admin-prefix conflict check compares exact paths only, so
`admin.prefix = "/api/cli"` puts admin routes behind the CLI bearer check.**
(Low)
- Files: `internal/httpapi/server.go:168-180` (reserved set compared with
  `==`), `:271-280` (`dispatch` applies the CLI bearer to any
  `/api/cli`-prefixed path), `:256-262` (the admin mount registers
  `prefix + "/"`).
- Problem: `/api/cli/chat` and `/api/cli/models` still win, but every other
  admin path under that prefix is reached through `dispatch` and therefore
  requires the CLI bearer token first, so an operator who picks that prefix gets
  a 401 instead of the admin. No security hole (the CLI gate is stricter), but
  the boot check advertises prefix validation it does not perform.
- Suggested fix: reject any admin prefix that equals or is a path-prefix of an
  existing route (`RouteChat`, `RouteModels`, `/api/cli`, `/healthz`,
  `/readyz`, `/metrics`), or mount admin before the CLI prefix check with an
  explicit exclusion.
- Basis: read.

## Verified faithful

The following P3 behaviours were checked and are faithful to the blueprint; the
named tests were executed as part of the green suite.

- **Argon2id parameters, PHC, per-user salt, parameter agility, constant-time
  verify, fail-closed parsing** (`internal/admin/auth.go:26-190`):
  `t=1,m=64 MiB,p=4,key=32`, `$argon2id$v=19$...`, `subtree.ConstantTimeCompare`
  over equal-length keys, bounds on memory/time/threads/salt/hash before any
  derivation, duplicate/unknown parameters rejected. Pinned by
  `TestHashPasswordRoundTrip`, `TestHashPasswordUsesFreshSalt`,
  `TestVerifyPasswordParameterAgility`, `TestVerifyPasswordRejectsMalformed`
  (22 malformed records) and `FuzzVerifyPassword`.
- **Session model** (`internal/admin/sessions.go`): 256-bit token, SHA-256 at
  rest only, `goatuin_session` cookie with `HttpOnly`, `Path=/`,
  `SameSite=Lax`, `Secure` under TLS or `secure_cookies`, fixation rotation
  (delete-before-create), expiry rejection + row delete, sliding refresh past
  half TTL. Pinned by `TestLoginStoresHashedTokenAndSetsCookieFlags`,
  `TestCookieSecureOnTLSOrConfigured`, `TestLoginRotatesSessionToken`,
  `TestExpiredSessionRejected`, `TestAuthenticateSlidesExpiry`,
  `TestLogoutDeletesServerSession`.
- **CSRF pair semantics** (`internal/admin/csrf.go`, `middleware.go`): login uses
  the pre-login double-submit pair; every authenticated non-GET route compares
  both the cookie and the hidden field against the session row's token, both
  halves always, constant-time; failures 403, oversized parses 413. Post-login
  the CSRF cookie is replaced with the session token (`setCookies`). Pinned by
  `TestLoginRequiresCSRF`, `TestPostLoginCSRF`, `TestValidateSessionCSRF`,
  `TestValidateAnonymousCSRF`, `TestLogout`.
- **D19 guard ordering and bypass resistance** (`internal/admin/guard.go`,
  `app.go:438-485`): body cap -> pre-login CSRF -> failure limit -> per-IP cap
  -> concurrency slot -> Argon2id -> failure record. Client IP from the
  connection only (`TestClientIPIgnoresProxyHeaders`); cookie rotation cannot
  reset state (`TestCookieRotationCannotBypassFailureLimit`). Pinned by the
  five acceptance rows in `guard_test.go` (2 concurrent verifications, 6th
  attempt 429 with `Retry-After >= 1`, 21st POST 429, single-attempt success,
  5 KiB -> 413 with zero derivations) and `app_test.go` for the real handler
  (413 page, normal login after 413, 2 MiB admin cap).
- **Body caps per surface** (`internal/admin/middleware.go:66-85`): 4 KiB on
  `POST /login` through `Guard.CheckLoginBody`, 2 MiB on every other admin
  route, 1 MiB editor text checked before validation; the CLI keeps its 16 MiB
  path. Pinned by `TestLoginBodyCappedAt4KiB`,
  `TestAdminPostBodyCappedAt2MiB`, `TestLoginBodyCapChunked`,
  `TestConfigEditorTextCappedAt1MiB`.
- **Template escaping and CSP** (`internal/admin/app.go:39-40,221-235`,
  `templates/*.gohtml`): `html/template` only, no `template.HTML`, no inline
  handlers/scripts/styles, pinned CSP
  `default-src 'self'; style-src 'self'; script-src 'self'; img-src 'self'` plus
  `nosniff`/`X-Frame-Options: DENY`, no-store caching. The playground's only
  `innerHTML` site escapes first (`playground.js:69-101`). Pinned by
  `TestAdminTemplatesHaveNoTrustedHTMLOrInlineHandlers`,
  `TestSecurityHeaders`, `TestTemplateInjectionRendersEscaped`,
  `TestUsagePageIsCSPClean`.
- **Secret redaction on dashboard, editor, inspector (D15/DEV-4/DEV-5)**:
  dashboard shows only `set (env:VAR)`/`set (cmd)`/`set (inline)`/`unset` and
  header *names* + set/unset (`dashboard.go:196-214,248-260`), endpoint userinfo
  dropped and scrubbed (`:262-275`); the editor masks by byte span and never
  renders a secret (`mask.go`, `configeditor.go:137-165`); the inspector
  scrubs every frame and error detail and single-line-escapes identifiers
  (`inspector.go:286-305,418-442`). Pinned by
  `TestDashboardRedactsSecretsAndHeaderValues` (poisoned key, header, model key,
  Brave key, auth token), `TestDashboardMarksEnvCmdAndUnsetSecrets`,
  `TestMaskSecretsRoundTrip`, `TestMaskSecretsHeaderEmbeddingKey`,
  `TestPoisonedAuthorizationHeaderNeverStored`,
  `TestErrorDetailKeepsUpstreamBodyFramesStayGeneric`.
- **Config editor mask/restore byte fidelity, atomic save, no disk on failure**
  (`internal/config/mask.go`, `internal/admin/configeditor.go:58-133,194-233`):
  `«secret:N»` spans restore the exact bytes; an edited/unknown/duplicated
  placeholder or a new inline secret is rejected with the exact message; the
  fingerprint (keyed HMAC over file bytes + resolved secrets) rejects stale
  forms; validation is `LoadBytes` on the restored text before any write;
  save is temp + fsync + rename + directory fsync with mode preservation.
  Pinned by `TestConfigEditorRoundTrip` (byte-identical file),
  `TestConfigEditorEnvReplacementSaves`, `TestConfigEditorLiteralRejected`,
  `TestConfigEditorInvalidTOMLRejected`,
  `TestConfigEditorSemanticErrorRejected` (mtime+hash unchanged),
  `TestConfigEditorCrashSafety` (no temp files), `TestConfigEditorStaleFormRejected`,
  `TestRestoreSecrets*`, `TestMaskSecretsRoundTrip`; probe 2 independently
  reproduced the span shape and round trip.
- **Reload: restart-only refusal, in-flight snapshot semantics, live keys**
  (`internal/config/reload.go`, `internal/httpapi/snapshot.go`, `signal.go`):
  `port`, `db_path`, `admin.enabled`, `admin.prefix` are kept at the running
  value and named in `PendingRestartOnly`; the exact warning text is logged; a
  failed reload leaves the old generation serving and readyz green; the atomic
  pointer swap gives each request one captured generation. Pinned by
  `TestReloadRefusesRestartOnlyAndAppliesLiveKeys`,
  `TestReloadRefusesEveryRestartOnlyKey`, `TestReloadInvalidConfigKeepsServing`,
  `TestReloadRefusesPortAndAppliesNewModel` (exact warning + `pending_restart_only`
  log field), `TestReloadMidTurnKeepsOldModelAndNextRequestUsesNewModel`
  (captured upstream model IDs), `TestReloadPicksUpSecretEnv`,
  `TestAppliedSwapDoesNotAffectInFlightRequest`,
  `TestAtomicSourceConcurrentReaders`.
- **Recorder factory retention across reload** (`internal/instance/instance.go:109-120,323-333`,
  `cmd/goatuin/main.go:169-195`): `optionsFor` is the single composition source
  for boot and reload and re-appends `WithRecorderFactory` on every generation,
  closing over the process-wide store and ring. Pinned at the unit level by
  `TestWithRecorderFactoryBuildsPerRequestRecorders` /
  `...TakesPrecedenceOverRecorder`; note the cmd-level property has no test
  (see the test-gap row under divergences).
- **SQLite wiring** (`internal/store/sqlite/store.go`, `migrate.go`,
  `migrations/0001-0003`): one embedded forward-only set applied in lexical
  order in one transaction per file, `schema_migrations(version, applied_at)`,
  idempotent second boot; WAL + `busy_timeout=5000` on both pools, write pool
  `SetMaxOpenConns(1)` plus a four-connection read pool; foreign keys on with
  cascade; no dynamic SQL anywhere (the only dynamic statement is
  `ListRecent`'s static fragment concatenation with `?` arguments, verified
  column by column). Pinned by `TestOpenConfiguresWALAndBusyTimeout`,
  `TestSchemaIntrospection`, `TestMigrateSecondBootIsNoop`,
  `TestMigrateResumesForwardAfterPartialSet`, `TestConcurrentReadWrite`,
  `TestEmbeddedMigrationsAreOrderedAndUnique`.
- **Retention** (`internal/store/retention.go`, `sqlite/usage.go:83-138`,
  `sqlite/log.go:238-269`): request_log capped at 10,000 rows and 30 days,
  raw usage rolled up per `(day, model_alias)` and deleted atomically at 90
  days, daily + boot sweep, counts logged. Rollup and raw are disjoint by
  construction, so `DailyAggregate` never double counts; probe 3 confirmed the
  totals are exact and a repeated sweep adds nothing. Pinned by
  `TestPruneUsageRollsUpAndKeepsAggregates`, `TestPruneRequestLogRowCap`,
  `TestPruneRequestLogAge`, `TestPruneRequestLogCascadesTurns`,
  `TestRunRetentionPrunesAtBootAndDailyAndLogsCounts`,
  `TestUsageRetentionKeepsRollups`.
- **Inspector queue bound and metrics** (`inspector.go:512-603`): 1024 slots,
  drop-oldest, one consumer preserving per-request order, every drop increments
  `goatuin_inspector_dropped_total`, depth published as
  `goatuin_inspector_queue_depth`, ring filled before the queue, panics
  recovered. Pinned by `TestQueueDropsOldestWhenFull` (exactly the oldest two
  dropped, order preserved) and
  `TestStalledStoreDropsOverAThousandAndKeepsRing` (turn path never waits,
  counter > 1024, depth == 1024, ring still shows the turn), plus
  `TestRecorderFailuresNeverEscape`, `TestSecondOutcomeIgnored`,
  `TestConcurrentTurnsStayCorrelated`.
- **Playground capability stripping, model picker, persistence**
  (`internal/admin/playground.go`): the controller is called with
  `config = {"model": ...}` and no capabilities, so client tools are absent and
  server tools remain; the picker lists the whole catalog (D24); the full stored
  transcript is replayed; the user message is persisted before the turn and the
  assistant text after it with `context.WithoutCancel`. Pinned by
  `TestPlaygroundReplaysFullTranscriptWithoutClientTools`
  (upstream `tools == [suggest_command]`, transcript exact, picked model),
  `TestPlaygroundModelPickerListsFullCatalog`,
  `TestPlaygroundKeepsServerToolsWithoutCapabilities`,
  `TestPlaygroundConversationSurvivesRestart`, `TestPlaygroundScriptedTurnStreamsTextFrames`,
  `TestPlaygroundForwardsFramesInOrder`.
- **Route label slice** (`internal/httpapi/middleware.go:37-40,156-158`,
  `controller.go:220`, `instance/ports.go:123-129`,
  `store/recorder.go:122-133`, migration `0003`): the middleware computes one
  bounded label (`POST /api/cli/chat`, `admin`, `not_found`), the controller
  copies it into `RequestEvent.Route`, the store maps it to
  `request_log.route`, and the playground overrides `Scope.Route` with
  `"playground"`. Pinned by `TestScopeValues`, `TestAdminMountedAtPrefixOutsideCLIAuth`,
  `TestPlaygroundPersistsModelAndUsage` (`detail.Route == "playground"`).
- **Metrics auth seam** (`internal/httpapi/metrics.go`, `server.go:168-180,249-255`,
  `main.go:252-255`): `/metrics` is gated on `adminApp.Authenticate` (an
  `AdminSessions.Validate` check that never writes cookies), a nil checker
  denies, the redirect honours a non-default admin prefix, and the CLI bearer
  never unlocks it. Pinned by the P2 metrics tests plus
  `TestAdminPrefixCannotShadowReservedRoutes`, `TestAuthenticateForMetrics`.
- **CHANGELOG and ADRs**: all ten P3 spec entries are present in
  `[Unreleased]` (`check-changelog` green) and ADRs 0013-0016 exist with the
  rejected alternative.

## Divergences vs blueprint

1. **H2 is an implementation/classification divergence from D22.** D22 says
   everything outside the four restart-only keys is live-reloadable;
   `admin.session_ttl_hours` is reported live but fixed at boot. Either the
   implementation or the D22 reading must change.
2. **M4 is a deliberate runtime limitation not represented in the restart-only
   set.** D22 explicitly lists logging as live-reloadable, but only `log.level`
   is; `log.format` is refused with a log warning and is invisible to the
   dashboard indicator and the reload summary's pending list.
3. **`request_payload` is unimplemented (M1)** while P3-02 and P3-06 describe
   captured request payloads; the response half is implemented.
4. **The persisted timeline is truncated per timeline (4 KiB), not per payload
   as P3-06 reads** (L3), and the two frame-ring bounds (256 vs 1024) are
   undocumented magic numbers.
5. **D20's "dropped records" is implemented as dropped events (L1)**, which
   changes the degraded-mode semantics (partial rows / silent whole-request
   loss) rather than dropping whole records.
6. **The inspector package location** (`internal/observability/inspector`
   instead of `internal/observability/inspector.go`) is a documented deviation
   (CHANGELOG P3-06, ADR 0014) because `instance` imports `observability`. The
   related `store -> instance` edge (L2) is not documented anywhere.
7. **`set (inline)` is a fourth secret display state** beyond P3-05's enumerated
   `set`/`unset`/`env:VAR`/`cmd:...`. It reveals no bytes and is arguably
   better, but the DoD wording says only the enumerated forms appear.
8. **`go 1.26.0`** in `go.mod` (up from the blueprint's 1.25) because of
   `modernc.org/sqlite v1.60.1`; recorded in CHANGELOG and the BLUEPRINT diff.
9. **`admin.prefix` is compared raw (L6)** although the mount is normalized;
   semantically equal rewrites produce a false restart-required indicator.
10. **Test gaps against the P3 DoD claims**: no cmd-level test asserts that a
    reloaded generation keeps the recorder factory and still writes
    `request_log` rows; no test renders a request detail while it is still
    running or after queue drops (M3); no test covers the dashboard probe's
    redirect policy (H1).

## Fix list (ordered)

1. **H1**: route the dashboard probe through the guarded P1-12 transport and
   disable redirect following; add a redirect-not-followed test and a
   link-local-target rejection case.
2. **H2**: make `admin.session_ttl_hours` live (atomic TTL read in
   `SessionManager`) or move it into the restart-only set with a D22
   amendment and the dashboard indicator; add a TTL-only reload test.
3. **M1**: capture the redacted, truncated request payload into
   `request_log.request_payload` through the 3.11 recorder; add a recorder test
   asserting it is stored and redacted.
4. **M2**: make the persisted frame timeline unambiguous (JSON-per-line or
   escaped) and parse that; add a multi-line-payload test.
5. **M3**: render the inspector detail/list from the ring when an in-memory
   entry exists, or remove the unused `App.inspector` wiring; add the
   stalled-store UI case.
6. **M4**: resolve `log.format` (switchable handler or pending-restart entry),
   and stop reporting it in `LiveChanges`.
7. **L1/L2/L3**: decide queue drop granularity and document it in ADR 0014;
   move or document the `store -> instance` edge; unify the frame bounds and
   per-frame truncation.
8. **L4/L11**: replace the session DELETE+INSERT refresh with an UPDATE; order
   the reload so level/scrubber mutations cannot survive a failed `Apply`.
9. **L9/L10/L13/L14**: pass the shared DEV-4 scrub set to the dashboard; cycle
   chart colours; match both NoopStore forms; reject overlapping admin
   prefixes.
10. **L5/L6/L7/L8/L12**: decide the username-timing disclosure; normalize the
    prefix comparison; move to `golang.org/x/term`; delete the stale playground
    comment; record the CSRF-before-rate deliberate exception.
11. Re-check the P3 DoD checkboxes after the above; the remaining deferrals
    should be the P4-owned docs/security-note items only.

## Verdict

**Request changes.** The P3 surface is large and mostly high quality: the
password and session handling is careful (PHC bounds, constant-time verify,
hashed tokens, fixation rotation, sliding TTL), the D19 ladder is implemented in
the documented order with real tests, CSRF is enforced on every state-changing
route including login/logout, the config editor's mask/restore/fingerprint
design is genuinely byte-faithful and writes atomically with a crash-safety
seam, the SQLite layer is WAL + busy_timeout + split pools with parameterized
SQL everywhere and an idempotent forward-only migration set, retention rollup is
provably double-count-free, the inspector queue is bounded and counted with the
ring filled ahead of it, the playground strips capabilities and is tested
against the captured upstream body, and the route label now flows end to end
into `request_log.route`. The suite is green under `-race` and `make lint`
passes.

Two findings block sign-off. The dashboard reachability probe is an unguarded,
redirect-following outbound dial on a web-reachable page, which defeats the
DEV-2/D14 dial-time guard that P1-12 exists to enforce (H1). And a reload that
changes `admin.session_ttl_hours` reports the change as applied live while the
session manager keeps the boot TTL, which is precisely the "reload reports
success while lying" failure D22 forbids (H2). The Medium findings then matter
for the P3 DoD: the request payload half of the inspector is never captured,
the persisted timeline can be corrupted or forged by ordinary multi-line model
text, the inspector ring has no admin read path, and `log.format` is refused but
reported inconsistently. Fix H1/H2 and M1/M2 before P3 sign-off; M3/M4 and the
Low items can follow in the phase-close pass.
