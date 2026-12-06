# ADR 0009: Enforce the model-endpoint egress policy at dial time

- **Status:** Accepted
- **Date:** 2026-12-05
- **Deciders:** project maintainers
- **Related:** blueprint section 3.13 (DEV-2) and decision D30, specs P0-18, P1-12, P2-01, ADR 0007

## Context

ADR 0007 rejects link-local and cloud-metadata model endpoints when the
configuration is validated. That check resolves a hostname once, at boot or
reload. The driver dials later, and DNS can return a different answer in
between (rebinding), or a hostname can be unresolvable at validation time and
resolve later. The config-time check is therefore necessary but not sufficient
for the property we want: **the connection a model request actually opens must
never be to a link-local or metadata address.**

The reference implementation has no such check at all. The threat model is the
same one ADR 0007 records: config is operator-owned, but the admin config editor
is web-reachable, so a compromised admin session or a careless config could
point a model endpoint at a metadata service. A blanket private-range block is
still unacceptable because self-hosting means loopback and RFC1918 engines.

## Decision

Adopt D30: every upstream model request uses a client from
`internal/provider/transport` whose dialer enforces the policy:

- The dialer resolves the endpoint host **at dial time**, once per connection.
- Every address in the answer is classified. An answer containing any forbidden
  address is rejected as a whole (fail closed), as is an empty answer or a
  resolution error.
- One validated address is pinned for the connection and the dialer's
  `ControlContext` hook re-checks the address about to be connected, so the
  pinned value cannot be swapped underneath the check.
- The dial-time classification is a deliberate superset of the config-time
  check (ADR 0007), not an identical table. Config-time rejects link-local
  (`169.254.0.0/16`, `fe80::/10`) and the named EC2 metadata endpoints
  (`169.254.169.254`, `fd00:ec2::254`). Dial-time additionally rejects
  multicast, the unspecified ranges (`0.0.0.0`, `::`), and the Alibaba
  (`100.100.100.200`) and Oracle (`192.0.0.192`) metadata addresses. The guard
  is therefore strictly stronger than boot validation, so a config-time
  acceptance that the dialer later rejects is safe (it fails closed at the
  connection). Loopback, RFC1918, and unique-local addresses remain allowed.
- The client does not follow redirects (`http.ErrUseLastResponse`) and ignores
  environment proxies (`Transport.Proxy == nil`), so neither can retarget the
  connection away from the validated address. A 3xx becomes an ordinary
  non-2xx upstream failure whose `Location` is never fetched.
- The resolver is injectable. Production uses the system resolver; tests use a
  scripted one and never touch DNS.

The client carries no overall `http.Client.Timeout`. The per-model total
deadline is supplied by the driver through the request context, and the
transport has its own dial, TLS-handshake, idle, and expect-continue timeouts.

## Consequences

- A config-time rejection can no longer be bypassed by DNS changing after
  validation. The residual in ADR 0007 is closed for model traffic.
- A hostname that fails to resolve at validation time is still not rejected at
  boot, but its first dial now fails closed with a transport error rather than
  reaching an unchecked destination.
- Redirects no longer work for model endpoints. No supported deployment
  depends on them, and a redirect is a plausible rebinding vector, so this is
  an intentional tightening.
- `HTTP_PROXY`/`HTTPS_PROXY`/`ALL_PROXY` no longer affect model calls. That is
  deliberate: a proxy would hide the dial target from the guard. Operators who
  need an egress proxy must front the endpoint at an address the guard accepts.
- The guard is per connection, not a DNS cache. Repeated dials re-resolve; this
  is cheap, and connection reuse keeps the common path from re-resolving on
  every call.
- A fail-closed resolution error is reported as an ordinary pre-stream
  `TransportFailed` and is retried by the P1-08 policy like any other
  connection error.

## Alternatives considered

- **Trust the config-time check** - rejected: DNS rebinding defeats it, and it
  was the explicit residual in ADR 0007.
- **Resolve once per client and cache forever** - rejected: it reintroduces the
  same staleness in a different place.
- **Reject every non-public address** - rejected for the same reason as ADR
  0007: it breaks local engines.
- **Follow redirects and validate each hop** - rejected: it turns one dial into
  an unbounded chain of dials, and the reference does not need redirect
  support.
- **Use the environment proxy** - rejected: the proxy sees the hostname and
  connects on our behalf, so the guard cannot enforce the destination.

## References

- `docs/BLUEPRINT.md` section 3.13 (DEV-2) and decision D30.
- `docs/BLUEPRINT.md` spec P1-12.
- `internal/provider/transport/` (`client.go`, `guard.go`, `resolver.go`).
- ADR 0007 (config-time rejection).
- `docs/SECURITY.md` (SSRF and model-endpoint policy).
