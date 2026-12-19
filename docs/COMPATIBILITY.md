# Compatibility and parity provability

Status: **P4 live (v1).** This page states what goatuin claims, how
each claim is proven, and where it deliberately differs. It covers the live
server (P1-03..P1-11: routes, controller, driver, keepalives, retries,
health probes, e2e suite) plus P2 engine completion (P2-01..P2-07:
Responses adapter, live web tools, fixture replay, multiturn and robustness
e2e, `/metrics`) plus P3 admin and persistence (P3-01..P3-10: SQLite store,
admin auth, dashboard, inspector, config editor, playground, usage) and P4
packaging (Dockerfile, compose, CI, release pipeline - see DEPLOYMENT.md).

## Client port compatibility

The `atuin-ai` client is a Go port of `atuinsh/atuin-ai` at commit
`c1514876` (fetched 2026-12-18), the standalone client extracted from Atuin
18.24. It uses the same labels as the server:

- **PA (port-faithful):** transcribed from upstream source and pinned by
  ported upstream tests.
- **PB (platform-adapted):** the same behavior through a different Go
  mechanism, with the limit documented here.
- **PC (documented divergence):** a deliberate difference.

| Area | Label | Difference |
|---|---|---|
| Shell command parsing (permissions) | PB | `mvdan.cc/sh` for POSIX shells instead of tree-sitter-bash; fish uses a conservative tokenizer. Anything a parser cannot see through is `opaque` and always asked. ADR 0019. |
| Terminal rendering | PB | A line-oriented VT100 subset instead of a full terminal emulator: cursor-up/down redraws are approximated, the alternate screen is tracked, SGR is stripped. |
| TUI | PB | Bubble Tea v2 + Bubbles + Lip Gloss instead of ratatui + eye-declare. Behaviour (FSM, driver, keys, dialogs) is shared with `--plain`; the views follow upstream (turn labels, markdown, tool rows, permission prompt under the conversation, picker, status bar), but the widgets and exact layout are approximations. ADR 0018. |
| Distro detection | PC | No `lsb_release` fallback (the client does not execute processes for context detection). |
| History attribution text | PC | A plain dash separates the fields where upstream uses an em dash. |
| Malformed permission file | PC | Fails closed to "ask" instead of skipping the file. Resolver rule. |
| Skill commands in the TUI | PA | Confirmed through the LoadSkill permission prompt, as upstream: text-only skills load without asking, and skills that embed commands ask before loading. |
| Persistence | PB | Synchronous in the line-mode driver rather than a separate actor; write order is preserved. |
| Invocation ID | PC | A fresh session shares one ID between the FSM and the session manager; upstream generates two. |
| Model picker after an error | PC | Opened from the Error state as well as Idle (upstream only Idle), so a broken model can be replaced before retrying. |
| `/undo` command | PC | Not in upstream: the TUI lists the session's pre-edit file snapshots and restores one file or all of them after a diff preview and an explicit confirmation. Files the agent created are deleted. Snapshot session directories are pruned after 30 days. |

## Pinned reference and supported wire protocol

Behavioral source of truth, in priority order:

1. `atuinsh/atuin-ai-core` at tag `v0.4.0`: Gleam sources, tests, and the
   recorded fixture tree.
2. `atuinsh/atuin-ai` at `main`: the Elixir server's routing, TOML config, and
   bearer auth; the Rust client's wire consumption.
3. `docs/BRIEF.md`.

The supported wire protocol is the **`atuin-ai-core` v0.4.0 standalone
contract**, consumed by the `atuin-ai` Rust client:

- `POST /api/cli/chat` and `GET /api/cli/models`.
- The SSE event set and payload shapes documented in `docs/PROTOCOL.md`.
- The session-UUID and `User-Agent: atuin/<version> atuin-ai/<version>` rules.

