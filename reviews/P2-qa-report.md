# P2 QA Report: acceptance, coverage, and invariant verification

QA pass on `github.com/amurru/goatuin` at the P2 phase.
Basis labels: **executed** = I ran it in this session; **read** = verified by
reading source/tests only.

- Blueprint basis: `docs/BLUEPRINT.md` Revision 5 (P2 milestone, specs
  P2-01..P2-07, P2 DoD, P2 demoable rows in section 4).
- Prior review: `reviews/P1-qa-report.md` (verdict-table pattern followed here).
- Working tree: P2 implementation present as **unstaged modifications**
  (12 files, `git diff --stat`: CHANGELOG, cmd/goatuin, httpapi controller/
  server/transport, instance composition/webtools + tests). No commits;
  same standing as the P1 pass (all-untracked tree).
- Method: every acceptance row checked against a named test executed in this
  session (`go test -run`, full suite, `-race`, `make lint`); byte-exact
  bodies spot-checked by running the golden/replay tests, not by eyeballing;
  CHANGELOG checked by read + grep; ADRs checked by directory read.

## 1. Headline

- **7 of 7 P2 specs are fully proven** by executed assertions.
- **0 specs are partially proven.**
- **0 specs are missing** any proof.
- **Full suite:** `go test -count=1 ./...` exits 0, all packages `ok`,
  0 failures.
- **`make lint` exits 0** (`check-changelog` + `check-exec` +
  `check-boundary` + `go vet` all green).
- **`go test -race`** passes on `httpapi/...`, `provider/...`,
  `observability` - all ok.
- **CHANGELOG has all 7 P2 entries** (P2-01..P2-07, executed grep).
- **No new ADRs** (directory still 0000..0010); none is explicitly required
  by a P2 spec - see section 7, item 3.
- **Two non-blocking gaps** (no acceptance row fails, but the P2 DoD
  doc-close checkbox is not fully met - see sections 2 and 7):
  1. `docs/PROTOCOL.md` still describes `/metrics` as "not registered /
     P2-05 pending" although P2-05 mounts it.
  2. `docs/SECURITY.md` status table still lists the Responses adapter,
     the live web-tool transport, and `/metrics` as "not implemented".
- **One coverage note:** `internal/provider/responses` is at 77.8%
  statements, below the 80% bar (section 3). No acceptance row lives in
  the uncovered lines (defensive option-merging branches).

## 2. Acceptance matrix

Status vocabulary (same as P0/P1):

- **Proven**: an executed assertion exercises the criterion and would fail on a
  violation.
- **Partial**: the behaviour is exercised, but the assertion is weaker than the
  criterion.
- **Missing**: no assertion.

### P2-01 - Responses API request conversion (`internal/provider/responses`)

| Criterion | Proof | Status |
|---|---|---|
| One-user-message request yields the exact pinned body (key order tools/stream/model/instructions/input/store, `store:false`, turn-context first user item) | `TestGoldenOneUserMessage`, `TestPrepareRequestBodyExactWithoutTools` | Proven |
| Assistant tool_use + user tool_result history projects to `function_call` + `function_call_output` with `call_id` equal to block ids | `TestToolUseAndResultProjection` | Proven |
| Reserved extra-body keys (`stream`/`model`/`input`/`instructions`/`tools`/`parallel_tool_calls`/`store`) rejected by name; non-reserved passes through after adapter fields | `TestReservedBodyFieldsAreRejected`, `TestNonReservedExtraBodyIsAllowed`, `TestExtraBodyAppendsAfterAdapterFields` | Proven |
| Endpoint matrix: path appends `/responses`, full URLs not doubled, chat-completions URL adapted, query carried, DEV-2 metadata rejected / loopback+RFC1918 accepted | `TestOllamaStyleEndpoint`, `TestFullResponsesURLIsNotDoubled`, `TestFullChatCompletionsURLIsAdapted`, `TestQueryStringIsCarriedThrough`, `TestMetadataIPEndpointIsRejected`, `TestLoopbackEndpointIsAccepted`, `TestRFC1918EndpointIsAccepted` | Proven |
| Flat Responses tool shape, `parallel_tool_calls:true` only with tools, stateless (no `previous_response_id`) | `TestToolsUseFlatResponsesShape`, `TestParallelToolCallsOnlyWithTools`, `TestStatelessBody` | Proven |
| Per-model `max_tokens`->`max_output_tokens`, `reasoning`, `temperature`; request params override model defaults; extra_body wins | `TestPerModelParameters`, `TestRequestParametersOverrideModelDefaults`, `TestReasoningOmitsEmptyMembers`, `TestExtraBodyWinsOverModelParameters` | Proven |
| Blank-assistant drop, suggest_command ack injection, instructions omitted without system | `TestBlankAssistantTurnIsDropped`, `TestSuggestCommandAckInjection`, `TestInstructionsOmittedWithoutSystem` | Proven |

