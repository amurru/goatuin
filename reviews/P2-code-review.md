# P2 Code Review: Responses adapter, live web tools, metrics, replay, multiturn/robustness

Reviewer: code-reviewer. Read-only review of everything P2 added on top of the
P1 snapshot: `internal/provider/responses` (options, prepare, provider, stream,
fixtures), the `internal/instance` Responses backend and web-transport default,
the driver surfaces P2 consumes, the production web-tool transport, the
`internal/observability` metrics registry, the `internal/httpapi` metrics
handler and mount, controller metrics/sampling/timing wiring, `cmd` boot
wiring, and the P2 test suites (`replay_test.go`, `upstream_bytes_test.go`,
`e2e_multiturn_test.go`, `e2e_robustness_test.go`).

Reference: `docs/BLUEPRINT.md` Revision 5 (P2 milestone, P2-01..P2-07, P2 DoD,
3.11/3.13/3.14 and D3/D5/D14/D30), the OpenAI Responses API reference and
`openai-python` type definitions via Context7, and
`/tmp/opencode/goatuin-ref` (`atuin-ai-core@v0.4.0`, `atuin-ai@main`). A
repo-wide read of the pinned tree confirms there is no Gleam Responses
implementation (`grep -rn "responses" /tmp/opencode/goatuin-ref/src` finds
none), so the P2-01/P2-02 wire contract must be judged against the OpenAI
reference, not a ported source.

Basis labels: **executed** = I ran it in this session; **probe** = executed via
`go test -overlay` with scratch files under `/tmp/opencode/p2probe` (nothing
written into the repo); **read** = verified by reading source/tests; **docs**
= checked against the OpenAI API reference / openai-python types through
Context7.

## Execution disclosure

Commands run (executed):

- `go build ./...`, `go vet ./...`, `gofmt -l .` - clean.
- `go test -count=1 ./...` - all packages ok.
- `go test -race -count=1 ./internal/provider/responses ./internal/observability ./internal/httpapi ./internal/instance ./internal/provider/transport` - all ok.
- `go test -count=1 -cover ./internal/provider/responses ./internal/observability ./internal/httpapi ./internal/instance ./internal/provider/transport` - 83.8%, 85.5%, 88.6%, 92.8%, 85.7%.
- `make lint` - changelog, exec, boundary, vet all pass.

Overlay probes (executed, repo untouched):

1. A `protocol = "responses"` model with `[models.body] store = true` loads
   successfully, and `instance.FromConfig(cfg).Backend("resp")` is then
   unavailable (the model is silently dropped).
2. A Responses `error` event with `code: "rate_limit_exceeded"` and a
   `response.failed` event with `response.error.code: "server_error"` both
   classify as `GenerationFailed`, not `RateLimited`/`Unavailable`.

External docs checks (Context7 / openai-python types):

- `error` streaming event: `code: string or null`; `response.failed` carries
  `response.error.code` from the symbolic `ResponseError` enum
  (`rate_limit_exceeded`, `server_error`, `server_overloaded`, ...).
- `response.completed` usage: `input_tokens`, `output_tokens`,
  `input_tokens_details.cached_tokens`, `input_tokens_details.cache_write_tokens`.
- `response.reasoning_summary_text.delta`, `response.output_text.delta`,
  `response.output_item.added`, `response.function_call_arguments.delta/done`,
  `response.incomplete` field names.
- Input item schema: `EasyInputMessageParam.content` is `str` or
  `ResponseInputMessageContentListParam`; the content union is
  `ResponseInputTextParam | ResponseInputImageParam | ResponseInputFileParam`
  (`output_text` is not a member). Assistant output is replayed either as a
  string or as the explicit `ResponseOutputMessageParam`
  (`type: "message"`, `status`, `content: [output_text]`).
- Prompt-caching guide confirms `ordinary_input_tokens = input_tokens -
  cached_tokens - cache_write_tokens`, which matches the decoder's
  `input_includes_cached = true` normalization.

