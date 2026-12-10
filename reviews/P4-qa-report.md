# P4 QA report - Packaging and release

Date: 2026-12-11
Tree: `/home/amurru/Projects/goatuin` (P4 uncommitted: `Dockerfile`, `docker-compose.yml`,
`compose.config.example.toml`, `.dockerignore`, `.github/workflows/{ci,release}.yml`,
`cmd/healthcheck/`, `internal/buildtest/{container,docs,workflow}_test.go`, plus the doc edits)
DoD source: `docs/BLUEPRINT.md` "### P4 - Packaging and release" (line 1090) and the P4-01..P4-04
specs (lines 3488-3599).
Method: every checkbox was re-verified from the tree, the built image, or a live container run;
the P4-01/P4-02/P4-03/P4-04 claims in the CHANGELOG were not trusted.

## Verdict

| # | DoD item | Verdict |
|---|---|---|
| 1 | Docker image: static (`CGO_ENABLED=0`, no compiler in final stage), non-root, size < 40 MB | **PASS** (image verified; a fresh `docker build` is not verifiable in this environment - see limitation L1) |
| 2 | Compose: config mount + data volume, healthcheck on `/healthz`, `host.docker.internal` upstream | **PASS** |
| 3 | CI: test + vet + lint on PRs with a race job; release: linux amd64+arm64 only, sha256 checksums, GHCR multi-arch via buildx, no darwin/windows/client artifacts | **PASS** (workflow config; GitHub Actions execution not verifiable - L2) |
| 4 | README provability labels + security notes; CONFIG.md complete; NOTICE verified | **PASS** (minor stale-text defects D1-D3 in other docs, none DoD-blocking) |
| 5 | Documentation close: P4 CHANGELOG entries, DEPLOYMENT/COMPATIBILITY filled, six docs non-stub and linked, release notes from the CHANGELOG released section | **PASS** |
| 6 | Full Go gates: `gofmt -l .`, `go vet ./...`, `go test ./... -count=1`, `make lint` | **PASS** |

No DoD-blocking defect was found. Four documentation nits were found (D1-D4), all pre-existing or
adjacent text, described at the end; none was fixed.

## Evidence

### 1. Docker image (P4-01)

The image `goatuin:p4-01` was inspected, exported, and run. A fresh build was also attempted.

- **Size < 40 MB**: `docker inspect goatuin:p4-01 --format '{{.Size}}'` -> `18238362` bytes
  (18.2 MB). PASS.
- **Non-root**: `docker inspect ... --format '{{.Config.User}}'` -> `65532:65532`; a live run
  reports the same (`docker inspect qa-p4-run --format '{{.Config.User}}'` -> `65532:65532`).
  PASS.
- **Static / CGO off**: exported the rootfs (`docker export $(docker create goatuin:p4-01)`),
  then `file goatuin healthcheck` -> both `ELF 64-bit LSB executable, x86-64, ... statically
  linked, ... stripped`; `readelf -d goatuin` -> "There is no dynamic section in this file";
  `ldd goatuin` -> "not a dynamic executable". The Dockerfile sets `CGO_ENABLED=0` on both build
  lines (`Dockerfile:30-31`). PASS.
- **No compiler (or shell) in the final stage**: the export lists 26 entries and only
  `/goatuin` (15,769,762 B), `/healthcheck` (2,277,538 B), `/etc/ssl/certs/ca-certificates.crt`,
  `/usr/share/doc/goatuin/{LICENSE,NOTICE}`, `/data` (65532-owned, with `.keep`), `/etc/goatuin`,
  plus the runtime-injected `/dev`, `/etc/hostname`, `/etc/hosts`, `/proc`, `/sys`. No toolchain,
  no package manager, no `/bin/sh`. The final stage is `FROM scratch` (`Dockerfile:41`) with no
  `RUN`, matching `TestDockerfileInvariants`. PASS.
