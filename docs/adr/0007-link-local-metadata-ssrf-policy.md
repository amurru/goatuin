# ADR 0007: Reject link-local and cloud-metadata model endpoints

- **Status:** Accepted
- **Date:** 2026-12-05
- **Deciders:** operator and project maintainers
- **Related:** blueprint section 3.13 (DEV-2), decision D14, specs P0-18, P1-01, P2-01, ADR 0002

## Context

goatuin dials only two kinds of destinations that an operator can configure:
per-model base URLs and the two fixed web-tool API hosts
(`api.search.brave.com`, `api.firecrawl.dev`). The `web_scrape` target URL is
fetched by Firecrawl, not by goatuin, so the classical "server fetches a
user-supplied URL" SSRF does not exist in v1.

Per-model base URLs are still an attack surface. Config is operator-owned, but
the future admin config editor is web-reachable and CSRF-protected; a
compromised admin session, or a careless config, could point a model endpoint at
a cloud metadata service (for example `169.254.169.254`) and exfiltrate
conversation content through the upstream request. The reference blocks
nothing.

A blanket private-range block is not acceptable: the primary self-hosted use
case is a local engine (Ollama on `127.0.0.1` or `host.docker.internal`, vLLM
on `10.x`).

## Decision

Adopt DEV-2:

- Endpoint-URL validation, using the same validation family in both provider
  adapters, rejects a base URL whose host is link-local (`169.254.0.0/16`,
  `fe80::/10`) or a known cloud-metadata endpoint (`169.254.169.254`,
  `fd00:ec2::254`, and siblings).
- The check runs at configuration/options validation time. It classifies a
  literal IP directly; for a hostname it resolves the name and checks every
  resolved address.
- Loopback and RFC1918/unique-local addresses remain allowed.
- The operator-facing error is:
  `endpoint URL "<url>" resolves to a link-local or metadata address, which is not allowed`.
- P0-18 owns the check and its tests; P1-01 surfaces the error as a boot
  failure naming the model alias; the Responses adapter (P2-01) inherits the
  same validation family.

## Consequences

- A configuration the reference accepts can now be rejected at boot or
  validation time. This is a deliberate documented divergence, not a parity
  defect.
- A hostname that does not resolve at validation time is not rejected; the
  reachability failure is left to request time so container DNS can come up
  later. DNS can also change between validation and dial, so this ADR alone
  does not close rebinding; ADR 0009 adds the dial-time resolution, pinning,
  and re-check that does. Request-time pinning is no longer future hardening.
- Existing local-engine setups keep working: loopback and RFC1918 are explicit
  acceptance tests, not accidents.
- Tests pin metadata-IP rejection, resolving-hostname rejection,
  loopback acceptance, and RFC1918 acceptance, with an injected resolver so the
  tests never touch the network.

## Alternatives considered

- **Block all private and loopback ranges** - rejected because it breaks the
  primary self-hosted use case (Ollama, vLLM) and would make goatuin unusable
  for its main audience.
- **Block nothing, matching the reference** - rejected because the admin editor
  makes endpoint config remotely reachable and metadata exfiltration is a
  concrete defense-in-depth concern.
- **Check only at request time** - rejected as the sole mechanism because a bad
  config would then fail per-request instead of at boot, and the operator would
  get a runtime error rather than a validation message. Request-time hardening
  remains a possible addition.

## References

- `docs/BLUEPRINT.md` section 3.13 (DEV-2), decision D14.
- `docs/BLUEPRINT.md` specs P0-18, P1-01, P2-01.
- `internal/provider/openaiendpoint/options.go`.
- `docs/SECURITY.md` (SSRF and DNS-rebinding residual).
