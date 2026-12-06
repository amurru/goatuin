# P0 Fix Re-Review

Reviewer: code-reviewer. Read-only verification of the P0 fixes against
`reviews/P0-code-review.md` (H1, H2, M1, M2, M3, L4), `docs/BLUEPRINT.md`
Revision 4 (3.2, 3.14/D29, DEV-2/D14), and the pinned v0.4.0 Gleam sources.
No repository files were modified; probe copies and overlays lived under
`/tmp/opencode`.

Basis labels: **executed** = I ran it in this session; **read** = verified by
reading source/tests only.

## Commands run (executed)

- `go build ./...`, `CGO_ENABLED=0 go build ./...`, `go vet ./...` - all pass.
- `gofmt -l .` - clean (no output).
- `go test -count=1 ./...` - all packages ok.
- `go test -race -count=1` on openaicompat, openaiendpoint, safety, webtools,
  httpapi/transport, buildtest, cmd/goatuin - all ok. (Full-suite `-race` was
  not run this session.)
- `make check-changelog` - "CHANGELOG.md is valid"; `make check-exec` - ok.
- Overlay mutation probes (virtual replacement, repo untouched), all failed the
  intended tests: H1 re-added reversal; H1 removed the pending copy
  (backing-array aliasing); H2 disabled `checkEndpointHost`; M1 removed the
  nested-script descent; L4 counted the untrimmed payload.
- Pure-function probe of `url.Parse`/`net.ParseIP` (no network) for H2
  spellings: userinfo, IPv4-mapped IPv6, `%25zone`, `fd00:ec2::254`, hex,
  decimal, leading-zero, trailing-dot hosts.

## Per-finding verdicts

**H1 - Closed.** `messages.go:338-348` appends in encounter order and `flush`
copies `pending` before `pending[:0]`; `textIndex == textCount-1` still marks
the last text part (`:335-358`). Tests `messages_test.go:92-158` pin exact
encoded part order and the breakpoint for `[Text a, Text b, ToolResult]` and a
trailing two-text message. Mutation: re-adding the reversal fails both tests;
aliasing `parts := pending` fails `TestUserToolResultBecomesToolMessageInOrder`
and `TestCachePointsApplyToOriginalMessageIndices`, so the backing-array reuse
is covered too, not just order.

**H2 - Closed.** `options.go:98-133,182-227` rejects literal IPs and every
resolved address in 169.254.0.0/16, fe80::/10, 169.254.169.254, fd00:ec2::254,
with the exact DEV-2 error, allowing loopback and RFC1918. Zone stripping
(`:186-193`) and `Equal`/`IsLinkLocalUnicast` handle `%25eth0` and
IPv4-mapped forms. The resolver is injected; `NewOptions` runs the check before
any request (and `PrepareRequest` reuses the same checked `Host`). The four
pinned cases exist (`openaiendpoint_test.go:234-305`), including mixed
resolver results. Mutation: disabling the check fails both rejection tests.
Bypass probe: userinfo, IPv4-mapped, zone, and fd00 are all blocked; no
`url.Parse` host-normalization bypass was found for a Go dialer.

**M1 - Closed.** `detectRemoteExecutionDepth` descends into shell `-c` scripts
(`patterns.go:623-649`) via the shared `nestedShellScripts`, depth-bounded.
Tests cover single and nested wrappers plus safe wrapped scripts
(`safety_test.go:231-271`). Mutation: removing the descent fails
`TestWrappedRemotePipesAreUnsafe`. The residual-class comment is present
(`patterns.go:610-622`).

**M2 - Closed.** `net/http` is gone from `internal/webtools`; the live client
lives at `internal/httpapi/transport/transport.go`, which only imports
`webtools` (no cycle, `go build` confirms). `ErrNoTransport` replaces the silent
live fallback (`webtools/search.go:52-55,121-126`) and is tested for both
executors; `Transport` now takes `context.Context` and both executors forward it
(`web_tools_test.go:257-288`), with caller-cancellation and timeout tests in
`transport_test.go`. `net/http` now appears only under `httpapi` and `provider`,
which 3.2 (BLUEPRINT `310-314`) permits.

