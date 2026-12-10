package httpapi

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/amurru/goatuin/internal/config"
	"github.com/amurru/goatuin/internal/instance"
	"github.com/amurru/goatuin/internal/observability"
	"github.com/amurru/goatuin/internal/protocol/uuid"
)

const serverTestConfig = `
endpoint = "http://127.0.0.1:11434/v1"

[[models]]
alias = "canned"
model = "canned"
`

// serverTestConfigWith returns a config with extra top-level keys inserted
// before the [[models]] table (TOML keys after a table header belong to that
// table, so appending them would silently hide them in the model entry).
func serverTestConfigWith(extraTopLevel string) string {
	return "endpoint = \"http://127.0.0.1:11434/v1\"\n" + extraTopLevel + "\n[[models]]\nalias = \"canned\"\nmodel = \"canned\"\n"
}

func fixedNow() time.Time {
	return time.Date(2026, time.December, 4, 12, 0, 0, 0, time.UTC)
}

func mustSnapshot(t *testing.T, toml string) Snapshot {
	t.Helper()
	cfg, err := config.LoadBytes([]byte(toml))
	if err != nil {
		t.Fatalf("config.LoadBytes() error = %v", err)
	}
	return Snapshot{Config: cfg, Instance: instance.FromConfig(cfg)}
}

func mustLogger(t *testing.T) (*observability.Logger, *bytes.Buffer) {
	t.Helper()
	var buffer bytes.Buffer
	logger, err := observability.New(observability.Config{
		Level:  "debug",
		Format: observability.FormatText,
		Output: &buffer,
	})
	if err != nil {
		t.Fatalf("observability.New() error = %v", err)
	}
	return logger, &buffer
}

func discardLogger(t *testing.T) *observability.Logger {
	t.Helper()
	logger, err := observability.New(observability.Config{Output: io.Discard})
	if err != nil {
		t.Fatalf("observability.New() error = %v", err)
	}
	return logger
}

type chatHandlerFunc func(http.ResponseWriter, *http.Request, *Scope)

func (handler chatHandlerFunc) ServeChat(writer http.ResponseWriter, request *http.Request, scope *Scope) {
	handler(writer, request, scope)
}

type modelsHandlerFunc func(http.ResponseWriter, *http.Request, *Scope)

func (handler modelsHandlerFunc) ServeModels(writer http.ResponseWriter, request *http.Request, scope *Scope) {
	handler(writer, request, scope)
}

func perform(handler http.Handler, method, path, body string, headers map[string]string) *httptest.ResponseRecorder {
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	request := httptest.NewRequest(method, path, reader)
	for name, value := range headers {
		request.Header.Set(name, value)
	}
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	return recorder
}

func newTestServer(t *testing.T, source SnapshotSource, logger *observability.Logger, configure func(*Options)) *Server {
	t.Helper()
	if logger == nil {
		logger = discardLogger(t)
	}
	options := Options{
		SnapshotSource: source,
		Logger:         logger,
		Now:            fixedNow,
	}
	if configure != nil {
		configure(&options)
	}
	server, err := New(options)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	return server
}

// TestUnknownAndWrongMethodRoutesReturn404 pins D4: wrong-method hits on known
// paths and unknown paths all render the same 404 JSON, never Go's automatic
// 405 and never an Allow header.
func TestUnknownAndWrongMethodRoutesReturn404(t *testing.T) {
	const wantBody = `{"error":"not_found","message":"No such route"}`

	cases := []struct {
		method string
		path   string
	}{
		{http.MethodGet, RouteChat},
		{http.MethodPost, RouteModels},
		{http.MethodPost, RouteHealthz},
		{http.MethodDelete, RouteReadyz},
		{http.MethodGet, "/does-not-exist"},
		{http.MethodGet, "/api/cli/chat/extra"},
		{http.MethodPost, RouteMetrics},
	}

	source := NewStaticSource(mustSnapshot(t, serverTestConfig))
	server := newTestServer(t, source, nil, func(options *Options) {
		options.Chat = chatHandlerFunc(func(writer http.ResponseWriter, _ *http.Request, _ *Scope) {
			t.Error("chat handler ran for a wrong-method request")
			writer.WriteHeader(http.StatusOK)
		})
		options.Models = modelsHandlerFunc(func(writer http.ResponseWriter, _ *http.Request, _ *Scope) {
			t.Error("models handler ran for a wrong-method request")
			writer.WriteHeader(http.StatusOK)
		})
	})

	for _, testCase := range cases {
		t.Run(testCase.method+" "+testCase.path, func(t *testing.T) {
			recorder := perform(server, testCase.method, testCase.path, "", nil)
			if recorder.Code != http.StatusNotFound {
				t.Fatalf("status = %d, want %d", recorder.Code, http.StatusNotFound)
			}
			if body := recorder.Body.String(); body != wantBody {
				t.Fatalf("body = %q, want %q", body, wantBody)
			}
			if allow := recorder.Header().Get("Allow"); allow != "" {
				t.Fatalf("Allow = %q, want no Allow header", allow)
			}
		})
	}
}

