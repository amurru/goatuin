package httpapi

// End-to-end integration suite over a scripted OpenAI-compatible upstream
// (blueprint P1-11). Every test here boots the real stack - config loader,
// instance composition, driver, controller, models handler, and HTTP server -
// against an httptest upstream and client. Only loopback sockets are used, so
// the suite runs without network access.
//
// The five reference mirror tests correspond to:
//   - TestE2EModelsEndpointByteExact
//   - TestE2EFullTextTurn
//   - TestE2EUpstreamErrorRedacts404
//   - TestE2EUnknownAliasFallsBackToDefault
//   - TestE2EWebTransportPreservesQueryAndStatus

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	appconfig "github.com/amurru/goatuin/internal/config"
	"github.com/amurru/goatuin/internal/engine/driver"
	webtransport "github.com/amurru/goatuin/internal/httpapi/transport"
	"github.com/amurru/goatuin/internal/instance"
	guarded "github.com/amurru/goatuin/internal/provider/transport"
	"github.com/amurru/goatuin/internal/webtools"
)

const e2eChatBody = `{"messages":[{"role":"user","content":"hi"}]}`

// e2eModelSpec is one [[models]] entry the config builder renders. Timeout and
// retry values are always explicit so every scenario controls its own budget.
type e2eModelSpec struct {
	Alias          string
	Name           string
	Description    string
	ModelID        string
	TimeoutSeconds int
	Retries        int
}

// e2eModels is the reference fixture: a canned model and a model the upstream
// 404s. The canned alias is first, so it is the catalog default.
func e2eModels(timeoutSeconds, retries int) []e2eModelSpec {
	return []e2eModelSpec{
		{
			Alias:          "canned",
			Name:           "Canned Model",
			Description:    "The fake upstream",
			ModelID:        "canned-model-v1",
			TimeoutSeconds: timeoutSeconds,
			Retries:        retries,
		},
		{
			Alias:          "missing",
			Name:           "Missing Model",
			Description:    "The upstream 404s this one",
			ModelID:        "missing-model",
			TimeoutSeconds: timeoutSeconds,
			Retries:        retries,
		},
	}
}

// e2eConfigTOML renders a minimal validated config. extraTopLevel lines must be
// top-level keys (auth_token, keepalive_seconds, ...) and are written before
// the first table header.
func e2eConfigTOML(endpoint string, extraTopLevel []string, models []e2eModelSpec) string {
	var builder strings.Builder
	fmt.Fprintf(&builder, "endpoint = %q\n", endpoint)
	for _, line := range extraTopLevel {
		builder.WriteString(line)
		builder.WriteByte('\n')
	}

	builder.WriteString("\n[request.body]\nspecial_param = true\n")
	for _, model := range models {
		builder.WriteString("\n[[models]]\n")
		fmt.Fprintf(&builder, "alias = %q\n", model.Alias)
		if model.Name != "" {
			fmt.Fprintf(&builder, "name = %q\n", model.Name)
		}
		if model.Description != "" {
			fmt.Fprintf(&builder, "description = %q\n", model.Description)
		}
		fmt.Fprintf(&builder, "model = %q\n", model.ModelID)
		fmt.Fprintf(&builder, "timeout_seconds = %d\n", model.TimeoutSeconds)
		fmt.Fprintf(&builder, "retries = %d\n", model.Retries)
	}
	return builder.String()
}

// e2eUpstreamRequest is one request the fake upstream received, recorded before
// the handler runs so the assertion sees exactly what the adapter sent.
type e2eUpstreamRequest struct {
	method   string
	path     string
	rawQuery string
	header   http.Header
	body     []byte
}

type e2eUpstreamHandler func(writer http.ResponseWriter, request *http.Request, body []byte)

type e2eUpstream struct {
	server *httptest.Server

	mu       sync.Mutex
	requests []e2eUpstreamRequest
}

func e2eNewUpstream(t *testing.T, handler e2eUpstreamHandler) *e2eUpstream {
	t.Helper()

	upstream := &e2eUpstream{}
	upstream.server = httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		body, err := io.ReadAll(request.Body)
		if err != nil {
			t.Errorf("read upstream request body: %v", err)
			http.Error(writer, "read error", http.StatusInternalServerError)
			return
		}
		upstream.record(e2eUpstreamRequest{
			method:   request.Method,
			path:     request.URL.Path,
			rawQuery: request.URL.RawQuery,
			header:   request.Header.Clone(),
			body:     body,
		})
		handler(writer, request, body)
	}))
	t.Cleanup(upstream.server.Close)
	return upstream
}

func (u *e2eUpstream) record(request e2eUpstreamRequest) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.requests = append(u.requests, request)
}

