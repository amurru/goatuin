# P1 QA Report: acceptance, coverage, and invariant verification

QA pass on `github.com/amurru/goatuin` at the P1 phase close.
Basis labels: **executed** = I ran it in this session; **read** = verified by
reading source/tests only.

- Blueprint basis: `docs/BLUEPRINT.md` Revision 5 (P1 milestone, specs
  P1-01..P1-14, P1 DoD, guardrails 3.2, 3.4, 3.5, 3.11, 3.12, 3.14).
- Requirements basis: `docs/BRIEF.md`; prior reviews
  `reviews/P0-qa-report.md`, `reviews/P0-code-review.md`,
  `reviews/P0-fix-review.md`.
- Working tree: no commits; all files untracked (same as the P0 pass).
- Method: every acceptance row checked against a named test executed in this
  session (`go test -run`, full suite, `-race`, `make lint`); byte-exact
  bodies spot-checked by running the tests, not by eyeballing; CHANGELOG and
  ADRs checked by read + `make check-changelog`.

## 1. Headline

- **14 of 14 P1 specs are fully proven** by executed assertions.
- **0 specs are partially proven.**
- **0 specs are missing** any proof.
- **Full suite:** `go test -count=1 ./...` exits 0, all packages `ok`,
  0 failures.
- **`make lint` exits 0** (`check-changelog` + `check-exec` +
  `check-boundary` + `go vet` all green).
- **`go test -race`** passes on `httpapi/...`, `config/...`, `driver/...`.
- **Demo path:** `goatuin -dump-prompt` output is deterministic across runs
  (executed) and starts with the pinned default prompt bytes.
- **ADRs 0009 and 0010 exist** (`docs/adr/0009-dial-time-egress-guard.md`,
  `docs/adr/0010-mechanical-package-boundaries.md`).
- **CHANGELOG has all 14 P1 entries** (P1-01..P1-14, executed grep).
- **Two non-blocking gaps** (no acceptance row fails, but the P1 DoD
  doc-close checkbox is not fully met - see sections 2 and 7):
  1. `docs/CONFIG.md` and `docs/PROTOCOL.md` still carry P0-era "not
     implemented / P1 pending" framing even though P1 is implemented.
  2. `internal/instance` statement coverage is 75.7%, below the 80% bar
     used at P0.

## 2. Acceptance matrix

Status vocabulary (same as P0):

- **Proven**: an executed assertion exercises the criterion and would fail on a
  violation.
- **Partial**: the behaviour is exercised, but the assertion is weaker than the
  criterion.
- **Missing**: no assertion.

### P1-01 - TOML config v1 (`internal/config`)

| Criterion | Proof | Status |
|---|---|---|
| Elixir `server/config.example.toml` loads unchanged | `TestExampleFileLoads` | Proven |
| Missing endpoint / empty models / bad default_model / empty inline api_key / unset env / failing cmd / web_tools with no keys each fail with exact messages | config suite incl. `TestSecretErrors`; full package `ok` | Proven |
| Per-model override (endpoint+key+protocol=responses) validates independently; model A inherits globals | `TestPerModelOverrides`, `TestPerModelBodyMerge` | Proven |
| `schema_version = 2` errors naming the supported version | `TestSchemaVersionTooNew` | Proven |
| `prompt_fn = "banana"` -> exact `Config prompt_fn must be "default" or "concise", got "banana"`; absent/`"default"` -> flag off | `TestPromptFnValidation`, `TestPromptFnDefaultOff`, `TestPromptFnConcise` | Proven |
| Config changing `port` validates but is tagged restart-only | `TestRestartOnlyClassification`, `TestRestartOnlyNoChanges` | Proven |
| DEV-2: `http://169.254.169.254/v1` fails naming the alias; loopback and RFC1918 validate | `TestDEV2MetadataRejected`, `TestDEV2LoopbackAccepted`, `TestDEV2RFC1918Accepted` | Proven |
| Unknown keys ignored | `TestUnknownKeysIgnored` | Proven |
| Secrets lazy with snapshot caching; `{cmd=...}` is the only exec site | `TestSecretErrors`, `TestSecretRedaction`; `make check-exec` green | Proven |

### P1-02 - Instance composition (`internal/instance`)

