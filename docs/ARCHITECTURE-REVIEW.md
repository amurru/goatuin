# Architecture Review: goatuin blueprint

Reviewer: architecture-strategy. Scope: `docs/BRIEF.md`, `docs/BLUEPRINT.md` (53 specs, D1-D17),
plus targeted verification against the pinned upstreams (`atuinsh/atuin-ai-core` @ `v0.4.0`,
`atuinsh/atuin-ai` @ `main`) via the GitHub contents API. Operator decisions 1-5 (concise flag,
playground models, cost display, metrics auth, linux-only release matrix) are folded in as
settled input.

## 1. Verdict

**Approve with conditions.** The blueprint's load-bearing claims survived every spot check I
ran against the pinned sources: the standalone RequestEnv and `match _` 404 (`router.ex:28-54`),
the `llm_selection_disabled` gate clearing `prompt_fn` (`config_domain.gleam:145-161`), models
key order `models`-then-`default` (`controller.gleam:82-85`), error message tables
(`controller.gleam:878-904`), the 60s/300s engine timeouts (`driver.gleam:57,74`), tool
timeouts 10s/35s (`web_tools.gleam:77,124`), iteration cap 50 (`loop.gleam:30`), inline store /
null recorder / open limiter composition (`instance_core.gleam:125-268`), SSE headers
(`streaming.gleam:23-26`), and the e2e mirror scenarios (`server_test.exs`). The seams
(protocol leaf, engine FSM purity, provider interface, segregated store interfaces) are the right
ones and match the Gleam split. The conditions: (a) the operator's concise-prompt decision needs
one precise design condition so it does not silently enable free-form model selection; (b) the
inspector recorder hook that P3-06 depends on is never defined in P1-05; (c) two NFR guards are
missing (unbounded inspector queue, Argon2id login DoS); (d) the release matrix must be
corrected to linux-only per operator decision 5; (e) the keepalive rationale rests on a client
deadline that does not exist in the client source - the mechanism stays, the rationale must be
fixed before it is published in a README.

## 2. One-way doors

| Door | Right call now? | Cheapest insurance |
|---|---|---|
| **SSE wire contract** (event set/order, headers, error codes+messages, 404/401 shapes, `credits` omission) | Yes - frozen by released Rust clients (`stream.rs:199-266` shows exact consumption: `done`/`error` terminate the read loop) | It is copied, not designed: goldens + fixture replay + the P1-11 redaction tests. Keepalive comments must stay non-semantic (they do, P1-07). |
| **Models endpoint bytes** (D7) | Yes - verified `controller.gleam:82-85` emits `models` before `default`; the brief's example (`BRIEF.md:62`) is the wrong order and the blueprint is right | Byte-exact test in P1-04 already pins it. |
| **SQLite schema v1** (`0001_init.sql`, forward-only) | Yes - but note 4 KiB payload truncation is permanent for recorded rows | Interface-segregated repositories (3.3) are the real insurance; the truncation cap is app-level (column is TEXT) so it can be raised later without a migration. |
| **Config schema** (per-model override keys, secret forms, `schema_version`) | Yes - superset of the Elixir shape; verified the Elixir accepts string/`env`/`cmd` secrets (`config_server.ex:70-108`), so the shapes compose | Unknown-key tolerance (3.8) makes future key removals degrade silently - document extension keys in CONFIG.md under a clearly-marked goatuin section. The new concise flag (operator decision 1) lands in this door: its name becomes operator-facing. |
| **Auth model** (CLI bearer vs DB-session admin, never crossing) | Yes - 3.9 is clean; operator decision 4 confirms D5 | The split middleware means tightening `/metrics` later is a config change, not code. |
| **Package boundaries** (3.2 import rule; protocol leaf; engine I/O-free) | Yes - mirrors the Gleam `engine/loop` vs `http/driver` split | The P0 DoD lint rule; cheap now, expensive later. |
| **Tool-call ID relay rule** (R2: never generate/rewrite IDs) | Yes - breaking it breaks continuation round-trips | Already tested via `duplicate_tool_completion_is_ignored` (P0-15). |
| **Provider seam** (`PrepareRequest`/`NewStreamDecoder`) | Yes - minimal surface, two implementations | Being minimal is the insurance; do not grow it (e.g., no streaming-write hook) without an ADR. |
| **License/attribution** (Apache-2.0 + NOTICE for ported prompt/tool text and fixtures) | Yes | One-way once releases are published; get NOTICE right in P0-01. |

