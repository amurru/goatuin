# ADR 0006: Define the scope of the parity promise

- **Status:** Accepted
- **Date:** 2026-12-05
- **Deciders:** operator and project maintainers
- **Related:** blueprint section 1, section 3.6, section 3.13, decisions D26 and D29, ADR 0002, ADR 0004

## Context

goatuin describes itself as a drop-in replacement for the standalone Atuin AI
server. That phrase can be read too broadly. The project does not run the
original server in CI, does not capture traffic from it, and does not perform
differential testing. Expectations come from four sources: ported Gleam test
cases, the recorded OpenRouter/Fireworks fixtures, the pinned source text
transcribed into golden files, and the OpenAI API reference for the Responses
adapter (which has no Gleam reference).

At the same time the operator has ruled that inherited security weaknesses are
not part of parity (D26), and the project adds surfaces the original does not
have (metrics, admin UI, keepalives, retries, per-model protocol selection).
Without a written boundary, "parity" becomes either an impossible promise or a
word that hides intentional differences.

## Decision

Define parity as follows.

**Parity governs:**

- The client wire contract: routes, request and response shapes, SSE event
  names and payload bytes, headers, status codes, and the models catalog shape.
- Prompt bytes and tool bytes: the system prompt variants, tool names, order,
  descriptions, and parameter schemas.
- Model-facing behavior: message projection, the tool loop, safety escalation
  format, usage normalization, and error classification.

**Parity does not govern:**

- Inherited security weaknesses. Those are hardened by default and recorded in
  the security-deviation register (ADR 0002).
- goatuin additions: `/healthz`, `/readyz`, `/metrics`, SSE keepalives,
  retries, structured logging, the admin UI, persistence, and per-model
  overrides.
- Internal package placement and process structure, as long as observable bytes
  and behavior do not change (ADR 0003).
- Operational choices such as body limits, where the reference's framework
  default is not a deliberate contract (the 16 MiB/400 versus 8 MiB/413
  divergence is documented, not silently different).

**Provability labels:** every parity claim in public documentation must carry
one of the labels defined in `docs/COMPATIBILITY.md`: transcribed-and-replayed,
documented-shape conformance, or canned-fixture coverage. No claim may say or
imply differential testing against a running original.

## Consequences

- Public documentation is honest about what is proven and what is not. Prompt
  and tool bytes are proven against hand-transcribed goldens plus the fixture
  tool arrays, not against a live server.
- Known blind spots stay visible: a single misreading in a golden can be
  mirrored in the implementation (R1); the Responses adapter conforms to the
  documented event set but not to any provider's deviations (R3); web tools are
  proven against canned bodies, not live APIs.
- Intentional divergences are not defects: the security register, the concise
  flag, body limits, and no-405 routing are listed with rationale.
- Reviewers have a rule for new work: if a change alters governed bytes it
  needs a parity argument; if it alters a non-governed area it needs a
  divergence entry, not a parity argument.

## Alternatives considered

- **Total parity, including inherited weaknesses and operational behavior** -
  rejected because it contradicts the operator's security ruling and would
  force goatuin to reproduce known bugs.
- **Wire-only compatibility, with no claim about prompt or tool bytes** -
  rejected because prompt and tool bytes are central to model behavior and are
  the project's highest-fidelity work; dropping the claim would understate what
  is proven.
- **Differential testing against the original** - rejected by the project
  constraints (no Elixir/Gleam at test time, no capture from the original
  server).

## References

- `docs/BLUEPRINT.md` section 1, section 3.6, section 3.13.
- `docs/COMPATIBILITY.md` (the public labels and known divergences).
- `docs/SECURITY.md` (the security-deviation register).
