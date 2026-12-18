# ADR 0018: Build the client TUI on Bubble Tea, Bubbles and Lip Gloss

- **Status:** Accepted
- **Date:** 2026-12-18
- **Deciders:** project maintainers
- **Related:** `docs/CLIENT-PORT-PLAN.md` (D3, C3), ADR 0017

## Context

The agent's interactive surface is an inline (not full-screen) TUI below the
prompt: an input editor, a live tail of the current turn, a permission
dialog, a model picker, slash-command suggestions, a spinner and status line,
and finished turns committed to scrollback.

Upstream implements it with ratatui plus eye-declare v2, which is itself an
Elm architecture (`Model`, `Msg`, `update`, `view`) with inline rendering and
scrollback pushes, and tui-textarea for the input.

The port needs a Go stack that keeps the FSM as the model (the driver loop is
`Update`), renders inline, and stays pure Go for the `CGO_ENABLED=0` build.

## Decision

Use the Charm stack, pinned in `go.mod`:

- `charm.land/bubbletea/v2` - the runtime (Elm architecture; inline mode is
  the default; `tea.Println` commits lines above the live view, the same
  scrollback model as eye-declare).
- `charm.land/bubbles/v2` - `textarea` for the input editor.
- `charm.land/lipgloss/v2` - styling and layout.

The Rust split is preserved: `internal/client/fsm` stays a pure state machine,
`internal/client/driver` executes effects, and `internal/client/tui` is the
Bubble Tea model that renders FSM state and translates keys into FSM events.
The driver's UI seam lets the TUI answer permission prompts asynchronously
(a dialog) and commit finished turns on `TurnEnded`.

Every addition is in the repository's dependency allowlist and enters with
this ADR.

## Consequences

- Rendering is not byte-identical to ratatui; golden frame tests pin this
  port's rendering at fixed sizes, not upstream's.
- The TUI and the plain-mode driver share one effect executor, so behavior
  (tool execution, permissions, persistence) is identical between frontends.
- Tests drive `Update` with synthetic messages; a pty is only needed for the
  shell-widget integration.
- The Charm modules are large dependency trees. They are isolated in
  `internal/client/tui`, which the server binary never imports.

## Alternatives considered

- **tcell + tview** - rejected: imperative widget tree, a worse match for the
  FSM-as-model design, and no inline-scrollback model.
- **Hand-rolled renderer over x/term** - rejected: reimplementing text
  editing, wrapping, paste and resize handling is more surface for terminal
  quirks than the port itself.
- **Full-screen alt-screen TUI** - rejected: upstream is inline and the
  scrollback is part of the UX.

## References

- `internal/client/tui/model.go`, `render.go`, `run.go`.
- `docs/CLIENT-PORT-PLAN.md` C3.
- Upstream `client/src/tui/app.rs` and `client/src/tui/view/`.