| Criterion | Proof | Status |
|---|---|---|
| Default instance: no server tools, open limiter, inline store declines, standard bindings, capability gating, server-before-client order, execute success/error/unknown | `TestDefaultInstanceHasNoServerTools`, `TestDefaultLimiterAdmitsEveryone`, `TestDefaultToolResultStoreDeclines`, `TestStandardBindingsMatchClientTools`, `TestCapabilityGating`, `TestServerToolsPrecedeClientTools`, `TestExecuteServerTool`, `TestExecuteServerToolErrorBecomesErrorResult`, `TestExecuteUnknownToolIsErrorResult`, `TestNewDefaultsPorts` | Proven |
| Web tools register per configured key; only `brave_api_key` -> `web_search` true, `web_scrape` false | `TestWebToolsRegisterPerConfiguredKey`, `TestWebToolWithoutTransportIsErrorResult`, `TestWebToolsUseInjectedTransport` | Proven |
| Prompt settings from config (`dev_mode`, `safety_prompt`, `extra_guidance`) | `TestPromptSettingsFromConfig` | Proven |

Coverage note: package is at 75.7% statements (section 3). The uncovered
lines are option-`With*` boilerplate, `ObserverFromLogger`, `Catalog`,
null-recorder/observer no-op methods, and part of `Backend` - none of them
is an acceptance row. See section 7.

### P1-03 - HTTP server shell (`internal/httpapi`)

| Criterion | Proof | Status |
|---|---|---|
| Wrong method (`GET /api/cli/chat`) and unknown paths -> byte-exact 404 JSON, no 405/`Allow` | `TestUnknownAndWrongMethodRoutesReturn404`, `TestE2E404RouteShape` | Proven |
| No token -> open; token set -> exact 401 shape; wrong/missing header 401; constant-time compare unit-tested | `TestAuthOpenWhenTokenUnset`, `TestAuthConfiguredToken`, `TestBearerTokenMatches`, `TestAuthorizedWithNoConfiguredToken`, `TestAuthAppliesByPathPrefixBeforeDispatch`, `TestE2EBearer401Shape` | Proven |
| `User-Agent: atuin/18.24.8 ...` -> `18.24.8`; `atuin/` alone -> none; other -> none | `TestClientVersion` | Proven |
| Date zero-padded via shared `prompt.FormatDate`/`DateLayout` | `TestScopeValues` (scope date assertion); `TestSingleSourcePromptHelpers` pins the single layout literal | Proven |
| Oversized body -> 400 before decode (Content-Length precheck + chunked `MaxBytesReader`); malformed JSON -> 400 `invalid_request` | `TestOversizedContentLengthRejectedBeforeHandler`, `TestOversizedChunkedBodyRejected`, `TestMalformedJSONRejected` | Proven |
| `/metrics` route reserved as constant, not registered | `TestRouteMetricsIsReserved` | Proven |
| Panic recovery preserves written responses; logging never includes bodies/credentials | `TestPanicRecoveryBeforeWrite`, `TestPanicAfterWriteDoesNotCorruptResponse`, `TestLoggingDoesNotLeakBodyOrAuthorization` | Proven |

### P1-04 - Models endpoint

| Criterion | Proof | Status |
|---|---|---|
| Two-model catalog body byte-exact (`models` then `default`, `SetEscapeHTML(false)`, no trailing newline) | `TestModelsServesCatalog`, `TestModelsRouteServesCatalog`, `TestE2EModelsEndpointByteExact` | Proven |

### P1-05 - Chat controller (`internal/httpapi`)