No repository file was modified to produce this review. The only writes were
the scratch test files under `/tmp/opencode/p2probe` and this review file.

## Findings

Severity summary: **2 High, 4 Medium, 8 Low**.

### `internal/provider/responses`

**H1. Responses stream error codes are symbolic, but the decoder only
classifies numeric codes, so real rate-limit/server failures become
`generation_failed`.** (High)
- Files: `internal/provider/responses/stream.go:377-388` (`handleError` calls
  `numericCode`), `:428-455` (`failedErrorFields` / `decodeErrorObject`),
  `:457-468` (`classifyStreamError`); tests
  `internal/provider/responses/stream_test.go:237-269`; fixture
  `internal/provider/responses/testdata/error.sse:2`; docs
  `docs/PROTOCOL.md` Responses event table; `CHANGELOG.md` P2-02 entry.
- Problem: The OpenAI Responses `error` event documents `code` as a string or
  null, and `response.failed` documents `response.error.code` as the symbolic
  `ResponseError` enum (`rate_limit_exceeded`, `server_error`,
  `server_overloaded`, `invalid_prompt`, ...). `numericCode` returns nil for any
  non-numeric string, and `classifyStreamError` then takes the
  `GenerationFailed` default. The numeric 429/5xx path only handles a shape the
  reference does not send. Probe: `"rate_limit_exceeded"` -> `GenerationFailed`;
  `"server_error"` -> `GenerationFailed`.
- Impact: A mid-stream Responses rate limit is not surfaced as
  `llm_rate_limit`, a server error is not `llm_unavailable`, the metrics
  `error_type` label is wrong, and the client gets "Failed to process LLM
  response" instead of the retryable rate-limit message. The docs and CHANGELOG
  claim the full taxonomy, and the tests only pin the synthetic numeric shape
  (`TestResponseFailedServerErrorIsUnavailable` uses `503`).
- Suggested fix: Classify symbolic codes explicitly (`rate_limit_exceeded` and
  equivalents -> `RateLimited`; `server_error`/`server_overloaded`/`slow_down`
  -> `Unavailable`; other `ResponseError` values -> `GenerationFailed`) while
  keeping the numeric fallback. Add tests for the symbolic strings, update
  `error.sse` and the P2-02 docs/CHANGELOG.
- Basis: docs + probe.

**H2. Assistant history is projected as an `output_text` content part inside a
plain role/content item, which is not the documented Responses input shape.**
(High)
- Files: `internal/provider/responses/prepare.go:213-220` (assistant text ->
  `encodeMessageContent(..., "assistant", "output_text", ...)`), `:251-263`
  (`encodeMessageContent` emits `{"role":...,"content":[{"type":...}]}` with no
  item `type`/`status`); tests
  `internal/provider/responses/responses_test.go:525-558`
  (`TestToolUseAndResultProjection` asserts the `output_text` item); blueprint
  `docs/BLUEPRINT.md:2893` pins the same shape; docs
  `docs/PROTOCOL.md:550-...`.
- Problem: In the Responses input item union, `EasyInputMessageParam.content`
  is `str` or `ResponseInputMessageContentListParam`, whose content union is
  `input_text | input_image | input_file`. `output_text` is a member of
  `ResponseOutputMessageParam`, which carries `type: "message"` and `status`.
  The emitted assistant item has neither, so it is not the documented replay
  shape. The unit tests assert the implementation's own assumption; the P2-06
  continuation test uses chat-completions only, so this path is not exercised
  end to end. This is a blueprint defect as well as an implementation defect.
- Impact: Any Responses turn that replays assistant text (normal multi-turn
  continuation, including a tool-result follow-up with assistant commentary)
  may be rejected by a strict OpenAI-compatible endpoint with an input-content
  error. The P2 DoD "same demo against a `protocol = "responses"` model" is not
  proven.