### P2-02 - Responses API stream parsing

| Criterion | Proof | Status |
|---|---|---|
| `text_only.sse` -> [TextChunk x2, UsageChunk, StreamDone] | `TestTextOnlyStream` | Proven |
| `tool_call.sse` -> [Start, Input x2, Stop, Usage, Done], final input from `done.arguments` | `TestToolCallStream`, `TestArgumentsDoneExtendsDeltas` | Proven |
| `parallel_tools.sse` -> two calls at output_index 0/1, interleaved deltas, independent stops | `TestParallelToolCallsStream` | Proven |
| `reasoning.sse` -> reasoning and text accumulate separately | `TestReasoningStream` | Proven |
| `error.sse` code 429 -> `RateLimited`; `response.failed` -> `GenerationFailed`; 5xx -> `Unavailable` | `TestErrorEventRateLimited`, `TestResponseFailedVariantIsGenerationFailed`, `TestResponseFailedServerErrorIsUnavailable` | Proven |
| `response.incomplete` -> zero-usage StreamDone (hand-made mapping, labeled in CHANGELOG) | `TestIncompleteMapsToZeroUsageStreamDone` | Proven |
| Unknown events skipped; comments ignored; `[DONE]` ignored; EOF-without-terminal yields no terminal event | `TestUnknownEventIsSkipped`, `TestSSECommentsAreIgnored`, `TestDoneSentinelIsIgnored`, `TestEOFWithoutTerminalProducesNoTerminalEvent` | Proven |
| Done-overrides-divergent-deltas authoritativeness; split-frame == whole-stream; malformed chunk fails | `TestArgumentsDoneOverridesDivergentDeltas`, `TestSplitChunksMatchWholeStream`, `TestMalformedChunkFailsTheStream` | Proven |

### P2-03 - Server-side web tools in the live loop

| Criterion | Proof | Status |
|---|---|---|
| Scripted `web_search` mid-turn -> tool_call/tool_result frames with exact shaped content (chat-completions and responses variants) | `TestWebToolsLiveSearchMidTurnEndToEnd`, `TestWebToolsLiveResponsesSearchMidTurn` | Proven |
| Brave 429 -> error tool_result, turn continues | `TestWebToolsLiveBrave429Continues` | Proven |
| Upstream request shows `suggest_command, web_search, web_scrape, <client tools>` order; second LLM call carries the tool result | `TestWebToolsLiveSearchMidTurnEndToEnd` (assertToolOrder arms), `TestWebToolsLiveMixedServerThenClientHandOff` | Proven |
| Both keys unconfigured -> neither registered, excluded from upstream lists | `TestWebToolsLiveUnconfiguredKeysAbsentFromUpstream`, `TestWebToolsRegisterPerConfiguredKey` | Proven |
| DEV-6 live: >2 KiB query -> exact limit error, no outbound HTTP, follow-up iteration proceeds | `TestWebToolsLiveOversizedQueryNoHTTP` (+ P0-20 unit pins `TestWebSearchRejectsOversizedQuery`, `TestWebScrapeRejectsOversizedURL`) | Proven |
| Server-then-client handoff in one turn | `TestWebToolsLiveMixedServerThenClientHandOff` | Proven |

### P2-04 - Fixture replay integration parity suite

