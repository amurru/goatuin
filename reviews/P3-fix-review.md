# P3 Fix Review

Reviewer: implementer. Verification of the P3 fixes against
`reviews/P3-code-review.md` (2H + 4M + 14L) after the two-worker fix pass
plus direct follow-ups. All verification executed against the live tree.

## Commands run (executed)

- `go build ./...`, `go vet ./...`, `gofmt -l .` - all clean.
- `go test -count=1 ./...` - all 37 packages ok.
- `go test -race -count=1 ./internal/admin ./internal/store/... ./internal/observability/... ./internal/httpapi ./cmd/goatuin` - all ok.
- `make lint` - changelog, check-exec, check-boundary, vet all pass.
- `go run ./tools/check-changelog -file CHANGELOG.md` - valid.

## Per-finding verdicts

**H1 - Closed.** Dashboard probe uses the P1-12 guarded client with a 2s
timeout and forced `ErrUseLastResponse` (injected clients are cloned, never
mutated). Pinned by `TestDashboardDefaultProbeClientIsGuarded`,
`TestDashboardProbeDoesNotFollowRedirects` (302 target gets zero requests),
`TestDashboardProbeLinkLocalRedirectIsNeverDialed`.

**H2 - Closed.** Session TTL is an atomic read by the manager; reload applies
it after the snapshot swap. Pinned by `TestSetTTLUpdatesManagerAndCookie`,
`TestReloadAppliesSessionTTL`.

**M1 - Closed.** `RequestEvent.RequestPayload` is produced from the bounded raw
chat body (only when inspector content is full), stored redacted/truncated.
Pinned by the recorder tests.

**M2 - Closed.** Frame timeline is one JSON object per line; parse is
structured. Multi-line payload test added.

**M3 - Closed.** Detail page consults the ring by trace id (`Ring.Lookup`)
before the stored row; stale comment removed. Pinned by the requests tests.

**M4 - Closed.** `log.format` is kept at the running value, reported in the
pending-restart list (dashboard + editor), never in live changes; D22 amended;
`log.level` stays live. Pinned by `TestReloadLogFormatIsPendingRestart`,
`TestReloadLogFormatWarnsAndReportsPending`,
`TestDashboardLogFormatRestartIndicator`.

**L1 - Closed.** Queue drops are request-granular with one counter increment
per lost request; ADR 0014 records the semantics and rejected alternative.

**L2 - Closed (recorded).** Store-to-instance edge documented in
`internal/store/recorder.go` and ADR 0014 rationale; packages not moved.

**L3 - Closed.** One shared frame bound (`instance.DefaultFrameRingSize`),
per-frame truncation with a tail marker, terminal frames preserved.

**L4 - Closed.** `AdminSessions.TouchSession` added to the port, SQLite, and
NoopStore; admin slides via a single UPDATE when available, fallback kept.
Pinned by `TestAdminSessionsTouch`,
`TestAuthenticateSlidesWithTouchWhenAvailable`.

**L5 - Closed (direct follow-up).** Unknown-username login derives against a
fixed dummy PHC inside the same concurrency slot. Pinned by
`TestUnknownUsernameStillDerives`, which asserts the 64 MiB Argon2id
allocation via `runtime.MemStats` rather than timing, so it is not flaky.

**L6 - Closed.** Prefix comparison normalizes like the mount. Pinned by
`TestReloadEquivalentAdminPrefixIsNotRestartOnly`.

**L7 - Closed (direct follow-up).** `x/term` replaces the deprecated
`x/crypto/ssh/terminal`; `go.mod` promotes it to a direct requirement.

**L8 - Closed.** Stale playground paragraph deleted.

**L9 - Closed.** Dashboard scrubber uses the shared DEV-4 set including D15
heuristic hits. Pinned by `TestDashboardScrubsHeaderHeuristicValues`.

**L10 - Closed.** Series indices cycle modulo the 8-colour palette. Pinned by
`TestUsageSeriesPaletteCycles`.

**L11 - Closed.** Reload applies the snapshot first, then mutates level, scrub
set, TTL. Pinned by `TestReloadFailureLeavesLiveStateUntouched`.

**L12 - Closed.** CSRF-rejected login POSTs consume the per-IP budget without a
derivation. Pinned by `TestLoginCSRFRejectionConsumesIPBudget`.

**L13 - Closed.** Both `NoopStore` forms matched. Pinned by
`TestStoreDisabledMatchesBothNoopForms`.

**L14 - Closed.** Prefix overlap in either direction is rejected. Pinned by
`TestAdminPrefixCannotShadowReservedSubtrees`.

## Residual notes

- All 20 findings are closed or recorded; no deferrals remain.
- The D22 amendment and ADR 0014 drop-count semantics are in the docs.