func (u *e2eUpstream) snapshot() []e2eUpstreamRequest {
	u.mu.Lock()
	defer u.mu.Unlock()
	requests := make([]e2eUpstreamRequest, len(u.requests))
	copy(requests, u.requests)
	return requests
}

func (u *e2eUpstream) count() int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return len(u.requests)
}

func (u *e2eUpstream) only(t *testing.T) e2eUpstreamRequest {
	t.Helper()
	requests := u.snapshot()
	if len(requests) != 1 {
		t.Fatalf("upstream requests = %d, want exactly 1", len(requests))
	}
	return requests[0]
}

func (u *e2eUpstream) endpoint() string {
	return u.server.URL + "/v1"
}

// endpointOn keeps the upstream's port but addresses the host by name, which
// is what forces the dial-time resolver to run.
func (u *e2eUpstream) endpointOn(t *testing.T, host string) string {
	t.Helper()
	parsed, err := url.Parse(u.server.URL)
	if err != nil {
		t.Fatalf("parse upstream URL: %v", err)
	}
	return "http://" + net.JoinHostPort(host, parsed.Port()) + "/v1"
}

// e2eStartStack builds the full serving stack around a validated config.
func e2eStartStack(t *testing.T, toml string, client *http.Client, options ...driver.Option) *e2eStack {
	t.Helper()

	cfg, err := appconfig.LoadBytes([]byte(toml))
	if err != nil {
		t.Fatalf("config.LoadBytes() error = %v", err)
	}

	logger := discardLogger(t)
	build := instance.FromConfig(cfg,
		instance.WithObserver(instance.ObserverFromLogger(logger)),
		instance.WithWebTransport(webtransport.New()),
	)

	driverOptions := []driver.Option{
		driver.WithTotalTimeout(10 * time.Second),
		driver.WithInactivityTimeout(5 * time.Second),
		driver.WithRetryBackoff(5*time.Millisecond, 5*time.Millisecond),
	}
	driverOptions = append(driverOptions, options...)
	runner := driver.New(client, driverOptions...)

	handler, err := New(Options{
		SnapshotSource: NewStaticSource(Snapshot{Config: cfg, Instance: build}),
		Logger:         logger,
		Now:            fixedNow,
		Chat:           NewController(runner, logger),
		Models:         NewModels(),
	})
	if err != nil {
		t.Fatalf("httpapi.New() error = %v", err)
	}

	server := httptest.NewServer(handler.Handler())
	t.Cleanup(server.Close)

	return &e2eStack{config: cfg, instance: build, handler: handler, server: server}
}

type e2eStack struct {
	config   *appconfig.Config
	instance *instance.Instance
	handler  *Server
	server   *httptest.Server
}

// e2eDo performs one request and reads the complete body.
func e2eDo(t *testing.T, method, target, body string, headers map[string]string) (*http.Response, string) {
	t.Helper()

	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	request, err := http.NewRequest(method, target, reader)
	if err != nil {
		t.Fatalf("http.NewRequest(%s %s) error = %v", method, target, err)
	}
	for name, value := range headers {
		request.Header.Set(name, value)
	}

	client := &http.Client{Timeout: 15 * time.Second}
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("%s %s error = %v", method, target, err)
	}
	defer func() { _ = response.Body.Close() }()

	data, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read %s %s body: %v", method, target, err)
	}
	return response, string(data)
}

func e2eChat(t *testing.T, stack *e2eStack, body string) (*http.Response, string) {
	t.Helper()
	return e2eDo(t, http.MethodPost, stack.server.URL+RouteChat, body, map[string]string{
		"Content-Type": "application/json",
	})
}

// --- SSE scripting helpers (the upstream side). -----------------------------

func e2eStartSSE(writer http.ResponseWriter) {
	writer.Header().Set("Content-Type", "text/event-stream")
	writer.WriteHeader(http.StatusOK)
	if flusher, ok := writer.(http.Flusher); ok {
		flusher.Flush()
	}
}

func e2eWriteSSE(t *testing.T, writer http.ResponseWriter, payloads ...string) {
	t.Helper()
	flusher, ok := writer.(http.Flusher)
	if !ok {
		t.Error("test response writer is not a flusher")
		return
	}
	for _, payload := range payloads {
		if _, err := fmt.Fprintf(writer, "data: %s\n\n", payload); err != nil {
			t.Errorf("write SSE payload: %v", err)
			return
		}
		flusher.Flush()
	}
}