There is **no numeric protocol version on the wire**. Compatibility is
shape-based. goatuin does not reject unknown client versions; it parses the
`atuin/<version>` token only to tailor the prompt: upgrade notes exist for
Atuin 18.14.0, 18.15.0, and 18.16.0, and the pty-proxy output-capture section
is included from 18.17.0 onward. A missing or unparseable token means
"unknown/outdated Atuin" wording.

Supported upstream protocols:

- OpenAI-compatible `POST {base}/chat/completions`: **P0 implements the pure
  projection, encoding, and decoder.** The live HTTP client is P1.
- OpenAI `POST {base}/responses`: **implemented (P2-01/P2-02).**
  Documented-shape conformance only; no reference implementation or recorded
  captures exist.

## Parity-provability labels

Every parity claim carries one of three labels. None of them means
"differentially tested against a running original"; goatuin does not run the
original server in CI and does not capture traffic from it.

### Transcribed and golden-checked

The behavior was transcribed from the pinned source text into Go and checked
against committed expectation files. The goldens are expectations, never
generated from the implementation.

- **System prompt bytes**: default and concise variants, `testdata/golden/prompt/`
  (21 files), `TestGoldenMatrix`. Anchor assertions check distinctive literals
  so a corrupted golden cannot silently pass.
- **Tool bytes**: all ten definitions, `testdata/golden/tools/`,
  `TestGoldenToolDefinitions`, `TestGoldenToolArrayStandard`,
  `TestGoldenToolArrayWithWeb`.
- **SSE frames**: headers, event bytes, done-usage shape, and the escalation
  format, `internal/httpapi/sse/encode_test.go`.
- **Wire encoding**: message projection and request assembly byte tests in
  `internal/provider/openaicompat` and `internal/provider/openaiendpoint`.

The tool array has a second, independent check: the recorded captures pin tool
names, order, and parameter-schema bytes exactly, and five of the eight
descriptions. Three descriptions are stale relative to v0.4.0 and are
normalized before comparison (see below). `TestFixtureToolArrayMatchesSourceAfterDocumentedDrift`
fails if the substitution list changes.

The fixture request bodies are **not** a prompt oracle. All nine recorded
captures carry a single user message and no system prompt; the two
`unavailable` captures are synthetic with empty bodies. `TestNoFixtureSystemPromptOracle`
and `TestFixturesContainNoSystemPromptOracle` pin that negative finding.

### Recorded-capture pinned (extended at P2-04)

The chat-completions decoder is replayed against the vendored captures: 11
files across 7 scenario directories (`text_only`, `suggest_command`,
`parallel_tools`, `web_search_call`, `byok_deepseek`, `non_byok_anthropic`,
`unavailable`). `TestAllFixtureFilesReplay`, `TestFixtureSkeletons`,
`TestFixtureBytesMatchUpstream` (git-blob SHA-1 and size), and
`TestFixtureReplayIsDeterministic` pin the event sequences, the heartbeat
comments, the nullable Fireworks usage, the error chunk with
`metadata.provider_name`, the BYOK cost path, and the byte identity of the
fixture files. P2-04 adds the integration layer: `TestReplayScenarioSetMatchesReference`
(11 files across the scenario set), `TestReplayEveryFixtureFile` (every file
decodes without `StreamProcessingFailed`, skeleton counts per scenario), and
`internal/httpapi/upstream_bytes_test.go` (our serialized tools array is
byte-identical to the fixture's after the three-description normalization;
`parallel_tool_calls` absent from our chat-completions body per D1; headers
compared minus `authorization`).

### Documented-shape conformance (Responses surface: implemented at P2)

Used where no reference implementation or capture exists. The expectation is
the current OpenAI API reference and hand-authored fixtures. This label does
**not** claim provider-specific behavior beyond OpenAI's documented event set.