// TestRoutesDispatchToHandlers proves the method-specific patterns reach the
// injected handlers and the health routes reach the P1-10 probes.
func TestRoutesDispatchToHandlers(t *testing.T) {
	source := NewStaticSource(mustSnapshot(t, serverTestConfig))
	server := newTestServer(t, source, nil, func(options *Options) {
		options.Chat = chatHandlerFunc(func(writer http.ResponseWriter, _ *http.Request, scope *Scope) {
			if scope == nil {
				t.Error("chat handler received a nil scope")
			}
			writer.WriteHeader(http.StatusOK)
			_, _ = writer.Write([]byte("chat"))
		})
		options.Models = modelsHandlerFunc(func(writer http.ResponseWriter, _ *http.Request, scope *Scope) {
			if scope == nil {
				t.Error("models handler received a nil scope")
			}
			writer.WriteHeader(http.StatusOK)
			_, _ = writer.Write([]byte("models"))
		})
	})

	chat := perform(server, http.MethodPost, RouteChat, `{}`, nil)
	if chat.Code != http.StatusOK || chat.Body.String() != "chat" {
		t.Fatalf("POST %s = %d %q, want 200 chat", RouteChat, chat.Code, chat.Body.String())
	}

	models := perform(server, http.MethodGet, RouteModels, "", nil)
	if models.Code != http.StatusOK || models.Body.String() != "models" {
		t.Fatalf("GET %s = %d %q, want 200 models", RouteModels, models.Code, models.Body.String())
	}

	for _, path := range []string{RouteHealthz, RouteReadyz} {
		recorder := perform(server, http.MethodGet, path, "", nil)
		if recorder.Code != http.StatusOK {
			t.Fatalf("GET %s status = %d, want 200", path, recorder.Code)
		}
		if body := recorder.Body.String(); body != "ok" {
			t.Fatalf("GET %s body = %q, want ok", path, body)
		}
	}
}

// TestNilHandlersAnswer503 pins the internal-wiring response used until
// P1-04/P1-05 install the real handlers.
func TestNilHandlersAnswer503(t *testing.T) {
	const wantBody = `{"error":"unavailable","message":"Handler not configured"}`

	source := NewStaticSource(mustSnapshot(t, serverTestConfig))
	server := newTestServer(t, source, nil, nil)

	for _, request := range []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodPost, RouteChat, `{}`},
		{http.MethodGet, RouteModels, ""},
	} {
		recorder := perform(server, request.method, request.path, request.body, nil)
		if recorder.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s %s status = %d, want %d", request.method, request.path, recorder.Code, http.StatusServiceUnavailable)
		}
		if body := recorder.Body.String(); body != wantBody {
			t.Fatalf("%s %s body = %q, want %q", request.method, request.path, body, wantBody)
		}
	}
}

// TestRouteMetricsRequiresAdminSession pins blueprint 3.9: /metrics is mounted
// but unauthenticated scrapes are redirected to admin login (302), never 401
// and never an open 200. P3 replaces the deny-by-default checker.
func TestRouteMetricsRequiresAdminSession(t *testing.T) {
	if RouteMetrics != "/metrics" {
		t.Fatalf("RouteMetrics = %q, want /metrics", RouteMetrics)
	}
	source := NewStaticSource(mustSnapshot(t, serverTestConfig))
	server := newTestServer(t, source, nil, nil)
	recorder := perform(server, http.MethodGet, RouteMetrics, "", nil)
	if recorder.Code != http.StatusFound {
		t.Fatalf("GET /metrics status = %d, want %d", recorder.Code, http.StatusFound)
	}
	if location := recorder.Header().Get("Location"); location != "/admin/login" {
		t.Fatalf("Location = %q, want /admin/login", location)
	}
}

