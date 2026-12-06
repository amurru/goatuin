# ADR 0012: Metrics exposition with a deny-by-default admin-session gate

- **Status:** Accepted
- **Date:** 2026-12-06
- **Deciders:** project maintainers
- **Related:** blueprint specs P2-05, section 3.9, OQ-2/decision D5, ADR 0009

## Context

`/metrics` must exist at P2 (the P2 demo curls it) but admin sessions do not
exist until P3. The OQ-2 ruling already closed the policy: admin session
required, always — including when no `auth_token` is configured — with no
open-by-default residual and no `metrics_public` option. The question left
for P2 is structural: how to mount a route whose authorizer does not exist
yet without shipping an open endpoint or a fake check.

Constraints: the 3.9 middleware split (CLI bearer never unlocks admin or
metrics); the D4 no-405 rule (wrong-method hits still return the 404 JSON);
the hand-rolled Prometheus exposition (no client library); the 3.11 queue
bound (the inspector drop counter is a P2-registered family).

## Decision

Ship the full registry and exposition at P2 with a deny-by-default gate:

- `internal/observability/metrics.go` owns the registry (all sixteen
  families: requests, llm calls/failures, tool calls, token totals,
  turn/TTFT/store-write histograms, keepalive, retries, inspector
  dropped/queue-depth, active turns, Go runtime gauges, build info).
- `internal/httpapi/metrics.go` owns the handler. Its allow-checker is
  `nil`-means-deny: a nil (or false) `MetricsAuth` answers 302 to
  `/admin/login`, never 401 and never an open 200. P2 wiring deliberately
  supplies no checker; P3 replaces it with the admin-session check without
  changing the handler.
- The route is mounted (not a reserved constant): wrong-method hits keep
  D4's 404 JSON through the method-less fallback, and only the keepalive
  sink counts delivered writes.

## Consequences

- No open-metrics window exists at any commit: the route is reachable but
  locked from the moment it is mounted. The P3 unlock is a checker swap,
  not a route or exposition change.
- Tests pin the seam, not just the output: deny returns 302 plus
  `Location: /admin/login`; allow returns the full HELP/TYPE exposition
  with `Content-Type: text/plain; version=0.0.4; charset=utf-8`; an
  explicit-deny checker behaves identically to the nil default; the mounted
  server denies by default.
- Adding a non-admin unlock (bearer, IP allowlist, public flag) would be a
  new ADR overturning OQ-2; none exists.

## Alternatives considered

- **Leave `/metrics` unmounted until P3** - rejected: P2-05 is the phase's
  demoable and its families (inspector dropped/queue-depth, store-write,
  active turns) back the 3.11 bound now.
- **Gate on the CLI bearer when configured** - rejected by OQ-2: bearer and
  admin sessions are disjoint surfaces (3.9), and bearer-gated-when-set
  reintroduces an open default.
- **Return 401/403 on deny** - rejected: 401 invites bearer retry and 403
  invites probing; 302 to admin login is the admin-surface convention.
- **Count attempted keepalives** - rejected: only delivered writes reflect
  wire behavior; muted (disconnected) ticks must not inflate the series.

## References

- `docs/BLUEPRINT.md` spec P2-05, section 3.9, OQ-2/D5
- `internal/observability/metrics.go`, `internal/httpapi/metrics.go`
- `internal/httpapi/metrics_test.go`
  (`TestMetricsHandlerDeniesUnauthenticated`,
  `TestMetricsMountedOnServerDeniesByDefault`,
  `TestMetricsHandlerServesAllowedExposition`)
- `docs/PROTOCOL.md` (`/metrics` exposition), `docs/SECURITY.md`
  (`/metrics` authentication), `docs/COMPATIBILITY.md` (metrics-auth row)
