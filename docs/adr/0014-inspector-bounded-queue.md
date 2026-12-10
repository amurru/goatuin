# ADR 0014: Inspector bounded persistence queue

- **Status:** Accepted
- **Date:** 2026-12-09
- **Deciders:** project maintainers
- **Related:** blueprint spec P3-06, section 3.11, decisions D8/D20, P2-05

## Context

The 3.11 `TurnRecorder` contract promises best-effort recording that never
affects the response. Filling the in-memory ring synchronously is required
for completeness, but the database leg behind it can stall. An unbounded
channel behind a stalled store turns a slow disk into unbounded memory
growth behind a live turn stream.

## Decision

The ring (last 200 requests, full detail) fills synchronously on the turn
path with no I/O; only the database leg is queued, through a bounded
1024-slot queue with drop-oldest overflow. Every drop increments
`goatuin_inspector_dropped_total` and queue depth is published as
`goatuin_inspector_queue_depth` (families registered in P2-05). Recorder
failures never fail the request. Payload capture honors
`inspector.content` (`full` stores DEV-4-redacted payloads truncated to
`max_payload_bytes`, default 4096; `off` stores metadata only with zero
payload bytes); client identifiers are stored DEV-5-sanitized.

## Consequences

A stalled store degrades to dropped records plus a rising counter, never
to memory growth or a failed turn. The turn still completes while queued
records drop and the ring still shows the turn. Tests pin the bound with a
stalled fake store, the drop counter, the ring synchronicity, the
`off`-means-zero-bytes rule, and fault injection on both legs.

Drops are counted per request, not per event (P3 review L1): the queue
tracks request boundaries, so once a request's first event is evicted the
rest of that request's events are suppressed and
`goatuin_inspector_dropped_total` increments once for it. A request is
therefore persisted whole or not at all - never as a half-written row with
missing turns - and the counter reflects requests lost rather than events
discarded. The per-event alternative was rejected because it silently
produced partial records and over-counted a single lost request.

## Alternatives considered

- **Unbounded queue** - rejected: honest best-effort needs a bound with
  teeth; unbounded is a memory leak behind a stalled DB.
- **Block the turn on a full queue** - rejected: violates the 3.11 promise
  that recording never affects the response.
- **Drop-newest** - rejected: drop-oldest keeps the freshest signal under
  sustained stall.

## References

- `docs/BLUEPRINT.md` spec P3-06, section 3.11, D8/D20
- `internal/observability/inspector/`, `internal/store/recorder.go`
- `internal/store/recorder_test.go`, `internal/admin/requests_test.go`,
  `internal/observability` metrics tests
- `docs/ADMIN.md` (requests inspector), `docs/PROTOCOL.md` (inspector
  route labels)

CHANGELOG records the what (P3-06 entry); this ADR records the why and
the rejected alternatives, per the 3.12 one-way-door rule. Tuning the
1024 depth later is a CHANGELOG-only change; removing the bound is a new
ADR.
