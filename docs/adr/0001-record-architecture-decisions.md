# ADR 0001: Record architecture decisions

- **Status:** Accepted
- **Date:** 2026-12-05
- **Deciders:** project maintainers
- **Related:** blueprint section 3.12 (documentation and changelog contract)

## Context

goatuin carries one-way-door decisions (the wire protocol, the provider and
security model) and deliberate security deviations from the reference. The
blueprint's `D`-numbers are internal planning shorthand: they are not a stable,
public record of *why* a choice was made, what it cost, or what was rejected.
Blueprint 3.12 requires that every one-way door and every security deviation
have a public-facing, dated Architecture Decision Record written when the
decision is implemented, not reconstructed at release time. Without a durable
log, maintainers and users cannot tell which behaviors are intentional, and a
later change can silently reverse a decision that was already argued.

## Decision

We will record every architecturally significant decision as a numbered
Markdown file under `docs/adr/`, starting from `docs/adr/0000-template.md`.
Each ADR is dated, states its context, the decision, its consequences, and the
alternatives considered. Records are immutable once accepted: a changed
decision is superseded by a new ADR that names the one it replaces, rather than
edited in place.

The status lifecycle is `Proposed`, `Accepted`, `Superseded by ADR-NNNN`, and
`Deprecated`. Each phase's Definition of Done requires the ADRs for the
decisions implemented in that phase, and the blueprint's internal `D`-numbers
cross-reference the public ADR where one exists.

## Consequences

- Decisions become reviewable in isolation, with their rationale and rejected
  options preserved in the repository.
- The blueprint remains the planning document while `docs/adr/` becomes the
  public record; the two must be cross-checked at each phase close.
- Writing ADRs adds work at implementation time, deliberately: the cost of
  recording a decision is paid once, where the context is still fresh.
- Documentation Support owns phase-close ADR completion and links each record
  from the relevant public docs.
- Enforcement is review-based: a phase is not signed off until its ADRs exist
  (blueprint 3.12 and each phase's Definition of Done).

## Alternatives considered

- **Keep decisions only in the blueprint's `D`-list** - rejected because the
  blueprint is an internal planning artifact, its numbering is not a public
  contract, and it does not preserve a per-decision date, consequences, or
  rejected alternative.
- **Use commit messages or pull-request threads as the record** - rejected
  because they are hard to discover, fragment the rationale, and cannot be
  linked as a stable public reference from documentation.
- **Adopt an external wiki** - rejected because it splits the decision record
  from the code it governs and can drift without review.

## References

- `docs/BLUEPRINT.md` section 3.12 and the phase Definition of Done.
- `docs/adr/0000-template.md`.
