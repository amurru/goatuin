package main

// SIGHUP reload tests (P3-08): the reloader is exercised directly (the signal
// loop is a thin Notify wrapper) against a real httpapi.Server and a scripted
// loopback upstream. net/http is allowed here because this is a _test.go file
// (blueprint 3.2 exemption).

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/amurru/goatuin/internal/admin"
	appconfig "github.com/amurru/goatuin/internal/config"
	"github.com/amurru/goatuin/internal/engine/driver"
	"github.com/amurru/goatuin/internal/httpapi"
	"github.com/amurru/goatuin/internal/instance"
	"github.com/amurru/goatuin/internal/observability"
	"github.com/amurru/goatuin/internal/store"
)

// syncBuffer is a goroutine-safe log sink: observer callbacks log from their
// own goroutines, so the reload tests must not race on a plain bytes.Buffer.
type syncBuffer struct {
	mu   sync.Mutex
	data bytes.Buffer
}

func (buffer *syncBuffer) Write(data []byte) (int, error) {
	buffer.mu.Lock()
	defer buffer.mu.Unlock()
	return buffer.data.Write(data)
}

func (buffer *syncBuffer) String() string {
	buffer.mu.Lock()
	defer buffer.mu.Unlock()
	return buffer.data.String()
}

// reloadFixture is one booted server plus its reloader and captured log.
type reloadFixture struct {
	path     string
	server   *httpapi.Server
	reloader *reloader
	logger   *observability.Logger
	logs     *syncBuffer
}

// reloadTOML renders a minimal validated config with extra top-level keys.
func reloadTOML(extra string) string {
	return "endpoint = \"http://127.0.0.1:11434/v1\"\n" + extra + "\n[[models]]\nalias = \"canned\"\nmodel = \"canned\"\n"
}

// newReloadFixture boots the full cmd-level stack around toml: the atomic
// snapshot source, the composed instance, the controller, and the reloader.
func newReloadFixture(t *testing.T, toml string) *reloadFixture {
	t.Helper()

	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte(toml), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	cfg, err := appconfig.Load(path)
	if err != nil {
		t.Fatalf("config.Load() error = %v", err)
	}

	logs := &syncBuffer{}
	logger, err := observability.New(observability.Config{
		Level:   "debug",
		Format:  observability.FormatJSON,
		Output:  logs,
		Secrets: secretValues(cfg),
	})
	if err != nil {
		t.Fatalf("observability.New() error = %v", err)
	}

	metrics := observability.NewMetrics(observability.MetricsOptions{Version: "test"})
	source := httpapi.NewAtomicSource(httpapi.Snapshot{
		Config:   cfg,
		Instance: instance.FromConfig(cfg, instanceOptions(logger, metrics)...),
	})
	runner := driver.New(nil,
		driver.WithTotalTimeout(10*time.Second),
		driver.WithInactivityTimeout(5*time.Second),
	)
	server, err := httpapi.New(httpapi.Options{
		SnapshotSource: source,
		Logger:         logger,
		Chat:           httpapi.NewController(runner, logger),
		Models:         httpapi.NewModels(),
	})
	if err != nil {
		t.Fatalf("httpapi.New() error = %v", err)
	}

	return &reloadFixture{
		path:   path,
		server: server,
		reloader: newReloader(path, server, logger, metrics, func(*appconfig.Config) []instance.Option {
			return instanceOptions(logger, metrics)
		}),
		logger: logger,
		logs:   logs,
	}
}

func (fixture *reloadFixture) rewrite(t *testing.T, toml string) {
	t.Helper()
	if err := os.WriteFile(fixture.path, []byte(toml), 0o600); err != nil {
		t.Fatalf("rewrite config: %v", err)
	}
}

// records decodes the captured JSON log lines.
func (fixture *reloadFixture) records(t *testing.T) []map[string]any {
	t.Helper()
	var records []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(fixture.logs.String()), "\n") {
		if line == "" {
			continue
		}
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("decode log line %q: %v", line, err)
		}
		records = append(records, record)
	}
	return records
}

// findRecord returns the first record whose key equals want, failing with the
// whole log otherwise.
func (fixture *reloadFixture) findRecord(t *testing.T, key, want string) map[string]any {
	t.Helper()
	for _, record := range fixture.records(t) {
		if value, ok := record[key].(string); ok && value == want {
			return record
		}
	}
	t.Fatalf("no log record with %s = %q; log:\n%s", key, want, fixture.logs.String())
	return nil
}