- `/v1/responses` request conversion: key order `tools?, stream, model,
  instructions, input, store, per-model params..., extraBody`; flat tools
  shape `{"type":"function","name":...}`; `"store": false` explicit;
  `"parallel_tool_calls":true` only with tools; `previous_response_id`
  never sent; assistant history replays as plain string message content
  (`{"role":"assistant","content":"..."}`). Pinned by `TestGoldenOneUserMessage`
  (`internal/provider/responses/testdata/one_user_message.json`),
  `TestPrepareRequestBodyExactWithoutTools`
  (`{"stream":true,"model":"gpt-x","instructions":"<system>",...,"store":false}`),
  `TestToolsUseFlatResponsesShape`, `TestParallelToolCallsOnlyWithTools`,
  `TestStatelessBody`, `TestInstructionsOmittedWithoutSystem`.
- `/v1/responses` stream parsing: `response.output_text.delta` ->
  TextChunk, `response.reasoning_summary_text.delta` -> ReasoningChunk,
  `response.output_item.added` (function_call) -> ToolCallStartChunk,
  `response.function_call_arguments.delta/done` -> Input/Stop (done is
  authoritative), `response.completed` -> UsageChunk (present only when
  `response.usage` is present) + StreamDone, `response.failed` / `error` ->
  StreamFailed (symbolic `rate_limit_exceeded`/`slow_down` -> RateLimited,
  `server_error`/`server_is_overloaded` (+ defensive `server_overloaded`
  alias) -> Unavailable, else GenerationFailed, numeric 429/5xx fallback),
  `response.incomplete` -> truncated success keeping deltas and reporting the
  event's usage when present (bare incomplete -> completed-with-empty, a
  hand-made goatuin decision, P2-02), unknown events skipped, `[DONE]`
  ignored. Five hand-authored fixtures under
  `internal/provider/responses/testdata/*.sse` (`text_only`, `tool_call`,
  `parallel_tools`, `reasoning`, `error`) replay with exact expected event
  sequences (`TestTextOnlyStream`, `TestToolCallStream`,
  `TestParallelToolCallsStream`, `TestReasoningStream`,
  `TestErrorEventRateLimited`, `TestResponseFailed*`,
  `TestUnknownEventIsSkipped`, `TestIncompleteAfterDeltasKeepsTextAndReportsUsage`,
  `TestBareIncompleteIsEmptyDoneWithNoUsage`).
- Providers that deviate from OpenAI's event vocabulary are a known unknown
  (R3).

### Canned-fixture coverage

Used for server-side web tools. Brave and Firecrawl response shaping is proven
against canned JSON bodies, not against the live APIs. Live API drift (field
renames, new envelopes) is out of scope for the proof and surfaces as an error
tool result, never a failed turn. The executors and the DEV-6 input caps exist
at P0 (`web_search query exceeds 2048-byte limit`,
`web_scrape url exceeds 8192-byte limit`, zero-transport-on-breach pinned);
per-key registration is live since P1-02; the live HTTP transport wiring is
implemented at P2-03 (10s Brave / 35s Firecrawl timeouts, fake-server e2e for
tool_call -> tool_result frames, 429 -> error tool result with turn
continuation, tool order `suggest_command, web_search, web_scrape, <client
tools>` in the captured upstream request, and the live DEV-6 mid-turn breach
with no outbound HTTP). Multiturn continuation and the safety-escalation
rewrite are proven e2e at P2-06
(`event: tool_call\ndata: {"id":"call_suggest_danger",...,"danger":"high","danger_notes":"[Server Warning] Recursive delete of critical directory"}`);
hostile-stream behavior (malformed frames, EOF-before-done,
`InvalidToolInput`, iteration cap, client abort, mid-protocol 429) at P2-07.

### What is not proven

- No differential test against the original Elixir server or the Gleam engine.
- No capture from a running original.
- No live Brave or Firecrawl API test.
- No provider-specific Responses behavior beyond the documented OpenAI event
  set.
