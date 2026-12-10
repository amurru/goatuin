# P4 Fix Review

Reviewer: implementer. Verification of the P4 fixes against
`reviews/P4-code-review.md` (6 Medium + 13 Low). All verification executed
against the live tree; the image was rebuilt and re-checked.

## Commands run (executed)

- `gofmt -l .`, `go vet ./...`, `go test ./... -count=1`, `make lint` - all clean.
- `python3 -c "import yaml; ..."` on both workflows - parse.
- `docker compose config -q` - valid.
- `docker build` of the final Dockerfile via a cache-fed local copy (the module
  proxy resets on this network), then a container run: `/healthz` 200, the
  in-container `/healthcheck` exits 0, runtime UID/GID 65532 from
  `/proc/<pid>/status`, export scan shows no shell/toolchain and now includes
  `/usr/share/doc/goatuin/LICENSE` + `NOTICE`, 18.2 MB image, fresh named
  volume gets `/data` + the SQLite files as 65532.

## Per-finding verdicts

**M1 - Closed.** Compose publishes `127.0.0.1:8080:8080` only, with a comment
explaining that the example leaves `/api/cli` open. Pinned by
`TestComposeInvariants`.

**M2 - Closed (documented).** `Secure` is set only when goatuin itself
terminates TLS; `SecureCookies` exists as an option but is never wired from
config, so an operator cannot force it. `DEPLOYMENT.md` and `SECURITY.md` now
say exactly that and advise keeping the proxy-to-goatuin hop trusted. Adding a
config key is a config-surface change outside P4.

**M3 - Closed.** The release job is `needs: [binaries, image]`, so a tag
never publishes a partial artifact set.

**M4 - Closed.** The builder is `FROM --platform=$BUILDPLATFORM` with
`ARG TARGETOS TARGETARCH` and `GOOS`/`GOARCH` on both builds, so the arm64 leg
cross-compiles instead of emulating the toolchain. A plain local build falls
back to the builder's own platform.

**M5 - Closed (documented).** `DEPLOYMENT.md` and `ADMIN.md` state that the
read-only config mount means the editor cannot save in the container; edit on
the host and send SIGHUP.

**M6 - Closed.** All five doc status lines are P4 live (v1) and the README
subtitle no longer says the admin UI is "on the roadmap".

**L1 - Closed.** The `# syntax` frontend directive is dropped (nothing
BuildKit-only is used).

**L2 - Won't fix (recorded).** The base image tracks `golang:1.26-alpine`, the
same version as `go.mod`; digest pinning would hide toolchain security updates
and force manual bumps.

**L3 - Closed (documented).** `DEPLOYMENT.md` states the healthcheck assumes
port 8080 and must be overridden with the port.

**L4 - Closed.** The probe reads the full status line with a `bufio.Reader`;
`TestProbeFragmentedStatusLine` and `TestProbeTimeoutOnSilentServer` pin the
fragmentation and deadline paths.

**L5 - Won't fix (recorded).** Actions stay pinned to major tags (readable
diffs, Dependabot-updatable); SHA pinning is deferred.

**L6 - Closed.** The release-notes awk also stops at a Keep-a-Changelog link
definition (`^\[[^]]+\]:`).

**L7 - No change (deliberate).** The exact-string workflow pins are the
"matrix creep fails loudly" contract; the test comments say so.

**L8 - Closed.** The README checklist now also pins "transcribed upstream
sources", "bearer", "CSRF", "redacted", and "no open-by-default residual".

**L9 - Closed.** `internal/buildtest/container_test.go` pins the Dockerfile
invariants (scratch final stage, `USER 65532:65532`, healthcheck, entrypoint,
license copy, no shell in the final stage) and the compose invariants
(read-only config mount, data volume, loopback port, host-gateway).

**L10 - Closed.** The P4-04 entry moved under Added with the other P4 specs.

**L11 - Closed.** `LICENSE` and `NOTICE` are copied into the image and removed
from `.dockerignore`; the rebuilt image contains them under
`/usr/share/doc/goatuin/`.

**L12 - Closed.** `DEPLOYMENT.md` says the DB lives wherever `db_path` points,
that `/data` is the compose example's location, and that the store is disabled
without it; the Dockerfile comment matches.

**L13 - Closed.** GHCR tags are computed from `${GITHUB_REPOSITORY,,}`, so a
renamed (uppercase) repository cannot break the push; `workflow_test.go`
pins the expression.

## Residual notes

- M2's deeper fix (a `secure_cookies` config key) is deferred as a
  config-surface change; the behavior is documented accurately.
- The image rebuild used the cache-fed local Dockerfile copy because this
  machine's network to `proxy.golang.org` resets mid-download; the committed
  Dockerfile is the standard network build.
