# P2 Fix Review

Reviewer: implementer. Verification of the P2 fixes against
`reviews/P2-code-review.md` (2H + 4M + 8L) after the three-worker fix pass
plus direct follow-ups. All verification executed against the live tree.

## Commands run (executed)

- `go build ./...`, `go vet ./...`, `gofmt -l .` - all clean.
- `go test -count=1 ./...` - all packages ok.
- `go test -race -count=1 ./internal/httpapi ./internal/provider/... ./internal/observability` - ok.
- `make lint` - changelog, check-exec, check-boundary, vet all pass.
- `go run ./tools/check-changelog -file CHANGELOG.md` - valid.

## Per-finding verdicts

**H1 - Closed.** Symbolic `ResponseError` codes classify per the reference
(`rate_limit_exceeded`/`slow_down` -> RateLimited,
`server_error`/`server_is_overloaded` (+ defensive `server_overloaded` alias)
-> Unavailable, else GenerationFailed, numeric fallback retained). The
reviewer's `server_overloaded` spelling is not documented; the verified
`server_is_overloaded` is implemented. Pinned by the symbolic tests and the
full-stack `TestE2EResponsesSymbolicRateLimitIsRateLimited`.

**H2 - Closed.** Assistant history replays as plain string content, verified
against the openai-python types (old item matched neither union member).
Blueprint acceptance, PROTOCOL, ADR 0011, and tests updated.

**M1 - Closed.** Responses reserved keys fail boot naming alias and key
(per-key tests); backend skip stays as commented defense.

**M2 - Closed.** `e2e_responses_test.go`: full-stack Responses turn-1/turn-2
continuation plus hostile symbolic-error case over the real stack.

**M3 - Closed.** Real-turn `/metrics` scrape test with label and cardinality
assertions, including the unknown-route negative.

**M4 - Closed (truncated success).** Incomplete keeps deltas, reports event
usage when present; bare incomplete stays zero-usage for the retry path.
Both cases pinned; docs state the semantics exactly.

**L1 - Closed.** Provider accepts an operator logger; production boot injects
it via `instance.WithProviderLogger`; `TestFromConfigRoutesProviderLoggerToResponsesBackend`
pins the routing.

**L2 - Closed.** Bounded `RouteChat` label.

**L3 - Closed.** Production web-tool transport allowlists the two fixed hosts
(loopback literals exempt for httptest); injected-client path documented as
test-only trust.

**L4 - Closed.** Missing usage reports not-present (parity).

**L5 - Closed.** `main.version` ldflags-owned (P4-03), wired into
`MetricsOptions`, `devel` default.

**L6 - Closed.** ADRs 0011/0012 exist (reviewer artifact corrected);
`RouteMetrics` comment and test reference fixed.

**L7 - Closed (kept).** The 50-call iteration test is honest e2e and runs in
seconds; the goroutine slack avoids flakes. No knob added deliberately.

**L8 - Closed.** Decoder buffers final args; single authoritative input chunk;
no FSM change needed.

## Residual notes

- P2-08/P2-09 e2e (M2/M3) and the P2-02/P2-03 amendments are in CHANGELOG.
- The blueprint P2-03 "NOT filtered" prose is corrected to the enforced
  DEV-2/D30 register.