// TestReloadInvalidConfigKeepsServing: a bad file on SIGHUP leaves the running
// generation untouched, readyz stays green, and the exact validation message is
// logged.
func TestReloadInvalidConfigKeepsServing(t *testing.T) {
	fixture := newReloadFixture(t, reloadTOML(""))
	before := fixture.server.Current().Config

	fixture.rewrite(t, reloadTOML(`default_model = "nope"`))
	fixture.reloader.reload()

	if after := fixture.server.Current().Config; after != before {
		t.Fatal("a failed reload replaced the running configuration")
	}

	recorder := httptest.NewRecorder()
	fixture.server.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, httpapi.RouteReadyz, nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("GET /readyz after a failed reload = %d, want 200 (%q)", recorder.Code, recorder.Body.String())
	}

	fixture.findRecord(t, "error", `default_model "nope" does not match any [[models]] alias`)
}

// TestReloadRefusesPortAndAppliesNewModel is the P3-08 restart-only acceptance:
// old port kept, new model live, exact warning logged, pending key exposed.
func TestReloadRefusesPortAndAppliesNewModel(t *testing.T) {
	fixture := newReloadFixture(t, reloadTOML(""))

	fixture.rewrite(t, `port = 9090
endpoint = "http://127.0.0.1:11434/v1"

[[models]]
alias = "canned"
model = "canned"

[[models]]
alias = "extra"
model = "extra"
`)
	fixture.reloader.reload()

	current := fixture.server.Current().Config
	if current.Port != 8080 {
		t.Fatalf("Port = %d, want the running 8080", current.Port)
	}
	if _, ok := current.LookupModel("extra"); !ok {
		t.Fatal("the live model change was not applied")
	}
	if !reflect.DeepEqual(current.RestartOnlyChanged, []string{"port"}) {
		t.Fatalf("RestartOnlyChanged = %v, want [port] (the dashboard indicator's data)", current.RestartOnlyChanged)
	}

	fixture.findRecord(t, "msg", `restart-only key "port" changed but was not applied; restart required`)

	summary := fixture.findRecord(t, "msg", "[server] configuration reloaded")
	if got := summary["pending_restart_only"]; got != "port" {
		t.Fatalf("pending_restart_only = %#v, want port", got)
	}
	if got := summary["models_added"]; got != "extra" {
		t.Fatalf("models_added = %#v, want extra", got)
	}
}

// TestReloadPicksUpSecretEnv: an env secret set after boot resolves again on
// reload and the shared scrubber switches to the new value.
func TestReloadPicksUpSecretEnv(t *testing.T) {
	const envVar = "GOATUIN_TEST_SIGHUP_KEY"
	t.Setenv(envVar, "first-value")

	fixture := newReloadFixture(t, reloadTOML(`api_key = { env = "`+envVar+`" }`))

	t.Setenv(envVar, "second-value")
	fixture.reloader.reload()

	if got := fixture.server.Current().Config.APIKey.Value(); got != "second-value" {
		t.Fatalf("APIKey.Value() = %q, want the reloaded env value", got)
	}
	secrets := fixture.logger.Scrubber().Secrets()
	for _, secret := range secrets {
		if secret == "first-value" {
			t.Fatalf("scrubber still holds the stale secret: %v", secrets)
		}
	}
	var found bool
	for _, secret := range secrets {
		if secret == "second-value" {
			found = true
		}
	}
	if !found {
		t.Fatalf("scrubber secrets = %v, want the reloaded value", secrets)
	}
}

// slowUpstream is a scripted OpenAI-compatible upstream whose first request
// streams one chunk, then blocks until released: the reload lands mid-turn.
type slowUpstream struct {
	server  *httptest.Server
	started chan struct{}
	release chan struct{}

	mu     sync.Mutex
	models []string
}

func newSlowUpstream(t *testing.T) *slowUpstream {
	t.Helper()
	upstream := &slowUpstream{
		started: make(chan struct{}),
		release: make(chan struct{}),
	}
	upstream.server = httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		body, err := io.ReadAll(request.Body)
		if err != nil {
			http.Error(writer, "read error", http.StatusInternalServerError)
			return
		}
		var payload struct {
			Model string `json:"model"`
		}
		_ = json.Unmarshal(body, &payload)

		upstream.mu.Lock()
		upstream.models = append(upstream.models, payload.Model)
		index := len(upstream.models)
		upstream.mu.Unlock()

		writer.Header().Set("Content-Type", "text/event-stream")
		writer.WriteHeader(http.StatusOK)
		flusher, ok := writer.(http.Flusher)
		if !ok {
			t.Error("upstream response writer is not a flusher")
			return
		}
		_, _ = fmt.Fprint(writer, "data: {\"choices\":[{\"delta\":{\"content\":\"Hello\"}}]}\n\n")
		flusher.Flush()

		if index == 1 {
			close(upstream.started)
			<-upstream.release
		}

		_, _ = fmt.Fprint(writer, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":1,\"completion_tokens\":1,\"total_tokens\":2}}\n\n")
		_, _ = fmt.Fprint(writer, "data: [DONE]\n\n")
		flusher.Flush()
	}))
	t.Cleanup(upstream.server.Close)
	return upstream
}