- The 21 prompt goldens cover each input axis plus one combined `*_full` case
  per variant; they sample the matrix rather than materializing every
  cross-product cell. Assembly is concatenative and each section is byte-pinned
  somewhere, but a combination-specific assembly bug could still slip through.
- A single misreading in a golden can be mirrored in the implementation. The
  anchors, the fixture tool-array oracle, and the PR side-by-side review are
  the mitigations, not a proof of exhaustive correctness.

## Known divergences

| Area | Divergence | Status |
|---|---|---|
| DEV-1 safety scanner | Detection fires on the dangerous construct; the tier-one keyword gate is gone. `chmod -R 777 /`, `curl ... \| sh`, `wget ... \| bash`, and fork bombs are Unsafe and escalate to high danger. No weakening opt-out. | Implemented, P0-06. |
| DEV-2 endpoint policy | Config-time rejection of per-model base URLs resolving to link-local or cloud-metadata addresses, plus the dial-time guard (fail closed, no redirects, no proxies). Loopback and RFC1918 stay allowed. | Implemented in validation (P0-18), boot-error surfacing (P1-01), and the dial-time guard (P1-12, ADR 0009). |
| DEV-3 login cap | Admin `POST /login` bodies are capped at 4 KiB. | Implemented, P3-03/P3-04. |
| DEV-4 credential scrubbing | One scrubber across logs, inspector, dashboard, and the config-editor warning feed. | Implemented: the shared scrubber and its slog wiring are live (P1-09); the dashboard, inspector, and config-editor legs are live (P3-05/P3-06/P3-07). |
| DEV-5 identifier sanitization | Client-supplied identifiers are single-line-escaped before logs or inspection; wire acceptance is unchanged. | Implemented for the live path (P1-03 scope capture, P1-09 logging) and the inspector (P3-02). |
| DEV-6 web-tool caps | `query` > 2,048 bytes returns `web_search query exceeds 2048-byte limit`; `url` > 8,192 bytes returns `web_scrape url exceeds 8192-byte limit`. Checked before key lookup and transport; no outbound call on breach. | **Implemented, P0-20.** |
| Concise prompt flag | Top-level operator key `prompt_fn`; default off. When on, a client asking for concise receives concise prompt bytes. | Implemented, P1-01 (key) + P1-05 (controller restore). |
| Stale fixture descriptions | `read_file`, `edit_file`, and `atuin_output` in the captures predate v0.4.0. Tests substitute exactly those three source descriptions before byte comparison. | Documented and pinned, P0-10/P0-21. |
| Grapheme semantics | Length counts and truncation use grapheme clusters, not runes or bytes. This matches the pinned reference; it is not a divergence. | Implemented, D28/P0-02/P0-08/P0-11/P0-14. |
| Body limit | CLI request bodies cap at 16 MiB and return 400 `invalid_request` (`Request body too large`). The reference's framework default is 8 MiB and 413. | Implemented, P1-03 (D6). |
| Wrong-method routing | Wrong-method requests get the 404 `not_found` JSON (`No such route`), never 405 and never an `Allow` header. | Implemented, P1-03 (D4). |
| Models key order | `GET /api/cli/models` emits `models` then `default`, entries as `alias`, `name`, `description`, HTML literal, no trailing newline. Matches the Gleam encoder; the brief's example shows the reverse top-level order. | Implemented, P1-04 (D7). |
| Decode-error wording | Goatuin renders `Failed to decode request parameters: <P0-02 Reason>` instead of the reference's `expected/got/path` triple. | Implemented, P1-05 (documented divergence). |
| Session-ID strictness | A non-string `session_id` is a 400 decode error (`session_id must be a string`). The reference also rejects it (`decode.optional(decode.string)` errors on a non-null non-string), so this is faithful; only the `DecodeError` wording differs. UUID-shape validation itself matches. | Implemented, P1-05 (faithful; wording differs). |
| SSE encoder placement | The encoder lives at `internal/httpapi/sse`, not `internal/protocol`. | Implemented; no wire change (D27). |
| `/metrics` auth | Admin session required always, including when `auth_token` is unset (302 to `/admin/login`). | Implemented, P2-05 (OQ-2, ADR 0012; deny by default until P3 admin sessions). |
| Responses request defaults | `store: false` explicit (reserved); `parallel_tool_calls: true` when tools are present; `previous_response_id` never sent. | Implemented, P2-01 (D3, ADR 0011). |
| Responses `response.incomplete` | Truncated success: arrived deltas are kept and the event's usage reported when present; a bare incomplete maps to completed-with-empty (loop EmptyResponse retry applies) plus a warning log. | Implemented, P2-02; hand-made decision, not ported behavior. |

