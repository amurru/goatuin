# P1 Fix Review

Reviewer: implementer. Verification of the P1 fixes against
`reviews/P1-code-review.md` (2H + 7M + 10L + 5 nits) after the four-worker fix
pass. All verification executed in this session against the live tree.

## Commands run (executed)

- `go build ./...`, `go vet ./...`, `gofmt -l .` - all clean.
- `go test -count=1 ./...` - all packages ok.
- `go test -race -count=1 ./internal/httpapi ./internal/engine/driver ./internal/config` - ok.
- `make lint` - changelog, check-exec, check-boundary, vet all pass.
- `go run ./tools/check-changelog -file CHANGELOG.md` - valid (14 P1 spec
  entries + 15 review-fix entries + P1-05 tail correction).
- Live smoke (executed): built `./cmd/goatuin`, booted with a minimal TOML on
  port 18423, `GET /healthz` -> 200, `GET /api/cli/models` -> byte-exact
  catalog body, SIGTERM -> graceful shutdown with in-flight wait. First live
  server run; H1 closed by demonstration, not just tests.

## Per-finding verdicts

**H1 - Closed (demonstrated).** `internal/httpapi/serve.go` owns the
`http.Server`, loopback-capable listener seam, SIGINT/SIGTERM handling, and
bounded shutdown; `cmd/goatuin` composes config -> scrubber-loaded logger ->
instance (observer + web transport) -> guarded driver -> controller/models ->
serve. The smoke test above booted the binary and served two routes. The
`boundary_test.go` predicate now treats `cmd` as the composition root (may
import the surface, never `net/http`), consistent with blueprint 3.2 line 296.
SIGHUP reload stays deferred to P3-08 by design.

**H2 - Closed.** `Temperature`/`MaxTokens` flow config model -> driver.Context
-> provider.ChatRequest -> openaiendpoint body as `temperature` /
`max_completion_tokens` after `messages`, before `extra_body`; explicit
extra_body wins on duplicates. Pinned by `TestPrepareRequestBodyExactSamplingFields`,
`TestPrepareRequestBodyExtraBodyWinsOverSampling`,
`TestPrepareRequestForwardsSamplingFields`,
`TestServeChatPassesPerModelSamplingToDriver`. `Reasoning` labeled P2-01-only.

**M1 - Closed.** `Scope.Logger` set in middleware; controller uses it for
pre-stream failures and builds the per-turn child from the base logger (no
duplicate keys) with session/invocation/model/protocol; installed as
`in.Observer` and `in.AttemptLog`. Pinned by `TestServeChatRequestScopedLogging`,
`TestServeChatPreStreamLogCarriesTraceID`,
`TestRequestScopeLoggerCarriesFieldsOnce`.

**M2 - Closed.** `RequestEvent.InvocationID`/`ClientVersion` pass through
`observability.SanitizeIdentifier` at emission. Pinned by
`TestServeChatSanitizesRecorderIdentifiers`.

**M3 - Closed.** Headers merge case-insensitively, extra wins; default auth
injection skipped when any-case Authorization present. Pinned by
`TestPerModelExtraHeadersDeduplicateCaseInsensitively`,
`TestExtraHeaderAuthorizationSuppressesDefaultAuth`.

**M4 - Closed.** `driver.AttemptEvent` + `WithAttemptLog`/`Context.AttemptLog`
fire per pre-stream attempt with status class and retriability, no bodies.
Pinned by `TestAttemptLogRecordsPreStreamAttempts`,
`TestAttemptLogPerTurnHookWinsOverDriverOption`, plus the e2e retry tests.

**M5 - Closed.** SECURITY.md status + capability table, README.md, CONFIG.md
inspector row are P1-live; DEV-4/DEV-5 marked implemented.

**M6 - Closed.** Docs corrected (reference also rejects non-string
session_id); `TestServeChatSessionIDNonString` pins the 400.

**M7 - Closed.** Bounded dispatcher (8 slots, 5s budget, drop on saturation).
Pinned by `TestBlockingObserverDoesNotDelayTurnOrAccumulate`.

**L1 - Closed (faithful).** Non-string invocation_id -> 400, null stays
absent. Pinned by `TestServeChatInvocationIDNonString`.

**L2 - Closed (faithful).** Single-space split; tests updated to reference behavior.

**L3 - Closed.** Close returns immediately; bound tightened to 100 ms.

**L4 - Closed.** Outcome detail scrubbed before emission. Pinned by
`TestServeChatRedactsOutcomeDetail`.

**L5 - Closed (recorded).** First-wins kept, rationale + test
(`TestConfigBackendDuplicateModelIDFirstWins`) consistent with controller timing.

**L6 - Closed (recorded).** Six Elixir wording divergences pinned by
`TestBootErrorWordingPinned`; blueprint-pinned strings untouched.

**L7 - Closed.** ADR 0009 states superset; ADR 0010 backed by the new
domain-layer assertion in `boundary_test.go`.

**L8 - Closed.** `TestRequestStartedLogsRouteOnce`.

**L9 - Closed.** Config cap threaded into the sink (default 4096). Pinned by
`TestServeChatInspectorPayloadLimit`,
`TestSSESinkUsesConfiguredPayloadLimit`.

**L10 - Closed.** Redacted String/GoString on Model and Options. Pinned by
`TestModelFormattingRedactsResolvedSecrets`.

**N1-N5 - Closed.** backend.Name() protocol; recorder concurrency doc;
singlesource asserts cmd helper calls; doc.go metrics mentions fixed; 429
shape documented as deferred.

## Residual notes

- The QA report's four "under-asserted" rows (M4 logging, boot DoD, DEV-5
  recorder, sampling wire) are now covered by the tests named above.
- `internal/instance` coverage is 96.3% (options_test.go closed the 75.7% gap).