- Suggested fix: Emit assistant text as a plain JSON string
  (`{"role":"assistant","content":"..."}`), or emit a full output-message item
  (`{"type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":...}]}`),
  then update the blueprint acceptance, golden tests, and the P2 docs. Add a
  strict-schema or recorded-shape test for assistant history.
- Basis: docs; no live OpenAI call was possible, so the severity rests on the
  documented type union.

**M4. `response.incomplete` is not "completed-with-empty" when deltas have
already arrived, and it discards the event's usage.** (Medium)
- Files: `internal/provider/responses/stream.go:355-365` (`handleIncomplete`
  returns only `StreamDone` and ignores `response.usage`), `:342-353`
  (`handleCompleted` for comparison); test
  `internal/provider/responses/stream_test.go:368-398` only covers the no-delta
  case; docs `docs/PROTOCOL.md` / `docs/COMPATIBILITY.md:184` / CHANGELOG say
  the EmptyResponse retry applies.
- Problem: If text or reasoning deltas arrived before `response.incomplete`
  (the usual case for `max_output_tokens` with partial output), the FSM has
  already accumulated them. `StreamDone` then finishes with non-empty text, so
  the loop's EmptyResponse retry does not apply and the client receives a
  truncated success with zero usage even though the event carries counts. The
  documented unconditional claim is false for that case.
- Suggested fix: Decide and document the behavior explicitly. Either reset the
  accumulated text/reasoning before `StreamDone` (to force the retry), or emit
  a failure/partial-usage result for a non-empty incomplete response; use
  `response.usage` if partial usage is meant to be reported. Add a
  delta-then-incomplete test.
- Basis: read + test gap.

**L1. The production Responses decoder logs `response.incomplete` warnings to
`slog.Default`, not the operator logger/scrubber.** (Low)
- Files: `internal/provider/responses/provider.go:45-47` returns `New()`;
  `internal/provider/responses/stream.go:82-...` defines `NewWithLogger`;
  `:363` is the warning site.
- Problem: `NewWithLogger` is used only by tests. The provider has no logger
  input, so the warning bypasses the P1 structured logger and its redaction
  configuration. The message contains only `incomplete_details.reason`, so this
  is not a secret leak, but it is inconsistent observability.
- Suggested fix: Plumb a logger into the Responses provider/options and use
  `NewWithLogger`, or expose the warning through the instance observer. Add a
  test that the provider warning reaches the configured logger.
- Basis: read.

**L4. A `response.completed` event without `response.usage` still emits a
present zero-usage report, diverging from chat-completions missing-usage
handling.** (Low)
- Files: `internal/provider/responses/stream.go:473-490` (`decodeUsage` returns
  `&report` with `Present: true` before checking for `response.usage`); contrast
  `internal/provider/openaicompat/stream/decoder.go` (usage chunk only when
  usage is present) via `internal/engine/stream/stream.go` `NoUsageData`.
- Problem: Missing usage becomes `Present: true` with zero tokens, so
  `NoUsageData` is false; chat-completions reports no usage data in the same
  edge. The blueprint says `present = true` for the completed event, so this is
  also a blueprint question, but it is not parity.
- Suggested fix: Return an empty (not present) report when `response.usage` is
  absent, or document the deliberate difference and add a test.
- Basis: read.

**L8. The divergent-arguments fallback re-announces the same tool index and
leaves a stale assembly in the FSM.** (Low)
- Files: `internal/provider/responses/stream.go:320-339` (`finalizeTool` emits
  a second `ToolCallStartChunk` at the same index when the done payload is not
  a prefix of the deltas); `internal/engine/stream/stream.go:...`
  `appendToolInput` appends by index to every matching assembly and
  `takeTool` removes only one.
- Problem: The FSM has no replace/reset operation. Re-announcing index N leaves
  the old assembly in `inProgress`; the authoritative payload is appended to
  both, and the stop consumes only the first. A later stop at the same index
  would finalize stale data. The comment calls this defensive because documented
  providers make `done` a superset, but it is a sharp edge in shared FSM state.