### Low-risk implementation differences

The admin surface (dashboard, inspector, config editor, playground, usage)
is a goatuin addition with no reference counterpart: it is not parity, and
carries no parity-provability label.

- **Token estimation of exotic number literals.** The Go estimator preserves a
  tool input's numeric literal spelling (`1.50` stays five characters); the
  Erlang encoder normalizes it (`1.5`). This only affects the 4-characters-per
  token heuristic, and only near the 180,000-token boundary.
- **Undecodable-chunk byte count.** The operator-facing detail for a malformed
  provider chunk counts the trimmed payload; the reference counts the untrimmed
  payload. Detail text only, and only when the chunk both fails to decode and
  carries surrounding whitespace.

### Parity quirks deliberately preserved

- `read_file` summaries read the `path` key, not `file_path`. That is the
  reference's historical quirk.
- Unknown model aliases decay to the default model and produce a normal
  stream; they are not an error.
- `suggest_command` is always terminal for classification, even when server
  tools are also present.

## Tolerance policy for unknown fields and older clients

- **Messages are strict** where the reference is strict: a missing or invalid
  role, a missing `content` on a non-assistant message, a non-map message, a
  non-list `messages` value, a `tool_result` without inline content when
  `remote` is not true, and an unknown block `type` fail the decode and produce
  the 400 `invalid_request` path.
- **Legacy assistant `tool_calls`** normalize into tool-use blocks after any
  text content. Empty string content contributes nothing.
- **Optional request config is lenient**: a non-map `config` decays to
  defaults; wrong-shaped fields decay individually; unknown `run_preference`
  becomes `auto`; unknown `prompt_fn` becomes none; unknown capabilities are
  dropped; extra top-level keys are ignored.
- **Unknown request fields** at message level are ignored; only the known
  shapes above are validated.
- **Session IDs**: any RFC 4122-shaped UUID is accepted, regardless of version
  or hex case. Absent or empty means "generate a UUIDv7".
- **Unknown client versions** are accepted; the prompt falls back to the
  unknown/outdated wording.
- **Unknown routes and wrong methods** return the CLI-style 404 JSON (live
  since P1-03, D4). Auth runs before dispatch, so an unauthenticated
  wrong-method hit under `/api/cli/*` is 401, not 404.

## Mirror-test notes

The Elixir mirror suite (`server/test/atuin_ai_server_test.exs`) is the
behavioral reference for the P1 end-to-end tests. One test is looser than
goatuin's intended behavior: its unknown-model-alias case accepts either 200 or
400. goatuin's P1 end-to-end test will pin the actual reference behavior, a 200
stream with the default model, and must not be weakened to match the loose
assertion. This is recorded so a future contributor does not "correct" goatuin
downward.

## Versioning

The project follows SemVer. Config files carry an optional `schema_version`
(implemented, P1-01); database migrations are forward-only and versioned (implemented,
P3-01/P3-02). A change that alters the wire contract, prompt bytes, tool bytes, or a
documented divergence updates this page and adds a changelog entry. See
`docs/adr/0006-wire-contract-parity-stance.md` for the decision boundary.
