# ADR 0003: Keep the SSE encoder at the HTTP surface

- **Status:** Accepted
- **Date:** 2026-12-05
- **Deciders:** project maintainers
- **Related:** blueprint section 3.2 and 3.5, decision D27, spec P0-12, ADR 0006

## Context

Blueprint revisions 1 and 2 placed the SSE encoder at
`internal/protocol/sse` while section 3.2 declared `internal/protocol` a true
leaf package. Those requirements cannot both hold. The encoder consumes
`engine/turn` types (`ToolCall`, `ToolResult`), calls `domain/safety` for the
`suggest_command` escalation, and writes through `net/http` header and status
APIs. The first implementation followed the spec and therefore broke the
package-boundary guardrail.

The reference keeps the equivalent code at `http/streaming.gleam`, in its HTTP
layer, importing `engine/turn`, `domain/safety`, and the plug FFI. goatuin's
layer diagram mirrors that split everywhere else.

## Decision

Move the encoder to `internal/httpapi/sse` (D27, Option B):

- `internal/protocol` returns to a true leaf: wire types, lenient decode,
  estimation, hydration, usage types, and controller error mapping only.
- `internal/httpapi/sse` owns the frame encoding, headers, status/flush glue,
  and the `suggest_command` escalation.
- Nothing below `httpapi` imports `httpapi`. `engine/driver` consumes the sink
  through its `EventSink` interface, which the HTTP layer implements.
- `net/http` stays confined to the HTTP-surface packages (`httpapi`, including
  `httpapi/sse`, and `admin`) plus the two engine-side exceptions: `provider`
  request construction and `engine/driver` I/O.
- P0-12 depends on P0-14 for the turn types; that missing dependency is what
  allowed the original contradiction.

The move is mechanical. The pure frame functions and their golden tests are
unchanged.

## Consequences

- The package-boundary rule in 3.2 now holds with no exceptions, which is what
  the P0 definition of done requires.
- The SSE bytes are unchanged, so clients see no difference.
- The encoder's tests remain in one place and continue to pin the wire frames,
  headers, done-usage shape, error default, and escalation format.
- Future HTTP-surface work (P1-03, P1-05) can wire the encoder to a real
  `http.ResponseWriter` without creating a reverse import arrow.

## Alternatives considered

- **Option A: amend 3.2 so `internal/protocol` may import `engine/turn`,
  `domain/safety`, and `net/http`** - rejected because it demotes the leaf to a
  mid-layer package, puts a backwards arrow in the import diagram
  (`engine/driver` already imports protocol), and weakens the `net/http`
  confinement rule across the tree.
- **Keep the encoder in `protocol` and duplicate the safety and turn logic** -
  rejected because it duplicates the escalation contract and diverges from the
  reference's layer placement, making two copies of security-sensitive logic.
- **Leave the interim `protocol/sse` location in place** - rejected because it
  is a known guardrail violation and the P0 phase explicitly closes on the
  boundary rule holding without exceptions.

## References

- `docs/BLUEPRINT.md` section 3.2, section 3.5, decision D27.
- `docs/BLUEPRINT.md` spec P0-12 and P0-14.
- `internal/httpapi/sse/`, `internal/protocol/`.
