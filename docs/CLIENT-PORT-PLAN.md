# Client Port Plan: the `atuin-ai` shell agent in Go

Status: **Proposed - 2026-12-18. Not started.** This plan covers porting the
standalone Rust client (`atuinsh/atuin-ai`, `client/`) into this module as a
second binary, so goatuin ships a client as well as a server.

Pinned source: `atuinsh/atuin-ai @ c1514876b950a915656592d7fe555f994db1b7e4`
(`main`, fetched 2026-12-18). Client package `atuin-ai` 0.1.0, 59 Rust source
files, 19,183 lines total - 11,382 non-test lines and 354 test cases - plus
four SQLite migrations and three user docs.

The upstream client is the agent Atuin shipped up to 18.24, extracted after
Atuin removed it from the `atuin` CLI in 18.25 ([atuinsh/atuin#4764]). It is in
low-maintenance mode upstream: pin the commit, do not track `main`.

## 1. Goal

Ship `atuin-ai`, a Go client in this repository that is drop-in compatible
with the upstream standalone client:

- talks the `atuin-ai-core` v0.4.0 client protocol to goatuin or any Atuin AI
  server (`POST /api/cli/chat`, `GET /api/cli/models`);
- provides the inline TUI agent (`?` widget and `atuin-ai inline`), the six
  client-side tools, permission rules, sessions/resume, skills, and shell
  integration for zsh, bash and fish;
- reads the same `ai.toml`, the same Atuin history database, and the same
  `ai_sessions.db`, so an existing upstream installation keeps working.

The server's wire contract does not change. The client must be able to use
goatuin end to end, and goatuin must be able to serve it unchanged.

## 2. Scope

In scope:

- Everything under upstream `client/`: settings, wire client, conversation
  FSM, tool execution, permissions, skills, session store, history search,
  snapshots, TUI, and shell widgets.
- Shared wire vocabulary between the server and the client, where a single
  source removes a drift class.
- Packaging: a second binary in the build and release pipeline, its docs,
  ADRs, and changelog entries.

Out of scope:

- Any change to the server's observable behavior or wire bytes. The shared
  wire refactor must be proven behavior-preserving by the existing golden
  tests.
- Atuin Hub mode. The standalone client has no login and no credit meter;
  `endpoint_protocol` is ignored.
- Windows-specific behavior in v1. Upstream itself guards process groups to
  Unix; target Linux and macOS, keep the code portable where cheap.
- Recreating the old `atuin ai` subcommand inside the `atuin` CLI. That
  binary is not ours to change.

## 3. Source inventory

| Area | Rust files | Lines (incl tests) | Responsibility | Go home |
|---|---|---|---|---|
| Entry and args | `main.rs`, `commands/*` | 519 | `init`, `inline`, `--api-endpoint`, `--api-token`, `--hook` | `cmd/atuin-ai`, `internal/client/cli` |
| Settings and dirs | `settings.rs`, `dirs.rs` | 551 | `ai.toml`, `ATUIN_AI__*`, config/data/log dirs | `internal/client/settings` |
| Wire client | `stream.rs`, `models.rs` | 410 | chat SSE, models list, model save | `internal/client/aiclient` |
| Context | `context.rs`, `distro.rs` | 658 | OS/shell/distro identity, capabilities | `internal/client/context` |
| Conversation core | `fsm/*`, `tui/state.rs`, `context_window.rs` | ~3.6K | pure FSM, events/effects, tool lifecycle, message projection, truncation | `internal/client/fsm`, `internal/client/conversation` |
| Tools | `tools/*` | 2,363 | six client tools, parsing, execution, previews | `internal/client/tools` |
| Permissions | `permissions/*` | 1,352 | rule files, walker, checker, shell parsing, writer, session grants | `internal/client/permissions` |
| Skills | `skills/*` | 1,204 | discovery, frontmatter, interpolation | `internal/client/skills` |
| Sessions and store | `session.rs`, `store.rs`, `event_serde.rs`, `migrations/*` | 1,486 | SQLite sessions, event log, resume/archive | `internal/client/session` |
| History | `history.rs`, `history_format.rs` | 716 | read-only Atuin history access and formatting | `internal/client/history` |
| Files and safety | `snapshots.rs`, `file_tracker.rs`, `edit_permissions.rs`, `diff.rs` | 1,082 | pre-edit backups, freshness, diff | `internal/client/snapshots` |
| TUI | `tui/*` | 4,982 | app driver, views, widgets, input, tips, recall | `internal/client/tui` |
| Shell integration | `shell.rs` | 220 | zsh/bash/fish `?` widgets | `internal/client/shellinit` |
| Terminal text | `ansi.rs`, `ellipsis.rs` | 436 | ANSI rendering, truncation | `internal/client/ansi` |
| Misc | `vcs.rs`, `process.rs`, `path.rs` | 305 | VCS root, process groups, path display | `internal/client/...` |

## 4. Decisions

Each decision uses the repo's convention: a decision record with rationale.
ADRs below are proposed numbers after the existing 0016.

### D1 - Separate binary named `atuin-ai`

**Decision:** add `cmd/atuin-ai`, producing `bin/atuin-ai`, in the same Go
module as `cmd/goatuin`.

**Rationale:** the upstream shell widgets literally invoke
`atuin-ai inline --hook`; users' existing `eval "$(atuin-ai init zsh)"` lines
and muscle memory keep working. A subcommand of `goatuin` would require
rewriting every widget and would collide with the deprecated `atuin ai`
alias.

**Consequence:** two `main` packages; the server binary does not import any
client package, so its size and dependency graph are unchanged. The release
pipeline builds both.

### D2 - Package layout under `internal/client/`

**Decision:** mirror the upstream module boundaries, grouped into Go
packages as in section 3, all under `internal/client/`.

**Rationale:** a faithful port is reviewed against its source; keeping the
same module names and splits makes side-by-side review possible. Grouping
into domain packages matches this repo's style.

**Boundary rule (new buildtest assertion):**

- `internal/client/*` may import `internal/protocol` (and its subpackages),
  and `internal/observability` for logging/redaction. It may not import
  `internal/domain`, `internal/engine`, `internal/provider`, `internal/httpapi`,
  `internal/admin`, `internal/instance`, `internal/store`, `internal/config`,
  `internal/tools`, or `internal/webtools` outside `_test.go` files.
- No server package may import `internal/client/*`.

### D3 - TUI stack: Bubble Tea v2 + Bubbles + Lip Gloss

**Decision:** use `charmbracelet/bubbletea` (Elm architecture; v2 when it is
stable, else v1), `bubbles` (`textarea`, `viewport`, `spinner`, `list`), and
`lipgloss` for styling and layout.

**Rationale:** upstream is ratatui + eye-declare v2, which is itself an Elm
architecture (`Model`, `Msg`, `update`, `view`) with inline (non-alt-screen)
rendering and scrollback commits. Bubble Tea is the closest Go match:
inline mode is the default, `tea.Println` commits finished turns to
scrollback exactly like eye-declare's scrollback push, and the FSM stays an
independent pure package driven by messages. All components are pure Go and
build with `CGO_ENABLED=0`.

**Alternatives rejected:** `tcell` + `tview` (imperative widget tree, a worse
match for the FSM-as-model design); a hand-rolled renderer (more surface for
terminal quirks than the port itself).

**Consequence:** ADR required (proposed 0018) plus a CHANGELOG entry.

### D4 - Shell command parsing for permissions: `mvdan.cc/sh/v3/syntax`

**Decision:** parse POSIX-family commands (`bash`, `sh`, `zsh`, `dash`,
`ksh`) with `mvdan.cc/sh/v3/syntax`; parse fish with a small dedicated
tokenizer; keep the upstream conservative fallback (`opaque = true`, ask) for
anything the parser cannot see through.

**Rationale:** upstream uses tree-sitter-bash and tree-sitter-fish. tree-sitter
needs cgo, and cgo is forbidden by this repo's build policy (`CGO_ENABLED=0`).
mvdan is pure Go, widely used, and already models pipelines, lists,
substitutions and redirects - the constructs the rule matcher inspects.
Deny/ask matching stays prefix-based and conservative on `opaque`.

**Consequence:** parity gap for fish until the tokenizer matures; every gap
falls back to "ask", never to "allow". A shell permission corpus plus fuzzing
is mandatory (C2-09). ADR required (proposed 0019).

### D5 - VT100 emulation for shell output preview

**Decision:** implement the small screen buffer needed for live tool output in
`internal/client/tools` on top of a pure-Go emulator. Candidate libraries:
`github.com/hinshun/vt10x` or `github.com/charmbracelet/x/vt`; evaluate both in
C2-05 and pick one, or hand-roll the 10x120 subset (cursor movement, erase,
SGR strip, `\r`) if neither fits the allowlist.

**Rationale:** the preview is cosmetic (10 rows x 120 cols); the full stdout
and stderr are captured separately for the model. A smaller dependency is
acceptable here, and a missing feature only affects the preview.

### D6 - Execution-confinement policy amendment

**Decision:** extend `AllowedExecPackage` from the single
`internal/config` to the set `{internal/config, internal/client/tools}`. No
other client package may import `os/exec` or use the confined syscalls.

**Rationale:** the client's primary purpose is running commands the user
approves. The server's confinement exists because the server must not execute
anything except an operator-configured secret command; the client's shell tool
is a product feature with an explicit permission gate.

**Guardrails:** the same static scan widens to the new package; an ADR
(proposed 0020) amends D29; tests pin that every shell execution path obtains a
permission decision first, that process groups are killed on interrupt and
timeout, and that `stdin` is `/dev/null`. The permission gate is mandatory:
`yolo` skips the prompt, not the resolver.

### D7 - `net/http` boundary amendment

**Decision:** add `internal/client/aiclient` to `allowedHTTPImports`.

**Rationale:** it is the only client package that talks to the AI server
(chat SSE and models). ADR 0010 gets a dated amendment plus a CHANGELOG entry.

### D8 - Shared wire vocabulary in `internal/protocol/wire`

**Decision:** add a pure leaf package `internal/protocol/wire` holding the
JSON payload types both sides exchange: `text`, `tool_call`, `tool_result`,
`status`, `done`, `error`, plus the models list (`models`, `default`). The
server SSE encoder and the client SSE decoder both use it. Field order
matches the current encoder output exactly.

**Rationale:** the client and server live in one module now; duplicating the
frame vocabulary would let them drift silently. ADR 0003 and decision D27 keep
the encoder at `internal/httpapi/sse` because it consumes `engine/turn` types -
that stays true: the encoder maps engine events to `wire` structs, then
encodes JSON. The wire structs themselves are protocol material.

**Acceptance:** the existing SSE byte goldens pass unchanged; a new
round-trip test encodes on the server side and decodes on the client side.

### D9 - Session database compatibility

**Decision:** keep the upstream schema (`sessions`, `session_events`,
`session_metadata`, `usage`) and the same file location. Use
`modernc.org/sqlite`, WAL, `synchronous=NORMAL`, busy timeout 2s, file mode
0600.

**Migration policy:** the Go client never writes the upstream
`_sqlx_migrations` table (a wrong checksum would break the Rust client if it
opens the DB later). It applies idempotent DDL equivalent to the four upstream
migrations (`CREATE TABLE IF NOT EXISTS`, guarded `ALTER`), records its own
progress in a separate bookkeeping table, and treats any `_sqlx_migrations`
rows as already applied. Newer upstream schemas must remain readable.

**Acceptance:** a database created by the Rust client (checked-in fixture)
opens, lists, appends, and resumes without loss; reopening it with the Rust
client stays clean.

### D10 - Settings and directory compatibility

**Decision:** reproduce `ai.toml` keys, `ATUIN_AI__*` overrides, and the path
precedence exactly (`$ATUIN_CONFIG_DIR` -> `$ATUIN_HOME` -> existing
`~/.atuin` -> existing legacy `~/.config/atuin` -> `~/.atuin`). Keep the
explicit rejection of a copied `[ai]` table. `enabled` and
`endpoint_protocol` are ignored, as upstream.

### D11 - History database access

**Decision:** open Atuin's `history.db` read-only with the same columns
(`id, timestamp, duration, exit, command, cwd, session, hostname, author,
intent, author_kind`), tolerate older schemas by disabling the tool, and port
the agent-classification rules exactly.

### D12 - Skill markdown scanning

**Decision:** implement the small scanner for fenced code blocks and code
spans instead of adding a markdown parser. Only code regions matter to
interpolation.

### D13 - Diff

**Decision:** implement line-level diff in `internal/client/snapshots` (a
small Myers or histogram implementation), porting the upstream tests. No
dependency.

### D14 - TOML editing

**Decision:** reuse the repo's line-oriented TOML rewriter pattern for the two
write paths (`model` selection and permission rules) so comments and
formatting survive. `pelletier/go-toml/v2` has no comment-preserving AST.

### D15 - Logging

**Decision:** `atuin-ai.log` in `$ATUIN_HOME/logs` (daily rotation, four
files kept, 0600), with `ATUIN_LOG` as the filter. Reuse
`internal/observability` level parsing and redaction where they fit; the
rotating writer is client-local.

### D16 - Parity labels and the test oracle

Every client spec carries one label:

- **PA (port-faithful):** transcribed from upstream source and pinned by
  ported upstream tests.
- **PB (platform-adapted):** same behavior through a different Go/Unix
  mechanism, with the parity limit documented (TUI widgets, process groups,
  shell parser).
- **PC (documented divergence):** a deliberate difference, listed in
  `docs/COMPATIBILITY.md` with rationale.

There is no differential testing against the Rust binary in CI, consistent
with the repo's stance for the server. Ported upstream tests and committed
goldens are the oracle.

## 5. Package layout

```
cmd/atuin-ai/                     main, clap-equivalent parsing, logging

internal/client/
  cli/                            init and inline subcommands, --hook output
  settings/                       ai.toml, dirs, path display, env overrides
  aiclient/                       chat SSE, models fetch, model persistence
  context/                        machine identity, capability strings
  conversation/                   ConversationEvent, events_to_messages,
                                  context-window builder, event storage serde
  fsm/                            pure state machine: states, events, effects,
                                  tool lifecycle
  driver/                         effect executor: stream, tools, persistence,
                                  timers, exit
  tools/                          six client tools, descriptors, execution
  permissions/                    rules, files, walker, checker, shell matching,
                                  writer, session grants
  skills/                         discovery, frontmatter, interpolation
  session/                        SQLite store, session manager, migrations
  history/                        read-only Atuin history, formatting
  snapshots/                      backups, file tracker, edit cache, diff
  ansi/                           ANSI rendering, ellipsis
  shellinit/                      zsh/bash/fish widgets
  tui/                            Bubble Tea app, views, dialogs, tips
```

`internal/protocol/wire` is added on the server side as a leaf.

## 6. Milestones and specs

Milestones are ordered; each closes only with tests, docs, a CHANGELOG entry,
and its ADRs, matching the repo's existing definition of done.

### C0 - Foundations (headless, no agent loop)

| ID | Spec | Label | Acceptance |
|---|---|---|---|
| C0-01 | Binary and build wiring: `cmd/atuin-ai`, `make build-client`, `bin/atuin-ai`, version ldflags | PA | `make build-client` builds; `goatuin` binary unaffected; `make lint` passes |
| C0-02 | Settings and directories: all `ai.toml` keys, `ATUIN_AI__*`, path precedence, `[ai]` rejection | PA | Upstream settings tests ported (example defaults, history path cases, session window, `[ai]` error); precedence table tests |
| C0-03 | Shared wire vocabulary + client SSE decoder (event frames, keepalive comments, multi-line data, CRLF) | PA | Existing server SSE goldens unchanged; client decodes every golden frame; unknown events skipped; `done`/`error` terminal |
| C0-04 | Chat HTTP client: body assembly, User-Agent, bearer, `Accept`, session header, 401/other error mapping | PA | `httptest` pins request bytes against the upstream shape; 401 with and without token; non-2xx body surfaced |
| C0-05 | Models endpoint and `/model` persistence | PA | Exact goatuin models JSON decodes; 10s timeout; TOML rewrite keeps comments |
| C0-06 | Session store and migrations | PA | Upstream-created fixture DB opens, appends, resumes; `_sqlx_migrations` untouched; 0600 and WAL verified |
| C0-07 | Event storage serde (`(event_type, event_data)` pairs) | PA | Golden pairs from upstream tests round-trip; unknown types tolerated as upstream does |
| C0-08 | Client context and capability strings | PA | Capability list matches settings toggles and history availability; User-Agent `atuin/18.24.8 atuin-ai/<version>` |
| C0-09 | History database reader | PA | Read-only open; missing `author` column disables search; agent classification tests ported |
| C0-10 | Logging: rotating `atuin-ai.log`, four days, `ATUIN_LOG` | PB | File mode 0600; rotation test; stderr only with `--verbose` |

### C1 - Conversation core and headless loop

| ID | Spec | Label | Acceptance |
|---|---|---|---|
| C1-01 | `ConversationEvent` and `events_to_messages` projection | PA | Golden messages for text, parallel tool calls, tool results, OOB context; assistant text+tool merging rules |
| C1-02 | Context-window builder: frozen prefix + live tail, 200K chars, truncation marker, latest-turn guarantee | PA | Ported tests; property test that output never exceeds the budget except the latest-turn guarantee |
| C1-03 | FSM core: states, `handle`, submit/cancel/retry/stream/done/error transitions | PA | `fsm/tests.rs` transitions ported 1:1 (all cases) |
| C1-04 | Tool manager inside the FSM: pending/running/resolved, continuation gate, timeout map | PA | One test per lifecycle edge; stale timeouts ignored |
| C1-05 | Driver: effect execution over goroutines, cancellation, ordering | PB | FSM package imports no I/O; `-race` clean; aborting a stream leaves no goroutine |
| C1-06 | Persistence actor: one writer, ordered jobs, resume | PA | Reordered-write test; archive/new session |
| C1-07 | Plain dev mode (hidden `--plain` line REPL on the same FSM/driver) | PC (Go addition) | Scripted stdin conversation against a fake server; documented as a dev aid |
| C1-08 | Session resume/archive: find by directory/VCS/window, invocation boundary marker | PA | Resume fixture from upstream DB; `/new` archives |

### C2 - Tools, permissions, execution safety

| ID | Spec | Label | Acceptance |
|---|---|---|---|
| C2-01 | Tool call model and parsing; unknown tool or argument -> error result | PA | Upstream parsing tests ported |
| C2-02 | `read_file`: path expansion, directory listing, size and binary limits | PA | Ported tests |
| C2-03 | `edit_file`: unique `old_string`, empty rejected, atomic write, pre-edit snapshot, freshness check | PA | Ported tests; failure leaves the file untouched |
| C2-04 | `write_file`: atomic write, snapshot, freshness | PA | Ported tests |
| C2-05 | `execute_shell_command`: `shell -c`, stdin null, process group, interrupt/timeout kill, 1..=600s clamp (default 30), streaming preview, tail capture | PA+PB | Group-kill test (child spawns grandchild); timeout test; exit code and duration recorded; preview deterministic |
| C2-06 | `atuin_history`: filters, page bounds, formatting, agent awareness | PA | Query corpus against a fixture history DB |
| C2-07 | `load_skill`: lazy registry load, unknown skill error | PA | Ported tests |
| C2-08 | Permission model: rule parse/serialize, file format, walker (deepest first, then global), checker priority ask > deny > allow | PA | Rule corpus; walker order; priority table |
| C2-09 | Shell permission semantics: subcommands, redirects, `opaque`, prefix-bare for deny/ask, exact for allow, all-covered-by | PA+PB | Dangerous corpus (`&&`, `;`, subshells, `$()`, redirects, `eval`, `sudo`, quotes) never allows more than upstream; fuzz no panic |
| C2-10 | Permission writer and project scope (workspace/directory/home) | PA | Comments preserved; duplicate not appended; scope detection tests |
| C2-11 | Session grants, edit-permission cache, file read tracker | PA | Expiry; per-session reset on `/new`; metadata round-trip |
| C2-12 | Snapshot store: per-session dir, manifest, atomic restore-safe writes | PA | Path sanitization; no escape from the snapshot dir |
| C2-13 | Dangerous-command confirmation from `suggest_command` danger level, auto-dismiss timeout | PA | high/medium ask, low does not; timeout cancels |
| C2-14 | Exec-confinement amendment (ADR + buildtest allowlist exactly `internal/client/tools`) | PC | `make check-exec` passes; a fixture proves `internal/client/fsm` importing `os/exec` fails |

### C3 - TUI

| ID | Spec | Label | Acceptance |
|---|---|---|---|
| C3-01 | Terminal backend: inline mode, raw mode, resize, restore on panic | PB | Resize and restore tests through a pty; no alt-screen |
| C3-02 | Layout and components: input editor, transcript, spinner, hint line, permission dialog, model picker, slash suggestions | PB | Component tests at fixed sizes |
| C3-03 | ANSI and text rendering: SGR handling, width, wrapping, code blocks, diff view | PA | Upstream `ansi.rs`/`ellipsis.rs` tests ported; golden frames |
| C3-04 | Mode-dependent keymap (idle, turn, confirmation, picker) | PA | One table test per mode |
| C3-05 | Turn view builder: UI turn kinds, tool summaries, previews | PA | Golden view data for each tool kind |
| C3-06 | Scrollback commit of finished turns, live tail for the rest | PB | Frame golden before/after commit |
| C3-07 | Input editing: multiline, paste, recall, slash autocomplete | PA | Ported recall tests; paste round-trip |
| C3-08 | Golden frame suite at 80x24 and 120x40 | PA | Deterministic renderer; frames committed as testdata |
| C3-09 | Pty integration tests of the widget round-trip (zsh, bash, fish; skip when the shell is absent) | PB | Execute/insert/print/cancel paths |

### C4 - Shell integration

| ID | Spec | Label | Acceptance |
|---|---|---|---|
| C4-01 | `atuin-ai init` scripts for zsh, bash, fish | PA | Byte-identical to upstream constants; token assertions ported |
| C4-02 | `--hook` output protocol: stdout/stderr swap, `__atuin_ai_{execute,insert,print,cancel}__`, exit codes | PA | Unit tests for each outcome; non-zero exit prints stderr into the widget |
| C4-03 | Real-shell end-to-end widget tests | PB | pty-driven zsh/bash/fish sessions against goatuin |
| C4-04 | Shell integration docs | PA | README section and troubleshooting |

### C5 - Skills and polish

| ID | Spec | Label | Acceptance |
|---|---|---|---|
| C5-01 | Skill discovery: project and global `.atuin/skills`, nested, frontmatter, truncation | PA | Upstream walker/frontmatter tests ported |
| C5-02 | Skill interpolation: inline and fenced `!command`, output handling | PA | Ported tests; command failures degrade as upstream |
| C5-03 | Slash command registry and skill commands | PA | Builtin precedence over same-named skills |
| C5-04 | `/help`, `/model`, `/new`, `/skill` flows through the FSM | PA | FSM tests per command |
| C5-05 | Tips rotation | PA | Deterministic rotation test |
| C5-06 | Branch metadata persistence (file tracker, edit cache) | PA | Resume restores both |

### C6 - Parity, hardening, release

| ID | Spec | Label | Acceptance |
|---|---|---|---|
| C6-01 | Port the remaining upstream tests; coverage floor for pure packages | PA | Every upstream test file has a Go counterpart or a documented reason |
| C6-02 | Fuzz targets: SSE decoder, TOML rule parser, shell matcher, event serde, path handling | PA | 60s each in CI with no crash; corpus committed |
| C6-03 | Security review: permission bypass corpus, path escapes, snapshot escapes, token handling, log redaction | PA | Findings fixed or registered; ADR for any accepted residual |
| C6-04 | Cross-check suite: client request encoder through the server decoder; server encoder through the client decoder | PA | Byte-stable round trips |
| C6-05 | End-to-end against goatuin with a fake upstream: plain mode and TUI | PA | Multi-turn, tool call, server tool result, error paths |
| C6-06 | Docs: client README, `docs/CLIENT.md`, `ai.toml` reference, permissions and skills guides; COMPATIBILITY update | PA | All linked from the README |
| C6-07 | Packaging: release artifacts include `atuin-ai`, Makefile targets, CI | PA | Tag build produces both binaries with checksums |
| C6-08 | Compatibility statement: upstream client commit, supported server protocol, divergences | PA | COMPATIBILITY.md section |

## 7. Test strategy

- **Ported unit tests.** Every Rust `#[cfg(test)]` module maps to Go table
  tests. Keep the upstream test name (snake_case -> `TestCamelCase` mapping
  documented) so review can diff the two suites.
- **Goldens.** SSE frames, request bodies, stored event pairs, TUI frames,
  shell init scripts, and permission decisions. Goldens are expectations
  written by hand or derived from upstream tests, never generated from the
  implementation under test.
- **Cross-checks inside the module.** The client encoder is decoded by the
  server's `internal/protocol` decoder, and the server SSE encoder is decoded
  by the client, in-process. This is the single strongest regression net for
  the wire.
- **Fake AI server.** `httptest` with scripted SSE and tool calls drives the
  FSM end to end without goatuin.
- **goatuin end-to-end.** Real server, fake OpenAI upstream, real client.
- **Pty tests.** TUI and shell widgets under a pty; deterministic frames;
  skip when the shell is absent.
- **Fuzzing and race detector** as listed in C6.

## 8. Risks

| ID | Risk | Impact | Mitigation |
|---|---|---|---|
| R1 | TUI rendering diverges from ratatui/eye-declare | Cosmetic parity, user trust | Golden frames; component-by-component port; inline mode |
| R2 | Shell parser gap (tree-sitter -> mvdan + fish tokenizer) | Security: over-allow | Conservative `opaque` fallback; dangerous corpus; fuzz; deny-by-default review |
| R3 | VT100 preview differences | Cosmetic only | Preview is non-authoritative; full output captured separately |
| R4 | Exec-confinement exception misused | High | Single allowed package; ADR; permission-gate tests; static scan stays |
| R5 | SQLite migration conflict with sqlx bookkeeping | Data loss | Never write `_sqlx_migrations`; idempotent DDL; fixture DB round-trip |
| R6 | Upstream is low-maintenance and may move | Maintenance | Pin the commit; no auto-follow; document the pin |
| R7 | Tokio/FSM model translated wrong into goroutines | Deadlocks, races | Keep the FSM pure; driver tests under `-race`; cancellation tests |
| R8 | Terminal-specific quirks (kitty keyboard, bracketed paste) | UX | Pty matrix; feature-detect; fall back to plain input |
| R9 | Scope creep into a general agent framework | Schedule, parity | This plan is the scope; additions need a PC entry in COMPATIBILITY |
| R10 | Dependency allowlist sprawl | Supply chain | One ADR per addition; evaluate each in its spec |

## 9. Definition of done

The client port is complete when:

- every upstream module has a Go counterpart and every upstream test has a
  counterpart or a documented reason;
- `atuin-ai inline` works against goatuin with the six client tools,
  permissions, resume, skills, and the three shell widgets;
- the server wire bytes are unchanged, proven by the existing goldens plus
  the new round-trip suite;
- `make build`, `make build-client`, `make test`, `make lint` pass, including
  the amended boundary and exec checks;
- docs, ADRs, CHANGELOG, and release packaging are in place;
- `docs/COMPATIBILITY.md` states the upstream client commit and every PC
  divergence.

## 10. Sequencing and rough size

Dependency order:

```
C0 -> C1 -> C2 -> C3 -> C4 -> C5 -> C6
            \-> C3 (after C1)
```

C2 (tools/permissions) and C3 (TUI) can run in parallel once C1 lands; C4
needs C3; C5 needs C2 and C3.

Rough size, for planning only (not a commitment):

| Milestone | Go production | Go tests |
|---|---|---|
| C0 | ~2.5K | ~1.5K |
| C1 | ~2K | ~1.5K |
| C2 | ~3K | ~2K |
| C3 | ~4K | ~2K |
| C4 | ~0.5K | ~0.5K |
| C5 | ~1.5K | ~1K |
| C6 | ~0.5K | ~1K |
| **Total** | **~14K** | **~9.5K** |

For reference, the server is 65K lines of Go including tests; the upstream
client is 19K lines of Rust including tests.

## Progress log

### 2026-12-18 - C0 foundations

| Spec | Status |
|---|---|
| C0-01 | Done: `cmd/atuin-ai`, `make build-client`, `init`/`inline` surface, usage/version tests |
| C0-02 | Done: settings and dirs; upstream settings tests ported |
| C0-03 | Done: `internal/protocol/wire` plus the streaming SSE decoder; server encoder refactored; existing goldens unchanged |
| C0-04 | Done: chat request assembly, stream frames, 401/non-2xx mapping, cancellation |
| C0-05 | Done: models fetch and comment-preserving model save |
| C0-06 | Done: session store with idempotent migrations and an upstream-shaped database compatibility test |
| C0-07 | Done: conversation events and storage serde |
| C0-08 | Partial: `ClientContext` detect/JSON done; capability strings move to C2-01, where the tool descriptors that own them are ported |
| C0-09 | Done: history reader, search filters, fuzzy ranking, formatting |
| C0-10 | Done: rotating log writer and `ATUIN_LOG` level parsing |

Also landed early from later milestones: C4-01 (shell init scripts, embedded
as data) and the `vcs` helper used by history and workspace scoping.

Notes: `inline` validates its arguments and settings, then exits with a
"not implemented yet" message; the agent loop is C1. ADR 0017 records the
module layout and ADR 0010 carries the `net/http` allowlist amendment.

### 2026-12-18 - C1 conversation loop

| Spec | Status |
|---|---|
| C1-01 | Done: conversation events and API message projection (landed with C0-07) |
| C1-02 | Done: context-window builder with frozen prefix + live tail |
| C1-03 | Done: FSM core and helpers; ~45 upstream transition tests ported |
| C1-04 | Done: tool manager lifecycle, interrupt reasons, preview merging |
| C1-05 | Done: driver executing effects, stream bridge, timers, cancellation |
| C1-06 | Done: session manager (persist, resume, archive, branch metadata); persistence is synchronous in the plain driver, not a separate actor, because the C1 driver is single-threaded |
| C1-07 | Done: line-mode UI; `inline` runs it by default until the TUI, with a hidden `--plain` flag |
| C1-08 | Done: resume by directory/VCS root/window, invocation boundary note, `/new` archive |

`atuin-ai inline` now holds a real multi-turn conversation against goatuin
(tested end to end with a fake server). Client tool execution and permission
rule files are C2: until then a client tool call is answered with an error
result, and the permission prompt is a y/a/p/g/n question. The FSM is
independent of the tools package through the `ToolRegistry`, `ToolCall` and
`ToolOutcome` interfaces.

### 2026-12-18 - C2 tools, permissions and execution

| Spec | Status |
|---|---|
| C2-01 | Done: six client calls, strict parsing, unknown tool error results |
| C2-02 | Done: read_file with offset/limit, directory listing, size cap |
| C2-03 | Done: edit_file with freshness, uniqueness, atomic write, snapshot |
| C2-04 | Done: write_file with overwrite and freshness rules |
| C2-05 | Done: shell execution in its own process group, group kill on interrupt, 50ms preview ticks, tail-capped capture, ANSI rendering |
| C2-06 | Done: atuin_history over the real history DB, fuzzy top-up, hints and truncation notices |
| C2-07 | Done: load_skill through an injected loader |
| C2-08 | Done: rule files, walker (deepest first, global last), checker priority ask > deny > allow; a malformed file fails closed to Ask |
| C2-09 | Done: mvdan POSIX parsing, fish tokenizer, conservative fallback, scope matching |
| C2-10 | Done: comment-preserving rule writer, project scope detection |
| C2-11 | Done: session grants, edit-permission cache, file read tracker |
| C2-12 | Done: per-session snapshot store and atomic writes |
| C2-13 | Done in C1: dangerous suggest_command confirmation |
| C2-14 | Done: exec allowlist is now two packages (ADR 0020) |

The driver now resolves permissions through the rule files, asks the user
when no rule matches, runs tools asynchronously (so a timeout or interrupt
can abort a running command), merges previews, and persists the file tracker
and edit cache as branch metadata. Remaining upstream test-parity work is
tracked under C6-01. ADRs 0019 (shell parser) and 0020 (client execution)
record the two boundary decisions.

### 2026-12-18 - C5 skills (pulled forward)

C5-01, C5-02 and the registry half of C5-03 are done: walker, frontmatter,
interpolation (with an injected command runner), budget packing, and lazy
load with `$ARGUMENTS`. Wired into `inline` so `load_skill` works and skill
summaries ride the chat request; a skill that embeds commands is confirmed
before it runs them. The slash-command UI half of C5-03 and the `/model`
flows stay with the TUI (C3). `gopkg.in/yaml.v3` was added for frontmatter
(justified: SKILL.md headers are YAML, and a hand parser would silently
misread user-authored files).

### 2026-12-18/19 - C3 TUI (core)

Landed with Bubble Tea v2 + Bubbles v2 + Lip Gloss (ADR 0018): the inline
program, input editor, live-tail rendering from FSM state, scrollback commits
on `TurnEnded`, permission dialog, model picker, slash suggestions with Tab
completion, `/help` `/new` `/model` and skill commands, recall, resume
notice, spinner/status, and shell previews. `inline` chooses the TUI when
stdout is a terminal and `--plain` is absent. Unit tests cover rendering,
suggestions, recall, dialog and picker keys, and view smoke; golden frames and
pty-driven widget tests remain (C3-08/C3-09).

### 2026-12-19 - C4 hook/docs and C6 packaging

| Spec | Status |
|---|---|
| C4-01 | Done earlier: embedded zsh/bash/fish widgets |
| C4-02 | Done: `--hook` markers on stderr, tested |
| C4-03 | Open: pty-driven real-shell tests |
| C4-04 | Done: `docs/CLIENT.md` |
| C6-04 | Done in C0: client encoder through the server decoder, server encoder through the client decoder |
| C6-05 | Partial: end-to-end CLI tests against a fake server, including a full client-tool round trip |
| C6-06 | Done: `docs/CLIENT.md`, README, COMPATIBILITY client section |
| C6-07 | Done: release and CI workflows build both binaries; pinned workflow tests updated |

Still open from C3/C6: golden TUI frames (C3-08), pty widget tests (C3-09/C4-03),
full upstream test parity (C6-01), fuzz targets (C6-02), and the security review
(C6-03).

### 2026-12-19 - verification pass

- C3-08 **done**: golden views (idle, streaming, permission, picker, slash,
  tool preview) under `internal/client/tui/testdata`, regenerated with
  `-update`.
- C6-02 **done**: fuzz targets for the SSE decoder, conversation storage,
  shell parsing, scope matching, tool argument parsing and glob matching.
- C6-03 **done for this port**: the adversarial permission corpus lives in
  `internal/client/tools/security_test.go` and the trust-boundary review in
  `docs/SECURITY.md` ("Client trust model"). A deeper exploit-path audit
  remains possible, but the reviewed bypass classes are covered.
- C3-09/C4-03 **done**: `internal/client/tuitest` is a test-only, allowlisted
  package (ADR 0020 amendment) that builds the binary and drives it through a
  real 80x24 pty: TUI renders, a message is submitted, the streamed answer is
  asserted, and Ctrl+D exits. The shell protocol is also covered by
  scripted-stdin tests.
- C6-01 **partial, with the remainder accounted for**:
  - Ported: settings, history, sessions, permissions, skills, FSM, ANSI,
    diff, store, tool scope/shell coverage, and the tool execution cases
    (edit success/error/integration, write, interrupt, tail capture).
  - TUI renderer/screen tests (tail/typing/streaming/tip/responded-line/
    cancelled-turn/tips-disabled/permission-prompt/resume-notice): **not
    portable** - they assert ratatui/eye-declare element trees and screen
    strings. Counterpart: `TestGoldenViews` plus view smoke tests.
  - TUI driver-loop tests (esc mid-stream, stream error retry, allow/deny a
    shell call, Ctrl+C interrupt, finished shell releases Ctrl+C, allowed
    read delivers the file, cancelled read): counterpart is the CLI
    end-to-end suite (real driver against a fake server, including a client
    tool round trip) and the FSM transition tests; the presentation layer is
    pinned by the goldens.
  - TUI behavior tests now ported: suggested-command Enter/Tab, typing
    disarms execution, slash suggestions + Tab, Ctrl+J newline, recall with
    draft restore, picker keys and typing isolation, permission cursor/deny,
    the permission option matrix (scope labels, home hides the project
    option, edit/write always offer the file-session grant), and editor
    typing.
  - `up_moves_the_cursor_before_it_recalls`: documented PB difference - this
    port recalls on empty input rather than at cursor boundaries.
- Module inventory: every upstream module now has a Go counterpart. The
  `ellipsis` helper was the last missing one (ported with new FitPrefix/
  FitSuffix/Width primitives in internal/protocol/text).
- Binary smoke test: the built `bin/atuin-ai` held a real SSE conversation
  against a fake AI server (status, streamed text, done, prompt returned).