func (upstream *slowUpstream) endpoint() string { return upstream.server.URL + "/v1" }

func (upstream *slowUpstream) capturedModels() []string {
	upstream.mu.Lock()
	defer upstream.mu.Unlock()
	return append([]string(nil), upstream.models...)
}

// TestReloadMidTurnKeepsOldModelAndNextRequestUsesNewModel is the P3-08 slow
// upstream acceptance: the in-flight turn finishes on its captured generation
// (old upstream model), the next request uses the reloaded one.
func TestReloadMidTurnKeepsOldModelAndNextRequestUsesNewModel(t *testing.T) {
	upstream := newSlowUpstream(t)
	oldTOML := fmt.Sprintf(`endpoint = %q

[[models]]
alias = "canned"
model = "old-model"
timeout_seconds = 5
retries = 0
`, upstream.endpoint())
	newTOML := fmt.Sprintf(`endpoint = %q
default_model = "next"

[[models]]
alias = "canned"
model = "old-model"
timeout_seconds = 5
retries = 0

[[models]]
alias = "next"
model = "new-model"
timeout_seconds = 5
retries = 0
`, upstream.endpoint())

	fixture := newReloadFixture(t, oldTOML)
	app := httptest.NewServer(fixture.server.Handler())
	t.Cleanup(app.Close)

	const chatBody = `{"messages":[{"role":"user","content":"hi"}]}`
	type chatResult struct {
		status int
		body   string
		err    error
	}
	chat := func() chan chatResult {
		result := make(chan chatResult, 1)
		go func() {
			response, err := http.Post(app.URL+httpapi.RouteChat, "application/json", strings.NewReader(chatBody))
			if err != nil {
				result <- chatResult{err: err}
				return
			}
			defer func() { _ = response.Body.Close() }()
			body, readErr := io.ReadAll(response.Body)
			result <- chatResult{status: response.StatusCode, body: string(body), err: readErr}
		}()
		return result
	}

	inFlight := chat()
	<-upstream.started

	fixture.rewrite(t, newTOML)
	fixture.reloader.reload()
	close(upstream.release)

	first := <-inFlight
	if first.err != nil {
		t.Fatalf("in-flight chat error = %v", first.err)
	}
	if first.status != http.StatusOK {
		t.Fatalf("in-flight chat status = %d, want 200", first.status)
	}
	if strings.Contains(first.body, "event: error") {
		t.Fatalf("in-flight turn failed: %q", first.body)
	}
	if !strings.Contains(first.body, "event: done") {
		t.Fatalf("in-flight turn did not complete: %q", first.body)
	}

	second := <-chat()
	if second.err != nil {
		t.Fatalf("next chat error = %v", second.err)
	}
	if !strings.Contains(second.body, "event: done") {
		t.Fatalf("next turn did not complete: %q", second.body)
	}

	models := upstream.capturedModels()
	if len(models) != 2 {
		t.Fatalf("upstream requests = %v, want exactly 2", models)
	}
	if models[0] != "old-model" {
		t.Fatalf("in-flight turn used %q, want the captured old-model", models[0])
	}
	if models[1] != "new-model" {
		t.Fatalf("next request used %q, want the reloaded new-model", models[1])
	}
}

// TestReloadAppliesSessionTTL: admin.session_ttl_hours is live (D22) - the
// reload hook updates the session manager - and a failed reload changes
// nothing.
func TestReloadAppliesSessionTTL(t *testing.T) {
	fixture := newReloadFixture(t, reloadTOML(""))

	adminApp, err := admin.NewApp(admin.AppOptions{
		Store:      store.NewNoop(),
		SessionTTL: time.Hour,
	})
	if err != nil {
		t.Fatalf("admin.NewApp() error = %v", err)
	}
	fixture.reloader.onApplied = func(next *appconfig.Config) {
		adminApp.SetSessionTTL(time.Duration(next.Admin.SessionTTLHours) * time.Hour)
	}

	fixture.rewrite(t, reloadTOML("[admin]\nsession_ttl_hours = 2"))
	if _, err := fixture.reloader.reload(); err != nil {
		t.Fatalf("reload() error = %v", err)
	}
	if got := adminApp.SessionTTL(); got != 2*time.Hour {
		t.Fatalf("SessionTTL() after reload = %v, want 2h", got)
	}

	// Invalid config: the running TTL stays.
	fixture.rewrite(t, reloadTOML("default_model = \"nope\"\n[admin]\nsession_ttl_hours = 3"))
	if _, err := fixture.reloader.reload(); err == nil {
		t.Fatal("reload() of an invalid config succeeded")
	}
	if got := adminApp.SessionTTL(); got != 2*time.Hour {
		t.Fatalf("SessionTTL() after a failed reload = %v, want the running 2h", got)
	}
}