// e2eCannedHandler streams the reference's canned completion.
func e2eCannedHandler(t *testing.T) e2eUpstreamHandler {
	return func(writer http.ResponseWriter, _ *http.Request, _ []byte) {
		e2eStartSSE(writer)
		e2eWriteCannedStream(t, writer)
	}
}

func e2eWriteCannedStream(t *testing.T, writer http.ResponseWriter) {
	t.Helper()
	e2eWriteSSE(t, writer,
		`{"choices":[{"delta":{"role":"assistant","content":"Hello"}}]}`,
		`{"choices":[{"delta":{"content":" from upstream"}}]}`,
		`{"choices":[{"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":7,"completion_tokens":3,"total_tokens":10}}`,
		`[DONE]`,
	)
}

// --- Assertion and synchronization helpers. ---------------------------------

func e2eAssertOrder(t *testing.T, body string, markers ...string) {
	t.Helper()
	previous := -1
	for _, marker := range markers {
		index := strings.Index(body, marker)
		if index < 0 {
			t.Fatalf("body missing %q; body = %q", marker, body)
		}
		if index <= previous {
			t.Fatalf("frame %q out of order; body = %q", marker, body)
		}
		previous = index
	}
}

func e2eWaitFor(t *testing.T, description string, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", description)
}

type e2eSyncBuffer struct {
	mu   sync.Mutex
	data strings.Builder
}

func (buffer *e2eSyncBuffer) Write(data []byte) (int, error) {
	buffer.mu.Lock()
	defer buffer.mu.Unlock()
	return buffer.data.Write(data)
}

func (buffer *e2eSyncBuffer) String() string {
	buffer.mu.Lock()
	defer buffer.mu.Unlock()
	return buffer.data.String()
}

// e2eResolver is the injectable DNS seam: every lookup returns fixed addresses.
type e2eResolver struct {
	addrs []netip.Addr

	mu      sync.Mutex
	lookups int
}

func (resolver *e2eResolver) LookupNetIP(context.Context, string, string) ([]netip.Addr, error) {
	resolver.mu.Lock()
	defer resolver.mu.Unlock()
	resolver.lookups++
	return append([]netip.Addr(nil), resolver.addrs...), nil
}

func (resolver *e2eResolver) count() int {
	resolver.mu.Lock()
	defer resolver.mu.Unlock()
	return resolver.lookups
}

// e2eRoundTripper records every outbound request URL. It proves a redirect was
// not followed even when the Location target is unreachable.
type e2eRoundTripper struct {
	base http.RoundTripper

	mu   sync.Mutex
	urls []string
}

func (transport *e2eRoundTripper) RoundTrip(request *http.Request) (*http.Response, error) {
	transport.mu.Lock()
	transport.urls = append(transport.urls, request.URL.String())
	transport.mu.Unlock()
	return transport.base.RoundTrip(request)
}

func (transport *e2eRoundTripper) snapshot() []string {
	transport.mu.Lock()
	defer transport.mu.Unlock()
	urls := make([]string, len(transport.urls))
	copy(urls, transport.urls)
	return urls
}

func e2eDecodeBody(t *testing.T, body []byte) map[string]any {
	t.Helper()
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("decode upstream request body %q: %v", body, err)
	}
	return payload
}

// --- The five reference mirror tests. ---------------------------------------

// TestE2EModelsEndpointByteExact mirrors "models endpoint serves the configured
// catalog": the full server renders the catalog with pinned key order and no
// trailing newline.
func TestE2EModelsEndpointByteExact(t *testing.T) {
	upstream := e2eNewUpstream(t, e2eCannedHandler(t))
	stack := e2eStartStack(t, e2eConfigTOML(upstream.endpoint(), nil, e2eModels(5, 2)), nil)

	response, body := e2eDo(t, http.MethodGet, stack.server.URL+RouteModels, "", nil)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", response.StatusCode)
	}
	if got := response.Header.Get("Content-Type"); got != "application/json" {
		t.Fatalf("content-type = %q, want application/json", got)
	}
	const want = `{"models":[{"alias":"canned","name":"Canned Model","description":"The fake upstream"},{"alias":"missing","name":"Missing Model","description":"The upstream 404s this one"}],"default":"canned"}`
	if body != want {
		t.Fatalf("body = %q, want %q", body, want)
	}
}