- Suggested fix: Extend the FSM with a replace/reset of one index (or buffer
  the final arguments in the decoder and emit a single authoritative input
  chunk), and keep the divergent-delta test.
- Basis: read.

### `internal/config` + `internal/instance`

**M1. Responses-reserved `extra_body` keys are accepted at config load and then
silently drop the model at runtime, while the catalog still advertises it.**
(Medium)
- Files: `internal/config/load.go:523` uses `openaiendpoint.NewOptions` (whose
  reserved set is only `stream`, `model`, `messages`, `tools`); successful load
  followed by `internal/instance/instance.go:184-200`, where
  `responses.NewOptions` fails and `ConfigBackend` does `continue`;
  `internal/provider/responses/options.go:154-166` has the correct Responses
  reserved check, but only on direct construction; `docs/CONFIG.md:78`.
- Problem: A Responses model with `[models.body] store = true` (or `input`,
  `instructions`, `parallel_tool_calls`, `previous_response_id`) passes
  `config.LoadBytes` and is listed by `/api/cli/models`, but
  `instance.FromConfig(...).Backend(modelID)` is false. Requests then get
  `unknown_model` with no boot error explaining why. Probe confirmed load ok +
  backend false. A second model with the same ID can then be served while
  `modelTiming` still uses the first (skipped) model's timeout/retries/sampling.
  `responses.NewOptions` also re-resolves DNS at `ConfigBackend` time, so a
  transient resolution failure can silently drop a model for the same reason.
- Suggested fix: Validate the Responses reserved set in `config.LoadBytes`
  (export a `responses.ValidateBody`/`CheckReservedFields` and call it from
  model parsing), returning a `modelError` with the alias. Make
  `ConfigBackend`/`FromConfig` surface construction errors instead of silently
  skipping, and avoid the duplicate DNS resolution by reusing the validated
  endpoint data. Add a config test for each reserved key.
- Basis: probe.

### `internal/httpapi` + P2 e2e

**M2. There is no full-stack e2e for `protocol = "responses"`; the P2 DoD
Responses demo and the P2-06 continuation are only proven for
chat-completions.** (Medium)
- Files: `internal/httpapi/e2e_multiturn_test.go:211-486` (the whole file uses
  the canned chat-completions model); `internal/httpapi/e2e_robustness_test.go`
  (all hostile streams are chat-completions chunks);
  `internal/httpapi/e2e_test.go` (no Responses model);
  `internal/instance/webtools_live_test.go:...TestWebToolsLiveResponsesSearchMidTurn`
  is the only Responses end-to-end-ish test, and it stops at the instance +
  driver layer.
- Problem: The per-model `protocol` branch in `instance.ConfigBackend` and the
  controller's generic use of the provider are not exercised through the HTTP
  stack. The assistant-history shape (H2) and symbolic error classification
  (H1) are exactly the kind of defect a full-stack Responses test would expose;
  unit tests currently assert the implementation's own assumptions.
- Suggested fix: Add a Responses-stack test that boots `httpapi.New`, posts a
  turn whose upstream emits a function call, then posts the continuation with
  assistant text + `function_call_output`; assert the captured `/v1/responses`
  body and the SSE frames. Add a Responses malformed/error stream case.
- Basis: read.

**M3. The metrics controller/observer wiring is never exercised by a real turn
and scrape; tests call the observer methods or pre-populate the registry.**
(Medium)
- Files: `internal/observability/metrics_test.go:190-320` (direct observer
  calls), `internal/httpapi/metrics_test.go:13-45` (manually populated
  registry), `internal/httpapi/metrics_test.go:156-192` (mounted handler with
  the manual registry); wiring under `internal/httpapi/controller.go:75-82`,
  `:270-342`.
