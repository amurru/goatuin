# Deployment

Status: **live (P4).** The Dockerfile, compose file, CI, and release pipeline
are implemented and tested. The image is a static scratch build of the
`goatuin` server; the `atuin-ai` shell agent ships as separate release
binaries, not in the image (ADR 0017).

## Container image

- **Registry**: `ghcr.io/amurru/goatuin`, tagged with the release version
  (`:0.1.0` style) and `:latest`. Multi-arch: `linux/amd64` and `linux/arm64`.
- **Contents**: only `/goatuin`, `/healthcheck`, the CA certificate bundle,
  `/data` (owned by the runtime user), and `/etc/goatuin`. No shell, no
  package manager, no toolchain - verified by an export scan, and the image
  is well under the 40 MB budget.
- **User**: numeric `65532:65532` (distroless "nonroot"; scratch has no
  `/etc/passwd`, so the id is numeric).
- **Paths**: config at `/etc/goatuin/config.toml` (the entrypoint passes
  `-config`); the SQLite database lives wherever `db_path` points - the
  compose example uses `/data/goatuin.db` - and `/data` is the writable
  volume for it. With no `db_path` the store is disabled (no persistence).
- **Healthcheck**: the image's `HEALTHCHECK` execs `/healthcheck`, a tiny
  static probe that GETs `/healthz` on `127.0.0.1:8080` and exits 0 only on
  200. It assumes the default port: if you change `port`, override the
  healthcheck (and the compose port mapping) or the container reports
  unhealthy.
- **Port**: 8080 (`EXPOSE`, and the example configs use it).

Build locally instead of pulling:

```sh
docker build -t goatuin .
```

The release image is built for both architectures by the tag workflow (see
below); a local `docker build` produces the host architecture only.

## Docker quickstart

Write a config (every key is documented in [`CONFIG.md`](CONFIG.md)); the
compose example [`compose.config.example.toml`](../compose.config.example.toml)
is a minimal valid file:

```sh
cp compose.config.example.toml config.toml
# edit endpoint/default_model for your engine
```

Run the server with the config mounted read-only and a named volume for the
database:

```sh
docker run -d --name goatuin \
  -p 8080:8080 \
  --add-host host.docker.internal:host-gateway \
  -v "$PWD/config.toml:/etc/goatuin/config.toml:ro" \
  -v goatuin-data:/data \
  ghcr.io/amurru/goatuin:latest
curl -s http://127.0.0.1:8080/healthz
```

`--add-host` is only needed when the upstream engine (for example Ollama)
runs on the host and the config uses `host.docker.internal`. Loopback and
RFC1918 upstreams are allowed by the endpoint policy; link-local and
cloud-metadata addresses are rejected (`DEV-2`, [`SECURITY.md`](SECURITY.md)).

Create the first admin user (the image has no shell, so exec the binary
directly; the password prompt reads a TTY or a piped line):

```sh
docker exec -it goatuin /goatuin admin adduser -db /data/goatuin.db -user admin
```

Reload a changed config without dropping in-flight turns:

```sh
docker kill -s HUP goatuin
```

