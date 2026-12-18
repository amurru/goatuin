# ADR 0020: Allow process execution in the client's tool executor

- **Status:** Accepted
- **Date:** 2026-12-18
- **Deciders:** project maintainers
- **Related:** `docs/CLIENT-PORT-PLAN.md` (D6, C2-05, C2-14), ADR 0017,
  blueprint 3.14/D29

## Context

D29 confines process execution to `internal/config`: the server must not
execute anything except the operator-configured `{ cmd = ... }` secret fetch.
The execution-confinement check in `internal/buildtest` enforces that
mechanically.

The client changes the picture: `execute_shell_command` is a deliberate
product feature. The model asks to run a command, the permission resolver
decides whether it runs, and the user sees the output. Porting the client
without shell execution would drop one of its six tools.

## Decision

The execution-confinement allowlist becomes exactly two packages:
`internal/config` (the server's secret fetch) and `internal/client/tools`
(the client's shell tool). No other package may import `os/exec` or use the
confined syscall forms.

The exception brings obligations:

- **The permission gate is mandatory.** Every shell execution flows through
  the FSM's `CheckPermission` effect and the resolver; `yolo` skips the
  prompt, never the resolver.
- **Process isolation.** The command runs in its own process group with
  stdin null; an interrupt or timeout kills the whole group, so background
  children cannot outlive the turn (pinned by a test that spawns a
  grandchild).
- **Bounded capture.** Each stream keeps a 4 MB tail; the model receives at
  most 2 MB per stream.
- **Rules stay deny-by-default.** An opaque parse or an unreadable rule file
  means "ask", never "allow".

The static scan keeps its teeth: a client package other than
`internal/client/tools` importing `os/exec` fails `make check-exec`, pinned
by a staged test.

## Consequences

- The client can run commands, which is its purpose; the server's confinement
  is unchanged.
- The allowlist is now a set, so its wording and pinned table change in the
  same commit (documentation contract).
- Residual classes of the static scan (dataflow through fields, interfaces,
  reflection, raw syscall numbers) are unchanged and remain documented in
  `docs/SECURITY.md`.

## Alternatives considered

- **No shell tool in the Go client** - rejected: it is one of the six tools
  and the main reason the agent is useful.
- **Run the shell through a helper binary** - rejected: more attack surface
  and no confinement gain; the helper would still execute.
- **Trust `yolo`-style bypass** - rejected: the resolver is the control, not
  the prompt.

## References

- `internal/buildtest/exec.go` and `exec_test.go`.
- `internal/client/tools/shell.go`, `shell_unix.go`.
- Blueprint 3.14/D29; `docs/SECURITY.md`.

## Amendment 2026-12-19: the test-only pty harness

`internal/client/tuitest` joins the allowlist. The directory contains only
`_test.go` files, so it ships nothing; driving a real terminal in tests
requires starting the built binary under a pty (`github.com/creack/pty`).
Its test builds `cmd/atuin-ai`, runs `inline` in an 80x24 pty against a fake
AI server, types a message, asserts the streamed answer, and quits with
Ctrl+D.

The runtime confinement is unchanged: no production package gained process
execution, and the scanner still rejects every other package.