- Problem: P2-05's acceptance says a scripted turn increments each family with
  expected labels. The tests prove the registry and the handler, but not that
  `ServeChat` installs `registry.NewTurn`, adds `ObserveRequest`, brackets
  `ActiveTurn*`, counts retries, or that a real turn's model/provider/route
  labels are correct. A regression in the controller wiring would stay green.
- Suggested fix: Add an e2e test that boots the stack with a registry, runs one
  successful turn and one pre-stream failure, scrapes `/metrics` with an allow
  checker, and asserts the series plus cardinality. Add a negative test that an
  unknown route does not create a new series.
- Basis: read.

**L2. The metrics `route` label is the raw request path, not the bounded route
constant/`routeLabel`.** (Low)
- Files: `internal/httpapi/controller.go:76` (`route := request.URL.Path`),
  used at `:80`, `:277`, `:341`; the bounded path set is
  `internal/httpapi/server.go:265-273` (`routeLabel`).
- Problem: Today only the exact `POST /api/cli/chat` handler reaches
  `ServeChat`, so cardinality is bounded by accident. A future prefix/wildcard
  mount or a direct handler call would create unbounded `{route=...}` series.
- Suggested fix: Use `RouteChat` (or a path-only equivalent of `routeLabel`)
  for the metric labels, keeping the documented `route="/api/cli/chat"` value
  and the same bounded set as the log field.
- Basis: read.

**L7. The robustness iteration-cap test performs 50 real upstream calls and
hardcodes the cap; the abort test's goroutine threshold can mask one leak.**
(Low)
- Files: `internal/httpapi/e2e_robustness_test.go:299-322` (50 calls, hardcoded
  `50`); `:340-390` (`runtime.NumGoroutine() <= before+3`).
- Problem: P2-07 suggests lowering the cap via an internal knob; no knob
  exists, so the test spends 50 loopback round trips and will fail if
  `loop.MaxToolIterations` changes. The +3 goroutine slack allows one leaked
  worker to pass. The loop already has a fast unit test for the cap.
- Suggested fix: Add an unexported test hook/driver option to lower the cap and
  assert the exact count in a few calls; tighten the goroutine assertion to the
  known worker set or assert a stable baseline over repeated scrapes.
- Basis: read.

### `internal/observability` + `cmd`

**L5. `goatuin_build_info` is always `version="devel"` in the production
boot.** (Low)
- Files: `cmd/goatuin/main.go:115` passes `observability.MetricsOptions{}`;
  `internal/observability/metrics.go:129-133` defaults empty to `"devel"`.
- Problem: P2-05's build-info family is present but does not identify a build;
  only tests inject a version.
- Suggested fix: Add a `version` variable populated by `-ldflags -X` and pass
  it in `MetricsOptions`; keep `devel` as the development default.
- Basis: read.

### `internal/provider/transport`

**L3. The web-tools transport does not itself enforce the fixed-host
allowlist; it trusts the executors.** (Low)
- Files: `internal/provider/transport/webtool.go:34-90` (adapter dials
  `request.URL` verbatim); `internal/webtools/search.go:66-...` and
  `internal/webtools/scrape.go:13-...` are the only places the fixed hosts are
  constructed.
- Problem: The default client is the P1-12 guard (no link-local/metadata, no
  redirects, no proxies), and the scrape target travels in the Firecrawl body,
  so the live posture is correct. But the adapter will dial any public URL it is
  handed, and an injected client is not guarded at all. A future executor
  regression or a new caller could turn this into an SSRF primitive to arbitrary
  public hosts.
- Suggested fix: Assert the host is exactly `api.search.brave.com` or
  `api.firecrawl.dev` inside the production transport (or wrap the executors'
  transport in a host-allowlist adapter), and add a rejection test. Keep the
  injected-client path test-only or document its trust requirement.
- Basis: read + tests.

### Docs and CHANGELOG

