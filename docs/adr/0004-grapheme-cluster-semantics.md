# ADR 0004: Count and truncate by grapheme cluster

- **Status:** Accepted
- **Date:** 2026-12-05
- **Deciders:** project maintainers
- **Related:** blueprint section 3.6, decision D28, specs P0-02, P0-08, P0-11, P0-14, ADR 0006

## Context

The reference is pinned to `gleam_stdlib@v1.0.3`, where `string.length` is
documented as the number of grapheme clusters (backed by Erlang
`string:length/1`) and `string.slice` is grapheme-indexed (`grapheme_slice`).
Earlier blueprint revisions described the reference's length unit as "runes".
That was wrong. Counting code points or bytes splits a decomposed accent, an
emoji, or a ZWJ family differently from the reference and changes either the
prompt bytes or the token estimate.

The affected parity surface is broad: token estimation (including the grapheme
count of a tool input's compact JSON encoding), user-context and skill
truncation, prompt context and turn-context truncation, and tool result
summaries.

## Decision

Adopt option (a): every parity-facing length count and truncation operates on
grapheme clusters (D28).

- Add `github.com/rivo/uniseg` as the only new dependency for this purpose
  (pure Go, zero transitive dependencies).
- Introduce one shared helper, `internal/protocol/text`, exposing
  `GraphemeLen` and `Truncate`. `uniseg` may be imported only there.
- Require every call site to use the helper. Callers append their own
  ellipsis or suffix in the source's exact format.
- Require non-ASCII tests at every truncation call site: precomposed and
  decomposed accents (one grapheme, two runes), emoji, and ZWJ family
  sequences (one grapheme, several runes). These are the cases where rune and
  grapheme counting disagree.

## Consequences

- Prompt, estimation, and summary bytes match the reference for user content
  that contains combining marks, emoji, and ZWJ sequences.
- A regression to rune or byte counting fails a named test at each call site
  rather than silently drifting.
- The dependency surface grows by exactly one small, zero-transitive package,
  confined to one package by review and test.
- The helper is a single point of change if the reference's Unicode behavior
  ever changes; changing it edits one package, not four.

## Alternatives considered

- **Keep runes and label the difference** - rejected because it knowingly ships
  divergent prompt bytes for ordinary user content, with no security or cost
  justification.
- **Count bytes** - rejected because it truncates mid-rune and diverges even
  further from the reference.
- **Use a per-package grapheme implementation** - rejected because several
  slightly different segmentation rules is exactly how byte parity rots. One
  helper keeps the rule testable in one place.

## References

- `docs/BLUEPRINT.md` section 3.6 and decision D28.
- `internal/protocol/text/`.
- `docs/COMPATIBILITY.md` (known divergences and provability labels).