// TestE2EFullTextTurn mirrors "chat endpoint streams a full turn from the
// upstream" and its recorded-request assertions: frame order, done usage, the
// configured wire model, the extra body field, stream true, and no
// authorization header when none is configured.
func TestE2EFullTextTurn(t *testing.T) {
	upstream := e2eNewUpstream(t, e2eCannedHandler(t))
	stack := e2eStartStack(t, e2eConfigTOML(upstream.endpoint(), nil, e2eModels(5, 2)), nil)

	response, body := e2eChat(t, stack, e2eChatBody)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", response.StatusCode)
	}
	headers := response.Header
	if got := headers.Get("Content-Type"); got != "text/event-stream" {
		t.Fatalf("content-type = %q, want text/event-stream", got)
	}
	if got := headers.Get("Cache-Control"); got != "no-cache" {
		t.Fatalf("cache-control = %q, want no-cache", got)
	}
	if got := headers.Get("X-Accel-Buffering"); got != "no" {
		t.Fatalf("x-accel-buffering = %q, want no", got)
	}
	sessionID := headers.Get("x-atuin-ai-session-id")
	if sessionID == "" {
		t.Fatal("session header is empty")
	}

	e2eAssertOrder(t, body,
		"event: status\ndata: {\"state\":\"processing\"}\n\n",
		"event: status\ndata: {\"state\":\"thinking\"}\n\n",
		"event: text\ndata: {\"content\":\"Hello\"}\n\n",
		"event: text\ndata: {\"content\":\" from upstream\"}\n\n",
		"event: done\ndata: {\"session_id\":\""+sessionID+"\"",
	)
	for _, marker := range []string{`"input_tokens":7`, `"output_tokens":3`, `"total_tokens":10`} {
		if !strings.Contains(body, marker) {
			t.Fatalf("done frame missing %q; body = %q", marker, body)
		}
	}
	if strings.Contains(body, "event: error") {
		t.Fatalf("successful turn emitted an error frame; body = %q", body)
	}

	request := upstream.only(t)
	if request.method != http.MethodPost {
		t.Fatalf("upstream method = %q, want POST", request.method)
	}
	if request.path != "/v1/chat/completions" {
		t.Fatalf("upstream path = %q, want /v1/chat/completions", request.path)
	}
	payload := e2eDecodeBody(t, request.body)
	if got := payload["model"]; got != "canned-model-v1" {
		t.Fatalf("upstream model = %#v, want canned-model-v1", got)
	}
	if got := payload["special_param"]; got != true {
		t.Fatalf("upstream special_param = %#v, want true", got)
	}
	if got := payload["stream"]; got != true {
		t.Fatalf("upstream stream = %#v, want true", got)
	}
	if got := request.header.Get("Authorization"); got != "" {
		t.Fatalf("upstream authorization = %q, want absent", got)
	}
}

// TestE2EUpstreamErrorRedacts404 mirrors "an upstream HTTP error fails the turn
// fast with a generic error event": the Ollama-shaped 404 body and status stay
// operator-only.
func TestE2EUpstreamErrorRedacts404(t *testing.T) {
	upstream := e2eNewUpstream(t, func(writer http.ResponseWriter, _ *http.Request, _ []byte) {
		writer.Header().Set("Content-Type", "application/json")
		writer.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(writer, `{"error":{"message":"model \"missing-model\" not found, try pulling it first","type":"api_error"}}`)
	})
	stack := e2eStartStack(t, e2eConfigTOML(upstream.endpoint(), nil, e2eModels(5, 2)), nil)

	response, body := e2eChat(t, stack, `{"messages":[{"role":"user","content":"hi"}],"config":{"model":"missing"}}`)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200 (the SSE stream starts before the upstream failure)", response.StatusCode)
	}
	want := "event: error\ndata: {\"message\":\"LLM request failed, please retry\",\"code\":\"upstream_error\"}\n\n"
	if !strings.Contains(body, want) {
		t.Fatalf("body missing the fixed upstream error; body = %q", body)
	}
	for _, leak := range []string{"HTTP 404", "not found, try pulling it first", "missing-model", "api_error"} {
		if strings.Contains(body, leak) {
			t.Fatalf("upstream detail %q leaked into the SSE stream: %q", leak, body)
		}
	}
	if got := upstream.count(); got != 1 {
		t.Fatalf("upstream hits = %d, want 1 (404 is deterministic)", got)
	}
}

// TestE2EUnknownAliasFallsBackToDefault mirrors "unknown model alias is a 400":
// an unknown alias decays to the default alias and the turn still streams.
func TestE2EUnknownAliasFallsBackToDefault(t *testing.T) {
	upstream := e2eNewUpstream(t, e2eCannedHandler(t))
	stack := e2eStartStack(t, e2eConfigTOML(upstream.endpoint(), nil, e2eModels(5, 2)), nil)

	response, body := e2eChat(t, stack, `{"messages":[{"role":"user","content":"hi"}],"config":{"model":"nonexistent"}}`)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", response.StatusCode)
	}
	if strings.Contains(body, "event: error") {
		t.Fatalf("unknown alias degraded to an error; body = %q", body)
	}
	if !strings.Contains(body, "event: done") {
		t.Fatalf("body missing done frame; body = %q", body)
	}
	if !strings.Contains(body, `"content":"Hello"`) {
		t.Fatalf("body missing streamed text; body = %q", body)
	}

	payload := e2eDecodeBody(t, upstream.only(t).body)
	if got := payload["model"]; got != "canned-model-v1" {
		t.Fatalf("upstream model = %#v, want the default canned-model-v1", got)
	}
}

