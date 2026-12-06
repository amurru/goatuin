package httpapi

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/amurru/goatuin/internal/config"
)

const healthTestConfig = `
endpoint = "http://127.0.0.1:11434/v1"

[[models]]
alias = "canned"
model = "canned"
`

func healthHolder(t *testing.T) *config.Holder {
	t.Helper()
	snapshot, err := config.LoadBytes([]byte(healthTestConfig))
	if err != nil {
		t.Fatalf("config.LoadBytes() error = %v", err)
	}
	return config.NewHolder(snapshot)
}

func serve(t *testing.T, handler http.Handler, method, path string, body string) *httptest.ResponseRecorder {
	t.Helper()
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(method, path, reader))
	return recorder
}

// TestHealthzAlwaysOK pins liveness: 200 "ok" with no dependencies touched.
// The config source panics if consulted, proving /healthz never reads it.
func TestHealthzAlwaysOK(t *testing.T) {
	health := NewHealth(panicSource{})

	recorder := serve(t, http.HandlerFunc(health.Liveness), http.MethodGet, "/healthz", "")

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusOK)
	}
	if body := recorder.Body.String(); body != "ok" {
		t.Fatalf("body = %q, want %q", body, "ok")
	}
	if got := recorder.Header().Get("Content-Type"); got != "text/plain; charset=utf-8" {
		t.Errorf("Content-Type = %q, want text/plain; charset=utf-8", got)
	}
}

func TestReadyzHealthyConfig(t *testing.T) {
	health := NewHealth(healthHolder(t))

	recorder := serve(t, http.HandlerFunc(health.Readiness), http.MethodGet, "/readyz", "")

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d (body %q)", recorder.Code, http.StatusOK, recorder.Body.String())
	}
	if body := recorder.Body.String(); body != "ok" {
		t.Fatalf("body = %q, want %q", body, "ok")
	}
}

func TestReadyzNoConfig(t *testing.T) {
	for name, source := range map[string]ConfigSource{
		"nil source":   nil,
		"empty holder": config.NewHolder(nil),
	} {
		t.Run(name, func(t *testing.T) {
			health := NewHealth(source)
			recorder := serve(t, http.HandlerFunc(health.Readiness), http.MethodGet, "/readyz", "")
			if recorder.Code != http.StatusServiceUnavailable {
				t.Fatalf("status = %d, want %d", recorder.Code, http.StatusServiceUnavailable)
			}
			if body := recorder.Body.String(); body != ReasonNoConfig {
				t.Fatalf("body = %q, want %q", body, ReasonNoConfig)
			}
		})
	}
}

func TestReadyzNoModelResolves(t *testing.T) {
	// A snapshot that reached the handler without a validated model backend
	// cannot happen through config.Load, but the probe must still fail closed.
	snapshot := &config.Config{Models: []config.Model{{Alias: "broken"}}}
	health := NewHealth(config.NewHolder(snapshot))

	recorder := serve(t, http.HandlerFunc(health.Readiness), http.MethodGet, "/readyz", "")

	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusServiceUnavailable)
	}
	if body := recorder.Body.String(); body != ReasonNoModel {
		t.Fatalf("body = %q, want %q", body, ReasonNoModel)
	}
}

// TestReadyzFlipsWithStubCheck is the acceptance flip: a fault-injected probe
// makes /readyz 503, and the same server returns 200 once the probe recovers.
// No handler rework is needed to add or clear a probe.
func TestReadyzFlipsWithStubCheck(t *testing.T) {
	var healthy atomic.Bool
	check := ReadinessCheck{
		Reason: ReasonDBFailure,
		Check: func(context.Context) error {
			if !healthy.Load() {
				return errors.New("ping: connection refused")
			}
			return nil
		},
	}
	health := NewHealth(healthHolder(t), check)
	handler := http.HandlerFunc(health.Readiness)

	down := serve(t, handler, http.MethodGet, "/readyz", "")
	if down.Code != http.StatusServiceUnavailable {
		t.Fatalf("down status = %d, want %d", down.Code, http.StatusServiceUnavailable)
	}
	if body := down.Body.String(); body != ReasonDBFailure {
		t.Fatalf("down body = %q, want %q", body, ReasonDBFailure)
	}

	healthy.Store(true)
	up := serve(t, handler, http.MethodGet, "/readyz", "")
	if up.Code != http.StatusOK {
		t.Fatalf("recovered status = %d, want %d", up.Code, http.StatusOK)
	}
	if body := up.Body.String(); body != "ok" {
		t.Fatalf("recovered body = %q, want %q", body, "ok")
	}
}

// TestReadyzDoesNotLeakProbeErrors pins the non-leaky contract: the rendered
// body is the stable reason phrase only, even when the probe error carries a
// DSN, credentials, and network detail.
func TestReadyzDoesNotLeakProbeErrors(t *testing.T) {
	secret := "postgres://operator:hunter2@10.0.0.5:5432/goatuin?sslmode=require"
	check := ReadinessCheck{
		Reason: ReasonDBFailure,
		Check: func(context.Context) error {
			return fmt.Errorf("ping %s: %w", secret, errors.New("i/o timeout"))
		},
	}
	health := NewHealth(healthHolder(t), check)

	recorder := serve(t, http.HandlerFunc(health.Readiness), http.MethodGet, "/readyz", "")

	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusServiceUnavailable)
	}
	body := recorder.Body.String()
	if body != ReasonDBFailure {
		t.Fatalf("body = %q, want exactly %q", body, ReasonDBFailure)
	}
	for _, leak := range []string{secret, "operator", "hunter2", "10.0.0.5", "i/o timeout", "postgres"} {
		if strings.Contains(body, leak) {
			t.Errorf("body leaked %q: %q", leak, body)
		}
	}
}

