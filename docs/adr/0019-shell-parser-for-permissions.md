# ADR 0019: Parse shell commands for permission matching with mvdan.cc/sh

- **Status:** Accepted
- **Date:** 2026-12-18
- **Deciders:** project maintainers
- **Related:** `docs/CLIENT-PORT-PLAN.md` (D4, C2-09), ADR 0017

## Context

The client's permission rules can scope a grant or denial to a command
pattern: `Shell(git commit *)`, `deny = ["Shell(rm)"]`. Deciding those rules
requires splitting a command line into the commands it will actually run, so
that `allow = ["Shell(git *)"]` cannot silently permit
`git add . && rm -rf /`.

Upstream uses tree-sitter-bash for POSIX shells and tree-sitter-fish for fish.
Both bindings require cgo, and this repository's build policy forbids cgo
(`CGO_ENABLED=0`, blueprint 3.1). A parser is still required: hand-rolled
splitting of `&&`, `;`, pipelines, substitutions and redirects is exactly the
kind of security-sensitive parsing that gets subtle cases wrong.

## Decision

Use `mvdan.cc/sh/v3/syntax` for POSIX-family shells (`sh`, `bash`, `zsh`,
`dash`, `ksh`): it is pure Go, it models lists, pipelines, substitutions and
redirects as the rule matcher needs them, and it is widely used.

Fish is parsed by a small dedicated tokenizer in
`internal/client/permissions/shell.go`; anything it cannot see through
(command substitution, braces, backticks, unbalanced quotes) marks the parse
`opaque`.

An opaque parse is never covered by an allow rule: the user is asked. This is
the upstream safety posture (tree-sitter error nodes set `opaque` too) and it
bounds the consequence of any parser gap to "one extra prompt", never "one
extra execution".

`mvdan.cc/sh/v3` joins the dependency allowlist and is the only shell parser.
The matching semantics (`prefix_bare` for deny/ask, exact for allow, redirect
handling, per-subcommand coverage) are ported unchanged.

## Consequences

- The build stays cgo-free and cross-compiles.
- Fish is a documented parity gap until its tokenizer is extended; it fails
  closed.
- The dangerous-command corpus and a fuzz target are mandatory (C2-09, C6-02)
  because the parser differs from upstream's grammar.
- Zsh-specific syntax that mvdan rejects becomes `opaque` (ask), not allowed.

## Alternatives considered

- **tree-sitter via cgo** - rejected: violates the build policy and would make
  the static binary impossible.
- **Hand-rolled POSIX tokenizer** - rejected: high risk in the exact place
  where mistakes grant execution.
- **Word-level fallback only** - kept as the `Other` shell path, but too coarse
  for the default shells.

## References

- `internal/client/permissions/shell.go` and its tests.
- `docs/CLIENT-PORT-PLAN.md` C2-09.
- Upstream `client/src/permissions/shell.rs`.