// TestServerWiresReadinessChecks proves Options.Readiness reaches the health
// handlers mounted inside the server shell.
func TestServerWiresReadinessChecks(t *testing.T) {
	source := NewStaticSource(mustSnapshot(t, serverTestConfig))
	server := newTestServer(t, source, nil, func(options *Options) {
		options.Readiness = []ReadinessCheck{{
			Reason: "db unreachable",
			Check: func(context.Context) error {
				return errors.New("ping failed")
			},
		}}
	})

	recorder := perform(server, http.MethodGet, RouteReadyz, "", nil)
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("GET /readyz status = %d, want 503", recorder.Code)
	}
	if body := recorder.Body.String(); body != "db unreachable" {
		t.Fatalf("GET /readyz body = %q, want %q", body, "db unreachable")
	}
}

func TestNewValidatesRequiredOptions(t *testing.T) {
	logger := discardLogger(t)
	source := NewStaticSource(mustSnapshot(t, serverTestConfig))

	if _, err := New(Options{Logger: logger}); err == nil {
		t.Fatal("New() with no SnapshotSource returned no error")
	}
	if _, err := New(Options{SnapshotSource: source}); err == nil {
		t.Fatal("New() with no Logger returned no error")
	}
}

// TestScopeCapturedOncePerRequest proves admission reads the source exactly
// once and every value the handler sees comes from that one snapshot.
func TestScopeCapturedOncePerRequest(t *testing.T) {
	first := mustSnapshot(t, serverTestConfig)
	first.Config.Port = 1111
	second := mustSnapshot(t, serverTestConfig)
	second.Config.Port = 2222

	source := &countingSource{snapshots: []Snapshot{first, second}}

	var got *Scope
	server := newTestServer(t, source, nil, func(options *Options) {
		options.Chat = chatHandlerFunc(func(writer http.ResponseWriter, _ *http.Request, scope *Scope) {
			got = scope
			writer.WriteHeader(http.StatusOK)
		})
	})

	recorder := perform(server, http.MethodPost, RouteChat, `{}`, nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", recorder.Code)
	}
	if got == nil {
		t.Fatal("chat handler did not receive a scope")
	}
	if got.Config == nil || got.Config.Port != 1111 {
		t.Fatalf("scope config = %+v, want the first snapshot (port 1111)", got.Config)
	}
	if got.Instance == nil {
		t.Fatal("scope instance is nil")
	}
	if calls := source.callCount(); calls != 1 {
		t.Fatalf("snapshot source calls = %d, want exactly 1", calls)
	}
}

// TestScopeValues pins the per-request derived values: a v7 trace id, the UA
// version, the UTC date, the injected clock, the decoded params, and context
// availability for downstream handlers.
func TestScopeValues(t *testing.T) {
	source := NewStaticSource(mustSnapshot(t, serverTestConfig))
	var got *Scope
	var contextScope *Scope

	server := newTestServer(t, source, nil, func(options *Options) {
		options.Chat = chatHandlerFunc(func(writer http.ResponseWriter, request *http.Request, scope *Scope) {
			got = scope
			contextScope, _ = ScopeFromContext(request.Context())
			writer.WriteHeader(http.StatusOK)
		})
	})

	body := `{"messages":[{"role":"user","content":"hi"}],"context":{"pwd":"/tmp"}}`
	recorder := perform(server, http.MethodPost, RouteChat, body, map[string]string{
		"User-Agent": "atuin/18.24.8 atuin-ai/0.4.0",
	})
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %q)", recorder.Code, recorder.Body.String())
	}
	if got == nil {
		t.Fatal("chat handler did not receive a scope")
	}
	if contextScope != got {
		t.Fatal("ScopeFromContext did not return the handler's scope")
	}
	if !isUUIDv7(got.TraceID) {
		t.Fatalf("TraceID = %q, want a UUIDv7", got.TraceID)
	}
	if got.AppVersion == nil || *got.AppVersion != "18.24.8" {
		t.Fatalf("AppVersion = %v, want 18.24.8", value(got.AppVersion))
	}
	if got.CurrentDate != "December 04, 2026" {
		t.Fatalf("CurrentDate = %q, want December 04, 2026", got.CurrentDate)
	}
	if !got.StartedAt.Equal(fixedNow()) {
		t.Fatalf("StartedAt = %v, want %v", got.StartedAt, fixedNow())
	}
	if got.Route != "POST "+RouteChat {
		t.Fatalf("Route = %q, want %q", got.Route, "POST "+RouteChat)
	}

	params, ok := got.Params.(map[string]any)
	if !ok {
		t.Fatalf("Params type = %T, want map[string]any", got.Params)
	}
	if _, ok := params["messages"]; !ok {
		t.Fatalf("Params = %#v, want messages", params)
	}
	contextParams, ok := params["context"].(map[string]any)
	if !ok || contextParams["pwd"] != "/tmp" {
		t.Fatalf("Params context = %#v, want pwd=/tmp", params["context"])
	}
}