The config is mounted read-only, so the **admin config editor cannot save**
in this setup - edit `config.toml` on the host and send SIGHUP (or mount it
writable if you want the editor's atomic save to work).

## Docker Compose quickstart

[`docker-compose.yml`](../docker-compose.yml) wires the service, the data
volume, `host.docker.internal`, and the healthcheck. The optional `ollama`
service sits behind a profile.

```sh
cp compose.config.example.toml config.toml   # then edit endpoint/default_model
docker compose up -d
curl -s http://127.0.0.1:8080/healthz
```

To deploy the **published image** instead of building (the file to copy to a
new host - it needs only this file and a config), use
[`docker-compose.ghcr.yml`](../docker-compose.ghcr.yml):

```sh
cp compose.config.example.toml config.toml   # then edit endpoint/default_model
docker compose -f docker-compose.ghcr.yml up -d
# pin a release: GOATUIN_VERSION=0.1.0 docker compose -f docker-compose.ghcr.yml up -d
```

Engine wiring, all documented in comments in both files:

- Ollama on the host: `endpoint = "http://host.docker.internal:11434/v1"`.
- Ollama in the compose network: `docker compose --profile ollama up -d` and
  `endpoint = "http://ollama:11434/v1"`.
- A hosted upstream: its URL plus `api_key` (inline, `{ env = ... }`, or
  `{ cmd = ... }`).

**Volume ownership.** A fresh named volume inherits the image's `/data`
ownership (65532), so the default path works. A volume that already exists
root-owned (created by `docker volume create`, an older image, or a restored
backup) makes the server fail to open the database. Fix it once:

```sh
docker run --rm -v goatuin-data:/data busybox chown -R 65532:65532 /data
```

## Release binaries

Every tag release attaches, for linux only (`D23`):

- `goatuin-linux-amd64`, `goatuin-linux-arm64` - static server binaries
  (`CGO_ENABLED=0`, `-trimpath`);
- `atuin-ai-linux-amd64`, `atuin-ai-linux-arm64` - the shell agent, built with
  the same flags and carrying the release version (ADR 0017);
- `checksums.txt` - SHA-256 for all four.

```sh
sha256sum -c checksums.txt
```

darwin is deferred and windows is optional later. The image contains only
the server; the client binaries are attached to the release.

## Release procedure

The full procedure is also at the top of
[`.github/workflows/release.yml`](../.github/workflows/release.yml):

1. Rename the `[Unreleased]` heading in [`CHANGELOG.md`](../CHANGELOG.md) to
   the release version and date (`## [0.1.0] - 2026-01-15`), leaving a fresh
   `[Unreleased]` section at the top. `make check-changelog` must pass.
2. Commit the changelog.
3. Tag that commit: `git tag v0.1.0`.
4. Push the tag: `git push origin v0.1.0`.

The tag workflow runs the tests, cross-compiles the two binaries, pushes the
multi-arch image to GHCR (version tag + `latest`), and creates the GitHub
release. The release notes are **generated from the CHANGELOG section that
matches the tag** - never hand-written - and the workflow fails with a clear
message when no released section exists for the tag.

## Upgrade and migration

- **Config**: `schema_version` is the only forward-compatibility gate. A file
  declaring a newer version than the binary supports fails with an upgrade
  message; unknown keys in a supported version are ignored, so an older binary
  tolerates a newer file's additions.
- **Database**: embedded, forward-only SQLite migrations tracked in a version
  table, applied at startup. There are no down migrations - a failed upgrade
  is fixed forward. Back up the database file (or the whole `/data` volume)
  before jumping versions.
- **Reload vs restart**: SIGHUP applies live keys without dropping an
  in-flight turn. `port`, `db_path`, `admin.enabled`, `admin.prefix`, and
  `[log] format` are restart-only: a changed value is refused with a logged
  warning, the old value keeps running, and the admin dashboard shows a
  restart-required indicator. Everything else - models, secrets, upstream,
  web tools, log level, inspector policy, session TTL - is live.
- **Image pinning**: `:latest` moves with each release; pin `:<version>` for
  reproducible deployments.

## Health, readiness, and operations

- `/healthz` returns 200 while the process is alive (the container
  healthcheck).
- `/readyz` returns 200 when a config snapshot is loaded, at least one model
  resolves, and - when a store is configured - the database ping succeeds. It
  returns 503 with a reason otherwise. On a serving process the only
  reachable 503 is a failed database ping; invalid config fails at boot or is
  refused on reload. A 503 on `/readyz` does not stop CLI turns, which work
  without a store.
- `/metrics` is Prometheus exposition, **admin-session-gated**: unauthenticated
  scrapes are redirected to the admin login. Scrape it with an admin session
  cookie or don't expose it.
- **No TLS in the image.** Terminate TLS at a proxy or load balancer in front
  of it. The admin session cookies are marked `Secure` only when goatuin
  itself terminates TLS; behind a proxy they are `HttpOnly` + `SameSite=Lax`
  but not `Secure`, so keep the proxy-to-goatuin hop on a trusted network
  (see [`SECURITY.md`](SECURITY.md)).
- **Logs** go to stdout as structured slog records with the shared credential
  scrubber; `docker logs` works as usual.