**L6. The P2 docs point at ADR 0011/0012 that do not exist, and one route
comment is still P1-era.** (Low)
- Files: `README.md:168-169` links
  `docs/adr/0011-responses-adapter-layout.md` and
  `docs/adr/0012-metrics-deny-by-default.md`; `docs/PROTOCOL.md:540,721,739`
  cite ADR 0011/0012; `docs/COMPATIBILITY.md:182-184` does the same;
  `docs/adr/` holds only 0000..0010; `internal/httpapi/server.go:25-26` still
  says `RouteMetrics` is "intentionally not registered yet".
- Problem: The P2 DoD documentation-close checkbox asks for ADRs for the
  phase's decisions; the shipped docs claim they exist, but the links are
  broken. The route comment contradicts the mounted handler. `docs/PROTOCOL.md`
  also names `TestRouteMetricsRequiresAdminSession` under
  `metrics_test.go` while it lives in `server_test.go`.
- Suggested fix: Write the two ADRs (or remove the links and record "no new
  one-way doors" in the phase close), update the route comment, and correct the
  test-file reference. This is prose/ADR work, not a code change.
- Basis: read.

## Verified faithful

The following P2 behaviours were checked and are faithful to the blueprint and,
where applicable, to the OpenAI reference:

- **Responses body key order and stateless posture** (`prepare.go:130-172`):
  `tools` first when present, then `stream`, `model`, `instructions` (omitted
  when nil), `input`, `store`, then per-model fields and extra body. Pinned by
  `TestGoldenOneUserMessage` and
  `TestPrepareRequestBodyExactWithoutTools`; the golden file matches byte for
  byte. `store:false` is explicit on every body; `previous_response_id` is never
  written and is on the reserved list. `TestStatelessBody`,
  `TestReservedBodyFieldsAreRejected`.
- **Reserved-key enforcement at the adapter seam** (`responses/options.go`):
  the full Responses list is rejected by name, including `previous_response_id`
  (stronger than the blueprint, which did not list it). The composition-level
  gap is M1, not a hole in `NewOptions`.
- **Turn context, blank assistant drop, suggest_command ack injection**
  (`prepare.go:182-243`): leading turn-context user item, shared P0-16
  normalization, ack as a `function_call_output`. Pinned by
  `TestToolUseAndResultProjection`, `TestBlankAssistantTurnIsDropped`,
  `TestSuggestCommandAckInjection`.
- **Tool projection**: flat Responses function objects, chat-completions order,
  `call_id` equals the relayed block id, ordered `function_call_output` items.
  Pinned by `TestToolsUseFlatResponsesShape`,
  `TestToolUseAndResultProjection`; live at the instance layer by
  `TestWebToolsLiveResponsesSearchMidTurn`.
- **Endpoint/path/query/header semantics** (`responses/options.go`,
  `prepare.go`): inherits P0-18 scheme/host/DEV-2 validation, `{{api_key}}`
  expansion, content-type, query passthrough, `/responses` path adaptation
  (including full `/chat/completions` and `/responses` URLs and percent-encoded
  paths). Pinned by the `Test...Endpoint`, `TestQuery...`,
  `TestPercentEncoded...`, and header tests.
- **Usage normalization parity** (`responses/stream.go:473-524`): maps
  `input_tokens`, `output_tokens`, `input_tokens_details.cached_tokens`, and
  `input_tokens_details.cache_write_tokens` with
  `input_includes_cached = true`. `usage.Extract` then subtracts cached + cache
  write, matching the OpenAI prompt-caching guide and the chat-completions
  decoder. Pinned by `TestTextOnlyStream` and `TestToolCallStream` (input 12
  with cached 4 -> normalized 8; total 15).
- **Stream event mapping** (`responses/stream.go`): text deltas, reasoning
  summary deltas, function-call starts, argument deltas/done, completed usage +
  done, failed/error, incomplete, unknown-event skip, comment skip, `[DONE]`
  ignore, split-frame equivalence. Pinned by the five fixtures and the extra
  tests in `stream_test.go`; field names checked against Context7.
- **Terminal-event semantics vs the driver** (`pipeline.go:...`
  `streamResponse`/`containsTerminalEvent`): a `StreamFinished` or
  `StreamFailedEvent` ends the attempt; EOF before a terminal event becomes
  "the LLM stream ended before the response completed"; the decoder does not
  invent a terminal on `[DONE]` or EOF. `TestEOFWithoutTerminal...`,
  `TestDoneSentinel...`, and the P2-07 chat e2e cover the seam.
- **Web-tool SSRF posture** (`provider/transport/webtool.go`,
  `webtools/search.go`, `scrape.go`): executors build only the two fixed HTTPS
  hosts, `web_scrape`'s target travels in the Firecrawl body, redirects are
  forced to `ErrUseLastResponse`, the default client is the P1-12 guard, and
  per-request timeouts are 10s/35s. Pinned by `webtool_test.go` (query
  preservation, injected client, timeout, redirect non-follow) and by the fake
  Brave/Firecrawl e2e. The only caveat is the defense-in-depth allowlist (L3).
- **Metrics family set and deny-by-default seam**
  (`observability/metrics.go`, `httpapi/metrics.go`): every P2-05 family is
  present with HELP/TYPE; label values are from bounded sets
  (`model`/`provider`/`error_type`/`tool`/`direction`/`is_error`/`outcome`),
  and the only loose one is `route` (L2). Nil `MetricsAuth` denies, explicit
  deny denies, explicit allow serves, wrong method is the D4 404. Pinned by
  `TestMetricsHandlerDeniesUnauthenticated`,
  `TestMetricsHandlerServesAllowedExposition`,
  `TestMetricsMountedOnServer{WithAllowChecker,DeniesByDefault}`,
  `TestMetricsSinkCountsOnlyDeliveredKeepalives`, and
  `TestMetricsExpositionIsPrometheusSane`.
- **Multiturn usage independence** (`e2e_multiturn_test.go`): turn 1 pauses
  with 7/3/10 usage, turn 2 completes with 11/4/15 and does not borrow turn 1's
  markers; legacy continuation is byte-identical to the block form; escalation,
  remote placeholder, and ack injection are pinned by named tests.
- **Robustness additions**: 50 empty finishes hit the iteration cap with the
  fixed `Max tool execution limit reached` error and no done frame; client
  abort drains the upstream, writes nothing further, and settles goroutines;
  a chat-completions mid-stream 429 becomes `llm_rate_limit`. The Responses
  429 path is H1.
- **Boot wiring** (`cmd/goatuin/main.go:111-140`): the process registry is
  created once, passed to `instance.WithMetrics`, handed to
  `httpapi.Options.Metrics`, and `MetricsAuth` is nil (deny by default); the
  driver gets the configured keepalive cadence. `make lint` passes the
  changelog/exec/boundary checks.
- **CHANGELOG**: all seven P2 entries are present and `check-changelog` accepts
  the file.

## Divergences vs blueprint

1. **H2 is a blueprint defect too.** BLUEPRINT 2893 pins
   `{"role":"assistant","content":[{"type":"output_text",...}]}` without the
   output-message `type`/`status`; the OpenAI input schema does not list
   `output_text` in the plain message content union. The implementation is
   faithful to the blueprint, but the blueprint (and therefore the golden
   tests) should be amended.
2. **H1 is a blueprint mis-modelling.** BLUEPRINT P2-02 says "HTTP-ish code
   `429` -> RateLimited; 5xx -> Unavailable"; the reference uses symbolic
   strings. The implementation follows the blueprint, but the docs/CHANGELOG
   now overclaim the taxonomy.
3. **The P2-01 acceptance example omits `parallel_tool_calls`** while the same
   spec's behavior bullet requires it when tools are present (BLUEPRINT
   2907-2912 vs 2905). The golden includes it (test comment acknowledges the
   contradiction). This is a reasonable resolution, but the acceptance text
   should be amended so the byte oracle and prose agree.
