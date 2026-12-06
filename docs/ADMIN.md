# Administration

Status: **not implemented (P3).** There is no database, no admin user, no
login, no dashboard, no inspector, no config editor, and no playground in the
P0 tree. `/admin` does not exist because no HTTP server exists yet. This page
records the intended admin surface and the security rules that will bind it; it
does not describe live behavior.

## Planned scope (P3-03 to P3-10)

- **First user**: created with a CLI subcommand. There is no web setup wizard.
- **Authentication**: Argon2id (t=1, m=64 MiB, p=4, 32-byte key, PHC format),
  a `HttpOnly` `SameSite=Lax` session cookie (`Secure` under TLS), and a CSRF
  token required on every state-changing route.
- **Login protection (DEV-3, D19)**: a 4 KiB cap on `POST /login` bodies,
  5 failed attempts per (IP, username) per 15 minutes, 20 login POSTs per
  minute per IP, and at most 2 concurrent Argon2id verifications process-wide.
  The last limit answers 503 with `Retry-After`.
- **Dashboard**: version, uptime, loaded config with secrets redacted, model
  catalog with resolved protocol and base URL, and reachability.
- **Request/turn inspector**: session, model, protocol, TTFT and duration,
  usage, outcome and error code, and truncated redacted payloads. It consumes
  the `TurnRecorder` contract defined in blueprint 3.11. Its DB persistence
  leg is bounded to 1024 entries with drop-oldest and a dropped counter.
- **Config editor**: validate before touching disk; atomic temp + rename save;
  preserve comments and unknown keys; accept secrets only as env/cmd
  references; warn, rather than error, on header values that look like literal
  credentials.
- **SIGHUP / reload**: `Load -> Validate -> Swap` through the same path as the
  editor. A restart-only key change is refused with a logged warning and a
  dashboard "restart required" indicator. An in-flight turn keeps the config
  snapshot it started with.
- **Playground**: persisted conversations, the same controller path as the CLI,
  no client capabilities by default, and every catalog model selectable. An
  admin session can therefore spend upstream tokens on any model.
- **Usage charts**: provider-reported cost only; an absent cost renders as `-`.
  There is no computed pricing table in v1.
- **Retention**: request log pruned to 10,000 rows or 30 days; raw usage events
  pruned to 90 days, with daily aggregates kept.

## Authentication boundaries

- Admin authentication and CLI authentication never share middleware.
- The CLI bearer token never unlocks admin.
- Admin cookies are never read by CLI handlers.
- `/metrics` requires an authenticated admin session **always**, including
  when `auth_token` is unset. It is not part of the CLI bearer surface, and
  there is no public-metrics mode. Unauthenticated scrapes redirect to the
  admin login.
- `/healthz` and `/readyz` stay unauthenticated.
- Secrets render only as `set`/`unset`, `env:VAR`, or `cmd:...`. All
  `[request.headers]` values are redacted to a name plus set/unset.

## What exists today

Nothing on this page. The P0 binary is a CLI scaffold plus `-dump-prompt`. See
`docs/SECURITY.md` for the security rules that apply once the admin surface is
implemented, and `docs/CONFIG.md` for the planned configuration keys.