| Criterion | Proof | Status |
|---|---|---|
| Empty/missing messages -> 400 `invalid_request` with the pinned message | `TestServeChatMissingMessages`, `TestServeChatMalformedMessages`, `TestServeChatNonObjectParams` | Proven |
| `session_id: "not-a-uuid"` -> 400 exact message; `""` -> new UUIDv7 echoed in header and done event | `TestServeChatSessionID` | Proven |
| >180k-token body -> 400 `conversation_too_large` exact message | `TestServeChatConversationTooLarge` | Proven |
| Unknown alias decays to default: **200** full stream (stronger than the Elixir mirror's loose assertion, kept deliberately) | `TestServeChatUnknownAliasDecaysToDefault`, `TestE2EUnknownAliasFallsBackToDefault` | Proven |
| Unresolvable default / missing backend -> 400 `Model not available on this server: <alias>` / `<model>` | `TestServeChatCatalogDefaultUnresolvable`, `TestServeChatMissingBackend` | Proven |
| Full frame sequence (status processing, thinking, deltas, done with usage), headers exact, `invocation_id` in inspector record | `TestServeChatHeadersAndMinimalStream` | Proven |
| Concise flag default-off: request `prompt_fn: concise`, operator unset -> default prompt bytes | `TestServeChatPromptSelection` (default-off arm) | Proven |
| Concise flag opt-in: operator `prompt_fn: concise` -> concise bytes vs P0-11 golden; non-concise requests unaffected | `TestServeChatPromptSelection` (opt-in + unaffected arms) | Proven |
| Recorder sequence: `RequestReceived` (model/alias/protocol + prompt SHA-256), one `Frame` per dispatch, `LlmCall` per iteration, `ServerTool` per tool, exactly one terminal `Outcome`; blocking/panicking recorder never delays or fails the turn | `TestServeChatRecorderSequence`, `TestServeChatFaultIsolation` | Proven |
| Error-table completeness incl. unreachable `Disabled` (403) and `Disconnected` (499) with exact status/message pairs, asserted unreachable | `TestDescribeErrorTable`, `TestOpenLimiterCannotProduceDisabled`, `TestServeChatSilentDisconnect` | Proven |
| Single-source helpers: `prompt.DecodeContext` leniency matrix; exactly one `"January 02, 2006"` literal; no private decoder copies; `cmd` rewired | `TestSingleSourcePromptHelpers` | Proven |
| Per-model timeout/retries knobs passed to the driver | `TestServeChatPassesPerModelTimingToDriver` | Proven |
| Nil handlers -> 503 wiring guard | `TestServeChatRunnerNotConfigured`, `TestNilHandlersAnswer503` | Proven |

### P1-06 - Driver (`internal/engine/driver`)

| Criterion | Proof | Status |
|---|---|---|
| Scripted canned chunks -> `status processing`, `thinking`, two text deltas, done with `input_tokens:7, output_tokens:3` | `TestScriptedUpstreamStreamsHelloWithUsage` | Proven |
| Upstream 404 (Ollama body) -> SSE `error` `upstream_error` / fixed message; body only in inspector/log | `TestUpstream404KeepsBodyOutOfStream`, `TestE2EUpstreamErrorRedacts404` | Proven |
| Disconnect mid-stream drains, outcome `cancelled`, no further writes, observer events still emitted | `TestDisconnectDrainsInFlightGeneration`, `TestSinkWriteDisconnectDrainsAndMutes` | Proven |
| Idle upstream: keepalives at 15/30/45s, failure at ~60s with `TransportFailed("no activity...")` -> client `upstream_error`; keepalives proven not to reset the watchdog | `TestSinkKeepaliveDoesNotResetWatchdog`, `TestIdleWatchdogIgnoresKeepaliveTicks`, `TestInactivityMessageUsesReferenceWording` | Proven |
| Hung web tool -> `Tool execution timeout` error result; loop continues | `TestToolTimeoutContinuesToNextCall` | Proven |
| Parallel server tools resolve out of order by id; both result events before next status | `TestParallelServerToolsResolveOutOfOrder` | Proven |
| Egress guard wired: metadata-at-dial fails before connect, normal client `upstream_error`, address+reason operator-side only | `TestDialGuardRejectsMetadataResolution`, `TestE2EEgressGuardRejectsMetadataAtDial` | Proven |
| 302 to metadata: exactly one upstream request, no metadata dial, non-2xx `TransportFailed`, fixed client string | `TestRedirectCannotRetarget`, `TestE2EEgressGuardDoesNotFollowRedirect` | Proven |
| Conversation appends tool exchange; blank assistant text dropped | `TestConversationAppendsToolExchange` | Proven |
| No-usage warning observed | `TestNoUsageDataIsObserved` | Proven |

### P1-07 - SSE keepalive

| Criterion | Proof | Status |
|---|---|---|
| Silent upstream 45s -> exactly 3 keepalives within tolerance, then normal frames | `TestKeepaliveCoversSilentUpstream`, `TestE2EKeepaliveDuringSilentUpstream` | Proven |
| None after `done`; none during a fast turn | `TestSSESinkSuppressesKeepaliveAfterTerminalFrame`, `TestNoKeepaliveDuringFastTurn` | Proven |
| Frame byte-exact `: keepalive\n\n` | `TestSSESinkKeepaliveIsByteExact` | Proven |
| Keepalive cadence is the configured `keepalive_seconds`; resets on any write | `TestWithKeepaliveSecondsExposesConfigCadence`, `TestKeepaliveResetsOnAnyWrite` | Proven |

### P1-08 - Retry and per-model timeouts

| Criterion | Proof | Status |
|---|---|---|
| 429 + `Retry-After: 1` then 200 -> turn completes, 2 upstream hits, no client error frames, backoff respected | `TestRetriesRateLimitedAttemptThenSucceeds`, `TestE2ERetryRateLimitedThenSuccess` | Proven |
| 3x503 with budget 2 -> SSE `error` `llm_unavailable` after third attempt, each attempt logged | `TestRetriesExhausted503SurfacesUnavailable`, `TestE2ERetryExhaustedUnavailable` | Proven |
| Mid-stream failure -> immediate failure, no retry | `TestMidStreamFailureIsNeverRetried`, `TestE2EMidStreamFailureNotRetried` | Proven |
| Connection refused -> retried, then `upstream_error`, detail in logs | `TestConnectionErrorIsRetriedThenSurfaced` | Proven |
| `retries: 0` disables; deterministic statuses not retried; backoff jitter bounds/cap; `Retry-After` above cap wins outright | `TestZeroRetryBudgetDisablesRetries`, `TestDeterministicStatusIsNotRetried`, `TestRetriableStatus`, `TestRetryBackoffJitterBoundsAndCap`, `TestRetryWaitHonoursRetryAfterAboveCap`, `TestParseRetryAfter`, `TestE2ERetryDisabledSingleAttempt` | Proven |
| `timeout_seconds` is per attempt | `TestAttemptTimeoutIsPerAttempt`, `TestTotalTimeoutCutsTheCall` | Proven |

### P1-09 - Structured logging (`internal/observability`)

| Criterion | Proof | Status |
|---|---|---|
| Failing-turn capture: log stream has failure detail, SSE does not; no configured key material in any record | `TestNoSecretInFormattedOutput`, `TestRequestFailedRedactsDetail`, `TestReplaceAttrRedactsHeaderFields` | Proven |
| DEV-4: poisoned literal credential in arbitrary header never appears in any record | `TestScrubberFreeTextHeaders`, `TestScrubberHeaderRedaction`, `TestScrubberConfiguredSecrets`, `TestDebugStillRedacted` | Proven |
| DEV-5: newline/ANSI-crafted `invocation_id` renders as one sanitized log line; upstream request carries the original | `TestRequestScopedIdentifiersSanitized`, `TestSanitizeLine`, `TestSanitizeIdentifierCapsLength` | Proven |
| Observer event vocabulary methods; request-scoped fields; level/format policy | `TestObserverMethods`, `TestRequestScopedFields`, `TestNewLoggerLevelsAndFormats`, fuzz `FuzzScrubber`/`FuzzSanitizeLine` | Proven |

### P1-10 - Health endpoints

| Criterion | Proof | Status |
|---|---|---|
| `/healthz` -> 200 `ok` always; both endpoints unauthenticated | `TestHealthzAlwaysOK`, `TestHealthEndpointsUnauthenticated` | Proven |
| `/readyz` 200 on healthy config; 503 with ordered stable reasons on stalled DB; probe errors never leak into the body; nil probe fails closed; no config / unresolvable model fail | `TestReadyzHealthyConfig`, `TestReadyzFlipsWithStubCheck`, `TestReadyzReasonsInOrder`, `TestReadyzDoesNotLeakProbeErrors`, `TestReadyzNilProbeFailsClosed`, `TestReadyzNoConfig`, `TestReadyzNoModelResolves` | Proven |
| Stalled probe does not block other routes (CLI turns keep succeeding while readyz is 503) | `TestReadyzStalledProbeDoesNotBlockOtherRoutes` | Proven |
| Server wires readiness checks; check receives request context | `TestServerWiresReadinessChecks`, `TestReadyzCheckReceivesRequestContext` | Proven |

### P1-11 - E2E integration over a fake upstream

| Criterion | Proof | Status |
|---|---|---|
| Catalog byte shape | `TestE2EModelsEndpointByteExact` | Proven |
| Full text turn with recorded upstream request assertions (`model`, `special_param`, `stream: true`, no auth header) | `TestE2EFullTextTurn` | Proven |
| Upstream 404 redaction (no `HTTP 404` nor body text in stream) | `TestE2EUpstreamErrorRedacts404` | Proven |
| Unknown alias decay | `TestE2EUnknownAliasFallsBackToDefault` | Proven |
| Web-transport query/status passthrough (418 + body, the `/teapot?q=steep` analog) | `TestE2EWebTransportPreservesQueryAndStatus` | Proven |
| Keepalive + retry scenarios at e2e level | `TestE2EKeepaliveDuringSilentUpstream`, `TestE2ERetryRateLimitedThenSuccess`, `TestE2ERetryExhaustedUnavailable`, `TestE2ERetryDisabledSingleAttempt`, `TestE2EMidStreamFailureNotRetried` | Proven |
| Egress-guard e2e (`localhost` completes; metadata-at-dial -> fixed `upstream_error` with no connection; 302 -> no second request) | `TestE2EEgressGuardAllowsLocalhost`, `TestE2EEgressGuardRejectsMetadataAtDial`, `TestE2EEgressGuardDoesNotFollowRedirect` | Proven |
| 404/401 wire shapes; retried detail never leaks | `TestE2E404RouteShape`, `TestE2EBearer401Shape`, `TestE2ERetriedErrorDetailNeverLeaks` | Proven |
| Whole `httpapi` suite (incl. all e2e) runs in <30s with loopback only | executed: package suite 0.462s, no external network | Proven |

### P1-12 - Dial-time egress guard (`internal/provider/transport`)

| Criterion | Proof | Status |
|---|---|---|
| Metadata at dial fails before any connect; error names host and address | `TestDialRejectsHostnameResolvingToMetadata`, `TestCheckAddrErrorNamesAddress` | Proven |
| Rebinding (public then metadata) passes first call, rejects second; exactly one connection to the first validated address | `TestDialRebindingDoesNotReachForbiddenAddress` | Proven |
| Mixed `[public, metadata]` rejected fail-closed; `[127.0.0.1, 10.0.0.5]` accepted | `TestDialRejectsMixedAnswers`, `TestDialAcceptsMixedLocalAnswers` | Proven |
| `::ffff:169.254.169.254` rejected; `::ffff:127.0.0.1` accepted and pinned as `127.0.0.1` | `TestCheckAddrRejectsMappedIPv6`, `TestDialMappedIPv6` | Proven |
| `fe80::1%eth0` rejected | `TestCheckAddrRejectsZoneForms`, `TestDialZoneForms` | Proven |
| `127.0.0.1`, `::1`, `10.1.2.3`, `172.16.5.4`, `192.168.1.9`, `fd12::1` dial; recorder asked for the numeric pinned address, never the hostname | `TestDialAcceptsLocalAndULATargetsAndPinsNumericAddress`, `TestCheckAddrAllowsLocalRanges` | Proven |
| Resolver error and empty answer fail closed with the "could not be resolved for the SSRF check" wording; zero connect calls | `TestDialResolutionFailureFailsClosed` | Proven |
| Literal `169.254.169.254`, `[::ffff:169.254.169.254]`, `0.0.0.0`, `::` fail without invoking the resolver | `TestDialRejectsLiteralForbiddenAddressesWithoutResolver` | Proven |
| Control hook rejects `169.254.169.254:443` directly | `TestControlRejectsForbiddenAddress` | Proven |
| `HTTP_PROXY` set -> dial target is the pinned address, not the proxy | `TestClientIgnoresEnvironmentProxy` | Proven |
| TLS fake upstream as `localhost` (resolver -> `127.0.0.1`) validates a `localhost` certificate (SNI preserved) | `TestTransportPreservesTLSHostname` | Proven |
| Pinned reject/allow table driven directly by table tests; no redirect following | `TestCheckAddrPinnedTable`, `TestClientDoesNotFollowRedirects`, `TestClientPolicy`, fallback-only-across-validated `TestDialFallsBackOnlyAcrossValidatedAddresses` | Proven |

### P1-13 - Mechanical package-boundary enforcement (`internal/buildtest`)

| Criterion | Proof | Status |
|---|---|---|
| Tree green; violation fixture names package and file:line with `imports net/http` + 3.2 citation | `TestHTTPBoundary`, `TestHTTPBoundaryRejectsStagedFixture` | Proven |
| Predicate table: each allowlisted prefix passes; `webtools`, `observability`, `cmd/goatuin`, bare `tools` fail | `TestBoundaryPredicatesRejectViolations` | Proven |
| Negative fixture via fixture-root scan; `make check-boundary` green on the real tree | `TestHTTPBoundaryRejectsStagedFixture`; executed `make lint` (runs `check-boundary`) | Proven |
| `make lint` invokes `check-boundary` | `TestMakefileComposesBoundaryCheck`; executed `make lint` exit 0 | Proven |
| Removing an allowlist entry while it imports `net/http` fails | `TestHTTPBoundaryRemovingAllowlistEntryFails`, `TestHTTPBoundaryAllowlistPinned` | Proven |
| Test files exempt; protocol leaf / layer direction / single-consumer rules intact | `TestHTTPBoundaryAllowsTestFiles`, `TestPackageBoundaryRules`, `TestSafetyScannerSingleConsumer` | Proven |

### P1-14 - Execution-confinement widening (`internal/buildtest`)

| Criterion | Proof | Status |
|---|---|---|
| Real tree stays green | `TestExecutionConfinement` (+ `TestExecutionConfinementAllowsInternalConfig`); executed `make check-exec` via `make lint` | Proven |
| `syscall.ForkExec` / `syscall.StartProcess` / `os.StartProcess` fixtures -> violations naming the symbol | `TestExecutionConfinementWidenedFixtures` | Proven |
| Dot-import bare `ForkExec` / `Command` -> violations | `TestExecutionConfinementWidenedFixtures` | Proven |
| Aliased `e.Command` -> violation | `TestExecutionConfinementWidenedFixtures` | Proven |
| `var f = syscall.ForkExec` / `f := os.StartProcess` -> violations at the assignment line | `TestExecutionConfinementWidenedFixtures` | Proven |
| Benign `syscall.Getpid()` clean; staged-fixture rejection; source-form rejection incl. business words like "execution" | `TestExecutionConfinementWidenedFixtures`, `TestExecutionConfinementRejectsStagedFixture`, `TestScanSourceRejectsForbiddenForms`, `TestScanSourceAllowsSafeBusiness` | Proven |

### P1 DoD checkboxes

| DoD item | Proof | Status |
|---|---|---|
| Server-test scenarios pass as Go integration tests | section P1-11 rows | Proven |
| Recorded-traffic parity on tools + projection (modulo model/session, 3-description normalization) | P0-10/P0-16/P0-18 suites still green in the full run | Proven |
| Keepalive >= 3 over 45s, none after `done`, watchdog independence | P1-07 rows | Proven |
| Retry honored, one upstream hit visible, no retry after first byte | P1-08 rows | Proven |
| Boots from Elixir `config.example.toml` unchanged; superset validates | `TestExampleFileLoads`, `TestPerModelOverrides` | Proven |
| Execution confinement (`check-exec` green, widened detectors, fixtures name the package) | P1-14 rows | Proven |
| Dial-time SSRF guard (all P1-12 rows) | P1-12 rows | Proven |
| Mechanical boundary (`check-boundary` green, composed into `make lint`, ADR 0010) | P1-13 rows; executed `make lint` | Proven |
| Single-source prompt helpers (one layout literal, no second decoder) | `TestSingleSourcePromptHelpers` | Proven |
| Upstream error bodies never in SSE output | `TestUpstream404KeepsBodyOutOfStream`, `TestE2EUpstreamErrorRedacts404`, `TestE2ERetriedErrorDetailNeverLeaks` | Proven |
| `/healthz` 200; `/readyz` 200/503-on-DB-only; CLI turns succeed while 503 | P1-10 rows | Proven |
| Concise flag default-off parity + opt-in, golden-asserted | `TestServeChatPromptSelection` | Proven |
| TurnRecorder vocabulary live end-to-end | `TestServeChatRecorderSequence`, `TestServeChatFaultIsolation`, driver `Frame` tests | Proven |
| Documentation close: CHANGELOG entries, PROTOCOL/CONFIG filled, ADRs | CHANGELOG + ADRs 0009/0010 proven; **PROTOCOL/CONFIG prose is stale - see section 7** | Partial |

### P1 demo checklist (blueprint section 4 + Revision 5 note)

| Item | Proof | Status |
|---|---|---|
| Concise flag default off / opt-in | `TestServeChatPromptSelection` both arms; `TestPromptFnDefaultOff` | Proven |
| TurnRecorder vocabulary live | `TestServeChatRecorderSequence` + driver frame tests | Proven |
| CHANGELOG per-spec entries (14/14) | executed `grep -o "P1-[0-9]*"` -> all 14 IDs; `make check-changelog` valid | Proven |
| `-dump-prompt` via shared helpers, deterministic | `TestSingleSourcePromptHelpers`; executed binary twice -> `cmp` identical; output starts with the pinned default prompt bytes | Proven |

## 3. Coverage report

Command: `go test -count=1 -cover ./...` (executed, full suite green first).

| Package | Coverage | Below 80%? | Assessment |
|---|---:|:---:|---|
| `cmd/goatuin` | 95.8% | no | - |
| `internal/buildtest` | (suite ok) | no | Boundary/exec/single-source assertions are the point |
| `internal/config` | 86.0% | no | - |
| `internal/domain/*`, `internal/protocol*`, `internal/tools*`, `internal/webtools`, `internal/engine/loop,stream,turn`, `httpapi/sse,transport`, `provider/openaicompat*`, `provider/openaiendpoint`, `provider/transport` | >= 80% (spot-checked: sse/transport/endpoint/usage unchanged from P0) | no | - |
| `internal/httpapi` | 90.2% | no | - |
| `internal/observability` | 93.8% | no | - |
| `internal/provider/transport` | 84.7% | no | - |
| `internal/engine/driver` | 82.5% | no | New P1 package; above threshold |
| `internal/instance` | **75.7%** | **yes** | Uncovered: `With*` option boilerplate, `ObserverFromLogger`, `Catalog`, part of `Backend`, null-recorder/observer no-op methods (`ports.go`). No acceptance row lives in these lines; all 16 instance tests pass. Below the P0-applied 80% bar - see section 7 |
| `internal/admin`, `internal/store` | no test files | n/a | P3 scaffolds; no P1 behaviour |

## 4. Tests added

No tests were added or modified in this pass. The tree already contained the
assertions for every row above; this pass executed them. (Contrast with the P0
pass, which added 11 tests - section 4 of `reviews/P0-qa-report.md`.)

## 5. Independent invariant verification

| Invariant | Method | Result |
|---|---|---|
| Byte-exact 404 for wrong-method and unknown paths, no 405 | `TestUnknownAndWrongMethodRoutesReturn404` + `TestE2E404RouteShape`, executed | Pass |
| Byte-exact models body (`SetEscapeHTML(false)`, key order, no trailing newline) | `TestModelsServesCatalog` + `TestE2EModelsEndpointByteExact`, executed | Pass |
| Byte-exact keepalive comment `: keepalive\n\n` | `TestSSESinkKeepaliveIsByteExact`, executed | Pass |
| Byte-exact done frame with usage and null costs | P0 `TestSendDoneFrame*` still green in the full run | Pass |
| Concise/default prompt bytes vs P0-11 goldens through the controller | `TestServeChatPromptSelection`, executed | Pass |
| Single date-layout literal, no second decoder | `TestSingleSourcePromptHelpers`, executed | Pass |
| Pinned `net/http` allowlist (mutation-tested) + ADR-only amendment rule | `TestHTTPBoundaryAllowlistPinned`, `TestHTTPBoundaryRemovingAllowlistEntryFails`, executed | Pass |
| Widened exec confinement incl. all six new fixture families | `TestExecutionConfinementWidenedFixtures`, executed | Pass |
| CHANGELOG structural check + all 14 P1 IDs | executed `make check-changelog` ("valid") + `grep -o` showing P1-01..P1-14 | Pass |
| ADRs for the phase's one-way doors | read: `docs/adr/0009-*` and `0010-*` present | Pass |
| Demo determinism | built binary, ran `-dump-prompt` twice, `cmp` identical | Pass |
| Race safety on the new concurrent surfaces | `go test -race` on `httpapi/...`, `config/...`, `driver/...`, executed, all ok | Pass |

## 6. Changes observed during this pass

None. Unlike the P0 pass (which overlapped a concurrent DEV-6 workstream),
no file changed under this pass: the full suite, race runs, and `make lint`
were executed against a stable tree. No overlay probes were needed - every
acceptance row already had a named test, and all of them pass.

## 7. Bugs and residual risks

### Open (non-blocking - no acceptance row fails)

1. **Docs-close gap (P1 DoD checkbox): `docs/CONFIG.md` and parts of
   `docs/PROTOCOL.md` still describe P1 as unimplemented.**
   - `docs/CONFIG.md:3-7`: status header says "**not implemented (P1-01)**...
     Nothing on this page is active behavior yet"; the whole key table is
     labeled "Planned ... (not active)". P1-01 is implemented and tested.
   - `docs/PROTOCOL.md:290`: section header reads "## Keepalives (P1, not
     implemented)" although P1-07 is implemented (the section body correctly
     describes the behavior).
   - `docs/PROTOCOL.md:305-334`: "P1 pending (live server)" lists the mux,
     auth, controller, driver, keepalives, logging, health, and e2e as
     pending - all implemented and proven above. The "Later" line correctly
     reserves P2/P3 items.
   - Effect: the implementation satisfies every behavioral checkbox, but the
     P1 DoD's "PROTOCOL.md and CONFIG.md are filled to P1 scope rather than
     left stubbed" is not met as written - these read as pre-P1 stubs with
     a few accurate P1 details grafted in (CONFIG.md's per-model key list,
     PROTOCOL.md's error tables). Owner per the blueprint is Documentation
     Support at phase close. No code changes needed; the fix is prose status
     correction, not new documentation.
2. **Low - `internal/instance` coverage 75.7%, below the 80% bar applied at
   P0.** Uncovered lines are option-`With*` setters, `ObserverFromLogger`,
   `Catalog`, part of `Backend`, and the null-recorder/observer no-ops.
   All are thin wrappers or intentional no-ops; the 16 behavior tests cover
   every P1-02 acceptance row. Either add trivial unit tests for the
   setters/getters or record a labeled acceptance (as P0-11's sampling was)
   that these lines are boilerplate outside the contract.

### Accepted decisions (not gaps)

1. **P1-04 key order follows the Gleam encoder, not the brief's example**
   (D7) - documented in the CHANGELOG entry; wire-semantically identical.
2. **P1-05 unknown-alias 200-with-default-stream** is stronger than the
   Elixir mirror's loose assertion and must not be "fixed" downward.
3. **`timeout_seconds` per-attempt worst case ~900s + backoff** (P1-08) is
   accepted and must be documented in CONFIG.md - which doubles as a reason
   to fix gap 1 rather than a separate gap.

### Closed

None opened in this pass. The P0-carried medium residual (dial-time SSRF
re-validation) is closed by P1-12: rebinding, mixed answers, mapped IPv6,
zones, fail-closed resolution, pinning, `Control` re-check, no redirects,
and no environment proxies are all proven above.

## 8. Proven versus assumed

**Proven by execution in this session:**

- Every acceptance row marked Proven above, via the named tests.
- Full suite green, `make lint` (changelog + exec + boundary + vet) exit 0.
- `go test -race` on `httpapi/...`, `config/...`, `driver/...` - all ok.
- Coverage table (section 3) via `go test -cover`.
- CHANGELOG validity (`make check-changelog`) plus presence of all 14 P1 IDs.
- ADRs 0009/0010 present; docs staleness verified by reading the exact lines.
- Demo path determinism and prompt prefix via a built binary.

**Assumed, not independently proven here:**

1. **Prompt text matches upstream `domain/prompt.gleam`.** Same standing
   assumption as P0 (goldens are hand-transcribed; fixtures carry no system
   prompt). `TestServeChatPromptSelection` proves the controller emits the
   golden bytes, not that the goldens match Gleam.
2. **Fixture checksum values match upstream v0.4.0.** Inherited from P0;
   not re-fetched (and must not be, per 3.1).
3. **Mirror-test semantic equivalence.** I verified test names and
   assertions, not a line-by-line diff against the Gleam/Elixir sources;
   that was the code review's basis.
4. **CHANGELOG entry prose accuracy.** I verified structure, all 14 spec
   IDs, and `make check-changelog`; I did not validate each entry's prose
   against the implementation.
5. **No hidden network or process execution.** Test doubles use loopback
   `httptest` listeners and injected resolvers/transports; the only
   `os/exec` site is `internal/config/secrets.go` per `make check-exec`.
6. **No mutation testing was run.** The boundary suite contains its own
   allowlist-removal mutation test
   (`TestHTTPBoundaryRemovingAllowlistEntryFails`); I did not inject
   violations into the real tree.

## 9. Test hygiene audit

- **Shell execution:** none. The `cmd` secret tests exercise configured
  commands only through the validated `secrets.go` path; scanner fixtures
  live under `testdata` and are parsed as AST, never compiled or executed.
- **External network:** none. E2e and driver tests use loopback `httptest`
  servers and injected fake resolvers/transports; `HTTP_PROXY`-resistance is
  asserted with a recording proxy, not a live one.
- **Wall clock:** keepalive/watchdog tests use short overrides and
  tolerances (`TestKeepaliveCoversSilentUpstream` 0.25s,
  `TestDialGuardRejectsMetadataResolution` 2.07s); no test depends on the
  real 15s/60s cadence.
- **Filesystem:** temp directories for writes; read-only access to
  `testdata/` and repo docs.
- **Dependencies:** none added for P1 beyond the P0 allowlist (no new
  `go.mod` requirements observed).

## 10. Final command output summary

Executed at the final snapshot:

```
$ go test -count=1 ./...
all packages ok, 0 failures (exit 0)

$ make lint
check-changelog: CHANGELOG.md is valid
ok  internal/buildtest (check-exec)
ok  internal/buildtest (check-boundary)
go vet ./... clean
LINT_EXIT=0

$ go test -race -count=1 ./internal/httpapi/... ./internal/config/... ./internal/engine/driver/...
ok (all five packages)

$ go test -count=1 -cover ./...
internal/httpapi 90.2%, internal/config 86.0%, internal/driver 82.5%,
internal/observability 93.8%, provider/transport 84.7%, cmd/goatuin 95.8%,
internal/instance 75.7% (below 80 - section 7)

$ grep -o "P1-[0-9]*" CHANGELOG.md | sort -u
P1-01..P1-14 (all 14 present)

$ ls docs/adr | grep 0009/0010
0009-dial-time-egress-guard.md, 0010-mechanical-package-boundaries.md present

$ go build -o /tmp/opencode/goatuin-demo ./cmd/goatuin
$ goatuin-demo -dump-prompt req.json (twice) -> cmp IDENTICAL
```

Verdict: **P1 is sign-off ready on test evidence: 14/14 specs fully proven.**
Two non-blocking follow-ups before the phase is closed as documented: (1)
correct the stale "not implemented / P1 pending" framing in `docs/CONFIG.md`
and `docs/PROTOCOL.md` (Documentation Support, prose-only); (2) raise
`internal/instance` coverage to the 80% bar or record the boilerplate
exclusion as accepted scope. No P1 acceptance criterion is unimplemented
and no behavioral bug blocks sign-off.