4. **`previous_response_id` is reserved** in the adapter although the
   blueprint's reserved list omitted it. This is a safe, statelessness-preserving
   strengthening; keep it and document it as such.
5. **`response.incomplete` is labeled hand-made** (as required), but the
   docs/CHANGELOG phrase "completed-with-empty so the EmptyResponse retry
   applies" is unconditional; M4 shows the partial-delta case.
6. **The web-tool transport landed in `internal/provider/transport`**, not the
   blueprint's `internal/webtools/transport.go`. The CHANGELOG and ADR 0008 /
   section 3.2 justify it (net/http boundary and instance import direction);
   record it in the ADR/phase notes if the blueprint is not amended.
7. **No Responses full-stack e2e** while the P2 DoD demo claims the same demo
   against a Responses model (M2).
8. **Docs cite ADR 0011/0012 that were never written** (L6), while `docs/adr`
   remains 0000..0010.
9. **`build_info` is not release-identifying** in the production boot (L5),
   which is a P2-05 completeness note rather than a blueprint divergence.

## Fix list (ordered)

1. **H1**: classify the symbolic Responses error codes and update
   `error.sse`, `stream_test.go`, `docs/PROTOCOL.md`, and the P2-02 CHANGELOG
   entry.
2. **H2**: change the assistant-history projection to a documented shape
   (string content or explicit output-message item), amend the blueprint
   acceptance, and add a strict-schema test.