// TestReloadLogFormatWarnsAndReportsPending: format cannot be switched on the
// boot handler, so the exact warning is logged, the key is pending-restart, and
// it is never reported as a live change (M4).
func TestReloadLogFormatWarnsAndReportsPending(t *testing.T) {
	fixture := newReloadFixture(t, reloadTOML(""))

	fixture.rewrite(t, reloadTOML("[log]\nformat = \"text\""))
	if _, err := fixture.reloader.reload(); err != nil {
		t.Fatalf("reload() error = %v", err)
	}

	fixture.findRecord(t, "msg", "[server] log format changed but was not applied; restart required")
	summary := fixture.findRecord(t, "msg", "[server] configuration reloaded")
	if got := summary["pending_restart_only"]; got != "log.format" {
		t.Fatalf("pending_restart_only = %#v, want log.format", got)
	}
	if got := summary["live_changes"]; got != "none" {
		t.Fatalf("live_changes = %#v, want none (format is not live)", got)
	}
	if current := fixture.server.Current().Config; current.Log.Format != "json" {
		t.Fatalf("running Log.Format = %q, want the boot json", current.Log.Format)
	}
}

// TestReloadFailureLeavesLiveStateUntouched: when Apply fails, the "keeping the
// running configuration" message must be true - the scrubber and session TTL
// were not mutated first (L11).
func TestReloadFailureLeavesLiveStateUntouched(t *testing.T) {
	const envVar = "GOATUIN_TEST_RELOAD_ORDER_KEY"
	t.Setenv(envVar, "first-value")

	path := filepath.Join(t.TempDir(), "config.toml")
	write := func(extra string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(reloadTOML(extra)), 0o600); err != nil {
			t.Fatalf("write config: %v", err)
		}
	}
	write(`api_key = { env = "` + envVar + `" }`)
	cfg, err := appconfig.Load(path)
	if err != nil {
		t.Fatalf("config.Load() error = %v", err)
	}

	logs := &syncBuffer{}
	logger, err := observability.New(observability.Config{
		Level: "debug", Format: observability.FormatJSON, Output: logs, Secrets: secretValues(cfg),
	})
	if err != nil {
		t.Fatalf("observability.New() error = %v", err)
	}
	metrics := observability.NewMetrics(observability.MetricsOptions{Version: "test"})
	// A static source cannot be swapped: Apply always fails after the new
	// config validated.
	source := httpapi.NewStaticSource(httpapi.Snapshot{
		Config:   cfg,
		Instance: instance.FromConfig(cfg, instanceOptions(logger, metrics)...),
	})
	server, err := httpapi.New(httpapi.Options{SnapshotSource: source, Logger: logger})
	if err != nil {
		t.Fatalf("httpapi.New() error = %v", err)
	}
	adminApp, err := admin.NewApp(admin.AppOptions{Store: store.NewNoop(), SessionTTL: time.Hour})
	if err != nil {
		t.Fatalf("admin.NewApp() error = %v", err)
	}
	hotReload := newReloader(path, server, logger, metrics, func(*appconfig.Config) []instance.Option {
		return instanceOptions(logger, metrics)
	})
	hotReload.onApplied = func(next *appconfig.Config) {
		adminApp.SetSessionTTL(time.Duration(next.Admin.SessionTTLHours) * time.Hour)
	}

	t.Setenv(envVar, "second-value")
	write(`api_key = { env = "` + envVar + `" }
[admin]
session_ttl_hours = 2`)
	if _, err := hotReload.reload(); err == nil {
		t.Fatal("reload() over a static source succeeded")
	}

	for _, secret := range logger.Scrubber().Secrets() {
		if secret == "second-value" {
			t.Fatalf("scrubber was updated despite the failed Apply: %v", logger.Scrubber().Secrets())
		}
	}
	if got := adminApp.SessionTTL(); got != time.Hour {
		t.Fatalf("SessionTTL() after a failed Apply = %v, want the running 1h", got)
	}
}
