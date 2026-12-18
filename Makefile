GO ?= go
BIN ?= bin/goatuin
BIN_AI ?= bin/atuin-ai

# Build identity for the dashboard and /metrics. The release workflow injects
# the tag; local builds derive it from git so a real checkout never reports
# "devel" or a missing revision. Override with VERSION=... REVISION=...
VERSION ?= $(shell v=$$(git describe --tags --always --dirty 2>/dev/null); echo $${v:-devel} | sed 's/^v//')
REVISION ?= $(shell git rev-parse HEAD 2>/dev/null || echo -)
LDFLAGS ?= -X main.version=$(VERSION) -X main.revision=$(REVISION)
# The client's version lives in internal/client/cli, not main.
LDFLAGS_AI ?= -X github.com/amurru/goatuin/internal/client/cli.version=$(VERSION)

.PHONY: build build-client test lint check-changelog check-exec check-boundary

build:
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o $(BIN) ./cmd/goatuin

# The shell agent. Separate binary on purpose: its widgets invoke
# `atuin-ai inline --hook`, and the server binary must stay free of client
# dependencies (see docs/CLIENT-PORT-PLAN.md).
build-client:
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags "$(LDFLAGS_AI)" -o $(BIN_AI) ./cmd/atuin-ai

test:
	$(GO) test ./...

check-changelog:
	$(GO) run ./tools/check-changelog -file CHANGELOG.md

# D29/guardrail 3.14 (widened by P1-14): no package outside internal/config may
# import os/exec or use syscall.Exec / ForkExec / StartProcess / os.StartProcess
# via any alias, dot import, or function value. The fixture tests prove the
# negative cases; the same checks run under `go test ./...`.
check-exec:
	$(GO) test ./internal/buildtest -run '^TestExecutionConfinement' -count=1

# 3.2/P1-13: net/http may only be imported by the pinned HTTP-surface allowlist
# (tests exempt). The same test runs under `go test ./...`.
check-boundary:
	$(GO) test ./internal/buildtest -run '^TestHTTPBoundary$$' -count=1

lint: check-changelog check-exec check-boundary
	@unformatted="$$(gofmt -l .)"; if [ -n "$$unformatted" ]; then \
		echo "gofmt required for:"; echo "$$unformatted"; exit 1; \
	fi
	$(GO) vet ./...