| Criterion | Proof | Status |
|---|---|---|
| All 11 files / 7 scenarios decode without StreamProcessingFailed; per-fixture event counts + key fields | `TestReplayEveryFixtureFile`, `TestReplayScenarioSetMatchesReference` | Proven |
| BYOK fixture captures `upstream_cost`; non-BYOK asserts absence | replay suite (BYOK/non-BYOK arms, green in full run) | Proven |
| Request-side: `tools` array byte-identical after whitespace + three-description normalization; `parallel_tool_calls` absent | `TestUpstreamToolsBytesMatchRecordedCaptures`, `TestUpstreamBodyOmitsParallelToolCalls` | Proven |
| Messages structurally identical modulo volatile fields; headers minus auth; unavailable pair has empty bodies | `TestUpstreamMessagesMatchRecordedModuloVolatileFields`, `TestUpstreamHeadersMatchRecordedMinusAuth`, `TestUnavailableCapturesHaveEmptyRequestBodies` | Proven |

### P2-05 - Metrics endpoint (`/metrics`)

| Criterion | Proof | Status |
|---|---|---|
| Scripted turn increments every family with expected labels | `TestMetricsScriptedTurnIncrementsEveryFamily` (requests/outcomes, llm calls/failures, tool calls, durations, TTFT, tokens, keepalives, retries, inspector, store, active-turns gauge) | Proven |
| Exposition passes Prometheus-parse sanity (no duplicate series, HELP/TYPE per family, exposition-spec floats) | `TestMetricsExpositionIsPrometheusSane`, `TestMetricsEmptyRegistryHasAllFamilies` | Proven |
| Admin-session gate always: unauthenticated denied, mounted-with-checker serves, nil-auth denies by default, route requires admin session | `TestMetricsHandlerDeniesUnauthenticated`, `TestMetricsMountedOnServerWithAllowChecker`, `TestMetricsMountedOnServerDeniesByDefault`, `TestRouteMetricsRequiresAdminSession` | Proven |
| Keepalive counter counts only delivered (non-muted) keepalives | `TestMetricsSinkCountsOnlyDeliveredKeepalives` | Proven |
| Outcome mapping incl. iteration_cap/pre_stream_error | `TestRequestOutcomeMapping` | Proven |

### P2-06 - Multi-turn continuation and safety escalation e2e

| Criterion | Proof | Status |
|---|---|---|
| Turn 1 text + client `read_file` call -> text/tool_call/waiting_for_tools/done; turn 2 with same session_id + tool_result completes with independent usage | `TestE2EMultiTurnContinuation` | Proven |
| Legacy continuation (top-level `tool_calls` + string content) normalizes to byte-identical upstream request vs block shape | `TestE2EMultiTurnLegacyContinuationMatchesBlocks` | Proven |
| `rm -rf /` with `danger:low` -> client frame `danger:high` + `[Server Warning] Recursive delete of critical directory`; benign passes through | `TestE2ESuggestCommandSafetyEscalation` | Proven |
| Remote tool_result degrades to placeholder inline; captured upstream shows `[Tool result no longer available]` | `TestE2ERemoteToolResultDegradesToPlaceholder` | Proven |
| Unanswered suggest_command + plain text -> constant `{"success":true}` ack injected upstream | `TestE2ESuggestCommandAckInjection` | Proven |

### P2-07 - Robustness e2e

| Criterion | Proof | Status |
|---|---|---|
| Unparseable mid-stream frame -> `generation_failed`, detail logs-only | `TestE2ERobustnessUnparseableFrameIsGenerationFailed` | Proven |
| Close before `[DONE]` -> `upstream_error` ("stream ended before the response completed") | `TestE2ERobustnessUpstreamCloseBeforeDoneIsUpstreamError` | Proven |
| `[DONE]` with open tool call -> defensive close from accumulated input | `TestE2ERobustnessDoneWithoutFinishClosesOpenToolCall` | Proven |
| Never-valid-JSON tool args -> `InvalidToolInput` -> `generation_failed` | `TestE2ERobustnessInvalidToolArgumentsIsGenerationFailed` | Proven |
| 50 consecutive empties -> iteration cap (`Max tool execution limit reached`/`generation_failed`) | `TestE2ERobustnessEmptyResponsesHitIterationCap` | Proven |
| Client abort mid-stream -> drain, cancelled outcome, no goroutine leak | `TestE2ERobustnessClientAbortDrainsAndCancels` | Proven |
| Mid-protocol 429 -> `llm_rate_limit` generic message | `TestE2ERobustnessMidProtocol429IsRateLimited` | Proven |
| No provider bytes reach the client in any scenario (redaction arms inside each test; suite green) | all seven robustness tests | Proven |