func TestTraceIDsAreUniquePerRequest(t *testing.T) {
	source := NewStaticSource(mustSnapshot(t, serverTestConfig))
	traceIDs := make(chan string, 128)
	server := newTestServer(t, source, nil, func(options *Options) {
		options.Chat = chatHandlerFunc(func(writer http.ResponseWriter, _ *http.Request, scope *Scope) {
			traceIDs <- scope.TraceID
			writer.WriteHeader(http.StatusOK)
		})
	})

	const requests = 100
	seen := make(map[string]struct{}, requests)
	for index := 0; index < requests; index++ {
		recorder := perform(server, http.MethodPost, RouteChat, `{}`, nil)
		if recorder.Code != http.StatusOK {
			t.Fatalf("request %d status = %d, want 200", index, recorder.Code)
		}
		id := <-traceIDs
		if !isUUIDv7(id) {
			t.Fatalf("trace id %q is not a UUIDv7", id)
		}
		if _, exists := seen[id]; exists {
			t.Fatalf("trace id %q repeated", id)
		}
		seen[id] = struct{}{}
	}
}

// TestServerConcurrentRequests shares one server across goroutines; run with
// -race this exercises the per-request scope and status writer isolation.
func TestServerConcurrentRequests(t *testing.T) {
	source := NewStaticSource(mustSnapshot(t, serverTestConfig))
	traceIDs := make(chan string, 64)
	server := newTestServer(t, source, nil, func(options *Options) {
		options.Chat = chatHandlerFunc(func(writer http.ResponseWriter, _ *http.Request, scope *Scope) {
			traceIDs <- scope.TraceID
			writer.WriteHeader(http.StatusOK)
		})
	})

	const requests = 50
	var waitGroup sync.WaitGroup
	for index := 0; index < requests; index++ {
		waitGroup.Add(1)
		go func() {
			defer waitGroup.Done()
			recorder := perform(server, http.MethodPost, RouteChat, `{}`, nil)
			if recorder.Code != http.StatusOK {
				t.Errorf("concurrent status = %d, want 200", recorder.Code)
			}
		}()
	}
	waitGroup.Wait()
	close(traceIDs)

	seen := make(map[string]struct{}, requests)
	for id := range traceIDs {
		if !isUUIDv7(id) {
			t.Fatalf("concurrent trace id %q is not a UUIDv7", id)
		}
		if _, exists := seen[id]; exists {
			t.Fatalf("concurrent trace id %q repeated", id)
		}
		seen[id] = struct{}{}
	}
	if len(seen) != requests {
		t.Fatalf("unique trace ids = %d, want %d", len(seen), requests)
	}
}

type countingSource struct {
	mu        sync.Mutex
	calls     int
	snapshots []Snapshot
}

func (source *countingSource) Current() Snapshot {
	source.mu.Lock()
	defer source.mu.Unlock()
	index := source.calls
	if index >= len(source.snapshots) {
		index = len(source.snapshots) - 1
	}
	source.calls++
	return source.snapshots[index]
}

func (source *countingSource) callCount() int {
	source.mu.Lock()
	defer source.mu.Unlock()
	return source.calls
}

func isUUIDv7(id string) bool {
	if !uuid.Valid(id) {
		return false
	}
	if id[14] != '7' {
		return false
	}
	switch id[19] {
	case '8', '9', 'a', 'b', 'A', 'B':
		return true
	default:
		return false
	}
}
