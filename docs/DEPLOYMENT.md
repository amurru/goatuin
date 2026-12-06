# Deployment

Status: **not implemented (P4).** There is no container image, no compose file,
no GHCR image, and no release binary yet. There is also no live server: the P0
binary is a CLI scaffold plus `-dump-prompt`. This page records the planned
packaging and upgrade path; it does not describe artifacts that exist.

## What exists today

- `make build` produces `bin/goatuin` with `CGO_ENABLED=0`.
- `goatuin -dump-prompt <request.json>` renders the system prompt and
  turn-context block for a local request file.
- `goatuin -config <path>` parses the flag and exits with a clear "not
  implemented" message.

Do not deploy the P0 binary as a server; it does not listen.

## Planned release matrix (P4, D23)

- **Platforms**: linux `amd64` and `arm64` only for v1.
- **Artifacts**: `goatuin-linux-amd64`, `goatuin-linux-arm64`, and a
  `checksums.txt` with SHA-256 sums.
- **Images**: multi-arch linux images on GHCR (`amd64` + `arm64`).
- **No client artifacts.** darwin is deferred; windows is optional later.

## Planned container image (P4)

- Multi-stage build, `CGO_ENABLED=0`, no compiler in the final stage.
- Runs as a non-root user.
- Target image size under 40 MB.
- Default config path `/etc/goatuin/config.toml`, default DB path
  `/data/goatuin.db`, both overridable.
- Config mounted read-only; data volume for the SQLite file.
- Healthcheck against `/healthz`.

## Planned compose setup (P4)

- Mounts `./config.toml` and a data volume.
- Healthcheck wired to `/healthz`.
- Works with a local engine through `host.docker.internal` (an example that
  the DEV-2 endpoint policy permits: loopback and RFC1918 are allowed).
- No TLS termination in the image; terminate TLS at a proxy or load balancer.

## Planned upgrade path (P4)

- **Config**: `schema_version` (P1) gates forward compatibility. A file
  declaring a newer version than the binary supports fails validation with an
  upgrade message. Unknown v1 keys are ignored.
- **Database**: forward-only embedded migrations with a version table. There
  are no down migrations; a failed upgrade is fixed forward.
- **Reload**: SIGHUP applies live keys without dropping an in-flight turn.
  Restart-only keys (`port`, `db_path`, `admin.enabled`, `admin.prefix`) keep
  their old value until restart, with a logged warning and a dashboard
  indicator.
- **Release notes**: generated from the CHANGELOG's released section, not
  written by hand.

## Planned health behavior

- `/healthz` returns 200 while the process is alive.
- `/readyz` returns 200 when a config snapshot is loaded, at least one model
  resolves, and the store ping succeeds (when a store is configured). It
  returns 503 with a reason otherwise. The only reachable 503 on a serving
  process is a failed DB ping; invalid config fails at boot or is refused on
  reload.
- A 503 on `/readyz` does not stop CLI turns; the CLI path works without a
  store.

## Not implemented

Everything above except the local `make build` and `-dump-prompt`. See
`docs/CONFIG.md`, `docs/SECURITY.md`, and `docs/PROTOCOL.md` for the planned
behavior in those areas.