3. **M1**: validate Responses reserved `extra_body` keys during config load and
   make `ConfigBackend` surface errors instead of silently dropping a model;
   add tests for `store`/`input`/`instructions`/`parallel_tool_calls`/
   `previous_response_id`.
4. **M2**: add a full-stack Responses turn-1/turn-2 continuation test (and a
   Responses hostile-stream case) over the real controller/HTTP stack.
5. **M3**: add an actual-turn `/metrics` e2e that asserts controller wiring,
   labels, and cardinality, not just direct observer calls.
6. **M4**: decide the `response.incomplete` partial-delta behavior, use or
   discard `response.usage` consistently, and pin both cases.
7. **L1/L4**: wire the operator logger into the Responses decoder; make the
   missing-usage edge match chat-completions or document the difference.
8. **L2/L5/L3**: use the bounded route label; inject a build version; add the
   transport host allowlist as defense-in-depth.
9. **L8**: remove the stale FSM assembly in the divergent-arguments path.
10. **L6/L7**: write or remove ADR 0011/0012, fix the stale `RouteMetrics`
    comment/test reference, and reduce the robustness test cost/threshold.
11. Re-check the P2 DoD checkboxes after the above; the only remaining
    deferrals should be the P3-owned admin unlock and inspector/store producers.

## Verdict

**Request changes.** The P2 surface is substantial and generally high quality:
the request body is deterministic and pinned, `store:false` is unconditional,
usage normalization is byte- and arithmetic-consistent with chat-completions,
the stream decoder is incremental and defensive, terminal semantics line up with
the driver, the web-tool transport has a credible SSRF posture, the metrics
registry is hand-rolled and Prometheus-sane with a real deny-by-default seam,
and the multiturn/robustness suites exercise the loop rather than just the pure
layers.

The two High findings are reference-level, not style: real Responses error
events use symbolic codes that the decoder currently maps to
`generation_failed`, and assistant history is emitted in a shape the documented
input schema does not list. The Medium findings then matter for phase sign-off:
a misconfigured Responses model is silently removed after being advertised, the
Responses path has no full-stack e2e, the metrics controller wiring is only
unit-simulated, and the `response.incomplete` documentation is broader than the
implementation. Fix H1/H2 and M1 before P2 sign-off; M2/M3/M4 and the Low items
can follow in the phase-close pass.
