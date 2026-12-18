# ADR 0017: Add the Atuin AI client as a second binary in the goatuin module

- **Status:** Accepted
- **Date:** 2026-12-18
- **Deciders:** project maintainers
- **Related:** `docs/CLIENT-PORT-PLAN.md` (D1, D2, D8), ADR 0010, ADR 0003

## Context

Atuin removed the AI agent from its CLI in 18.25 ([atuinsh/atuin#4764]); on
18.28 `atuin ai` is only an old alias for `atuin threads`. The agent lives on
as the standalone Rust client in `atuinsh/atuin-ai`. This repository already
contains goatuin, a Go server for exactly the protocol that client speaks
(`POST /api/cli/chat`, `GET /api/cli/models`, the SSE frame set, the
`x-atuin-ai-session-id` header), and its own blueprint pins the Rust client at
`atuin/18.24.8 atuin-ai/0.4.0` as the wire consumer.

The user wants a client in this project again, after their Atuin update
removed it, so they can keep using the goatuin service. The question this ADR
settles is where that client lives and how it relates to the server.

## Decision

1. **A separate binary, `cmd/atuin-ai`,** built by `make build-client` to
   `bin/atuin-ai`. The shell widgets invoke `atuin-ai inline --hook`, so the
   name is part of the interface; a `goatuin` subcommand would require
   rewriting every widget and would collide with the deprecated `atuin ai`.
2. **Client code under `internal/client/`**, mirroring the upstream Rust
   module boundaries (settings, aiclient, conversation, fsm, driver, tools,
   permissions, skills, session, history, snapshots, tui, shellinit). A
   faithful port is reviewed against its source, so the module names and their
   splits are kept.
3. **A one-way boundary between the halves.** Client packages may import
   `internal/protocol` (and its subpackages) and `internal/observability`;
   they may not import `internal/domain`, `internal/engine`,
   `internal/provider`, `internal/httpapi`, `internal/admin`,
   `internal/instance`, `internal/store`, `internal/config`, `internal/tools`,
   or `internal/webtools`. No server package may import `internal/client`.
   `cmd` packages are composition roots and may depend on either half.
4. **Shared wire vocabulary.** SSE payload types that both halves exchange
   live in the leaf `internal/protocol/wire`; the server encoder and the
   client decoder both use them. The encoder stays in `internal/httpapi/sse`
   per ADR 0003 because it maps `engine/turn` types.

The rule is enforced by `internal/buildtest` alongside the existing boundary
checks, and it is composed into `make lint` through plain `go test ./...`.

## Consequences

- The server binary is unchanged: it imports no client package, so its
  dependency graph and size are unaffected.
- The client and server cannot silently drift on SSE field names.
- The release pipeline must build and ship two binaries; the client's docs,
  CHANGELOG entries and ADRs join the same process.
- The client port carries upstream's MIT license terms. `NOTICE` credits
  `atuinsh/atuin-ai` and the standalone client repository.
- Adding a client dependency (TUI stack, shell parser) goes through the same
  allowlist discipline as the server's.

## Alternatives considered

- **Re-add the AI subcommand to the `atuin` CLI** - not ours to change; the
  user's `atuin` is an upstream binary.
- **`goatuin ai` subcommand** - rejected: breaks the widgets' `atuin-ai`
  invocation and collides with the deprecated alias.
- **Keep using the Rust client** - rejected as the long-term answer: it is in
  low-maintenance mode upstream and the user asked for the client inside this
  project. It remains a useful parity oracle during review.
- **A thin client only (chat, no tools/TUI)** - rejected: it would not restore
  what the user lost (the shell agent with tools, permissions and resume).

## References

- `docs/CLIENT-PORT-PLAN.md`
- `internal/buildtest/boundary_test.go` (client/server separation rule)
- `internal/protocol/wire/wire.go`
- ADR 0003 (SSE encoder boundary) and ADR 0010 (mechanical boundaries)
- Upstream: `atuinsh/atuin-ai` client README and `client/src`