No door is wrongly taken. The two semi-doors created *by this review's inputs* are the concise
flag's config key and the `[[models]]` extension keys; both are insured by 3.8's
unknown-key tolerance plus documentation.

## 3. System-level conflicts

**Stateless CLI path vs persisted playground.** No real conflict: P3-09 replays the full
transcript through the stateless controller, so persistence is presentation-only and engine
state stays request-scoped. Verified the tool list makes pause-for-client-tools impossible in
the playground (no capabilities -> no client tools in the list, and `suggest_command` is
terminal per P0-14). Residuals to state in P3-09: playground turns mix into the same
`request_log`/`usage_events` (route label exists - good), and with operator decision 2 the
playground can drive *any* catalog model, so a compromised admin session can burn upstream
tokens; that is accepted admin-trust risk, but the README security notes should say so.

**One engine, two auth realms.** Handled by 3.9 (no shared auth middleware; cookies never read
by CLI handlers; bearer never unlocks admin). The playground calls the controller in-process,
not over `/api/cli/chat`, so no realm crossing occurs. Clean.

**Prompt parity vs per-model knobs.** `temperature`/`max_tokens`/`reasoning`/extra-body ride in
the upstream body only - they never touch prompt bytes, and the reserved-key guard (P0-18)
keeps `messages`/`tools`/`stream`/`model` untouchable. The genuine conflict is the concise flag
(operator decision 1): see D2 below - the danger is that "expose concise" is implemented by
flipping `llm_selection_enabled`, which would also change *model selection* semantics.

**One Store for audit, auth, playground.** Contention is fine (see NFR numbers), but two real
gaps: (1) the inspector's async DB persistence queue is unbounded - "best-effort, never
blocks" (P3-06) permits an unbounded channel that grows without limit behind a stalled DB;
(2) `/login` runs Argon2id at m=64 MiB per attempt, unauthenticated and unthrottled - a
memory/CPU DoS amplifier (D9). Both are fixable with small guards (required changes 3, 4).
Also note `/readyz` couples CLI serving readiness to the DB ping even though the CLI path works
without the store (NoopStore mode exists, P3-01); acceptable, but document that a full DB
volume makes readyz 503 while CLI turns still succeed.