// TestE2EWebTransportPreservesQueryAndStatus mirrors "the engine's web transport
// preserves the response status": the production web-tool transport forwards the
// query string and returns the upstream's 418 and body unchanged.
func TestE2EWebTransportPreservesQueryAndStatus(t *testing.T) {
	upstream := e2eNewUpstream(t, func(writer http.ResponseWriter, request *http.Request, _ []byte) {
		if request.URL.Path != "/teapot" {
			http.NotFound(writer, request)
			return
		}
		writer.WriteHeader(http.StatusTeapot)
		_, _ = io.WriteString(writer, "short and stout q="+request.URL.Query().Get("q"))
	})

	response, err := webtransport.New()(context.Background(), webtools.HTTPRequest{
		Method:  webtools.Get,
		URL:     upstream.server.URL + "/teapot?q=steep",
		Timeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatalf("web transport error = %v", err)
	}
	if response.Status != http.StatusTeapot {
		t.Fatalf("status = %d, want 418", response.Status)
	}
	if response.Body != "short and stout q=steep" {
		t.Fatalf("body = %q, want %q", response.Body, "short and stout q=steep")
	}

	request := upstream.only(t)
	if request.path != "/teapot" {
		t.Fatalf("upstream path = %q, want /teapot", request.path)
	}
	if request.rawQuery != "q=steep" {
		t.Fatalf("upstream raw query = %q, want q=steep", request.rawQuery)
	}
}

// --- goatuin additions. -----------------------------------------------------

// TestE2EKeepaliveDuringSilentUpstream proves the production sink-driven
// keepalive reaches the wire while the upstream is silent, and the turn still
// completes normally afterwards.
func TestE2EKeepaliveDuringSilentUpstream(t *testing.T) {
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseUpstream := func() { releaseOnce.Do(func() { close(release) }) }
	defer releaseUpstream()

	upstream := e2eNewUpstream(t, func(writer http.ResponseWriter, request *http.Request, _ []byte) {
		e2eStartSSE(writer)
		select {
		case <-release:
		case <-request.Context().Done():
			return
		}
		e2eWriteCannedStream(t, writer)
	})
	// The cadence comes from the request's captured config (keepalive_seconds
	// = 1), i.e. the production path the reload also drives, not a driver
	// option override.
	stack := e2eStartStack(t, e2eConfigTOML(upstream.endpoint(), []string{"keepalive_seconds = 1"}, e2eModels(5, 2)), nil)

	request, err := http.NewRequest(http.MethodPost, stack.server.URL+RouteChat, strings.NewReader(e2eChatBody))
	if err != nil {
		t.Fatalf("http.NewRequest() error = %v", err)
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := (&http.Client{Timeout: 10 * time.Second}).Do(request)
	if err != nil {
		t.Fatalf("chat request error = %v", err)
	}
	defer func() { _ = response.Body.Close() }()

	var buffer e2eSyncBuffer
	readDone := make(chan error, 1)
	go func() {
		_, err := io.Copy(&buffer, response.Body)
		readDone <- err
	}()

	e2eWaitFor(t, "keepalive comment on the silent stream", func() bool {
		return strings.Contains(buffer.String(), driver.KeepaliveComment)
	})
	releaseUpstream()

	select {
	case err := <-readDone:
		if err != nil {
			t.Fatalf("read chat stream: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("turn did not finish after the upstream resumed")
	}

	body := buffer.String()
	e2eAssertOrder(t, body, driver.KeepaliveComment, `"content":"Hello"`, "event: done")
	if strings.Contains(body, "event: error") {
		t.Fatalf("keepalive turn emitted an error frame; body = %q", body)
	}
}

// TestE2ERetryRateLimitedThenSuccess proves a pre-stream 429 with Retry-After
// is retried and the successful attempt streams with no error frame.
func TestE2ERetryRateLimitedThenSuccess(t *testing.T) {
	var hits int32
	upstream := e2eNewUpstream(t, func(writer http.ResponseWriter, _ *http.Request, _ []byte) {
		if atomic.AddInt32(&hits, 1) == 1 {
			writer.Header().Set("Retry-After", "0")
			writer.Header().Set("Content-Type", "application/json")
			writer.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(writer, `{"error":"rate-limited-secret"}`)
			return
		}
		e2eStartSSE(writer)
		e2eWriteCannedStream(t, writer)
	})
	stack := e2eStartStack(t, e2eConfigTOML(upstream.endpoint(), nil, e2eModels(5, 2)), nil)

	response, body := e2eChat(t, stack, e2eChatBody)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", response.StatusCode)
	}
	if got := atomic.LoadInt32(&hits); got != 2 {
		t.Fatalf("upstream hits = %d, want 2", got)
	}
	if strings.Contains(body, "event: error") {
		t.Fatalf("retried rate limit surfaced an error; body = %q", body)
	}
	if !strings.Contains(body, `"content":" from upstream"`) || !strings.Contains(body, "event: done") {
		t.Fatalf("successful retry did not stream the completion; body = %q", body)
	}
}

// TestE2ERetryExhaustedUnavailable proves an exhausted 5xx budget surfaces the
// fixed llm_unavailable error after exactly retries+1 attempts.
func TestE2ERetryExhaustedUnavailable(t *testing.T) {
	var hits int32
	upstream := e2eNewUpstream(t, func(writer http.ResponseWriter, _ *http.Request, _ []byte) {
		atomic.AddInt32(&hits, 1)
		writer.Header().Set("Content-Type", "application/json")
		writer.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(writer, `{"error":"upstream-down-secret"}`)
	})
	stack := e2eStartStack(t, e2eConfigTOML(upstream.endpoint(), nil, e2eModels(5, 2)), nil)

	_, body := e2eChat(t, stack, e2eChatBody)
	if got := atomic.LoadInt32(&hits); got != 3 {
		t.Fatalf("upstream hits = %d, want 3 (budget 2 + first attempt)", got)
	}
	want := "event: error\ndata: {\"message\":\"LLM service temporarily unavailable\",\"code\":\"llm_unavailable\"}\n\n"
	if !strings.Contains(body, want) {
		t.Fatalf("body missing the fixed unavailable error; body = %q", body)
	}
}

// TestE2ERetryDisabledSingleAttempt proves retries = 0 makes exactly one
// attempt at the e2e layer.
func TestE2ERetryDisabledSingleAttempt(t *testing.T) {
	var hits int32
	upstream := e2eNewUpstream(t, func(writer http.ResponseWriter, _ *http.Request, _ []byte) {
		atomic.AddInt32(&hits, 1)
		writer.WriteHeader(http.StatusServiceUnavailable)
	})
	stack := e2eStartStack(t, e2eConfigTOML(upstream.endpoint(), nil, e2eModels(5, 0)), nil)

	response, body := e2eChat(t, stack, e2eChatBody)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", response.StatusCode)
	}
	if got := atomic.LoadInt32(&hits); got != 1 {
		t.Fatalf("upstream hits = %d, want 1 with retries = 0", got)
	}
	if !strings.Contains(body, `"code":"llm_unavailable"`) {
		t.Fatalf("body missing llm_unavailable; body = %q", body)
	}
}

// TestE2EMidStreamFailureNotRetried proves a failure after stream bytes reached
// the loop is terminal and never retried.
func TestE2EMidStreamFailureNotRetried(t *testing.T) {
	var hits int32
	upstream := e2eNewUpstream(t, func(writer http.ResponseWriter, _ *http.Request, _ []byte) {
		atomic.AddInt32(&hits, 1)
		e2eStartSSE(writer)
		e2eWriteSSE(t, writer, `{"choices":[{"delta":{"content":"partial"}}]}`)

		hijacker, ok := writer.(http.Hijacker)
		if !ok {
			t.Error("test response writer is not a hijacker")
			return
		}
		connection, _, err := hijacker.Hijack()
		if err != nil {
			t.Errorf("hijack upstream connection: %v", err)
			return
		}
		_ = connection.Close()
	})
	stack := e2eStartStack(t, e2eConfigTOML(upstream.endpoint(), nil, e2eModels(5, 2)), nil)

	_, body := e2eChat(t, stack, e2eChatBody)
	if got := atomic.LoadInt32(&hits); got != 1 {
		t.Fatalf("upstream hits = %d, want exactly 1 (mid-stream failures are terminal)", got)
	}
	if !strings.Contains(body, `"content":"partial"`) {
		t.Fatalf("body missing the partial text before the failure; body = %q", body)
	}
	if !strings.Contains(body, `"code":"upstream_error"`) {
		t.Fatalf("body missing upstream_error; body = %q", body)
	}
}

// TestE2EEgressGuardAllowsLocalhost proves the guarded client resolves a
// hostname at dial time, accepts the loopback answer, and completes the turn.
func TestE2EEgressGuardAllowsLocalhost(t *testing.T) {
	resolver := &e2eResolver{addrs: []netip.Addr{netip.MustParseAddr("127.0.0.1")}}
	upstream := e2eNewUpstream(t, e2eCannedHandler(t))
	stack := e2eStartStack(t, e2eConfigTOML(upstream.endpointOn(t, "localhost"), nil, e2eModels(5, 2)), guarded.NewClient(resolver))

	response, body := e2eChat(t, stack, e2eChatBody)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", response.StatusCode)
	}
	if strings.Contains(body, "event: error") {
		t.Fatalf("loopback upstream through localhost failed; body = %q", body)
	}
	if !strings.Contains(body, `"content":"Hello"`) || !strings.Contains(body, "event: done") {
		t.Fatalf("body missing the completed stream; body = %q", body)
	}
	if got := resolver.count(); got < 1 {
		t.Fatalf("resolver lookups = %d, want at least 1", got)
	}
	if got := upstream.count(); got != 1 {
		t.Fatalf("upstream hits = %d, want 1", got)
	}
}

// TestE2EEgressGuardRejectsMetadataAtDial proves a resolver that answers with a
// cloud-metadata address fails closed before any connection, and the client
// still sees the fixed upstream_error message.
func TestE2EEgressGuardRejectsMetadataAtDial(t *testing.T) {
	resolver := &e2eResolver{addrs: []netip.Addr{netip.MustParseAddr("169.254.169.254")}}
	upstream := e2eNewUpstream(t, e2eCannedHandler(t))
	stack := e2eStartStack(t, e2eConfigTOML(upstream.endpointOn(t, "localhost"), nil, e2eModels(5, 0)), guarded.NewClient(resolver))

	response, body := e2eChat(t, stack, e2eChatBody)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200 (the SSE stream starts before the dial)", response.StatusCode)
	}
	want := "event: error\ndata: {\"message\":\"LLM request failed, please retry\",\"code\":\"upstream_error\"}\n\n"
	if !strings.Contains(body, want) {
		t.Fatalf("body missing the fixed upstream_error; body = %q", body)
	}
	for _, leak := range []string{"169.254.169.254", "link-local", "Hello"} {
		if strings.Contains(body, leak) {
			t.Fatalf("guard detail %q leaked into the SSE stream: %q", leak, body)
		}
	}
	if got := upstream.count(); got != 0 {
		t.Fatalf("upstream hits = %d, want 0 (the dial must fail before any connection)", got)
	}
	if got := resolver.count(); got < 1 {
		t.Fatalf("resolver lookups = %d, want at least 1", got)
	}
}

