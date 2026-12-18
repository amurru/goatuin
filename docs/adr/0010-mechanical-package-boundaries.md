# ADR 0010: Mechanically enforce package boundaries and the net/http allowlist

- **Status:** Accepted
- **Date:** 2026-12-05
- **Deciders:** project maintainers
- **Related:** blueprint section 3.2, specs P1-13 and P1-14, ADR 0003, ADR 0008

## Context

The layer rules in section 3.2 are the main structural defense against parity
drift: the protocol package is a leaf, the pure FSMs do no I/O, nothing below
the HTTP surface imports it, and `net/http` is confined to the HTTP surfaces
plus the two narrow engine-side exceptions. Prose rules decay. A well-meaning
PR can add `net/http` to a pure package "just for a health check", or have the
loop FSM import the transport, and every test still passes because the
dependency graph has no way to complain.

Two specific drifts already happened during P0:

- The production web-tool transport lived in `internal/webtools`, violating
  the HTTP-surface rule (fixed in ADR 0008).
- `internal/observability` was about to grow handler middleware, which would
  have imported `net/http` into a package the layer table keeps pure (Revision
  5 moves it to `internal/httpapi/middleware.go`).

The execution-confinement rule (D29) had the same shape: a review convention
("do not import `os/exec`") is not enough for an RCE-relevant invariant.

## Decision

Enforce the boundaries mechanically, as ordinary Go tests under
`internal/buildtest`, composed into `make lint` and therefore into CI:

1. **`net/http` allowlist.** Only these packages, and their subpackages, may
   import `net/http`:
   `internal/httpapi`, `internal/admin`, `internal/provider/openaiendpoint`,
   `internal/provider/responses` (reserved for P2-01),
   `internal/provider/transport` (the ADR 0009 guard), and
   `internal/engine/driver`.
   `_test.go` files are exempt because `httptest` is the test tool of choice.
   The check walks every non-test Go file, parses imports, matches whole path
   segments (so `internal/httpapix` cannot masquerade as `internal/httpapi`),
   and fails with:
   `package <pkg> imports net/http; net/http is confined to the HTTP surface per 3.2 - see docs/BLUEPRINT.md (at <file>:<line>)`.
2. **Layer direction.** The import-direction rules (protocol is a leaf,
   domain packages import only `internal/domain` and `internal/protocol`
   types, and nothing below `httpapi` imports `httpapi` or `admin`) are
   asserted by the same check. The net/http allowlist is the mechanical proxy
   for the pure-FSM I/O rule: a pure FSM that reached for the network would
   have to import `net/http`, which the allowlist rejects.
3. **Single-consumer invariants.** The safety scanner has exactly one consumer;
   the shared surface helpers exist once. These are pinned so a second copy
   fails the build.
4. **Allowlist changes are governed.** The allowlist is a pinned table test.
   Widening it requires a dated ADR under `docs/adr/` plus a CHANGELOG entry;
   an unaccompanied change fails even if the code compiles.
5. **Execution confinement.** `make check-exec` additionally rejects
   `os/exec` under any import alias, dot imports, `syscall.Exec`,
   `syscall.ForkExec`, `syscall.StartProcess`, `os.StartProcess`, and
   function values referring to those, outside the single `internal/config`
   allowlist. Plain `go test ./...` runs the same check.

The checks deliberately use only the Go parser and standard library. They do
not build the module, run the compiler, or call the network, so they are fast
and hermetic.

## Consequences

- A boundary violation fails locally with the exact package and `file:line`,
  before review, and fails CI even when no test exercises the offending path.
- The allowlist is now the single source of truth for the `net/http`
  exception; the layer table and the check cannot drift silently.
- Adding a legitimate new HTTP-surface package requires an ADR and a CHANGELOG
  entry. That is intentionally heavier than editing a list, because it makes
  the architectural decision explicit.
- Test files can use `httptest` freely, so the check never gets in the way of
  tests.
- The execution check raises the bar from "review hope" to a mechanical gate
  for RCE-relevant imports, while its residual classes (dataflow through
  fields, interfaces, reflection, and raw syscall numbers) remain documented
  in `docs/SECURITY.md` rather than being overclaimed.

## Alternatives considered

- **Review convention only** - rejected: two drifts already occurred, and both
  passed tests.
- **`go list` plus a dependency-graph tool** - rejected: it requires building
  the module and produces slower, less precise errors than the parser.
- **A linter plugin** - rejected: it adds a toolchain dependency and an
  external configuration surface for an invariant that is small and stable.
- **Blanket ban on `net/http` with a build tag exception** - rejected: build
  tags are easy to forget at the call site and harder to explain than a
  package allowlist.
- **Allow all `internal/provider/*`** - rejected: only the request builders
  and the egress client need HTTP; keeping the list narrow keeps the surface
  auditable.

## References

- `docs/BLUEPRINT.md` section 3.2 and specs P1-13/P1-14.
- `internal/buildtest/httpboundary.go` and `internal/buildtest/exec.go`.
- `Makefile` (`check-boundary`, `check-exec`, `lint`).
- ADR 0003 (SSE encoder boundary) and ADR 0008 (web-tool transport boundary).

## Amendment 2026-12-18: the client HTTP surface

The client port (ADR 0017) adds one package that must speak HTTP:
`internal/client/aiclient`, which sends `POST /api/cli/chat` and
`GET /api/cli/models` to the Atuin AI server. It is added to the allowlist,
and the pinned table test in `internal/buildtest` is updated with it. No
other client package may import `net/http`; in particular the FSM, the
conversation model, the TUI and the tool executor stay HTTP-free (the
executor's own process execution is governed separately by D29).

The rule's rationale is unchanged: the allowlist stays the single source of
truth, and the addition is documented here plus in the CHANGELOG.

