# Multi-stage build (P4-01): the builder carries the Go toolchain, the final
# stage is scratch with only the two static binaries plus the CA bundle. go.mod
# declares `go 1.26.0`, so the base image is golang:1.26 - raise both together.
# The alpine variant is used because it is the same toolchain in a fraction of
# the download size; CGO is off, so the builder's libc never reaches the image.
#
# The builder runs on the build platform and cross-compiles to the target one,
# so the linux/arm64 leg of a multi-arch build is a native Go cross-compile
# instead of a full emulated toolchain.
FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS build

ARG TARGETOS
ARG TARGETARCH

# Build identity shown on the admin dashboard and in goatuin_build_info.
# The release workflow passes the tag and commit; plain builds keep the
# development defaults.
ARG VERSION=devel
ARG REVISION=

WORKDIR /src

# Dependencies first: the module layer stays cached when only source changes.
COPY go.mod go.sum ./
RUN go mod download

COPY . .

# CGO_ENABLED=0 gives fully static binaries (modernc.org/sqlite is pure Go), so
# scratch needs no libc. -trimpath keeps build paths out of the binary and
# -s -w keeps the image well under the 40 MB budget. The admin templates,
# static assets, and SQL migrations are embedded by the Go build, so no runtime
# files are needed beside the binaries. TARGETOS/TARGETARCH are set by BuildKit
# for a multi-arch build; a plain local build falls back to the builder's own
# platform.
RUN CGO_ENABLED=0 GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH:-$(go env GOARCH)} go build -trimpath -ldflags="-s -w -X main.version=${VERSION} -X main.revision=${REVISION}" -o /out/goatuin ./cmd/goatuin
RUN CGO_ENABLED=0 GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH:-$(go env GOARCH)} go build -trimpath -ldflags="-s -w" -o /out/healthcheck ./cmd/healthcheck

# /data is the SQLite directory (when the config sets db_path there, as the
# compose example does) and /etc/goatuin the config mount point. The final
# stage copies them with UID 65532 so a *fresh* named volume mounted at /data
# inherits that ownership (Docker copies the directory metadata into an empty
# named volume); an already-root-owned volume needs a one-time chown (see
# docker-compose.yml).
RUN mkdir -p /out/data /out/etc/goatuin && touch /out/data/.keep

FROM scratch

COPY --from=build /out/goatuin /goatuin
COPY --from=build /out/healthcheck /healthcheck

# Apache-2.0 redistribution requires the license text and NOTICE in the image.
COPY LICENSE NOTICE /usr/share/doc/goatuin/

# scratch ships no system roots, so HTTPS upstreams (OpenAI, OpenRouter, ...)
# would fail certificate verification. distroless/static - the spec's other
# allowed final stage - carries this bundle; local HTTP engines (Ollama) do not
# need it.
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=build --chown=65532:65532 /out/data /data
COPY --from=build --chown=65532:65532 /out/etc/goatuin /etc/goatuin

EXPOSE 8080

# Numeric UID:GID because scratch has no /etc/passwd for a name to resolve.
# 65532 is the conventional "nonroot" id (distroless).
USER 65532:65532

# The config is mounted at /etc/goatuin/config.toml; the SQLite database
# (db_path) lives under /data.
VOLUME ["/data"]

# scratch has no shell or curl, so the healthcheck is a static Go helper that
# GETs /healthz over loopback and exits 0 only on a 200.
HEALTHCHECK --interval=30s --timeout=5s --start-period=5s --retries=3 CMD ["/healthcheck"]

ENTRYPOINT ["/goatuin", "-config", "/etc/goatuin/config.toml"]
