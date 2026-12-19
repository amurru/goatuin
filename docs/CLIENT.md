# The `atuin-ai` client

goatuin ships two binaries: the server (`goatuin`) and the shell agent
(`atuin-ai`). The agent is a Go port of the standalone Rust client from
[`atuinsh/atuin-ai`](https://github.com/atuinsh/atuin-ai) - the AI shell
assistant Atuin removed from its own CLI in 18.25. It talks to goatuin (or any
Atuin AI server) over the same protocol the server implements.

## Build and install

```sh
make build-client        # builds bin/atuin-ai
# or
go build -o bin/atuin-ai ./cmd/atuin-ai
```

Put `bin/atuin-ai` on your `PATH`. The agent also needs `atuin` itself: it
reads Atuin's history database and the bash widget builds on `atuin init`
helpers.

## Configure

Settings live in `ai.toml`, beside Atuin's `config.toml`:

- `$ATUIN_CONFIG_DIR/ai.toml` when set
- `$ATUIN_HOME/ai.toml` when set
- `~/.atuin/ai.toml`
- legacy `~/.config/atuin/ai.toml` (used when it already exists)

Minimal file:

```toml
endpoint = "http://localhost:8080"
# api_token = "..."   # when the server sets AUTH_TOKEN
```

The keys are the old `[ai]` table of Atuin's `config.toml`, moved to the top
level: `[ai.opening]` becomes `[opening]`, `[ai.capabilities]` becomes
`[capabilities]`, and the `[ai]` header itself is rejected with an explanation.
`enabled` and `endpoint_protocol` are ignored: the standalone agent has no Hub
login, so an endpoint is all it needs.

Every key can be overridden with `ATUIN_AI__<KEY>`, with `__` between nested
keys, e.g. `ATUIN_AI__MODEL=llama` or
`ATUIN_AI__CAPABILITIES__ENABLE_FILE_TOOLS=false`.

See `internal/client/settings/testdata/ai.example.toml` for the full annotated
example.

## Use

```sh
atuin-ai inline                 # interactive agent
atuin-ai inline "why did my build fail?"
atuin-ai inline --api-endpoint http://localhost:8080
atuin-ai init zsh               # print the `?` widget, after `atuin init zsh`
```

The interactive UI opens when stdout is a terminal; `--plain` forces the
line-mode fallback (also used automatically for pipes and scripts).

Keys in the TUI: Enter sends, Shift+Enter adds a line, Tab completes the top
slash command or inserts the suggested command, Esc cancels a generation (or
exits at an idle prompt), Ctrl+C interrupts a running tool or quits, Ctrl+D
quits an empty prompt. `/help`, `/model`, `/new`, `/undo` and `/<skill>` are
available; `?` at an empty prompt opens the agent from the shell widget.

## Undo

`/undo` lists the files the agent changed this session and restores one (or
all of them) after a diff preview and an explicit confirmation. Backups are
taken before the first change to each file, so an undo returns a file to how
it was at the start of the session, not to the previous turn. Files the agent
created are deleted on undo. A file that changed on disk since the agent last
saw it is flagged in the confirmation, which then defaults to Cancel. The
agent notices the restored file as changed and re-reads it before its next
edit.

## What it can do

- Chat with the server's model, streaming text and status. The TUI renders
  assistant markdown (headings, lists, tables, code blocks with syntax
  highlighting); line mode keeps the raw text for pipes and hooks.
- Run the client-side tools the server asks for, with your permission:
  `read_file`, `edit_file`, `write_file`, `execute_shell_command`,
  `atuin_history`, `load_skill`.
- Search your Atuin history (read-only) with Atuin's own search semantics.
- Resume the previous conversation in the same directory or repository
  (default window: one hour), or start a fresh one with `/new`.
- Discover skills under `.atuin/skills` (project) and `~/.atuin/skills`
  (global), interpolating `!`command`` when a skill embeds commands.

## Permissions

Tool calls are checked against `permissions.ai.toml` files found from the
working directory up to the filesystem root, plus the global
`~/.atuin/permissions.ai.toml`:

```toml
[permissions]
allow = ["Read", "Shell(git *)"]
deny  = ["Shell(rm)"]
ask   = ["Write"]
```

Priority is ask, then deny, then allow, within each file; the deepest file
wins first. Without a matching rule the agent asks, and your answer can grant
the tool once, for the session, for the project, or globally (which writes a
rule).

## Sessions and data

Conversations are stored in Atuin's data directory
(`~/.atuin/data/ai_sessions.db`, or the legacy `~/.local/share/atuin` while it
exists), in the same schema as the Rust client - so an existing installation
keeps its history and both clients can read the database in turn. Snapshots of
files before they are edited live under `ai/snapshots/<session>/`; session
directories with no snapshot activity for 30 days are pruned at startup (the
current session is never pruned). Logs are
`atuin-ai.log.<date>` in `~/.atuin/logs`, rotated daily, four kept, user-only
readable.

## Differences from the upstream Rust client

The port is behavior-faithful, with documented platform differences:

- Shell command parsing uses `mvdan.cc/sh` instead of tree-sitter (cgo is
  forbidden here). Fish parsing is approximate, and anything a parser cannot
  see through is always asked, never allowed.
- Terminal output rendering uses a line-oriented VT100 subset rather than a
  full terminal emulator; cursor-up/down redraws are approximated.
- Distro detection does not fall back to running `lsb_release`.
- The TUI is built on Bubble Tea instead of ratatui/eye-declare. The views
  follow upstream (turn labels, markdown, tool rows, the permission prompt
  under the conversation, the picker and the status bar), but the widgets and
  the exact layout are approximations, not a frame-identical reproduction.
- A malformed permission file fails closed (everything asks) instead of being
  skipped.