- **Runs with a mounted config and serves `/healthz`** (P4-01 acceptance):
  `docker run -d --name qa-p4-run -p 127.0.0.1:18080:8080 -v /tmp/opencode/p401/run-config.toml:/etc/goatuin/config.toml:ro -v qa-p4-data:/data goatuin:p4-01`
  then `curl http://127.0.0.1:18080/healthz` -> `ok` with HTTP 200. Cleaned up afterwards
  (`docker rm -f qa-p4-run`, `docker volume rm qa-p4-data`). PASS.
- **`docker build`**: `timeout 240 docker build -t goatuin:qa-p4-build .` reached
  `#8 [build 4/8] RUN go mod download` and stalled until the timeout canceled it
  (`ERROR: failed to build: failed to solve: Canceled: context canceled`, exit 124). This is the
  documented environment limitation (network to proxy.golang.org resets), not a product defect;
  no `goatuin:qa-p4-build` image was produced. The properties above were verified on the
  pre-built `goatuin:p4-01` instead.

### 2. Compose (P4-02)

- Wiring by inspection: `docker-compose.yml:51` mounts `./config.toml:/etc/goatuin/config.toml:ro`,
  `:52` mounts `goatuin-data:/data`, `:55-61` healthchecks `["CMD", "/healthcheck"]` (which GETs
  `/healthz`), `:53-54` maps `host.docker.internal:host-gateway`. `internal/buildtest`'s
  `TestComposeInvariants` also passes.
- `docker compose config --quiet` -> OK.
- Live run: copied `compose.config.example.toml` to `config.toml` with
  `endpoint = "http://host.docker.internal:11434/v1"`, then `docker compose up -d` (no
  `--build`, using the existing `goatuin:local` image) -> container `goatuin` reached
  `Up (healthy)`; `curl http://127.0.0.1:8080/healthz` -> `ok` (200);
  `docker inspect goatuin --format '{{json .State.Health.Status}}'` -> `"healthy"`.
- **`host.docker.internal` upstream works**: a fake OpenAI-compatible upstream (a tiny Go server,
  `/tmp/opencode/qa-p4/fakeupstream`, not in the repo) ran on host port 11434. A chat turn
  `curl -sN -X POST http://127.0.0.1:8080/api/cli/chat -H 'Content-Type: application/json' -d '{"messages":[{"role":"user","content":"hi"}]}'`
  streamed `status processing` / `status thinking` / `event: text data: {"content":"Hello from
  the fake upstream."}` / `event: done` with usage, and the upstream logged
  `/v1/chat/completions from 172.19.0.2:55824` - i.e. the container dialed the host through
  `host.docker.internal`.
- **DB lands in the volume**: `docker run --rm -v goatuin-data:/data redis:8-alpine ls -la /data`
  -> `goatuin.db`, `goatuin.db-shm`, `goatuin.db-wal` owned by `65532` (plus `.keep`).
- **SIGHUP reload** (P4-02 acceptance): `docker kill -s HUP goatuin` then the logs show
  `[server] configuration reloaded ... pending_restart_only:"none"`; the container stayed
  healthy.
- **Cleanup**: `docker compose down -v` removed the `goatuin` container, the `goatuin-data`
  volume and the `goatuin_default` network; `config.toml` was deleted (verified absent); the fake
  upstream was killed (port 11434 free again).
- Pre-existing leftovers from earlier P4 work that were in the environment before this run and
  were left untouched: containers `beautiful_goodall` (created from `goatuin:p4-01`),
  `great_shamir` (exited), and volumes `goatuin-p401-data`, `goatuin-test-data`,
  `goatuin_goatuin-data`.

### 3. CI and release workflows (P4-03)

- `.github/workflows/ci.yml`: triggers on `pull_request:` (all) and `push` to `main`; jobs
  `vet` (`go vet ./...`), `test` (`go test ./...`), `race`
  (`go test -race -count=1 ./internal/store/... ./internal/admin/...`), `lint` (`make lint`),
  `changelog` (`make check-changelog`), `build` (`CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build ./cmd/goatuin`).
