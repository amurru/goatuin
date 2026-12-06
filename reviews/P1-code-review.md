# P1 Code Review: config, instance, HTTP shell, driver, egress guard, boundaries

Reviewer: code-reviewer. Read-only review of everything P1 added on top of the
P0 snapshot: `internal/config`, `internal/instance` + the `internal/provider`
seam, `internal/observability`, `internal/httpapi` (shell, auth, version,
middleware, health, models, controller, errors, recorder, sink, e2e),
`internal/domain/prompt/{date,context}.go`, `internal/engine/driver`,
`internal/provider/transport`, `internal/buildtest` (P1-13/P1-14 and the
single-source check), `cmd/goatuin`, ADR 0009/0010, SECURITY.md, CHANGELOG,
and the P1 docs.

Reference: `docs/BLUEPRINT.md` Revision 5 (P1-01..P1-14, D1-D30,
3.2/3.11/3.12/3.13/3.14), `reviews/P0-code-review.md`,
`reviews/P0-fix-review.md`, and the pinned upstream at
`/tmp/opencode/goatuin-ref` (`atuin-ai-core@v0.4.0`, `atuin-ai@main`). The
gleam_stdlib v1.0.3 `decode.optional` / `optional_field` semantics were
checked against the pinned dependency source.

Basis labels: **executed** = I ran it in this session; **probe** = executed
via `go test -overlay` with scratch files under `/tmp/opencode/p1probe`
(nothing written into the repo); **read** = verified by reading source/tests
only.

## Execution disclosure

Commands run (executed):

- `go build ./...`, `go vet ./...`, `gofmt -l .` - all clean.
- `go test -count=1 ./...` - all packages ok.
- `go test -race -count=1 ./...` - all packages ok.
- `make lint` - `check-changelog`, `check-exec`, `check-boundary`, `gofmt`,
  `vet` all pass.
- `./bin/goatuin -config internal/config/example/config.example.toml` - prints
  `loading is not implemented yet`, exit 1 (H1).
- Five overlay probes (repo untouched):
  1. sampling keys: loaded a config with `temperature`/`max_tokens` and
     printed the prepared upstream body (H2);
  2. duplicate headers: `[request.headers] Authorization` +
     `[models.extra_headers] Authorization` (M3);
  3. `session_id`/`invocation_id` wrong-typed request bodies (M6, L1);
  4. captured logger on a pre-stream 400 (M1) and a recorder capturing
     raw identifiers (M2);
  5. driver retry: three 503 attempts against a recording observer (M4).

Read-only: the pinned Gleam sources, the fixture tree, ADRs, docs, and one
targeted fetch of the pinned gleam_stdlib v1.0.3 `decode.gleam` from
`raw.githubusercontent.com` to confirm `optional`/`optional_field` semantics
(M6). No other network; no process execution outside `go test` / the built
binary; no repository modification.

## Findings

### High