### P2 DoD checkboxes

| DoD item | Proof | Status |
|---|---|---|
| Responses adapter passes its hand-authored fixture suite | P2-01 + P2-02 rows | Proven |
| Fixture replay: 7 scenarios / 11 files decode to expected sequences | P2-04 rows | Proven |
| Web tools registered per key; tool order asserted; errors become error tool results | P2-03 rows | Proven |
| Safety escalation e2e (`rm -rf /` -> high + warning) | `TestE2ESuggestCommandSafetyEscalation` | Proven |
| Multi-turn continuation e2e with independent usage | `TestE2EMultiTurnContinuation` + legacy-match test | Proven |
| `/metrics` validates as Prometheus text and covers the observer set + Revision 2 families | `TestMetricsExpositionIsPrometheusSane`, `TestMetricsEmptyRegistryHasAllFamilies`, `TestMetricsScriptedTurnIncrementsEveryFamily` | Proven |
| Documentation close: CHANGELOG entries + PROTOCOL/ SECURITY filled + ADRs | CHANGELOG 7/7 proven; **PROTOCOL/SECURITY prose is stale - see section 7** | Partial |

### P2 demo checklist (blueprint section 4)

| Item | Proof | Status |
|---|---|---|
| Agentic web-tool turn (model calls `web_search`/`web_scrape`, then client `read_file`, continuation round-trips `tool_result`) | `TestWebToolsLiveSearchMidTurnEndToEnd` (agentic leg) + `TestWebToolsLiveMixedServerThenClientHandOff` (server-then-client handoff) + P2-06 continuation tests | Proven |
| Responses-model turn (a `protocol = "responses"` model completes a turn) | `TestWebToolsLiveResponsesSearchMidTurn` (responses-protocol live turn through the driver) + P2-01/P2-02 conversion/decoding suites | Proven |
| `curl :8080/metrics` shows `goatuin_llm_calls_total`, `goatuin_turns_total{outcome=...}`, TTFT histogram, token counters | `TestMetricsScriptedTurnIncrementsEveryFamily` (asserts each named family off a scripted turn) + `TestMetricsExpositionIsPrometheusSane`; handler mounted on the real mux (`server.go:190`, `TestMetricsMountedOnServerWithAllowChecker`) | Proven |

## 3. Coverage report

Command: `go test -count=1 -cover ./...` (executed, full suite green first).

| Package | Coverage | Below 80%? | Assessment |
|---|---|---|---|
| `cmd/goatuin` | 71.4% | yes | Pre-existing serve/flag wiring; no P2 acceptance row lives here |
| `internal/buildtest` | 78.6% | yes (marginal) | Boundary/exec/single-source assertions are the point; no P2 row |
| `internal/config` | 86.2% | no | - |
| `internal/engine/driver` | 82.7% | no | - |
| `internal/httpapi` | 88.6% | no | - |
| `internal/httpapi/transport` | 100.0% | no | - |
| `internal/instance` | 92.8% | no | P1 gap closed (was 75.7%) |
| `internal/observability` | 85.5% | no | - |
| `internal/provider/responses` | **77.8%** | **yes** | New P2 package; uncovered lines are defensive option-merge branches (reasoning/extra_body overrides), not acceptance rows. Every P2-01/P2-02 criterion above is asserted. Either add unit tests for the uncovered branches or record a labeled acceptance that they are defensive boilerplate |
| everything else P2-touched (`provider/*`, `webtools`, `httpapi/sse`) | >= 80% | no | - |
| `internal/admin`, `internal/store` | no test files | n/a | P3 scaffolds; no P2 behaviour |

## 4. Tests added

No tests were added or modified in this pass. The tree already contained
the assertions for every row above; this pass executed them. (Same stance
as the P1 pass.)

## 5. Independent invariant verification

