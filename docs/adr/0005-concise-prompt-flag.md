# ADR 0005: Expose the concise prompt through an opt-in operator flag

- **Status:** Accepted
- **Date:** 2026-12-05
- **Deciders:** operator and project maintainers
- **Related:** blueprint decision D2 and D18, spec P0-08 and P1-01, ADR 0006

## Context

The reference standalone server fixes `llm_selection_enabled = false`. In that
mode its feature gate (`llm_selection_disabled` in `domain/config.gleam`)
unconditionally clears `prompt_fn`, so no client can select the concise prompt
variant even though the client sends `config.prompt_fn`. The operator chose to
make the variant available for self-hosted deployments.

Two implementation paths are possible:

1. Set `llm_selection_enabled = true`. This restores `prompt_fn`, but it also
   switches model selection to raw-string passthrough. Unknown `config.model`
   values would stop decaying to the default and become unresolvable provider
   IDs, turning the reference's 200 response into a 400. That is a much larger
   and less obvious divergence than exposing one prompt variant.
2. Run the reference gate unchanged, then restore only the request-decoded
   `prompt_fn` in a dedicated post-gate step.

## Decision

Adopt path 2 (D18):

- Add a top-level operator key `prompt_fn` with values `"default"` or absent
  (off, the default) and `"concise"` (on). P1-01 owns the key and its
  validation; invalid values are a boot error.
- Add the pure `RestorePromptFnAfterGate(gated, decodedPromptFn)` helper in
  P0-08. The controller calls it only when the operator key is `"concise"` and
  always after `ApplyFeatureGates`.
- Never flip `llm_selection_enabled`. Model selection stays under the
  reference's disabled-mode semantics.
- When the key is off, do nothing; the gate output stands and behavior is
  byte-identical to the reference.
- When the key is on, restore only the values the decoder already accepted
  (`"default"` or `"concise"`). Unknown request values were dropped at decode
  time and can never reach the restore.

At P0 close the helper and its tests exist; the operator key and the controller
call are P1 work.

## Consequences

- With the flag off, there is no prompt-bytes divergence. With it on, a request
  that asks for concise receives concise prompt bytes, which is the only
  intentional prompt-bytes divergence in the project.
- Model-selection decay for unknown aliases is preserved, so the reference's
  200-response behavior is not turned into 400s.
- The P1 e2e suite must prove both states: the flag unset produces the default
  prompt byte-for-byte even for a concise request, and the flag set produces
  the concise golden.
- Documentation must state the divergence and its default-off posture in
  `docs/CONFIG.md`, `docs/COMPATIBILITY.md`, and the changelog.

## Alternatives considered

- **Flip `llm_selection_enabled`** - rejected because it changes model
  selection, introduces new 400s for unknown aliases, and does far more than
  expose one prompt variant.
- **Inject the request value before the gate** - rejected because the gate
  clears it; the restore must happen after the reference behavior runs.
- **Keep the concise variant dormant to maximize parity** - rejected by the
  operator, who chose to expose the feature with a default-off flag.

## References

- `docs/BLUEPRINT.md` decisions D2 and D18.
- `docs/BLUEPRINT.md` specs P0-08, P1-01, P1-05.
- `internal/domain/config/gates.go`.