**Metrics/health vs AUTH_TOKEN.** D5 (confirmed by operator decision 4): `/metrics` open when
no token is configured. The families expose model names and token volumes only - acceptable, but
it must be called out in the README security notes ("set `auth_token` on internet-facing
boxes"). `/healthz`+`/readyz` unauthenticated is standard; readyz reason strings leak minimal
info ("db unreachable", "no model resolves").

**Hot reload vs in-flight turns.** The snapshot-at-admission design (3.10, tested in P3-08) is
correct. The gap is reload *scope*: P3-08 logs "admin/db changes" but never says which keys are
reload-immutable. `db_path`, `admin.prefix`, and `port` cannot take effect without reopening
SQLite or re-mounting the mux; a SIGHUP that "succeeds" while silently not applying them is a
lie. Enumerate restart-only keys and refuse/log on change (required change 7).

**Per-model timeouts vs the "60s client deadline".** The premise is wrong: the client has *no*
stream deadline. `client/src/stream.rs:153` builds a bare `reqwest::Client::new()` (no timeout)
and the eventsource loop (`stream.rs:199-274`) has no idle watchdog; the only client timeouts
are the 10s models fetch (`models.rs:40`), a 5s confirmation timer (`fsm/mod.rs:290`), and
client-side shell tool timeouts. The 60s number is the *engine's own* inactivity constant
(`driver.gleam:57`). Nothing about the design needs to change - keepalives and the watchdog are
still right (see D17) - but R8/D17/README must not claim the client enforces 60s. Separately:
the watchdog must not be reset by keepalive writes; P1-06's acceptance ("keepalives at
15/30/45s, then fail at 60s") pins this correctly - keep that test.

**Retries vs no-text-before-first-byte.** Correctly scoped (P1-08: only connection errors and
pre-stream 429/5xx; mid-stream never retried). Two notes: say explicitly that
`timeout_seconds` (default 300 = `llm_stream_timeout_ms`, `driver.gleam:74`) is **per attempt**,
so worst case with the default retry budget is ~900s+backoff before the client sees an error,
covered by keepalives; and confirm the retry backoff's jitter does not exceed the
`Retry-After`-honoring rule already specified.

**Dormant concise prompt (D2) - now the concise flag.** Verified the dormancy analysis:
`llm_selection_disabled` clears `prompt_fn` unconditionally
(`config_domain.gleam:145-161`) and the standalone env sets it false (`router.ex:29`), so
`prompt_fn: "concise"` never survives on the reference server; the concise builder exists and
is reachable only through that gate (`prompt.gleam:53-55,189`). The operator now wants it
exposed. **Design condition:** the flag must restore `prompt_fn` *after* the reference gate runs
with `llm_selection_enabled=false` - it must NOT set `llm_selection_enabled=true`, because
that flag additionally switches model selection to raw-string passthrough
(`llm_selection_gated`, `config_domain.gleam:132-143,383-399`): unknown `config.model` values
would stop decaying to the default and become `CustomModel`/"openrouter:"-prefixed IDs that
goatuin's per-model backend cannot resolve, turning the 200-decay behavior (P1-05) into 400s -
a far larger, undocumented divergence. Default false; both states tested end-to-end against the
existing P0-11 concise goldens; divergence documented in README/CONFIG.md.

## 4. NFR review (budgets and violations)

- **Memory per turn.** Typical (100 KB conversation): <1 MiB. Worst case: 16 MiB body (D6)
  decodes to roughly 2-3x in Go structures (~40 MiB), plus the system prompt (~21 KB), plus
  *unbounded* accumulated response text - parity forbids capping it (Gleam does not), and no
  default `max_tokens` is sent, so a runaway upstream over a 300s call can accumulate hundreds
  of MB. Budget to state: ~1-5 MiB/turn steady state; document the pathological ceiling and
  recommend operators set per-model `max_tokens` in CONFIG.md. Do not add a hard cap (it would
  be a behavior change); an optional `max_inflight_turns` guard, default off, is the honest
  mitigation for parity.
- **Goroutine lifecycle on disconnect.** Sound: driver-owned set, request-context cancel, drain
  to upstream completion, `runtime.NumGoroutine` settle test (P2-07). Budget: a disconnected
  turn holds its reader up to the 300s call cap. Acceptable; say so in docs.
- **Upstream idle.** Verified anchors: 60s inactivity (`driver.gleam:57`, message text at
  `409-410`), 300s total (`driver.gleam:74`), tools 10s/35s (`web_tools.gleam:77,124`),
  "Tool execution timeout" (`driver.gleam:445`). Keepalive 15s covers idle windows.
- **SQLite write contention.** Per CLI turn: 1 request row + N turn rows + 1 usage row (3-5
  typical, 52 at the 50-iteration cap). At 20 turns/s that is ~100-200 small writes/s against a
  single modernc writer in WAL - comfortably within its envelope (thousands of small
  inserts/s). The real risks are the unbounded inspector queue (change 3) and the retention
  prune sharing the writer - already batched per R4. Race-detected in CI (P4-03).
- **Body/payload caps.** CLI 16 MiB (D6) - note the reference mounts `Plug.Parsers` with no
  explicit length (`router.ex:15`), so the framework default (8 MiB, 413) applies; goatuin's
  16 MiB then 400 is a deliberate divergence to document. Config editor 1 MiB (P3-07) is
  specified; the **admin-side shared body limit is not** - pick a number (2 MiB suggested).
- **Log volume.** ~6-10 lines/turn typical; a 50-iteration pathological turn ~200 lines. Fine.
- **Startup/readiness.** Migrations one transaction per file, retention at boot; sub-second
  boot expected, well inside the compose 30s healthcheck. One test-design flaw: P1-10's
  "readyz flips 503 -> 200 across a config swap" is nearly unreachable - boot fails on invalid
  config and SIGHUP refuses it (P3-08), so the only live 503 trigger is the DB ping. Reword the
  acceptance to the reachable case.
- **Observability gaps.** Missing: dropped-inspector-writes counter (pairs with change 3),
  active-turns gauge, store write latency/queue depth, Go runtime gauges + `goatuin_build_info`
  (hand-rolled, no library needed). All cheap; all non-blocking.

## 5. Sequencing review

The two parallel tracks are *mostly* independent: the Responses adapter (P2-01/02) needs only
P0-16/P0-13 for its core, but its config integration waits on P1-01 (`protocol` per-model key);
the store track needs P1-01's `db_path`. Both are small couplings - note them, no reordering
needed. Goldens are not circular: P0-11's goldens are hand-transcribed from `prompt.gleam`,
not generated from the Go serializer, and the tool serializer (P0-09) precedes the definitions
(P0-10) that use it - no unrecoverable ordering mistake exists.

The one real dependency flaw: **P3-06 depends on "P1-05 recorder hooks" that P1-05 never
defines.** P1-05 step 13 says only "record the outcome ... best-effort"; P3-06 needs per-frame
timeline events (status/text/tool_call/tool_result/error with timestamps), per-call TTFT, and
tool sequences. If P1-05 lands an outcome-only hook, P3-06 must rework the controller and
driver. Define the recorder event vocabulary where the events already flow (P1-06's observer)
or in P1-05, before either is implemented (required change 2, blocking).

Minor: P2-04 correctly waits for P1-05 (request-byte comparison needs the controller); P2-05
correctly waits for P1-06's observer events, which *are* enumerated there. P3-09's dependency
on P1-05 is fine.

## 6. Decisions D1-D17

- **D1** (leading turn context, no cache points, no `parallel_tool_calls`) - agree; verified
  via the P0-18 mirror of `openai_endpoint` and the e2e upstream assertions
  (`server_test.exs:166-169`). Porting the OpenRouter trailing layout without emitting it is
  justified: the recorded fixtures contain `cache_control` bytes the projection must decode.
- **D2** (concise dormant) - the *analysis* is verified correct
  (`config_domain.gleam:145-161`, `router.ex:29`), but the operator has overridden the default.
  Now **needs the design condition** in section 3: a separate post-gate restore of
  `prompt_fn`, never an `llm_selection_enabled` flip. This is the single most trap-prone item
  in the plan.
- **D3** (Responses layout) - agree on layout; one guard: OpenAI's Responses `store` defaults to
  true, i.e. the provider retains conversation content. Since `previous_response_id` is never
  sent, explicit `store: false` costs nothing and matches a self-hosting project's privacy
  posture. Recommend flipping.
- **D4** (no 405s) - verified (`router.ex:48-54`). Implementation trap to note in P1-03: Go
  1.22+ method-pattern `ServeMux` *auto-emits 405* for a path registered under a different
  method; suppressing it to 404 requires deliberate handling. The acceptance test already pins
  the behavior.
- **D5** (auth split, `/metrics` bearer-when-configured) - operator decision 4 confirms;
  agree. The README must recommend `auth_token` for internet-facing deployments (open metrics
  otherwise).
- **D6** (16 MiB) - agree, but document the reference's 8 MiB/413 default as a known divergence
  (see NFR caps).
- **D7** (models key order) - verified the blueprint is right and the brief's example
  (`BRIEF.md:62`) is wrong (`controller.gleam:82-85`). Keep the golden.
- **D8** (inspector full/4 KiB default) - agree; redaction tests (P3-06) are the load-bearing
  part and they exist. 4 KiB x 10k rows ~ tens of MB - fine.
- **D9** (Argon2id t=1, m=64 MiB; CLI-only bootstrap) - parameters fine, no web wizard is
  right. **Needs a guard**: 64 MiB per concurrent verification behind an unthrottled
  unauthenticated `POST /login` is a DoS amplifier. Add per-IP+username rate limiting and cap
  concurrent verifications (~2). (Required change 4.)
- **D10** (`credits` never emitted) - verified `instance_core.gleam:125-136` and the comment
  that released clients tolerate omission. Agree.
- **D11** (any RFC 4122-shaped UUID) - agree; mirrors the FFI (`ffi/uuid.gleam` external
  `valid`). P0-19's test matrix is the insurance.
- **D12** (retention defaults) - agree.
- **D13** (modernc) - agree; it is genuinely the only no-cgo option, and R4's mitigations
  match the write-volume analysis above.
- **D14** (SSRF: no private-IP filtering of operator base URLs) - agree with the analysis:
  goatuin dials only operator-configured endpoints plus `api.search.brave.com` /
  `api.firecrawl.dev`; `web_scrape` targets are fetched by Firecrawl, not goatuin. Documented
  trust boundary + deferred flag is the right call. Note the config editor makes that trust
  web-reachable, which is acceptable (admin = operator trust, CSRF-protected writes).
- **D15** (masked-span config editing) - strong design, agree. One hole: an operator's *literal*
  secret in a random header (e.g. `Authorization = "Bearer sk-live-..."` without `{{api_key}}`)
  is invisible to both the masker (works on known key names) and the dashboard redaction -
  the dashboard would render it raw. Guard: redact all `[request.headers]` values on the
  dashboard (name + set/unset) and treat un-masked unknown inline strings as a validation
  warning, not an error.
- **D16** (hand-rolled UUIDv7) - agree; ~30 lines, RFC 9562, test-pinned.
- **D17** (15s keepalive) - agree with the *mechanism* (it also covers silent server-tool
  windows, and comment frames are ignored by conformant SSE parsers; the P1 TUI demo proves it
  end-to-end). The *rationale* must be re-anchored: no client deadline exists
  (`stream.rs:153,199-274`); the true anchors are the engine's own 60s inactivity kill
  (`driver.gleam:52-57` - which the keepalive does not and must not reset) and proxy idle
  timeouts (nginx's default 60s). Fix R8/README wording before publication.

## 7. Test strategy critique (no capture from the original)

**Actually provable** (because recorded upstream bytes already exist in the core repo - the
no-capture constraint costs nothing here): decoder behavior on all 7 OpenRouter captures;
tools-array byte equality (the fixtures pin 8 of 10 tool definitions exactly); usage
normalization, capabilities, safety, upgrades, config gates, loop/turn/stream FSM dispatch (all
ported Gleam tables); SSE frame bytes; controller error mapping; models bytes; router
404/401; keepalive/retry/timeout behavior against scripted fakes.

**Provable but weaker than it looks:** full system-prompt bytes. The goldens are
hand-transcribed expectations checked against hand-transcribed Go constants - one misreading
applied to both passes silently. The anchors (3.6) and PR side-by-side review reduce but do
not eliminate this. Cheap strengthening: the 7 recorded fixture *request bodies* contain
engine-produced `messages` including a system prompt; if any fixture's request context matches
a golden matrix cell, those recorded bytes are an independent, non-hand-made prompt oracle.
Check during P0-11 (required change 15).

**Unprovable - must be labeled, not implied:** (1) "drop-in replacement" as an end-to-end
property: what is proven is equivalence to the transcribed sources, not to the running original
server; the README parity statement should say exactly that. (2) Responses API behavior: no
reference implementation, no recorded captures; hand-authored fixtures prove conformance to
the *documented* event set only; providers deviating from OpenAI's events are a known unknown
(R3 says this honestly - carry the label into the README). (3) Real Brave/Firecrawl shaping:
canned bodies only; live API drift is out of scope. (4) The Elixir mirror test "unknown model
alias is a 400" is itself loose (`server_test.exs:206-225` asserts `200 or 400` with a comment
saying decay is the behavior); goatuin's P1-05 test pinning a 200 full stream is *stronger*
than its mirror - keep it, but note the asymmetry so a future reviewer does not "fix" it
downward. (5) The `response.incomplete`-as-empty choice (P2-02) is a hand-made decision, not a
ported one - label it.

## 8. Required changes before the human gate

Blocking:

1. **Concise flag design condition** (operator decision 1): spec the flag (P1-01 key +
   P1-05/P0-11 tests) as a post-gate `prompt_fn` restore with `llm_selection_enabled`
   fixed at false; default off; e2e tests for both states against the concise goldens;
   README/CONFIG.md document the divergence. Rationale: `config_domain.gleam:132-161`.
2. **Define the inspector recorder event vocabulary** in P1-05/P1-06 (per-frame, per-call,
   outcome events) so P3-06 consumes rather than invents it; otherwise P3-06 reworks the
   controller.
3. **Bound the inspector persistence queue** (P3-06): bounded, drop-oldest (e.g. 1024), with a
   `goatuin_inspector_dropped_total` metric. "Best-effort" alone permits unbounded growth.
4. **Admin login guard** (P3-03/D9): per-IP+username rate limit + concurrent-verification
   cap (~2) around Argon2id (64 MiB/attempt); tested.
5. **Release matrix** (operator decision 5): P4-03 and the P4 DoD drop darwin and windows
   targets; v1 ships linux amd64+arm64 binaries + multi-arch linux images only; strike "all 5
   binaries".
6. **Fix the keepalive rationale** in R8/D17/README: there is no client-side 60s deadline
   (`stream.rs:153`, no idle watchdog); anchor on the engine's 60s inactivity constant
   (`driver.gleam:57`) and proxy idle timeouts; keep the P1-06 test that proves keepalives do
   not reset the watchdog.

Non-blocking:

7. P3-08: enumerate restart-only keys (`port`, `db_path`, `admin.prefix`); log-and-refuse on
   change instead of implying they applied.
8. P1-08: state that `timeout_seconds` is per attempt; note the ~900s worst case with default
   retries and that keepalives cover it.
9. P2-01/D3: send explicit `store: false` on Responses requests; one-line privacy rationale.
10. P3-05/D15: redact all `[request.headers]` values on the dashboard (name + set/unset).
11. 3.9: give the admin surface an explicit body-limit number (2 MiB suggested).
12. P1-01/D6: document the reference's Plug.Parsers 8 MiB/413 default vs goatuin's 16 MiB/400.
13. P1-03/D4: note the ServeMux auto-405 mechanism that must be suppressed.
14. P2-05: add active-turns gauge, store write latency/queue depth, Go runtime gauges,
    `goatuin_build_info` (pairs with change 3's drop counter).
15. P0-11: check the fixture request bodies for a usable independent prompt oracle; use it if
    present.
16. README: parity-provability labels per section 7 (transcribed-and-replayed, not
    differentially tested; Responses = documented-shape conformance; web tools = canned
    fixtures); security notes for open `/metrics` without `auth_token` and playground model
    access (operator decisions 2, 4).
17. P1-10: reword the readyz acceptance to the reachable 503 trigger (DB ping), since invalid
    configs cannot reach a serving state.
18. 3.4/P1-05: include the ported-but-unreachable controller errors `Disabled`
    (`feature_disabled`, `controller.gleam:895-899`) and `Disconnected` (499
    `client_disconnected`, `905-909`) so the taxonomy table is complete.

**Operator-decision impact:** decision 1 creates the only new (semi) one-way door - a new
operator-facing config key in the schema, plus the sole intentional wire-visible divergence
(prompt bytes under the flag); both insured by default-off, tests, and documentation. Decision
4 leaves an accepted residual (open `/metrics` without a token) - documentation, not code.
Decisions 2, 3, and 5 create no new doors or NFR risks; decision 5 strictly reduces release
surface.