**M3 - Closed.** `cmd/goatuin/main.go:59-107` wires `-dump-prompt` through
`config.FromParams` + `prompt.Select` + `prompt.TurnContext`; output is
system prompt + turn context + `\n`. `main_test.go:86-136` compares byte-exact
against three golden cells with a pinned clock, and the error paths are tested.
No live behavior: read file, pure functions, write stdout.

**L4 - Closed, and the original premise was wrong.** The pinned
`stream.gleam:53-66` binds `payload` to `string.trim(data)` and counts
`string.byte_size(payload)`, i.e. the trimmed payload. `decoder.go:100-102`
uses the trimmed string, and `decoder_test.go:358-384` pins 8 bytes for
`"  not json  "`. Mutation: counting `payload` fails that test.

**internal/buildtest - Acceptable, no blocking issue.** `Scan` walks the real
tree, skips `testdata/vendor/node_modules` and dot-dirs, detects `os/exec`
imports (including aliases) and `syscall.Exec`/`os.StartProcess` (including dot
imports), and the allowlist is exactly `internal/config`
(`exec.go:21-252`). The negative fixture proves teeth; `make check-exec` and
plain `go test ./...` both fail on a regression here.

## New findings (severity order)

1. **Medium - H2 is a config-time DNS check only; the P1 driver can still be
   rebound.** `internal/provider/openaiendpoint/options.go:196-203`: when
   `resolve(host)` errors, the host is accepted, and nothing re-validates at
   dial time. A host that is unresolvable at config load (DNS not up) or
   resolves public then link-local later (DNS rebinding) reaches the metadata
   range once the driver exists. The blueprint pins config validation, so this
   does not reopen H2, but P1-01/P2-01 should re-check the dialed IP (e.g. in a
   `DialContext` that pins the resolved address) or reject unresolved hosts.
   Decimal/hex/leading-zero/trailing-dot numeric hosts also take the resolver
   path and are allowed if it errors; Go's own dialer treats them as names, so
   no Go-dial bypass was demonstrated.

2. **Low - the M1 residual comment points at a document that does not contain
   the list yet.** `internal/domain/safety/patterns.go:621` says "See
   docs/SECURITY.md for the public residual list", but `docs/SECURITY.md` is
   still the 25-line P0-01 stub. Subsumed by the original M4 docs close; make
   the reference true (or soften it) when M4 lands.

3. **Low - the `-dump-prompt` date layout and context decoder are duplicated,
   not shared.** `cmd/goatuin/main.go:99` inlines `"January 02, 2006"` and
   `:113-134` reimplements the lenient context decode that the P1 controller
   will need. Extract one helper per concern before P1-06 to avoid byte drift
   between the demo path and the live path.

4. **Low - exec-confinement coverage is spec-minimal.** `buildtest/exec.go:215-245`
   covers the D29-enumerated forms but not `syscall.ForkExec`,
   `syscall.StartProcess`, or a dot-imported bare function value
   (`var f = StartProcess`). D29 does not name them, so this is not a breach;
   list them as residuals if the rule is ever widened.

5. **Nit - no mechanical net/http boundary check.** 3.2 is now satisfied (grep:
   `net/http` only in `httpapi/*` and `provider/*`), but enforcement is still
   review-only; `go vet` does not check imports. A one-line test alongside
   `buildtest` would prevent a silent reintroduction in `webtools`.

## Verdict

**P0 fixes approved - no blocking findings in the reviewed delta.** H1, H2, M1,
M2, M3, and L4 are closed with tests that fail under mutation, and
`internal/buildtest` is sound for D29.

Phase sign-off remains blocked by one item outside this delta, unchanged from
the original review: **M4** - `CHANGELOG.md` `[Unreleased]` is still empty and
`docs/adr/` has no D26/DEV-1 or D27 records. Close M4 (and the SECURITY.md
residual list, which also resolves new finding 2) before declaring P0 done.