// TestE2EEgressGuardDoesNotFollowRedirect proves a 302 toward cloud metadata is
// returned to the driver, not followed: exactly one outbound request happens.
func TestE2EEgressGuardDoesNotFollowRedirect(t *testing.T) {
	upstream := e2eNewUpstream(t, func(writer http.ResponseWriter, _ *http.Request, _ []byte) {
		writer.Header().Set("Location", "http://169.254.169.254/latest/meta-data/")
		writer.WriteHeader(http.StatusFound)
	})
	transport := &e2eRoundTripper{base: guarded.NewTransport(nil)}
	stack := e2eStartStack(t, e2eConfigTOML(upstream.endpoint(), nil, e2eModels(5, 0)), &http.Client{Transport: transport})

	_, body := e2eChat(t, stack, e2eChatBody)
	if !strings.Contains(body, `"code":"upstream_error"`) {
		t.Fatalf("body missing upstream_error; body = %q", body)
	}
	for _, leak := range []string{"169.254.169.254", "meta-data", "HTTP 302"} {
		if strings.Contains(body, leak) {
			t.Fatalf("redirect detail %q leaked into the SSE stream: %q", leak, body)
		}
	}
	if got := upstream.count(); got != 1 {
		t.Fatalf("upstream hits = %d, want 1 (redirect is not followed)", got)
	}
	urls := transport.snapshot()
	if len(urls) != 1 {
		t.Fatalf("outbound requests = %v, want exactly 1", urls)
	}
	if strings.Contains(urls[0], "169.254.169.254") {
		t.Fatalf("outbound request targeted metadata: %q", urls[0])
	}
	if !strings.HasPrefix(urls[0], upstream.server.URL) {
		t.Fatalf("outbound request = %q, want the configured upstream %q", urls[0], upstream.server.URL)
	}
}