**H1. The live server is not wired: the binary still cannot serve, so the P1
demoable and the "boots from config" DoD are unmet.**
- Files: `cmd/goatuin/main.go:3-6` ("scaffold ... live server is wired up in a
  later milestone"), `cmd/goatuin/main.go:67-74` (`-config` prints "loading
  is not implemented yet", exit 1); `internal/httpapi/server.go:125-127`
  ("It owns no listener or http.Server; boot wiring constructs those around
  Handler"). A repo-wide grep finds no `http.Server`, `ListenAndServe`,
  `Shutdown`, `signal.Notify`, or `func Serve` anywhere.
- Evidence (executed): the built binary exits 1 with the "not implemented"
  message for a valid config. The P1 stack is composed only inside
  `internal/httpapi/e2e_test.go` (`e2eStartStack`), never by production code.
- Impact: the P1 "Demoable" (the Rust TUI pointed at goatuin) cannot be run;
  `docs/BLUEPRINT.md` P1 DoD "`goatuin` boots from
  `server/config.example.toml`" is false for the binary; `port`, `[log]`,
  `keepalive_seconds`, the logger's secret set, the instance observer, and the
  web-tool transport have no production wiring path. The P1 libraries are
  real and e2e-tested; the phase deliverable is not.
- Fix: add the lifecycle to `internal/httpapi` (per 3.2's "the server
  lifecycle lives in httpapi": an `http.Server` constructor/serve function,
  listener, graceful shutdown) and make `cmd` a thin boot shim: `config.Load`
  -> `observability.New` (level/format plus every resolved secret) ->
  `instance.FromConfig` (observer, recorder, `httpapi/transport.New()`) ->
  `NewController` + `driver.New(nil, WithKeepaliveSeconds(cfg.KeepaliveSeconds))`
  -> `httpapi.Serve`. If the lifecycle is intentionally deferred, record the
  deferral in the blueprint/CHANGELOG and downgrade the P1 DoD instead of
  claiming a live server (PROTOCOL.md says "P1 live").

**H2. Per-model `temperature` and `max_tokens` are parsed, validated, and
documented as live, but never reach the upstream request.**
- Files: `internal/config/config.go:116-118` (`Temperature`, `MaxTokens`,
  `Reasoning` fields), `internal/config/load.go:464-483` (parsed), `:524-540`
  (stored on `Model`); `internal/provider/provider.go:23-30`
  (`ChatRequest` has only System/Messages/TurnContext/Tools);
  `internal/provider/chatcompletions.go:34-41` forwards only those four;
  `internal/provider/openaiendpoint/prepare.go:99-140` writes
  `tools,stream,model,messages,...extra` and nothing else. `grep -rn
  "MaxTokens|Temperature"` outside `internal/config` finds only unrelated
  `usage`/`stream` identifiers.
- Evidence (probe): a model with `temperature = 0.2` and `max_tokens = 123`
  prepares `{"stream":true,"model":"m","messages":[]}` - neither key, and no
  `max_completion_tokens`, is present.
- Impact: `docs/CONFIG.md:80-81` says temperature is "Passed to the upstream
  request when set" and `max_tokens` "Maps to `max_completion_tokens`"; both
  are false. `docs/SECURITY.md:242` relies on `max_tokens` as the operator's
  memory ceiling; that control is inert. A per-model `reasoning` table is
  carried but unused for chat-completions (acceptable until P2-01, but it
  should be labeled).
- Fix: thread the resolved sampling knobs through `provider.ChatRequest` into
  the adapter (or store them on `openaiendpoint.Options` and have
  `PrepareRequest` write `temperature` and `max_completion_tokens`), pin the
  body key order, and add a recorded-request test asserting both fields. Until
  then, either remove the keys or label them "validated, not yet applied".

### Medium

**M1. The request-scoped logger is created but never reaches the controller or
the driver, so turn and failure log lines have no request correlation.**
- Files: `internal/httpapi/middleware.go:149-154` creates `active :=
  logger.WithRequest(...)` and uses it only for the start/finish lines; the
  `Scope` (`middleware.go:21-37`) does not carry it. `controller.go:38,47,266`
  logs pre-stream failures on the base logger; `controller.go:237` passes
  `scope.Instance.Observer()` (the boot logger), so `LlmCallStarted`,
  `LlmCallFailed`, `TurnCompleted`, and `[cli_chat] request failed` have no
  `trace_id`, `session_id`, `model`, or `invocation_id`.
- Evidence (probe): a 400 missing-messages request logs
  `[cli_chat] request failed (pre-stream): missing messages` with no
  `trace_id`; the start/finish lines have a `trace_id` but empty
  `session_id`/`invocation_id`/`model_*` fields.
- Impact: P1-09's "request-scoped logger carries session_id, trace_id, model,
  invocation_id, user_agent_version" holds only for the middleware's own two
  lines. A production incident cannot join the failure line to the LLM lines
  of the same turn. It also means the per-request secret scrubber is not the
  one writing the turn lines (though the base scrubber is shared).
- Fix: put the `active` logger on the `Scope`; after resolution the controller
  should build a child with `SessionID`, `InvocationID`, `ModelAlias`,
  `ModelID`, `Protocol` and pass it as the driver's per-request `Observer`
  (e.g. `in.Observer = instance.ObserverFromLogger(requestLogger)`), and use
  it in `preStreamError`. Add a capture test asserting the failure line and
  `llm_call_failed` carry the trace/session/model fields.

**M2. DEV-5 is not applied at the inspector seam: `RequestEvent.InvocationID`
and `ClientVersion` are recorded raw, unbounded, contradicting PROTOCOL.md.**
- Files: `internal/httpapi/controller.go:182-192` passes `invocationID` and
  `clientVersionValue(scope.AppVersion)` unchanged to
  `instance.RequestReceived`; `internal/instance/ports.go:118-128` is the
  inspector payload; `internal/httpapi/recorder.go` forwards it unchanged.
  The log path sanitizes (`logging.go:157-171`), but the recorder path does
  not.
- Evidence (probe): `invocation_id` with a newline and ANSI escape
  (`bad\n\x1b[31mID`) is captured by the recorder as `"bad\n\x1b[31mID"`
  (raw), and there is no length cap (body limit is 16 MiB).
- Impact: `docs/PROTOCOL.md:200` states `invocation_id` is echoed into the
  inspector "after single-line sanitization"; it is not. The P3 inspector
  (and any dashboard that renders it) would receive control characters and
  arbitrarily long client input. DEV-5's whole point is one sanitized value
  before any log or inspector payload; the wire/upstream value stays original.
- Fix: sanitize at emission (`observability.SanitizeIdentifier`) for the
  recorder event while keeping the raw value for any upstream use; add a test
  asserting the recorded value is one line, capped, and equals
  `SanitizeIdentifier(raw)`.

**M3. `mergeHeaders` does not deduplicate, so a header present in both
`headers` and `extra_headers` is sent twice (two `Authorization` lines).**
- File: `internal/config/validate.go:169-183` (`mergeHeaders` appends base +
  extra and sorts; no map). `internal/config/load.go:449-454` also injects the
  default `authorization: Bearer {{api_key}}` when `headers` is nil and
  `extra_headers` is non-empty, even if the extra already contains an
  Authorization header. `internal/provider/openaiendpoint/prepare.go:63-65`
  uses `Header.Add`, so both lines go on the wire.
- Evidence (probe): `[request.headers] Authorization = "Bearer base"` plus
  `[models.extra_headers] Authorization = "Bearer extra"` produces
  `content-type`, `Authorization: Bearer base`, `Authorization: Bearer
  extra`; with no `[request.headers]` but a global `api_key`, it produces
  `Authorization: Bearer extra` and `authorization: Bearer sk-base`.
- Impact: a plausible operator config (override the auth header per model)
  sends an ambiguous duplicate Authorization header. Upstreams commonly
  reject or ignore duplicate auth headers; the operator's explicit override
  does not win as `mergeBody` does. Not covered by any test (all header tests
  use distinct names).
- Fix: merge case-insensitively into a map (extra wins, matching `mergeBody`),
  skip the default-auth injection when the effective set already has an
  authorization header, and add tests for both duplicate spellings/cases.

**M4. Retry attempts are not logged; only the final failure is, so P1-08's
"each attempt logged with status" is unmet.**
- Files: `internal/engine/driver/pipeline.go:81-121` (`runPipeline` has no
  observer/logger; each `runAttempt` result is consumed internally),
  `internal/engine/driver/driver.go:838-859` (`observeFailure` runs only for
  the final synthesized failure). `retry.go` has no logging hook.
- Evidence (probe): a 503 upstream with budget 2 records 3 upstream hits but
  exactly 1 `llm_call_failed` observer event (`hits=3 ... observer_llm_failed=1`).
- Impact: an operator cannot see that a turn was retried or which attempt
  returned 429/5xx; only the last detail is visible. The blueprint P1-08
  acceptance explicitly requires per-attempt status logging.
- Fix: pass an attempt callback (or the per-turn logger) into `runPipeline`
  and log each pre-stream attempt with iteration, attempt number, and status
  class/detail (no body); keep the client seeing only the final failure. Test
  a 429-then-200 turn and an exhausted 5xx turn for the expected attempt
  records.

**M5. The public security/deployment docs still describe P1 as unimplemented
and contradict PROTOCOL.md/CONFIG.md/CHANGELOG.**
- Files: `docs/SECURITY.md:3-9` ("there is no HTTP server, no configuration
  loader, no authentication"), `:154` ("At P0 no configuration is loaded"),
  `:216-222` (the "Not implemented yet" table lists the HTTP server, config
  loader, driver, logging as not implemented), `:282-286` ("There is no
  authentication ... the binary parses -config and exits"); `README.md:10-14`
  ("no live server yet"), `:30` (CONFIG.md is a "P1 stub"), `:78`
  (keepalives "planned, P1"); `docs/CONFIG.md:47` (web-tool "consumers land
  in P2-03", although P1-02 registers the executors and the controller runs
  them).
- Impact: an operator reading SECURITY.md gets the wrong posture (no server,
  no secrets, no auth) while PROTOCOL.md says "P1 live" and the code has all
  of it. The P1 DoD's documentation close is explicitly not deferred, and the
  security posture document is the one place a false "not implemented" is
  dangerous (it also understates the DEV-4/DEV-5 obligations now live).
- Fix: update the status lines and the "Not implemented yet" table to the P1
  state, mark DEV-4/DEV-5 implemented, correct the README/CONFIG statements,
  and keep the P2/P3/P4 rows. (This is the same close item as the original
  P0 M4, still open.)

**M6. The "non-string session_id is stricter than the reference" claim is
false; the reference also rejects it, and no test pins the behavior.**
- Files: `docs/PROTOCOL.md:154-155,194-196`, `docs/COMPATIBILITY.md:138`,
  `CHANGELOG.md:41` all say the reference decays a non-string `session_id` to
  absent and goatuin is "stricter". The reference
  (`http/controller.gleam:763-766,832-847`) uses
  `decode.optional_field("session_id", None, decode.optional(decode.string))`;
  gleam_stdlib's `optional` returns the inner decoder's errors for any
  non-null value, so a numeric `session_id` is a `DecodeError` -> 400, exactly
  like the Go port (`controller.go:84-94`).
- Evidence (probe): `{"session_id":123,...}` -> 400 `Failed to decode request
  parameters: session_id must be a string` (faithful, not divergent). There is
  no Go test for the non-string case; `TestServeChatSessionID` covers only
  "not-a-uuid" and "".
- Impact: the code is correct, but the docs advertise a false divergence. A
  future maintainer "fixing" the port to decay to absent would silently break
  parity, and the missing test would not catch it. COMPATIBILITY.md is a
  public compatibility promise.
- Fix: correct PROTOCOL/COMPATIBILITY/CHANGELOG to "the reference also rejects
  it; wording differs via the DecodeError reason", and add a controller test
  pinning a non-string `session_id` to the 400 decode error.

**M7. Observer callbacks run in unbounded goroutines with no timeout; the
reference bounds each at 5s.**
- File: `internal/engine/driver/driver.go:1129-1137` (`emit` spawns
  `go func(){ ... event() }()` with only a panic recover). The reference
  `http/driver.gleam:707-722` spawns an unlinked process and `kill_after`s it
  at 5000 ms explicitly so a wedged observer "can't accumulate one live
  process per observation under sustained traffic".
- Impact: a slow or blocked observer (for example a logger writing to a full
  stderr pipe) leaks one goroutine per observation indefinitely; a turn emits
  several observations per LLM call. Not wire-visible, but a resource leak
  under a failure mode the reference explicitly handled.
- Fix: run the callback with a bounded context/timeout (or a small bounded
  worker queue) and drop/return on expiry; add a test with a blocking observer
  that asserts no goroutine accumulation and no turn delay.

### Low

**L1. A non-string `invocation_id` is silently accepted (200) where the
reference returns a decode error (400).**
- File: `internal/httpapi/controller.go:100-105` only assigns when the value
  is a string and otherwise ignores it. The reference
  (`controller.gleam:768-772`) decodes `invocation_id` with
  `decode.optional(decode.string)`, so a number/bool is a `DecodeError`.
- Basis: probe (`invocation_id:123` -> 200 full stream). Low: optional
  identifier, malformed client only, no security impact. Fix: mirror the
  `session_id` type check (400 decode error) or document the leniency.

**L2. `ClientVersion` splits at any whitespace, not only a space as the
reference does.**
- File: `internal/httpapi/version.go:19-22` uses `IndexAny(" \t\r\n\v\f")`;
  the reference `parse_client_version` (`controller.gleam:866-876`) uses
  `string.split(rest, " ")`. A UA such as `atuin/0.19.0\tother/1.0` yields
  `0.19.0` in Go but `0.19.0\tother/1.0` upstream, changing the semver parse
  and therefore the prompt's upgrade-tailored bytes. `version_test.go` pins
  the divergent tab case. Low: unusual UA, prompt-bytes only. Fix: split on a
  single space or record the divergence.

**L3. `bufferedRecorder.Close` adds up to 250 ms to every request when the
recorder stalls; the fault-isolation test's 2 s bound does not prove
"never delays the turn".**
- File: `internal/httpapi/recorder.go:15-18,94-105` waits
  `recorderCloseTimeout` (250 ms) for the drain goroutine. The test
  `controller_test.go:601-645` accepts anything under 2 s.
- Impact: a blocking recorder delays the handler return (and thus the client
  connection close) by a bounded but user-observable 250 ms per request. The
  contract says "never delays"; the reference uses fire-and-forget processes.
  Low: bounded and documented in code. Fix: drop the remaining queue at Close
  (or cap the wait much lower) and tighten the test to a realistic bound.

**L4. `OutcomeEvent.ErrorDetail` is emitted to the recorder unscrubbed.**
- File: `internal/httpapi/controller.go:252-259` passes
  `outcome.ErrorDetail` (upstream status/body snippet, up to 4 KiB) without
  the controller's `redact` function, while frames are redacted in
  `sink.go:181-193`. Low: the inspector is operator-side and P3 can scrub on
  write, but the controller already holds the shared scrubber and the seam
  should be consistent. Fix: `redact(outcome.ErrorDetail)` or document the
  inspector's obligation.

**L5. Duplicate model IDs resolve first-wins in Go, last-wins in the
reference.**
- File: `internal/instance/instance.go:150-165` skips a model whose
  `ModelID` is already registered. The Elixir `options_by_model`
  (`server/lib/atuin_ai/server/config.ex:195-208`) builds a `Map` keyed by
  `model.model`, so the last duplicate wins. Low: aliases sharing a provider
  ID with different endpoints/keys are unusual; `modelTiming`
  (`controller.go:277-290`) is internally consistent first-wins. Fix: either
  match the reference or record the choice.

**L6. Config boot-error wording diverges from the Elixir for inherited keys.**
- Files: `internal/config/secrets.go:176-180,140,198-209,104-107`,
  `internal/config/load.go:329-333`. The Elixir
  (`server/lib/atuin_ai/server/config.ex:70-131`) says
  `Config names api_key env var VAR, but it is not set`,
  `Config api_key specified \`cmd\` with no \`run\` option`,
  `Config api_key cmd produced an empty value`,
  `Config api_key cmd failed with exit N`,
  `Config [web_tools] needs brave_api_key and/or firecrawl_api_key`, and
  `Config api_key must have an \`env\` or \`cmd\` key or be a string, got: ...`.
  Go emits different sentences (pinned by `config_test.go`). Low: operator
  text only, and the blueprint only pins four strings; but P1-01 says "exact
  for the inherited subset" and "mirroring the Elixir wording". Fix: align or
  record as a wording divergence.

**L7. ADR 0009 and 0010 overclaim what is enforced.**
- Files: `docs/adr/0009-dial-time-egress-guard.md:36-39` says "The same
  classification as DEV-2 is used" and lists multicast/unspecified/Alibaba/
  Oracle; the config-time check (`openaiendpoint/options.go:196-227`) rejects
  only link-local plus 169.254.169.254/fd00:ec2::254 - it accepts `0.0.0.0`,
  `100.100.100.200`, `192.0.0.192`, and multicast (the dial guard rejects
  them). `docs/adr/0010-mechanical-package-boundaries.md:45-50` says the
  check asserts "domain depends on protocol types only"; `boundary_test.go`
  asserts the protocol leaf and the httpapi direction, not the domain layer.
- Impact: security and architecture documents state guarantees the mechanical
  tests do not provide. The dial guard is strictly stronger, so the
  classification difference is safe; the domain-layer claim is an uncovered
  guardrail. Low. Fix: share one classification table (or reword ADR 0009) and
  either add a domain-layer assertion or soften ADR 0010.

**L8. `RequestStarted` logs `route` twice (duplicate JSON/text keys).**
- Files: `observability/logging.go:168` (`WithRequest` adds `route`) and
  `:196-200` (`RequestStarted` logs `route` again).
- Evidence (probe): the start line renders `route="POST /api/cli/chat" ...
  method=POST route="POST /api/cli/chat"`. Low: duplicate keys confuse strict
  JSON log parsers. Fix: drop the explicit `route` argument or the
  `WithRequest` field for these lines.

**L9. `[inspector].max_payload_bytes` is validated but the live frame cap is
hardcoded to 4096.**
- Files: `internal/config/config.go:84` and `validate.go:291-300` accept the
  key; `internal/httpapi/sink.go:19` uses `framePayloadLimit = 4 * 1024` and
  `newSSESink` (`sink.go:56-62`) takes no cap. `docs/CONFIG.md:57` says the
  live 4 KiB cap applies but does not say the key is inert until P3. Low:
  config key silently ignored; the P3 inspector owns persistence. Fix: thread
  the configured cap into `newSSESink` now, or label the key "P3 only".

**L10. `Model` and `openaiendpoint.Options` have no redacted `String`, so
formatting one prints the resolved Authorization header.**
- Files: `internal/config/config.go:97-127` stores `Options` (whose
  `Headers` include the expanded `Bearer <key>`, `openaiendpoint/options.go:59-61`);
  `Config.String` (`config.go:232-252`) is safe, but `Model`/`Options` are
  not. Low: `fmt.Sprintf("%+v", config.Models[0])` would print the key; a
  logger scrubber catches it if the key is configured, a raw `fmt` to stderr
  does not. Fix: add `String`/`GoString` redaction to `Model` (or store the
  resolved key only in an unexported field).

### Nits

**N1.** `internal/httpapi/controller.go:188` hardcodes
`Protocol: provider.NameChatCompletions` in the recorder event instead of
`backend.Name()`. Harmless today (only chat-completions backends exist) but a
latent P2 bug for responses models.

**N2.** `internal/instance/ports.go:169-175` does not state whether a
`TurnRecorder` implementation must be safe for concurrent calls. The
controller wraps each request in its own `bufferedRecorder`, so a single
shared inspector recorder is called from several per-request drain goroutines.
Document the concurrency contract (or serialize in the inspector).

**N3.** `internal/buildtest/singlesource_test.go:26,89-100` pins the one date
layout and the absence of copied `decodePromptContext`/`lenientContextField`
functions, but does not assert that `cmd/goatuin` calls the helpers. The
blueprint's "deleting the cmd rewire makes the assertion fail" is only true
via `main_test.go:TestDumpPromptDecodesRequestContext`, not the tree
assertion. Low/nit.

**N4.** `internal/observability/doc.go:1-2` and `internal/httpapi/doc.go:1-2`
mention a metrics registry / metrics endpoint that P2-05 has not landed
(the package is logging/redaction only). Cosmetic.

**N5.** The reference's `send_rate_limit_error` emits a 429 body with
`limit`/`used` plus a `retry-after` header
(`http/controller.gleam:942-966`); the Go `Describe` row
(`internal/httpapi/errors.go:153-154`) emits only `{"error","message"}` and
`instance.LimitCheckError` (`internal/instance/ports.go:47-52`) carries only a
detail/type, not the limit/used/retry-after values. Unreachable under
`OpenLimiter` today, but a hosted limiter in P3 would need the richer shape.
Nit/future seam.

## Reconciliation with `reviews/P1-qa-report.md`

The QA report (timestamp 23:35) marks 14/14 specs proven and two non-blocking
doc/coverage gaps. The test run and lint results it reports match mine (full
suite, `-race`, `make lint` all green). Four of its "Proven" rows are
under-asserted by the tests it names; the probes above contradict them. These
are exactly the "green suite that asserts the wrong expectation" cases the
review must flag:

1. **P1-08 "each attempt logged"** is marked proven by
   `TestRetriesExhausted503SurfacesUnavailable` and
   `TestE2ERetryExhaustedUnavailable`. Those tests assert the hit count and
   the final `llm_unavailable` frame, not log records. Probe: 3 hits produce
   1 `llm_call_failed` event (M4).
2. **P1 DoD "Boots from `config.example.toml`"** is marked proven by
   `TestExampleFileLoads`. That test exercises `config.Load`, not a serving
   binary; the binary exits 1 (H1). The loader checkbox is real; the boot
   checkbox is not.
3. **P1-09 DEV-5 "the upstream request carries the original value"** is
   marked proven by `TestRequestScopedIdentifiersSanitized`. That test checks
   the logger's child fields only; it does not exercise the recorder. Probe:
   the recorder receives the raw newline/ANSI identifier (M2).
4. **P1-01 per-model overrides** is marked proven by `TestPerModelOverrides`.
   That test asserts parsed `Model` fields, not the prepared upstream body;
   the sampled keys never reach the wire (H2).

The QA report's docs-gap claim about `docs/CONFIG.md:3-7` and
`docs/PROTOCOL.md:290,305-334` was true at its timestamp; both files were
rewritten later (00:32/00:34) and now say "implemented"/"P1 live". The
remaining stale documents are `docs/SECURITY.md` and `README.md` (M5). Its
`internal/instance` 75.7% coverage note is a coverage observation, not a
behavioral finding; I did not treat it as one.

## Per-package rollup

| Package / area | H | M | L | Summary |
|---|---|---|---|---|
| `cmd/goatuin` | 1 | 0 | 0 | helper rewire done; live boot missing (H1) |
| `internal/config` | 1 | 1 | 2 | sampling keys inert (H2), duplicate headers (M3), boot wording (L6), Model fmt (L10) |
| `internal/instance` + `internal/provider` | 0 | 0 | 1 | faithful composition; duplicate-ID precedence (L5), concurrency doc (N2), Protocol (N1) |
| `internal/observability` | 0 | 1 | 2 | scrubber faithful; request-scope not propagated (M1), duplicate route (L8), observer bound is in driver |
| `internal/httpapi` | 0 | 2 | 2 | auth/errors/models/health/controller sound; DEV-5 inspector (M2), request logger (M1), Close tail (L3), Outcome detail (L4), max payload (L9) |
| `internal/engine/driver` | 0 | 2 | 0 | loop execution faithful; retry attempts unlogged (M4), unbounded observer goroutines (M7) |
| `internal/provider/transport` | 0 | 0 | 0 | P1-12 faithful to the pinned acceptance matrix |
| `internal/domain/prompt` | 0 | 0 | 0 | date/context helpers faithful; single-sourced |
| `internal/buildtest` | 0 | 0 | 1 | P1-13/P1-14 faithful; ADR overclaim (L7), single-source nit (N3) |
| `docs/adr`, `docs/*`, CHANGELOG | 0 | 2 | 1 | stale SECURITY/README/CONFIG (M5); false session_id divergence (M6); ADR wording (L7) |

## Verified faithful (read, and where noted executed)

- **Auth constant-time**: `internal/httpapi/auth.go:30-49` exact
  `Bearer <token>` shape including no-whitespace and constant-time SHA-256 +
  `subtle.ConstantTimeCompare`; `auth_test.go` pins accept/reject shapes and
  the 401 body; `e2e_test.go` pins the wire 401. Matches P1-03 3.9.
- **Error table**: `internal/httpapi/errors.go:129-160` is the complete
  reference `describe_error` table (9 rows, exact status/code/message,
  including `Disabled` 403 `feature_disabled` and `Disconnected` 499
  `client_disconnected`), with `errors_test.go:TestDescribeErrorTable`
  covering every row and its unreachability. The only intended divergence is
  `DecodeError`'s P0-02 `Reason` wording, documented. The reference's
  `send_rate_limit_error` extra `limit`/`used`/`retry-after` shape is not
  ported, but `LimitExceeded` is unreachable under `OpenLimiter` (see N5).
- **Recorder isolation**: `recorder.go` is a per-request bounded queue
  (1024), single drain goroutine, drop-newest, panic-recovered, order
  preserving; `controller_test.go:TestServeChatFaultIsolation` covers a
  panicking and a blocking recorder; the controller emits
  `RequestReceived`/`Frame`/`LlmCall`/`ServerTool`/`Outcome` in the pinned
  order (`TestServeChatRecorderSequence`).
- **Sink redaction**: `sink.go:149-193` renders the exact wire frame, redacts
  only the inspector payload (wire stays true), then truncates at 4 KiB
  without splitting UTF-8; `sink_test.go` asserts wire-vs-inspector and
  truncation; `SendKeepalive` is byte-exact and suppressed after
  done/error. Caveats: M2/L4/L9 above.
- **Watchdog/keepalive independence**: `driver.go:903-950` keeps two timers;
  only upstream chunks and tool completions call `resetWatchdog`;
  `keepalive.go` reads the sink's `LastWrite`; the tests
  `TestIdleWatchdogIgnoresKeepaliveTicks` and
  `TestSinkKeepaliveDoesNotResetWatchdog` prove the watchdog fires at the
  configured deadline despite keepalives, and the e2e keepalive test covers
  the production sink path.
- **Retry only pre-stream**: `pipeline.go:126-216` and `retry.go` retry only
  dial/connection errors and pre-stream 429/5xx; a 2xx stream that has emitted
  any event is terminal (`containsTerminalEvent`, `StreamFailedEvent` is
  terminal, no retry); `retry_test.go` covers 429-then-200, exhausted 5xx,
  mid-stream reset, connection refused, deterministic 4xx, `retries=0`,
  per-attempt timeout, jitter cap, and Retry-After above the cap. Only the
  per-attempt log is missing (M4).
- **Egress guard (P1-12)**: `guard.go`/`client.go`/`resolver.go` match the
  P1-12 acceptance matrix, exercised by `guard_test.go`/`client_test.go`:
  literal-IP rejection without resolver, hostname metadata rejection,
  rebinding (second lookup rejected, exactly one connection),
  mixed-answer fail-closed, mapped IPv6, zone forms, accepted
  loopback/RFC1918/ULA with numeric pinning, resolution failure and empty
  answer fail-closed, `ControlContext` direct check, `Proxy == nil` under
  `HTTP(S)_PROXY`, TLS/SNI preserved for `localhost`, and the pinned
  reject/allow table. Wired as the driver default (`driver.New(nil)`) and
  exercised e2e (`TestE2EEgressGuardAllowsLocalhost`,
  `...RejectsMetadataAtDial`, `...DoesNotFollowRedirect`).
- **Boundary allowlist (P1-13)**: `httpboundary.go` has the exact pinned
  allowlist (`httpapi`, `admin`, `provider/openaiendpoint`,
  `provider/responses` reserved, `provider/transport`, `engine/driver`),
  path-segment matching, `_test.go` exemption, the exact violation wording,
  and a negative fixture; `TestHTTPBoundaryAllowlistPinned`,
  `TestBoundaryPredicates`, `TestMakefileComposesBoundaryCheck`, and the
  real-tree `TestHTTPBoundary` all pass under `go test ./...` and
  `make check-boundary`.
- **Exec scanner (P1-14)**: `exec.go` detects `os/exec` under aliases/blank/
  dot imports, `syscall.Exec/ForkExec/StartProcess`, `os.StartProcess`,
  selector function values, and dot-imported bare calls, with the exactly
  `internal/config` allowlist; the fixtures and `make check-exec` prove
  teeth; the benign `syscall.Getpid` fixture stays clean.
- **Decode wording**: the only controller decode divergence is the
  `expected/got/path` triple replaced by the P0-02 `Reason` after the stable
  prefix; `errors_test.go:TestDecodeReasonUsesProtocolReason` pins it, and
  the middleware's malformed-JSON message matches the P1-03 acceptance.
- **Session identification**: absent/empty -> a UUIDv7 echoed in
  `x-atuin-ai-session-id` and the done frame; invalid -> the exact 400; the
  code's strictness on a non-string value is faithful (M6 is a doc/test
  issue, not a behavior bug).
- **Prompt helpers**: `prompt/date.go:9-15` is the single `"January 02,
  2006"` layout, `FormatDate` converts UTC; `prompt/context.go` matches the
  reference `context_decoder` leniency (absent/null/non-map -> empty,
  non-string field -> absent, extra keys ignored, empty string stays
  present); `singlesource_test.go` pins one layout and no copied decoder;
  `cmd -dump-prompt` uses both and matches the goldens.
- **Config loader (P1-01)**: the upstream example shape loads, the required
  keys and defaults match, inline/env/cmd secrets resolve at load and redact
  in `String`/`Format`, per-model endpoint/api_key/protocol/body/timeout/
  retries overrides resolve, DEV-2 rejects metadata with the exact alias
  message and accepts loopback/RFC1918, restart-only keys are tagged, and
  the `Holder` swaps atomically. The unsupported body keys and the inert
  sampling keys are H2/L6 above.
- **Instance (P1-02)**: `New`/`FromConfig` defaults, 7 standard bindings,
  open limiter, inline store decline, null recorder/observer, prompt
  settings, server-tool order (suggest_command, server tools, client tools),
  web-tool registration order (`web_search` then `web_scrape`), injected
  transport and `ErrNoTransport`, backend resolution, and
  execute/error/unknown tool results match the reference tests.
- **E2E (P1-11)**: the five `atuin_ai_server_test.exs` mirrors plus
  keepalive, retry 429-then-200 / exhausted 5xx / `retries=0` / mid-stream
  no-retry, egress guard (loopback, metadata at dial, no redirect), 404/401
  wire shapes, and retried-detail redaction are all named passing tests over
  a loopback fake upstream. The suite is hermetic and fast.
- **`cmd -dump-prompt` helper rewire**: the private decoder and inline layout
  are gone; `main.go:83-110` uses `config.FromParams`, `prompt.DecodeContext`,
  `prompt.Select`, `prompt.FormatDate`, and `prompt.TurnContext`;
  `main_test.go` pins three golden cells and the context anchors. Only the
  live boot is missing (H1).

## Divergences vs blueprint

Documented and accepted (not findings):

- `DecodeError` wording (`Reason` instead of `expected/got/path`).
- 16 MiB body cap with 400 `invalid_request` instead of the reference's
  8 MiB/413 (D6).
- The concise `prompt_fn` operator flag (D18).
- DEV-1 hardened safety scanner and the dial-time DEV-2 guard (D26/D30, ADR
  0009), including no redirects and ignored environment proxies.
- SSE keepalives as a goatuin addition (P1-07), and the reference
  `send_rate_limit_error` extra body not ported because the open limiter
  makes it unreachable.
- Responses-protocol models validate but return "not available" until P2-01.

Undocumented or contradicted by this review:

- The binary cannot serve (H1), while PROTOCOL.md says "P1 live".
- `temperature`/`max_tokens` are inert (H2) while CONFIG.md says they are
  applied; SECURITY.md relies on `max_tokens`.
- `session_id` non-string is claimed "stricter than the reference" (M6); it
  is actually faithful.
- `invocation_id` non-string is more lenient than the reference (L1).
- `ClientVersion` splits on all whitespace, not a space (L2).
- Retry attempts are not logged although P1-08 requires it (M4).
- SECURITY.md/README/CONFIG.md still describe P1 as unimplemented or P2
  (M5).
- ADR 0009 says the config-time and dial-time classifications are identical;
  they are not (L7).

## Fix list (ordered)

1. Wire the live server lifecycle in `httpapi` and boot `cmd` (H1), or
   formally defer it and amend the P1 DoD/CHANGELOG/PROTOCOL.
2. Apply per-model `temperature`/`max_tokens` (and label `reasoning` for
   P2-01) with a recorded-request test (H2).
3. Sanitize and cap recorder identifiers at the controller seam (M2).
4. Propagate the request-scoped logger into the controller and driver (M1).
5. Deduplicate headers case-insensitively, extra wins, and skip the default
   auth when an explicit one exists (M3).
6. Log each retry attempt via an attempt callback and test it (M4).
7. Correct SECURITY.md/README/CONFIG.md and the session_id claim (M5/M6);
   add the non-string session test (M6).
8. Bound observer callbacks (M7).
9. Decide and test non-string `invocation_id` (L1); fix or document the
   ClientVersion split (L2).
10. Fix the recorder Close tail and the Outcome detail scrub (L3/L4).
11. Fix the remaining Low/Nit items (L5-L10, N1-N4), and re-check the ADRs
    (L7).

## Verdict

**Request changes.** The P1 libraries are high quality: the auth gate is
genuinely constant-time, the error table is complete and pinned, the recorder
and sink are isolated and redacted, the watchdog and keepalive are independent
by construction and by test, retries are confined to the pre-stream window,
the P1-12 egress guard matches its acceptance matrix case for case, and both
mechanical buildtest rules have teeth. The two High findings are real:
the phase's own demoable/boot requirement is not met by the binary, and two
documented per-model knobs silently do nothing on the wire (the second is a
memory-control promise in SECURITY.md). The Medium findings are a request-log
correlation gap, a DEV-5 inspector leak, duplicate auth headers, missing
per-attempt retry logs, and stale/incorrect public docs.

If the live boot is an intentional later-phase deferral, say so in the
blueprint and CHANGELOG and downgrade H1 to a documentation/plan issue;
H2, M1-M4, and M6 should still be fixed before P1 sign-off.
