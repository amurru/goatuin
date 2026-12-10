# ADR 0013: Admin session and CSRF model

- **Status:** Accepted
- **Date:** 2026-12-09
- **Deciders:** project maintainers
- **Related:** blueprint specs P3-03/P3-04, sections 3.9/3.13, decisions D9/D19/DEV-3, ADR 0012

## Context

The admin surface needs a browser login that the CLI bearer token must
never unlock (3.9). Passwords are verified with Argon2id at 64 MiB per
attempt (D9), so an unthrottled unauthenticated `POST /login` is a
memory/CPU amplifier. The session must survive only in the database, work
behind TLS-terminating proxies, and protect every state-changing route
including login itself.

## Decision

DB-backed sessions with hashed tokens and double-submit CSRF:

- Argon2id `t=1`, `m=65536`, `p=4`, 32-byte key, PHC form
  `$argon2id$v=19$m=65536,t=1,p=4$<salt>$<hash>`, per-user salt,
  parameter-agile constant-time verification; `Invalid username or
  password.` for both wrong passwords and unknown users; login rotates the
  token.
- 256-bit random session token, SHA-256 hash at rest, sliding TTL from
  `admin.session_ttl_hours` (default 168 h); cookies `goatuin_session`
  (`HttpOnly`) and `goatuin_csrf` with `Path=/`, `SameSite=Lax`, `Secure`
  under TLS or configured `SecureCookies`; `POST /logout` deletes the row.
- Per-session token delivered as the `goatuin_csrf` cookie plus a hidden
  form field on every non-GET admin route (login included); missing or
  mismatched pair is 403; the 4 KiB `POST /login` body cap (DEV-3) is
  checked before any rate-state or derivation work.
- D19 triple guard, all checked before any Argon2id work and keyed on
  client IP plus username: 5 failures per (IP, username) per 15-minute
  window then 429 with `Retry-After`; 20 login POSTs per minute per IP
  then 429 with `Retry-After`; at most 2 concurrent verifications
  process-wide then 503 with `Retry-After: 2`.

## Consequences

No web setup wizard exists: accounts come only from `goatuin admin
adduser|passwd`. A stolen database still hides raw tokens (hashes only)
and passwords (Argon2id). The `/metrics` allow-checker becomes the admin
session (ADR 0012 unlock). Tests pin the PHC shape, the cookie flags, the
403 without token, the rotation, and each guard with its `Retry-After`.

## Alternatives considered

- **CLI bearer unlocks admin** - rejected: 3.9 keeps the surfaces
  disjoint; a bearer leak must not become an admin takeover.
- **JWT/stateless sessions** - rejected: revocation and sliding expiry
  need server state;logout must delete.
- **SameSite=Strict or Secure-always** - rejected: Strict breaks
  reasonable navigation flows; Secure-always breaks plain-LAN deployments
  without TLS termination.

## References

- `docs/BLUEPRINT.md` specs P3-03/P3-04, D9/D19/DEV-3
- `internal/admin/auth.go`, `sessions.go`, `csrf.go`, `guard.go`
- `internal/admin/auth_test.go`, `sessions_test.go`, `csrf_test.go`,
  `guard_test.go`, `app_test.go`
- `docs/ADMIN.md` (operator view), `docs/SECURITY.md` (admin
  authentication)

CHANGELOG records the what (P3-03/P3-04 entries); this ADR records the
why and the rejected alternatives, per the 3.12 one-way-door rule.
Reversible admin-UI details stay CHANGELOG-only.