// TestE2E404RouteShape pins D4 through the full server: unknown paths and
// wrong-method hits render the same 404 JSON with no Allow header.
func TestE2E404RouteShape(t *testing.T) {
	upstream := e2eNewUpstream(t, e2eCannedHandler(t))
	stack := e2eStartStack(t, e2eConfigTOML(upstream.endpoint(), nil, e2eModels(5, 2)), nil)

	const wantBody = `{"error":"not_found","message":"No such route"}`
	cases := []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/does-not-exist"},
		{http.MethodGet, RouteChat},
		{http.MethodPost, RouteModels},
		{http.MethodPost, RouteMetrics},
		{http.MethodPost, RouteHealthz},
	}
	for _, testCase := range cases {
		t.Run(testCase.method+" "+testCase.path, func(t *testing.T) {
			response, body := e2eDo(t, testCase.method, stack.server.URL+testCase.path, "", nil)
			if response.StatusCode != http.StatusNotFound {
				t.Fatalf("status = %d, want 404", response.StatusCode)
			}
			if body != wantBody {
				t.Fatalf("body = %q, want %q", body, wantBody)
			}
			if got := response.Header.Get("Content-Type"); got != "application/json" {
				t.Fatalf("content-type = %q, want application/json", got)
			}
			if got := response.Header.Get("Allow"); got != "" {
				t.Fatalf("allow = %q, want no Allow header", got)
			}
		})
	}
}

