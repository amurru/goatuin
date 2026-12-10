# ADR 0016: NoopStore mode for database-less deployments

- **Status:** Accepted
- **Date:** 2026-12-09
- **Deciders:** project maintainers
- **Related:** blueprint specs P3-01/P3-02, sections 3.7/3.8, decision D12

## Context

goatuin must remain a pure drop-in without a database: operators who only
need the CLI contract should not have to provision SQLite, run migrations,
or accept a readiness dependency on a file. At the same time the admin
surface cannot function without storage for users, sessions, request logs,
usage events, and playground conversations.

## Decision

Empty `db_path` runs `NoopStore` (CLI-only mode): the server boots, serves
CLI routes, and `/readyz` ignores the database. Every admin page renders
the `Store not configured` 503 page with
`The admin interface is disabled: this deployment has no database. Set db_path in the configuration and restart.`
When `db_path` is set, boot opens, migrates (forward-only, idempotent,
`schema_migrations`), and applies `PRAGMA journal_mode=WAL` plus
`busy_timeout=5000`; retention prunes `request_log` to 10,000 rows / 30
days and raw `usage_events` to 90 days with daily aggregates kept.
`db_path` is restart-only: reload refuses a changed value with
`restart-only key "db_path" changed but was not applied; restart required`
and the dashboard shows the restart-required indicator.

## Consequences

No-database deployments keep working with no migration, retention, or
readiness cost. Admin is explicitly disabled there rather than
half-working. Changing `db_path` requires a restart, so no live
re-opening race exists. Tests pin the NoopStore errors, the 503 title and
body, the WAL/busy-timeout configuration, the retention bounds, and the
restart-only refusal.

## Alternatives considered

- **Require a database always** - rejected: breaks the drop-in promise
  and forces storage on CLI-only operators.
- **In-memory store fallback** - rejected: silently losing users,
  sessions, and history across restarts is worse than an explicit
  disabled page.
- **Live-switch the store on reload** - rejected: reopening SQLite under
  in-flight turns risks split-brain reads; refuse-and-restart is honest.

## References

- `docs/BLUEPRINT.md` specs P3-01/P3-02, D12
- `internal/store/store.go`, `internal/store/noop.go`,
  `internal/store/sqlite/store.go`
- `internal/store/noop_test.go`,
  `internal/store/sqlite/store_test.go`,
  `internal/store/retention_test.go`, `internal/store/aggregate_test.go`,
  `internal/admin/app_test.go`
- `docs/ADMIN.md` (NoopStore), `docs/CONFIG.md` (`db_path`)

CHANGELOG records the what (P3-01/P3-02 entries); this ADR records the
why and the rejected alternatives, per the 3.12 one-way-door rule.
Retention-bound tuning stays CHANGELOG-only.
