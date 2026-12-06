package httpapi

import (
	"context"
	"io"
	"net/http"
	"strings"

	"github.com/amurru/goatuin/internal/config"
)

// Readiness reason phrases. These are the only strings /readyz renders on
// failure: they name the failure class, never its cause, so database DSNs,
// filesystem paths, and upstream detail cannot leak through the probe.
const (
	ReasonNoConfig  = "no config loaded"
	ReasonNoModel   = "no model resolves"
	ReasonDBFailure = "db unreachable"

	reasonUnavailable = "unavailable"
)

// ConfigSource supplies the active immutable configuration snapshot. It is
// implemented by *config.Holder (P1-01); the CLI server shell (P1-03) passes
// the same holder it serves requests from.
type ConfigSource interface {
	Current() *config.Config
}

// ReadinessCheck is one readiness probe. Reason is the stable, non-leaky phrase
// reported in the /readyz body when Check fails; the error itself is never
// written to the response. Check must honor ctx and is called on every probe.
type ReadinessCheck struct {
	Reason string
	Check  func(ctx context.Context) error
}

// Health serves the unauthenticated liveness (/healthz) and readiness
// (/readyz) probes. The value is immutable after construction, so it is safe
// for concurrent use.
type Health struct {
	source ConfigSource
	checks []ReadinessCheck
}

// NewHealth builds the health handlers. source supplies the "snapshot loaded"
// and "a model's backend options resolve" checks; extra probes run afterwards
// in order. When a store is configured (P3) the caller appends a check with
// Reason ReasonDBFailure, so adding the DB ping needs no handler change.
func NewHealth(source ConfigSource, extra ...ReadinessCheck) *Health {
	checks := make([]ReadinessCheck, len(extra))
	copy(checks, extra)
	return &Health{source: source, checks: checks}
}

// Liveness serves GET /healthz: 200 "ok" whenever the process is alive. It
// touches no dependency, so it reports liveness rather than readiness.
func (health *Health) Liveness(w http.ResponseWriter, _ *http.Request) {
	writePlain(w, http.StatusOK, "ok")
}

// Readiness serves GET /readyz: 200 "ok" when the config snapshot has at least
// one resolvable model backend and every registered probe passes; otherwise
// 503 with a newline-separated reason list. The body never includes probe
// errors. Invalid config cannot reach a serving process (boot fails, reloads
// are refused), so on a live server the reachable 503 trigger is a failing
// registered probe such as the store ping.
func (health *Health) Readiness(w http.ResponseWriter, request *http.Request) {
	reasons := health.readinessReasons(request.Context())
	if len(reasons) == 0 {
		writePlain(w, http.StatusOK, "ok")
		return
	}
	writePlain(w, http.StatusServiceUnavailable, strings.Join(reasons, "\n"))
}

// Mount registers both probes on mux with method-scoped patterns. P1-03 owns
// the surrounding mux, the wrong-method 404 fallbacks, and the auth wrapper;
// these routes are mounted outside the auth surface so they stay open.
func (health *Health) Mount(mux *http.ServeMux) {
	mux.HandleFunc("GET /healthz", health.Liveness)
	mux.HandleFunc("GET /readyz", health.Readiness)
}

func (health *Health) readinessReasons(ctx context.Context) []string {
	var reasons []string
	if reason := health.snapshotReason(); reason != "" {
		reasons = append(reasons, reason)
	}
	for _, check := range health.checks {
		if check.Check == nil {
			// A probe that cannot run must not report ready: fail closed.
			reasons = append(reasons, check.reason())
			continue
		}
		if err := check.Check(ctx); err != nil {
			reasons = append(reasons, check.reason())
		}
	}
	return reasons
}

// snapshotReason verifies the currently mounted configuration. A snapshot with
// at least one model whose endpoint options validated means P1-02 can build a
// backend for it: config loading runs openaiendpoint.NewOptions per model and
// refuses the snapshot otherwise.
func (health *Health) snapshotReason() string {
	if health == nil || health.source == nil {
		return ReasonNoConfig
	}
	snapshot := health.source.Current()
	if snapshot == nil {
		return ReasonNoConfig
	}
	for index := range snapshot.Models {
		model := &snapshot.Models[index]
		if model.ModelID != "" && model.Options.Scheme != "" && model.Options.Host != "" {
			return ""
		}
	}
	return ReasonNoModel
}

func (check ReadinessCheck) reason() string {
	if check.Reason == "" {
		return reasonUnavailable
	}
	return check.Reason
}

func writePlain(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}