// TestE2EBearer401Shape pins the full-server bearer gate: missing and wrong
// tokens get the fixed 401 JSON, and the configured token still works.
func TestE2EBearer401Shape(t *testing.T) {
	upstream := e2eNewUpstream(t, e2eCannedHandler(t))
	stack := e2eStartStack(t, e2eConfigTOML(upstream.endpoint(), []string{`auth_token = "s3cret"`}, e2eModels(5, 2)), nil)

	const want401 = `{"error":"unauthorized","message":"Invalid or missing bearer token"}`

	unauthorized := []struct {
		name    string
		method  string
		path    string
		headers map[string]string
	}{
		{"chat without token", http.MethodPost, RouteChat, map[string]string{"Content-Type": "application/json"}},
		{"chat with wrong token", http.MethodPost, RouteChat, map[string]string{
			"Content-Type":  "application/json",
			"Authorization": "Bearer wrong",
		}},
		{"models without token", http.MethodGet, RouteModels, nil},
	}
	for _, testCase := range unauthorized {
		t.Run(testCase.name, func(t *testing.T) {
			response, body := e2eDo(t, testCase.method, stack.server.URL+testCase.path, e2eChatBody, testCase.headers)
			if response.StatusCode != http.StatusUnauthorized {
				t.Fatalf("status = %d, want 401", response.StatusCode)
			}
			if body != want401 {
				t.Fatalf("body = %q, want %q", body, want401)
			}
		})
	}

	response, body := e2eDo(t, http.MethodGet, stack.server.URL+RouteModels, "", map[string]string{
		"Authorization": "Bearer s3cret",
	})
	if response.StatusCode != http.StatusOK {
		t.Fatalf("authorized models status = %d, want 200", response.StatusCode)
	}
	if !strings.Contains(body, `"default":"canned"`) {
		t.Fatalf("authorized models body = %q, want the catalog", body)
	}
}

// TestE2ERetriedErrorDetailNeverLeaks proves a retried non-2xx status and body
// stay out of every SSE frame.
func TestE2ERetriedErrorDetailNeverLeaks(t *testing.T) {
	var hits int32
	upstream := e2eNewUpstream(t, func(writer http.ResponseWriter, _ *http.Request, _ []byte) {
		if atomic.AddInt32(&hits, 1) == 1 {
			writer.Header().Set("Content-Type", "application/json")
			writer.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(writer, `{"error":"retried-secret-body","detail":"internal-upstream-detail"}`)
			return
		}
		e2eStartSSE(writer)
		e2eWriteCannedStream(t, writer)
	})
	stack := e2eStartStack(t, e2eConfigTOML(upstream.endpoint(), nil, e2eModels(5, 2)), nil)

	_, body := e2eChat(t, stack, e2eChatBody)
	if got := atomic.LoadInt32(&hits); got != 2 {
		t.Fatalf("upstream hits = %d, want 2", got)
	}
	if !strings.Contains(body, "event: done") {
		t.Fatalf("body missing done frame; body = %q", body)
	}
	for _, leak := range []string{"HTTP 500", "Internal Server Error", "retried-secret-body", "internal-upstream-detail"} {
		if strings.Contains(body, leak) {
			t.Fatalf("retried detail %q leaked into the SSE stream: %q", leak, body)
		}
	}
}
