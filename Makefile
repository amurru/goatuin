GO ?= go
BIN ?= bin/goatuin

.PHONY: build test lint check-changelog check-exec check-boundary

build:
	CGO_ENABLED=0 $(GO) build -trimpath -o $(BIN) ./cmd/goatuin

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