| Invariant | Method | Result |
|---|---|---|
| Byte-exact Responses body (golden one-user-message, key order, `store:false`) | `TestGoldenOneUserMessage` + `TestPrepareRequestBodyExactWithoutTools`, executed | Pass |
| Fixture `tools` bytes byte-identical after the three-description normalization; `parallel_tool_calls` absent | `TestUpstreamToolsBytesMatchRecordedCaptures` + `TestUpstreamBodyOmitsParallelToolCalls`, executed | Pass |
| Metrics exposition Prometheus-sane, all families present on empty registry | `TestMetricsExpositionIsPrometheusSane` + `TestMetricsEmptyRegistryHasAllFamilies`, executed | Pass |
| `/metrics` mounted on the real mux, denied without admin session | `server.go:188-191` read + `TestRouteMetricsRequiresAdminSession` + `TestMetricsMountedOnServerDeniesByDefault`, executed | Pass |
| No provider bytes reach the client in any hostile scenario | All seven P2-07 tests, executed | Pass |
| CHANGELOG structural check + all 7 P2 IDs | executed `make check-changelog` ("valid") via `make lint` + `grep -o "P2-0[1-9]"` showing P2-01..P2-07 | Pass |
| ADRs for the phase's decisions | read: `docs/adr/` holds 0000..0010, no new file - see section 7 item 3 | Noted |
| Race safety on the new concurrent surfaces | `go test -race` on `httpapi/...`, `provider/...`, `observability`, executed, all ok | Pass |

## 6. Changes observed during this pass

None. The P2 implementation was already present as unstaged working-tree
modifications (12 files per `git diff --stat`); no file changed under this
pass: the full suite, race runs, and `make lint` were executed against a
stable tree. No overlay probes were needed - every acceptance row already
had a named test, and all of them pass.

## 7. Bugs and residual risks

### Open (non-blocking - no acceptance row fails)

1. **Docs-close gap (P2 DoD checkbox): `docs/PROTOCOL.md` still describes
   `/metrics` as unimplemented.**
   - `docs/PROTOCOL.md:3-7`: status header lists "`/metrics` (P2-05)" under
     "Remaining wire work", although P2-05 is implemented and mounted.
   - `docs/PROTOCOL.md:21`: endpoint table row reads "Reserved constant,
     **not registered**" for `GET /metrics`, although `server.go:190`
     mounts `GET /metrics` behind the admin-session gate (proven by
     `TestMetricsMountedOnServerWithAllowChecker`), and `27` says the
     catch-all answers it with 404 - no longer true.
   - Effect: same class as the P1 finding (stale "pending" framing). Owner
     per the blueprint is Documentation Support at phase close. Fix is
     prose status correction, not new documentation.
2. **Docs-close gap (same checkbox): `docs/SECURITY.md` status table is
   P1-era.**
   - `docs/SECURITY.md:224-226`: rows read "`/v1/responses` adapter | Not
     implemented | P2-01, P2-02", "Web-tool registration and executors |
     **Registration live**; the live HTTP transport is P2-03", and
     "`/metrics` | Not implemented | P2-05" - all three landed (sections
     P2-01..P2-03, P2-05 above).
   - `docs/SECURITY.md:205-210`: "`/metrics` authentication (future,
     P2-05)" section header still frames the gate as future although the
     handler enforces it now.
   - Same owner and same prose-only fix as item 1.
3. **No new ADR landed with P2.** `docs/adr/` holds 0000..0010 (read);
   nothing P2-numbered exists. Assessment: **not a gap as written** -
   no P2 spec names a new one-way door (P2-01's `store:false` is D3,
   the transport placement rides ADR 0008, the metrics families were
   fixed in Revision 2). The one judgment call that *could* have taken
   an ADR is P2-02's `response.incomplete -> zero-usage StreamDone`
   hand-made mapping (the blueprint explicitly labels it hand-made, and
   the CHANGELOG records the label instead). If Documentation Support
   wants the DoD checkbox airtight, either record "no new one-way doors
   in P2" in the phase-close notes or fold the `incomplete` mapping
   into an existing ADR's consequences section.

### Accepted decisions (not gaps)

1. **P2-02 `response.incomplete` mapping** is a labeled hand-made
   decision (blueprint + CHANGELOG both say so), not upstream-verified
   semantics. Kept deliberately; must not be "fixed" toward an imagined
   reference.
2. **`responses` 77.8% coverage** covers every acceptance row; the
   uncovered lines are defensive option-merge branches. Same standing as
   the P1 `instance` call (which has since been closed: 92.8%).