// TestReadyzReasonsInOrder pins the multi-reason body shape: one stable reason
// per failing check, in registration order, newline separated.
func TestReadyzReasonsInOrder(t *testing.T) {
	health := NewHealth(nil,
		ReadinessCheck{Reason: ReasonDBFailure, Check: func(context.Context) error { return errors.New("x") }},
		ReadinessCheck{Reason: "cache unavailable", Check: func(context.Context) error { return errors.New("y") }},
	)

	recorder := serve(t, http.HandlerFunc(health.Readiness), http.MethodGet, "/readyz", "")

	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusServiceUnavailable)
	}
	want := ReasonNoConfig + "\n" + ReasonDBFailure + "\ncache unavailable"
	if body := recorder.Body.String(); body != want {
		t.Fatalf("body = %q, want %q", body, want)
	}
}

// TestReadyzNilProbeFailsClosed makes a wiring mistake (a registered probe with
// no function) report not-ready instead of silently passing.
func TestReadyzNilProbeFailsClosed(t *testing.T) {
	health := NewHealth(healthHolder(t), ReadinessCheck{Reason: ReasonDBFailure})

	recorder := serve(t, http.HandlerFunc(health.Readiness), http.MethodGet, "/readyz", "")

	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusServiceUnavailable)
	}
	if body := recorder.Body.String(); body != ReasonDBFailure {
		t.Fatalf("body = %q, want %q", body, ReasonDBFailure)
	}
}

// TestReadyzCheckReceivesRequestContext proves probes get the request context
// so a hung dependency can be cancelled with the request.
func TestReadyzCheckReceivesRequestContext(t *testing.T) {
	type contextKey string
	const key contextKey = "probe"
	var seen any
	check := ReadinessCheck{
		Reason: ReasonDBFailure,
		Check: func(ctx context.Context) error {
			seen = ctx.Value(key)
			return nil
		},
	}
	health := NewHealth(healthHolder(t), check)

	request := httptest.NewRequest(http.MethodGet, "/readyz", nil)
	request = request.WithContext(context.WithValue(request.Context(), key, "value"))
	recorder := httptest.NewRecorder()
	health.Readiness(recorder, request)

	if seen != "value" {
		t.Fatalf("probe context value = %v, want %q", seen, "value")
	}
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusOK)
	}
}

// TestHealthEndpointsUnauthenticated mounts the probes exactly as P1-03 will
// and proves an absent, wrong, or unrelated Authorization header never changes
// the result: health and readiness are outside the auth surface.
func TestHealthEndpointsUnauthenticated(t *testing.T) {
	mux := http.NewServeMux()
	NewHealth(healthHolder(t)).Mount(mux)

	for _, path := range []string{"/healthz", "/readyz"} {
		for _, authorization := range []string{"", "Bearer wrong-token", "Basic dXNlcjpwYXNz"} {
			request := httptest.NewRequest(http.MethodGet, path, nil)
			if authorization != "" {
				request.Header.Set("Authorization", authorization)
			}
			recorder := httptest.NewRecorder()
			mux.ServeHTTP(recorder, request)

			if recorder.Code != http.StatusOK {
				t.Errorf("GET %s with Authorization %q = %d, want 200", path, authorization, recorder.Code)
			}
			if body := recorder.Body.String(); body != "ok" {
				t.Errorf("GET %s body = %q, want %q", path, body, "ok")
			}
		}
	}
}

// TestReadyzStalledProbeDoesNotBlockOtherRoutes mirrors the reachable
// acceptance asymmetry at the handler level: a stalled store probe makes
// /readyz 503 while an unrelated route still serves. The full concurrent CLI
// turn assertion lives in the P1-11 end-to-end suite.
func TestReadyzStalledProbeDoesNotBlockOtherRoutes(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	check := ReadinessCheck{
		Reason: ReasonDBFailure,
		Check: func(ctx context.Context) error {
			close(entered)
			select {
			case <-release:
				return errors.New("db still stalled")
			case <-ctx.Done():
				return ctx.Err()
			}
		},
	}
	health := NewHealth(healthHolder(t), check)
	mux := http.NewServeMux()
	health.Mount(mux)
	mux.HandleFunc("POST /api/cli/chat", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "turn")
	})

	readyCode := make(chan int, 1)
	go func() {
		recorder := httptest.NewRecorder()
		mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/readyz", nil))
		readyCode <- recorder.Code
	}()

	<-entered
	chat := serve(t, mux, http.MethodPost, "/api/cli/chat", "{}")
	if chat.Code != http.StatusOK {
		t.Fatalf("chat status = %d, want 200 while readyz is stalled", chat.Code)
	}

	close(release)
	if code := <-readyCode; code != http.StatusServiceUnavailable {
		t.Fatalf("readyz status = %d, want %d", code, http.StatusServiceUnavailable)
	}
}

type panicSource struct{}

func (panicSource) Current() *config.Config {
	panic("liveness must not read the config snapshot")
}
