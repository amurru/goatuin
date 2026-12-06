# ADR 0011: Responses adapter conversion layout and stateless posture

- **Status:** Accepted
- **Date:** 2026-12-06
- **Deciders:** project maintainers
- **Related:** blueprint specs P2-01/P2-02, decisions D1/D3, risk R3, ADR 0008, ADR 0010

## Context

Models with `protocol = "responses"` must be served through the same
`POST /api/cli/chat` client route. No Gleam reference implementation exists
for `/v1/responses` (risk R3): the OpenAI API reference event/field set is the
only oracle, plus five hand-authored fixtures. The adapter must therefore make
placement, key-order, tool-shape, and statelessness choices that cannot be
"ported" — only documented and pinned.

Constraints: the 3.2 package boundaries (the adapter is an HTTP-surface
package alongside `openaiendpoint`, reserved since P1-13); the P0-16
normalization vocabulary (blank-assistant dropping, suggest_command ack) must
be reused, not reimplemented; DEV-2/D30 egress policy must hold on both
adapters; the wire JSON rules (pinned key order, `SetEscapeHTML(false)`)
apply unchanged.

## Decision

Place conversion and stream decoding in `internal/provider/responses`
(`options.go`, `prepare.go`, `stream.go`, hand-authored
`testdata/*.sse`), behind the existing `Provider`/`StreamDecoder` seam:

- Request key order is `tools?, stream, model, instructions, input, store,
  per-model params..., extraBody`. `instructions` carries the system prompt
  (omitted when absent); the turn context is the first user item (leading
  layout, D1). History projects to `input_text` / `output_text` /
  `function_call` (`call_id`) / `function_call_output` items; the
  `{"success": true}` ack and blank-message dropping reuse P0-16.
- Tools use the flat Responses shape
  `{"type":"function","name":...,"description":...,"parameters":...}` (no
  `function` nesting), in the same order as the chat-completions list.
  `max_tokens` maps to `max_output_tokens`; `reasoning` maps to
  `{"effort","summary"}`; `parallel_tool_calls: true` only with tools.
- Stateless posture (D3): `"store": false` is always explicit, `store` is a
  reserved `extraBody` key, and `previous_response_id` is never sent.
- Stream mapping follows the documented event set
  (`response.output_text.delta`,
  `response.reasoning_summary_text.delta`, `response.output_item.added`,
  `response.function_call_arguments.delta/done`, `response.completed`,
  `response.failed`, top-level `error`); `response.completed` usage uses
  `input_includes_cached = true`. `response.incomplete` maps to
  completed-with-empty plus a warning log (a goatuin choice, labeled in
  code and docs as hand-made). Unknown events are skipped; `[DONE]` is
  ignored; EOF without a terminal is a transport failure.
- Options validation delegates to the P0-18 family (including DEV-2) and
  adapts the path to `/responses`; the driver dials through the P1-12
  guarded transport, so both adapters share one egress policy.
- Correction (P2 review H2): assistant history replays as a plain string
  message (`{"role":"assistant","content":"..."}`), not as an `output_text`
  content part inside a plain role/content item — the plain message content
  union lists only `input_text`/`input_image`/`input_file`, and
  `output_text` belongs to an explicit output-message item. The
  `input_text` / `output_text` projection wording above is superseded for
  the assistant side; the code, golden tests, PROTOCOL.md, and BLUEPRINT
  P2-01 pin the string shape.

## Consequences

- One package owns the whole Responses surface; the `net/http` allowlist
  entry reserved since P1-13 is now occupied (no allowlist change needed —
  the reservation was the ADR-controlled step).
- Every byte on this surface is pinned by adapter tests and the five
  hand-authored fixtures, but the provability label stays
  documented-shape conformance: a provider that deviates from OpenAI's event
  vocabulary is a known unknown (R3), stated in PROTOCOL.md and
  COMPATIBILITY.md.
- Future Responses-only parameters arrive as new per-model options plus
  `extraBody` passthrough, not as reserved-key removals; un-reserving
  `store` would be a new ADR.

## Alternatives considered

- **Reuse the chat-completions tool nesting** - rejected: the Responses API
  documents the flat shape; nesting would 400 on OpenAI.
- **Send `previous_response_id` for continuation turns** - rejected: goatuin
  is stateless; the full conversation already rides in `input`, and storing
  server-side state contradicts the standalone composition.
- **Omit `store: false` and accept the provider default** - rejected per D3:
  the default is provider-side retention; explicit false costs nothing.
- **Map `response.incomplete` to a stream failure** - rejected: an
  incomplete generation still carries usable content; completed-with-empty
  lets the loop's EmptyResponse retry apply uniformly.

## P2 ADR scope judgment

P2-01/P2-02 needed an ADR because they create a new HTTP-surface package
and a new statelessness posture (one-way doors). P2-03 (live web-tool
transport), P2-04 (fixture replay integration), P2-06 (multiturn/safety
e2e), and P2-07 (robustness e2e) do not: they wire existing seams and lock
behavior with tests, so CHANGELOG-only entries suffice. The metrics
deny-by-default seam (P2-05) is the second one-way door; it gets ADR 0012.

## References

- `docs/BLUEPRINT.md` specs P2-01/P2-02, decisions D1/D3, risk R3
- `internal/provider/responses/` (`options.go`, `prepare.go`, `stream.go`)
- `internal/provider/responses/testdata/` (five hand-authored `.sse` fixtures
  plus `one_user_message.json`)
- ADR 0008 (web-tool transport boundary), ADR 0010 (boundary allowlist)
- `docs/PROTOCOL.md` (Responses section), `docs/COMPATIBILITY.md`
  (documented-shape conformance)