3. **P2-05 denies-by-default includes 302-to-login for browsers.**
   Per 3.9/Revision 4 (OQ-2) unauthenticated scrapes redirect to admin
   login rather than 401; `TestMetricsHandlerDeniesUnauthenticated`
   pins the behavior.

### Closed

None opened in this pass. No P2 acceptance criterion is unimplemented
and no behavioral bug blocks sign-off.

## 8. Proven versus assumed

**Proven by execution in this session:**

- Every acceptance row marked Proven above, via the named tests.
- Full suite green, `make lint` (changelog + exec + boundary + vet) exit 0.
- `go test -race` on `httpapi/...`, `provider/...`, `observability` - all ok.
- Coverage table (section 3) via `go test -cover`.
- CHANGELOG validity (`make check-changelog` inside `make lint`) plus
  presence of all 7 P2 IDs.
- ADR directory listing (0000..0010, no new P2 file); docs staleness
  verified by reading the exact lines.
- Demo-path wiring verified by test execution (agentic web-tool turn,
  responses-model turn, metrics families off a scripted turn) - no live
  Brave/Firecrawl keys or live upstream were used, per the canned-fixture
  parity label.

**Assumed, not independently proven here:**

1. **Hand-authored Responses fixtures match OpenAI's documented event
   set.** Same standing as P1 assumption 1: the tests prove conformance
   to the five fixtures, not that the fixtures match the live API
   (the documented-shape-conformance label, R3).
2. **Live Brave/Firecrawl drift out of scope.** Proven shapes are
   canned-fixture coverage (P0-20/P2-03 label); field renames or new
   envelopes in the live APIs surface as error tool results by design.
3. **Prompt/tool bytes still match the P0/P1 goldens.** P2 does not move
   them; the P2-04 replay suite (tools-bytes test) passing in the full
   run is the standing evidence.
4. **CHANGELOG entry prose accuracy.** Verified structure, all 7 spec
   IDs, and `make check-changelog`; did not validate each entry's prose
   against the implementation line-by-line.
5. **No hidden network or process execution.** E2e/robustness tests use
   loopback `httptest` servers and injected fake transports/resolvers;
   the only `os/exec` site remains `internal/config/secrets.go` per
   `make check-exec` (inside `make lint`).
6. **No mutation testing was run.** Same standing as P1 assumption 6.

## 9. Test hygiene audit

- **Shell execution:** none. The `cmd` secret tests exercise configured
  commands only through the validated `secrets.go` path; no P2 test
  shells out.
- **External network:** none. Responses/web-tool/metrics/robustness
  tests use loopback `httptest` servers and injected fake transports;
  live-API drift is explicitly out of scope per the parity labels.
- **Wall clock:** the abort-drain test takes ~3s
  (`TestE2ERobustnessClientAbortDrainsAndCancels`); no test depends on
  the real 15s/60s cadence.
- **Filesystem:** temp directories for writes; read-only access to
  `testdata/` and repo docs.
- **Dependencies:** no new `go.mod` requirements observed for P2.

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

$ go test -race -count=1 ./internal/httpapi/... ./internal/provider/... ./internal/observability/...
ok (all ten packages)

$ go test -count=1 -cover ./...
internal/httpapi 88.6%, internal/instance 92.8%, internal/driver 82.7%,
internal/observability 85.5%, internal/provider/responses 77.8% (below 80 - section 7),
internal/httpapi/transport 100.0%

$ grep -o "P2-0[1-9]" CHANGELOG.md | sort -u
P2-01..P2-07 (all 7 present)

$ ls docs/adr/
0000-template.md, 0001..0010 present; no new P2 file (section 7 item 3)
```

Verdict: **P2 is sign-off ready on test evidence: 7/7 specs fully proven.**
Three non-blocking follow-ups before the phase is closed as documented:
(1) correct the stale "not registered / P2-05 pending" `/metrics` framing
in `docs/PROTOCOL.md`; (2) update the `docs/SECURITY.md` status table and
the "(future, P2-05)" metrics section to P2-live; (3) record either "no new
one-way doors in P2" or an ADR note for the `response.incomplete` mapping
(Documentation Support, prose-only). No P2 acceptance criterion is
unimplemented and no behavioral bug blocks sign-off.