- `.github/workflows/release.yml`: tag trigger `v*`; matrix with exactly
  `goarch: amd64` and `goarch: arm64` and `GOOS: linux`; `sha256sum goatuin-linux-* > checksums.txt`;
  buildx (`docker/setup-buildx-action@v3`) pushing
  `platforms: linux/amd64,linux/arm64`, `push: true`, to
  `ghcr.io/${GITHUB_REPOSITORY,,}:<version>` and `:latest`; release notes extracted with the
  awk block at `release.yml:128-140` (tested separately, item 5); release attaches only
  `goatuin-linux-amd64`, `goatuin-linux-arm64`, `checksums.txt`. No non-comment line names
  darwin or windows; there is no client binary (`cmd/` contains only `goatuin` and
  `healthcheck`).
- `go test ./internal/buildtest -count=1 -v`: all tests PASS, including
  `TestReleaseWorkflowMatrixPinned` and `TestCIWorkflowWiring`.
- Race detector locally green:
  `go test -race -count=1 ./internal/store/... ./internal/admin/...` -> exit 0
  (`internal/store` ok, `internal/store/sqlite` ok 13.8s, `internal/admin` ok 16.9s).
- Not verifiable here: actual GitHub Actions execution, the multi-arch buildx build, and the
  GHCR push (no runner and no arm64 build was executed; I verified the workflow configuration
  and the build tests only).

### 4. README, CONFIG.md, NOTICE (P4-04)

README (`README.md`) contains each required label/note, with line references:

- Parity statement: `:44-46` "proven equivalent to the *transcribed upstream sources* ... **not
  differentially tested against the running original**".
- Responses adapter: `:47-48` "*documented-shape conformance* (the reference has no such adapter
  and no captures exist)"; also `:122`, `:153`.
- Web tools: `:48-49` "*canned-fixture coverage* (live Brave/Firecrawl drift is out of scope)".
- `/metrics` gating with no open residual: `:180-182` "admin-session-gated by default: there is
  no open-by-default residual and no configuration caveat".
- Playground admin trust: `:190-191` "An admin session can edit the config and spend upstream
  tokens on any catalog model through the playground."
- SSRF boundary with DEV-2: `:186-189` "Endpoints are validated at config time and re-checked at
  dial time; link-local and cloud-metadata addresses are rejected while loopback and RFC1918
  stay allowed (D14, DEV-2)."
- Upstream error redaction: `:188-189` "Upstream error bodies are redacted before they reach the
  client."
- Memory ceiling + `max_tokens` advice: `:192-194` "A turn accumulates its full response text in
  memory - parity forbids capping it - so set a per-model `max_tokens` ...".
- 300s drain: `:194` "A disconnected turn drains for up to 300 seconds."
- 3.13 register pointer: `:174-175` "the full trust model, audit scope, and deviation register
  are in [`docs/SECURITY.md`]"; `docs/SECURITY.md:26-38` carries DEV-1..DEV-6 in full (DEV-1 is
  the hardened safety scanner).
- `go test ./internal/buildtest -run 'TestReadmeCarriesParityLabelsAndSecurityNotes'` PASS.

