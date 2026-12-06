# ADR 0008: Keep the production web-tool transport at the HTTP surface

- **Status:** Accepted
- **Date:** 2026-12-05
- **Deciders:** project maintainers
- **Related:** blueprint section 3.2, spec P0-20 and P2-03, ADR 0003

## Context

`internal/webtools` implements the pure `web_search` and `web_scrape`
executors and their result shaping. It needs an HTTP transport to make the two
outbound calls, but section 3.2 confines `net/http` to the HTTP-surface
packages (`httpapi`, including `httpapi/sse`, and `admin`) plus the engine-side
exceptions (`provider` request construction and `engine/driver` I/O). The
first P0 implementation built a production `net/http` client inside
`internal/webtools` and fell back to it whenever the injected transport was
nil. That violated the boundary, made tests one forgotten injection away from
live network I/O, and left the transport seam without a `context.Context`,
which P1-06 needs to cancel in-flight tool calls on client disconnect.

## Decision

Keep the transport seam in `internal/webtools` but move its production
implementation to the HTTP surface:

- `webtools.Transport` is a function taking `context.Context` and an
  `HTTPRequest`, returning a `Response` or an error.
- The production implementation lives at `internal/httpapi/transport` and uses
  `net/http`, matching the HTTP-surface placement rule.
- A nil transport is an explicit `ErrNoTransport`; the executors never fall
  back to a live client.
- The pure package keeps only the interface and the request/response types.
  Tests inject fakes.

## Consequences

- `internal/webtools` stays free of `net/http`, so the package-boundary rule
  holds and unit tests cannot accidentally touch the network.
- P1-06 can pass the request context through the seam and cancel in-flight
  web-tool calls when the client disconnects or the turn ends.
- The live wiring (P2-03) has one obvious place to construct the production
  transport and one obvious error to handle if it is forgotten.
- The wire behavior is unchanged: the executors, request shapes, status
  mapping, timeouts, and shaped results are the same.

## Alternatives considered

- **Leave the production client inside `internal/webtools`** - rejected because
  it violates the `net/http` confinement rule and keeps a silent live-network
  fallback in a pure package.
- **Move the whole executor into `engine/driver`** - rejected because the
  executors and result shaping are pure domain logic used by the instance
  composition; moving them into the engine would mix tool semantics with I/O
  orchestration and make the pure tests heavier.
- **Require callers to inject a transport but keep a nil fallback** - rejected
  because a missing dependency must fail loudly, not silently reach the
  network.

## References

- `docs/BLUEPRINT.md` section 3.2 and spec P0-20/P2-03.
- `internal/webtools/`, `internal/httpapi/transport/`.
- `docs/SECURITY.md` (web-tool trust boundary).