CONFIG.md: cross-checked every key the loader reads (`internal/config/load.go`, `validate.go`,
`reload.go`) against the tables - all 19 top-level keys and all 15 `[[models]]` keys are
documented with type/default/error text (`docs/CONFIG.md:44-88`). `prompt_fn` divergence:
`:52` and `:142-143`. Safety-hardening divergence: `:144-145` ("there is no opt-out key, ever").
16 MiB/400 body-limit divergence: `:59` and `:153-154` ("16 MiB with a 400 `invalid_request`
response, versus the reference's framework default of 8 MiB with 413").

NOTICE: `NOTICE:6-13` names `atuinsh/atuin-ai-core@v0.4.0` with the prompt/tool text and the
seven recorded fixture scenarios, and `NOTICE:15-17` names `atuinsh/atuin-ai` with the routing,
TOML shape and wire protocol; `:19` retains upstream copyright terms. `LICENSE` is Apache-2.0
(header verified), and both files are in the image at `/usr/share/doc/goatuin/`.

### 5. Documentation close (3.12)

- CHANGELOG `[Unreleased]` has an entry for each P4 spec: **P4-03** (`CHANGELOG.md:29`),
  **P4-01** (`:30`), **P4-02** (`:31`), **P4-04** (`:32`). `make check-changelog` passes.
- DEPLOYMENT.md is filled (183 lines): container image/GHCR (`:7-35`), docker run
  (`:37-81`), compose (`:83-110`), release binaries/checksums (`:112-125`), release procedure
  (`:127-143`), upgrade/migration (`:145-162`), health/readiness/operations (`:164-183`).
  COMPATIBILITY.md is filled (257 lines) with the pinned reference and the wire-protocol
  compatibility promise (`:13-43`) plus the provability labels and divergence tables.
- Six public docs non-stub and linked from README: `CONFIG.md` 164, `PROTOCOL.md` 785,
  `ADMIN.md` 326, `SECURITY.md` 467, `COMPATIBILITY.md` 257, `DEPLOYMENT.md` 183 lines;
  README links each at `README.md:198-209`; `TestPublicDocsCompleteAndLinked` PASS.
- Release notes from the CHANGELOG released section: ran the exact awk block from
  `release.yml:128-140` against a scratch changelog (`/tmp/opencode/qa-p4/scratch-CHANGELOG.md`).
  For tag `0.1.0` it produced exactly the `## [0.1.0]` section body (`### Added` ... `- a fix`),
  trimmed, stopping before `## [0.0.9]` and before the link definitions; for `0.0.9` it produced
  `- older release`; for a missing tag it produced empty output, which the workflow's
  `grep -q '[^[:space:]]'` guard turns into exit 1 with the "no released section" error.
- Negative changelog gate: removing `## [Unreleased]` from a copy and running
  `go run ./tools/check-changelog -file <copy>` -> `missing [Unreleased] section`, exit 1.

### 6. Go gates

Run from the repo root on go1.27.4:

- `gofmt -l .` -> empty output (exit 0).
- `go vet ./...` -> exit 0, no output.
- `go test ./... -count=1` -> exit 0; 37 packages `ok`, no `FAIL` (log
  `/tmp/opencode/go-test-full.log`).
- `make lint` -> exit 0 (check-changelog valid, check-exec and check-boundary tests pass,
  gofmt clean, vet clean).

## Defects and observations

None blocks the P4 DoD. Documentation defects found (not fixed, per instructions):

- **D1 (minor) - docs/SECURITY.md:345**: the capability table still says
  `Packaging, compose, images, release binaries | Not implemented | P4-01 to P4-03`, while the
  same page's status line (`docs/SECURITY.md:3`) says "P4 live (v1)". Stale P3-era row.
- **D2 (minor) - docs/COMPATIBILITY.md:10-11**: "Packaging is the remaining later phase and is
  labeled as such" contradicts `docs/COMPATIBILITY.md:3` "P4 live (v1)".
- **D3 (minor) - docs/CONFIG.md:51 and :83**: stale forward-looking text ("The live HTTP
  transport lands in P2-03; until then...", "until the Responses adapter lands in P2-01"), both
  long since implemented.
- **D4 (minor, pre-existing) - docs/SECURITY.md:26**: the register heading still says
  "(status at P1)"; and two paragraphs are duplicated verbatim: `:93-108` vs `:110-119`
  ("goatuin ... makes outbound requests only to") and `:155-156` vs `:158-159`
  ("`internal/webtools` applies two byte caps ...").

D1-D3 are adjacent to P4 status updates (the status lines were changed to "P4 live" without the
neighbouring text); D4 predates P4. All six docs still pass the non-stub/linked checks.

## Limitations

- **L1**: A fresh `docker build` cannot complete here because `go mod download` stalls on the
  network to proxy.golang.org (environment limitation stated by the spawning session; reproduced
  as a timeout). The image `goatuin:p4-01`, built from this Dockerfile beforehand, was inspected
  and run instead; every DoD image property was verified on it.
- **L2**: GitHub Actions cannot run locally. CI/release were verified by reading the workflows,
  by the `internal/buildtest` workflow tests, and by running the race job locally; the actual
  multi-arch buildx build, GHCR push, and GitHub release were not executed.
- **L3**: No Ollama was available; `host.docker.internal` upstream wiring was proven with a fake
  OpenAI-compatible upstream on the host, which exercises the same network path.
