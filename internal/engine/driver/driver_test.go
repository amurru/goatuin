package driver

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/amurru/goatuin/internal/domain/usage"
	"github.com/amurru/goatuin/internal/engine/loop"
	"github.com/amurru/goatuin/internal/engine/turn"
	"github.com/amurru/goatuin/internal/instance"
	"github.com/amurru/goatuin/internal/protocol"
	"github.com/amurru/goatuin/internal/provider"
	"github.com/amurru/goatuin/internal/provider/openaiendpoint"
	"github.com/amurru/goatuin/internal/provider/transport"
)

// ---------------------------------------------------------------------
// Test doubles
// ---------------------------------------------------------------------

type wireEvent struct {
	kind  string
	value string
	usage usage.Usage
}

type fakeSink struct {
	mu        sync.Mutex
	events    []wireEvent
	hosts     []string
	lastWrite time.Time
}

func (s *fakeSink) add(kind, value string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, wireEvent{kind: kind, value: value})
	s.lastWrite = time.Now()
}

func (s *fakeSink) SendText(text string) { s.add("text", text) }

func (s *fakeSink) SendToolCall(call turn.ToolCall) { s.add("tool_call", call.ID) }

func (s *fakeSink) SendToolResults(results []turn.ToolResult) {
	for _, result := range results {
		s.add("tool_result", result.ID+":"+result.Result)
	}
}

func (s *fakeSink) SendStatus(status string) { s.add("status", status) }

func (s *fakeSink) SendDone(u usage.Usage) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, wireEvent{kind: "done", usage: u})
	s.lastWrite = time.Now()
}

func (s *fakeSink) SendError(message, code string) {
	s.add("error", code+":"+message)
}

func (s *fakeSink) HostEffect(event HostEvent) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hosts = append(s.hosts, event.Kind)
}

func (s *fakeSink) snapshot() []wireEvent {
	s.mu.Lock()
	defer s.mu.Unlock()
	events := make([]wireEvent, len(s.events))
	copy(events, s.events)
	return events
}

func (s *fakeSink) wireStrings() []string {
	out := make([]string, 0)
	for _, event := range s.snapshot() {
		if event.kind == "done" {
			out = append(out, "done")
			continue
		}
		out = append(out, event.kind+":"+event.value)
	}
	return out
}

func (s *fakeSink) hosted(kind string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, host := range s.hosts {
		if host == kind {
			return true
		}
	}
	return false
}

// selfRecordingSink marks itself as the production-shaped sink (it owns Frame
// recording), so the driver records only muted commands.
type selfRecordingSink struct{ *fakeSink }

func (selfRecordingSink) RecordsFrames() {}

// disconnectSink simulates a write failure: the first text write reports the
// client gone, the way the SSE sink's failed writer does.
type disconnectSink struct {
	*fakeSink
	mu           sync.Mutex
	disconnected bool
}

func (s *disconnectSink) SendText(text string) {
	s.fakeSink.SendText(text)
	s.mu.Lock()
	s.disconnected = true
	s.mu.Unlock()
}

func (s *disconnectSink) Disconnected() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.disconnected
}

type recordingRecorder struct {
	mu     sync.Mutex
	types  []string
	frames []instance.FrameEvent
	llm    []instance.LlmCallEvent
}

func (r *recordingRecorder) add(kind string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.types = append(r.types, kind)
}

func (r *recordingRecorder) RequestReceived(instance.RequestEvent) { r.add("request") }
func (r *recordingRecorder) Frame(event instance.FrameEvent) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.types = append(r.types, "frame")
	r.frames = append(r.frames, event)
}
func (r *recordingRecorder) LlmCall(event instance.LlmCallEvent) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.types = append(r.types, "llm")
	r.llm = append(r.llm, event)
}
func (r *recordingRecorder) ServerTool(instance.ServerToolEvent) { r.add("tool") }
func (r *recordingRecorder) Outcome(instance.OutcomeEvent)       { r.add("outcome") }

type observerEvent struct {
	kind     string
	duration time.Duration
	detail   string
}

type recordingObserver struct {
	mu     sync.Mutex
	events []observerEvent
}

func (o *recordingObserver) add(event observerEvent) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.events = append(o.events, event)
}

func (o *recordingObserver) LlmCallStarted(int, string) {
	o.add(observerEvent{kind: "llm_started"})
}
func (o *recordingObserver) LlmFirstToken(_ int, ttft time.Duration) {
	o.add(observerEvent{kind: "llm_first_token", duration: ttft})
}
func (o *recordingObserver) LlmCallCompleted(_ int, duration time.Duration, _ *time.Duration, _ int) {
	o.add(observerEvent{kind: "llm_completed", duration: duration})
}
func (o *recordingObserver) LlmCallFailed(_ int, _ string, detail string, duration time.Duration) {
	o.add(observerEvent{kind: "llm_failed", duration: duration, detail: detail})
}
func (o *recordingObserver) ServerToolCompleted(name string, duration time.Duration, isError bool) {
	o.add(observerEvent{kind: "server_tool:" + name, duration: duration})
}
func (o *recordingObserver) TurnCompleted(outcome string, _ int, duration time.Duration, _ usage.Usage) {
	o.add(observerEvent{kind: "turn:" + outcome, duration: duration})
}
func (o *recordingObserver) NoUsageData() { o.add(observerEvent{kind: "no_usage_data"}) }

func (o *recordingObserver) snapshot() []observerEvent {
	o.mu.Lock()
	defer o.mu.Unlock()
	events := make([]observerEvent, len(o.events))
	copy(events, o.events)
	return events
}

func (o *recordingObserver) count(kind string) int {
	count := 0
	for _, event := range o.snapshot() {
		if event.kind == kind {
			count++
		}
	}
	return count
}

type staticResolver struct {
	address netip.Addr
}

func (r staticResolver) LookupNetIP(context.Context, string, string) ([]netip.Addr, error) {
	return []netip.Addr{r.address}, nil
}

// ---------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------

func newProvider(t *testing.T, serverURL string) provider.Provider {
	t.Helper()
	parsed, err := url.Parse(serverURL)
	if err != nil {
		t.Fatalf("url.Parse(%q): %v", serverURL, err)
	}
	port, err := strconv.Atoi(parsed.Port())
	if err != nil {
		t.Fatalf("parse port: %v", err)
	}
	return provider.NewChatCompletions(openaiendpoint.Options{
		Scheme: openaiendpoint.SchemeHTTP,
		Host:   parsed.Hostname(),
		Port:   &port,
		Path:   "/chat/completions",
		Model:  "canned",
	})
}

func stringPointer(value string) *string { return &value }

func baseContext(t *testing.T, upstreamURL string) Context {
	t.Helper()
	return Context{
		SessionID:   "session-1",
		Provider:    newProvider(t, upstreamURL),
		System:      stringPointer("system prompt"),
		Messages:    []protocol.Message{{Role: protocol.RoleUser, Content: protocol.Text("hi")}},
		TurnContext: stringPointer("turn context"),
		IsServerTool: func(string) bool {
			return false
		},
	}
}

func startSSE(writer http.ResponseWriter) {
	writer.Header().Set("Content-Type", "text/event-stream")
	writer.WriteHeader(http.StatusOK)
	if flusher, ok := writer.(http.Flusher); ok {
		flusher.Flush()
	}
}

func writeSSE(t *testing.T, writer http.ResponseWriter, payloads ...string) {
	t.Helper()
	flusher, ok := writer.(http.Flusher)
	if !ok {
		t.Fatal("test response writer is not a flusher")
	}
	for _, payload := range payloads {
		if _, err := fmt.Fprintf(writer, "data: %s\n\n", payload); err != nil {
			t.Errorf("write SSE payload: %v", err)
			return
		}
		flusher.Flush()
	}
}

func waitFor(t *testing.T, description string, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", description)
}

// ---------------------------------------------------------------------
// Acceptance
// ---------------------------------------------------------------------

// blockingObserver wedges the observer dispatcher: the first callback blocks
// until release is closed. A bounded dispatcher can neither delay the turn nor
// start one goroutine per observation.
type blockingObserver struct {
	once    sync.Once
	started chan struct{}
	release chan struct{}
	mu      sync.Mutex
	calls   int
}

func newBlockingObserver() *blockingObserver {
	return &blockingObserver{started: make(chan struct{}), release: make(chan struct{})}
}

func (o *blockingObserver) observe() {
	o.mu.Lock()
	o.calls++
	o.mu.Unlock()
	o.once.Do(func() { close(o.started) })
	<-o.release
}

func (o *blockingObserver) callCount() int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.calls
}

func (o *blockingObserver) LlmCallStarted(int, string)                               { o.observe() }
func (o *blockingObserver) LlmFirstToken(int, time.Duration)                         { o.observe() }
func (o *blockingObserver) LlmCallCompleted(int, time.Duration, *time.Duration, int) { o.observe() }
func (o *blockingObserver) LlmCallFailed(int, string, string, time.Duration)         { o.observe() }
func (o *blockingObserver) ServerToolCompleted(string, time.Duration, bool)          { o.observe() }
func (o *blockingObserver) TurnCompleted(string, int, time.Duration, usage.Usage)    { o.observe() }
func (o *blockingObserver) NoUsageData()                                             { o.observe() }

func TestBlockingObserverDoesNotDelayTurnOrAccumulate(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writeSuccessfulRetryStream(t, writer)
	}))
	defer server.Close()

	observer := newBlockingObserver()
	t.Cleanup(func() { close(observer.release) })

	retries := 0
	in := baseContext(t, server.URL)
	in.Retries = &retries
	in.TimeoutSeconds = 5
	in.Recorder = &recordingRecorder{}
	in.Observer = observer

	driver := instantRetries(t)
	before := runtime.NumGoroutine()
	started := time.Now()
	outcome := driver.Run(context.Background(), in, &fakeSink{})
	elapsed := time.Since(started)

	if outcome.Outcome != "success" {
		t.Fatalf("outcome = %q, want success (%+v)", outcome.Outcome, outcome)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("turn took %v with a wedged observer; the observer must never delay the turn", elapsed)
	}
	select {
	case <-observer.started:
	case <-time.After(2 * time.Second):
		t.Fatal("the observer never ran; the dispatcher did not start a callback")
	}

	// Flood the dispatcher while every observer callback is wedged. Each call
	// must return immediately, the in-flight callbacks must stay capped at the
	// slot pool, and no goroutine may be spawned per observation.
	for index := 0; index < 1000; index++ {
		driver.emit(observer, observer.observe)
	}
	waitFor(t, "bounded observer callbacks", func() bool {
		return observer.callCount() >= observerConcurrency
	})
	if got := observer.callCount(); got != observerConcurrency {
		t.Fatalf("observer callbacks started = %d, want the %d-slot cap while wedged", got, observerConcurrency)
	}
	if after := runtime.NumGoroutine(); after > before+2*observerConcurrency+10 {
		t.Fatalf("goroutines grew from %d to %d under a wedged observer", before, after)
	}
}

func TestScriptedUpstreamStreamsHelloWithUsage(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		startSSE(writer)
		writeSSE(t, writer,
			`{"choices":[{"delta":{"content":"Hello"}}]}`,
			`{"choices":[{"delta":{"content":" from upstream"}}]}`,
			`{"choices":[{"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":7,"completion_tokens":3}}`,
			`[DONE]`,
		)
	}))
	defer server.Close()

	sink := &fakeSink{}
	recorder := &recordingRecorder{}
	observer := &recordingObserver{}
	in := baseContext(t, server.URL)
	in.Recorder = recorder
	in.Observer = observer

	outcome := New(transport.NewClient(nil)).Run(context.Background(), in, sink)

	if outcome.Outcome != "success" {
		t.Fatalf("outcome = %q, want success (%+v)", outcome.Outcome, outcome)
	}
	if outcome.LLMCalls != 1 {
		t.Fatalf("llm calls = %d, want 1", outcome.LLMCalls)
	}
	if outcome.Usage.InputTokens != 7 || outcome.Usage.OutputTokens != 3 {
		t.Fatalf("usage = %+v, want 7/3", outcome.Usage)
	}

	want := []string{"status:thinking", "text:Hello", "text: from upstream", "done"}
	if got := sink.wireStrings(); !equalStrings(got, want) {
		t.Fatalf("wire events = %v, want %v", got, want)
	}
	events := sink.snapshot()
	done := events[len(events)-1]
	if done.usage.InputTokens != 7 || done.usage.OutputTokens != 3 {
		t.Fatalf("done usage = %+v, want 7/3", done.usage)
	}

	waitFor(t, "LlmCallCompleted", func() bool { return observer.count("llm_completed") == 1 })
	if observer.count("llm_first_token") != 1 {
		t.Fatalf("first-token observations = %d, want 1", observer.count("llm_first_token"))
	}
	waitFor(t, "TurnCompleted", func() bool { return observer.count("turn:success") == 1 })
	waitFor(t, "LlmCall recorder", func() bool { return countKind(recorder, "llm") == 1 })
	if got := countKind(recorder, "frame"); got < 4 {
		t.Fatalf("recorded frames = %d, want at least the four wire events", got)
	}
	if !sink.hosted("trace") {
		t.Fatal("no trace host effect was emitted")
	}
}

func TestNoUsageDataIsObserved(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		startSSE(writer)
		writeSSE(t, writer,
			`{"choices":[{"delta":{"content":"Hello"}}]}`,
			`{"choices":[{"delta":{},"finish_reason":"stop"}]}`,
			`[DONE]`,
		)
	}))
	defer server.Close()

	sink := &fakeSink{}
	recorder := &recordingRecorder{}
	observer := &recordingObserver{}
	in := baseContext(t, server.URL)
	in.Recorder = recorder
	in.Observer = observer

	outcome := New(transport.NewClient(nil)).Run(context.Background(), in, sink)
	if outcome.Outcome != "success" {
		t.Fatalf("outcome = %q, want success", outcome.Outcome)
	}

	waitFor(t, "NoUsageData observation", func() bool {
		return observer.count("no_usage_data") == 1
	})
	recorder.mu.Lock()
	defer recorder.mu.Unlock()
	if len(recorder.llm) != 1 || !recorder.llm[0].NoUsageData {
		t.Fatalf("recorded LLM calls = %+v, want one NoUsageData call", recorder.llm)
	}
}

func TestFrameRecordingSinkOwnsDeliveredFrames(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		startSSE(writer)
		writeSSE(t, writer,
			`{"choices":[{"delta":{"content":"Hello"}}]}`,
			`{"choices":[{"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`,
			`[DONE]`,
		)
	}))
	defer server.Close()

	sink := selfRecordingSink{fakeSink: &fakeSink{}}
	recorder := &recordingRecorder{}
	in := baseContext(t, server.URL)
	in.Recorder = recorder
	in.Observer = &recordingObserver{}

	if outcome := New(transport.NewClient(nil)).Run(context.Background(), in, sink); outcome.Outcome != "success" {
		t.Fatalf("outcome = %q, want success", outcome.Outcome)
	}
	if got := countKind(recorder, "frame"); got != 0 {
		t.Fatalf("driver recorded %d delivered frames; the sink owns those", got)
	}
}

func TestUpstream404KeepsBodyOutOfStream(t *testing.T) {
	body := `{"error":"model 'canned' not found"}`
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		writer.WriteHeader(http.StatusNotFound)
		_, _ = writer.Write([]byte(body))
	}))
	defer server.Close()

	sink := &fakeSink{}
	observer := &recordingObserver{}
	recorder := &recordingRecorder{}
	in := baseContext(t, server.URL)
	in.Recorder = recorder
	in.Observer = observer

	outcome := New(transport.NewClient(nil)).Run(context.Background(), in, sink)

	if outcome.Outcome != "failed" || outcome.ErrorCode != "upstream_error" {
		t.Fatalf("outcome = %q/%q, want failed/upstream_error", outcome.Outcome, outcome.ErrorCode)
	}
	if got := countKind(recorder, "llm"); got != 1 {
		t.Fatalf("recorded LLM calls = %d, want one failed call", got)
	}
	if !strings.Contains(outcome.ErrorDetail, "HTTP 404 Not Found") {
		t.Fatalf("operator detail = %q, want the status line", outcome.ErrorDetail)
	}
	if !strings.Contains(outcome.ErrorDetail, "model 'canned' not found") {
		t.Fatalf("operator detail = %q, want the upstream body", outcome.ErrorDetail)
	}

	want := []string{"status:thinking", "error:upstream_error:LLM request failed, please retry"}
	if got := sink.wireStrings(); !equalStrings(got, want) {
		t.Fatalf("wire events = %v, want %v", got, want)
	}
	for _, event := range sink.wireStrings() {
		if strings.Contains(event, "canned") || strings.Contains(event, "404") {
			t.Fatalf("upstream detail leaked into the client stream: %q", event)
		}
	}

	waitFor(t, "LlmCallFailed", func() bool { return observer.count("llm_failed") == 1 })
	failed := findObserver(observer, "llm_failed")
	if !strings.Contains(failed.detail, "model 'canned' not found") {
		t.Fatalf("observer detail = %q, want the body", failed.detail)
	}
}

func TestDialGuardRejectsMetadataResolution(t *testing.T) {
	client := transport.NewClient(staticResolver{address: netip.MustParseAddr("169.254.169.254")})
	in := Context{
		SessionID: "session-1",
		Provider: provider.NewChatCompletions(openaiendpoint.Options{
			Scheme: openaiendpoint.SchemeHTTPS,
			Host:   "metadata.test",
			Port:   intPointer(443),
			Path:   "/chat/completions",
			Model:  "canned",
		}),
		System:      stringPointer("system prompt"),
		Messages:    []protocol.Message{{Role: protocol.RoleUser, Content: protocol.Text("hi")}},
		TurnContext: stringPointer("turn context"),
		Recorder:    &recordingRecorder{},
		Observer:    &recordingObserver{},
	}
	sink := &fakeSink{}

	outcome := New(client).Run(context.Background(), in, sink)

	if outcome.Outcome != "failed" || outcome.ErrorCode != "upstream_error" {
		t.Fatalf("outcome = %q/%q, want failed/upstream_error", outcome.Outcome, outcome.ErrorCode)
	}
	if !strings.Contains(outcome.ErrorDetail, "169.254.169.254") {
		t.Fatalf("operator detail = %q, want the rejected address", outcome.ErrorDetail)
	}
	want := []string{"status:thinking", "error:upstream_error:LLM request failed, please retry"}
	if got := sink.wireStrings(); !equalStrings(got, want) {
		t.Fatalf("wire events = %v, want %v", got, want)
	}
}

func TestRedirectCannotRetarget(t *testing.T) {
	var requests int32
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		atomic.AddInt32(&requests, 1)
		writer.Header().Set("Location", "http://169.254.169.254/latest/meta-data/")
		writer.WriteHeader(http.StatusFound)
	}))
	defer server.Close()

	sink := &fakeSink{}
	in := baseContext(t, server.URL)
	in.Recorder = &recordingRecorder{}
	in.Observer = &recordingObserver{}

	outcome := New(transport.NewClient(nil)).Run(context.Background(), in, sink)

	if got := atomic.LoadInt32(&requests); got != 1 {
		t.Fatalf("upstream requests = %d, want exactly 1", got)
	}
	if outcome.Outcome != "failed" || outcome.ErrorCode != "upstream_error" {
		t.Fatalf("outcome = %q/%q, want failed/upstream_error", outcome.Outcome, outcome.ErrorCode)
	}
	if !strings.Contains(outcome.ErrorDetail, "HTTP 302 Found") {
		t.Fatalf("operator detail = %q, want the redirect status", outcome.ErrorDetail)
	}
	if !strings.Contains(outcome.ErrorDetail, "Location: http://169.254.169.254/latest/meta-data/") {
		t.Fatalf("operator detail = %q, want the Location snippet", outcome.ErrorDetail)
	}
	want := []string{"status:thinking", "error:upstream_error:LLM request failed, please retry"}
	if got := sink.wireStrings(); !equalStrings(got, want) {
		t.Fatalf("wire events = %v, want %v", got, want)
	}
}

func TestIdleWatchdogIgnoresKeepaliveTicks(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		startSSE(writer)
		<-request.Context().Done()
	}))
	defer server.Close()

	var ticks int32
	sink := &fakeSink{}
	in := baseContext(t, server.URL)
	in.Recorder = &recordingRecorder{}
	in.Observer = &recordingObserver{}

	driver := New(transport.NewClient(nil),
		WithInactivityTimeout(80*time.Millisecond),
		WithTotalTimeout(5*time.Second),
		WithKeepalive(10*time.Millisecond, func() { atomic.AddInt32(&ticks, 1) }),
	)
	started := time.Now()
	outcome := driver.Run(context.Background(), in, sink)
	elapsed := time.Since(started)

	if outcome.Outcome != "failed" {
		t.Fatalf("outcome = %q, want failed", outcome.Outcome)
	}
	if !strings.Contains(outcome.ErrorDetail, "no activity from the LLM stream within 80ms") {
		t.Fatalf("operator detail = %q, want the inactivity message", outcome.ErrorDetail)
	}
	if elapsed < 60*time.Millisecond || elapsed > 2*time.Second {
		t.Fatalf("watchdog fired after %v, want ~80ms", elapsed)
	}
	if got := atomic.LoadInt32(&ticks); got < 1 {
		t.Fatalf("keepalive ticks = %d, want at least one (and they must not reset the watchdog)", got)
	}
	want := []string{"status:thinking", "error:upstream_error:LLM request failed, please retry"}
	if got := sink.wireStrings(); !equalStrings(got, want) {
		t.Fatalf("wire events = %v, want %v", got, want)
	}
}

// blockingTransport holds every request until its context ends. It exercises
// the driver's per-call total timeout without a server or timing race.
type blockingTransport struct{}

func (blockingTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	<-request.Context().Done()
	return nil, request.Context().Err()
}

func TestTotalTimeoutCutsTheCall(t *testing.T) {
	sink := &fakeSink{}
	in := Context{
		SessionID:   "session-1",
		Provider:    newProvider(t, "http://127.0.0.1:1"),
		System:      stringPointer("system prompt"),
		Messages:    []protocol.Message{{Role: protocol.RoleUser, Content: protocol.Text("hi")}},
		TurnContext: stringPointer("turn context"),
		Recorder:    &recordingRecorder{},
		Observer:    &recordingObserver{},
	}

	driver := New(&http.Client{Transport: blockingTransport{}},
		WithTotalTimeout(70*time.Millisecond),
		WithInactivityTimeout(5*time.Second),
	)
	outcome := driver.Run(context.Background(), in, sink)

	if outcome.Outcome != "failed" {
		t.Fatalf("outcome = %q, want failed", outcome.Outcome)
	}
	if !strings.Contains(outcome.ErrorDetail, "total timeout") {
		t.Fatalf("operator detail = %q, want the total-timeout message", outcome.ErrorDetail)
	}
	want := []string{"status:thinking", "error:upstream_error:LLM request failed, please retry"}
	if got := sink.wireStrings(); !equalStrings(got, want) {
		t.Fatalf("wire events = %v, want %v", got, want)
	}
}

func TestInactivityMessageUsesReferenceWording(t *testing.T) {
	if got := inactivityMessage(60 * time.Second); got != "no activity from the LLM stream within 60s" {
		t.Fatalf("inactivityMessage(60s) = %q", got)
	}
	if got := inactivityMessage(80 * time.Millisecond); got != "no activity from the LLM stream within 80ms" {
		t.Fatalf("inactivityMessage(80ms) = %q", got)
	}
}

func TestToolTimeoutContinuesToNextCall(t *testing.T) {
	var requests int32
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		index := atomic.AddInt32(&requests, 1)
		startSSE(writer)
		if index == 1 {
			writeSSE(t, writer,
				`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call-1","type":"function","function":{"name":"slow_tool","arguments":"{}"}}]}}]}`,
				`{"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`,
				`[DONE]`,
			)
			return
		}
		writeSSE(t, writer,
			`{"choices":[{"delta":{"content":"done"}}]}`,
			`{"choices":[{"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`,
			`[DONE]`,
		)
	}))
	defer server.Close()

	sink := &fakeSink{}
	observer := &recordingObserver{}
	in := baseContext(t, server.URL)
	in.IsServerTool = func(name string) bool { return name == "slow_tool" }
	in.ExecuteTool = func(ctx context.Context, call turn.ToolCall) turn.ToolResult {
		<-ctx.Done()
		return turn.ToolResult{ID: call.ID, Name: call.Name, Result: "late", IsError: true}
	}
	in.Recorder = &recordingRecorder{}
	in.Observer = observer

	driver := New(transport.NewClient(nil), WithInactivityTimeout(80*time.Millisecond))
	outcome := driver.Run(context.Background(), in, sink)

	if outcome.Outcome != "success" {
		t.Fatalf("outcome = %q, want success (%+v)", outcome.Outcome, outcome)
	}
	if got := atomic.LoadInt32(&requests); got != 2 {
		t.Fatalf("upstream requests = %d, want 2", got)
	}
	strings := sink.wireStrings()
	if !contains(strings, "tool_result:call-1:Tool execution timeout") {
		t.Fatalf("wire events = %v, want the timeout tool_result", strings)
	}
	if !contains(strings, "text:done") {
		t.Fatalf("wire events = %v, want the post-tool answer", strings)
	}
	waitFor(t, "server tool observation", func() bool {
		return observer.count("server_tool:slow_tool") == 1
	})
}

func TestParallelServerToolsResolveOutOfOrder(t *testing.T) {
	var requests int32
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		index := atomic.AddInt32(&requests, 1)
		startSSE(writer)
		if index == 1 {
			writeSSE(t, writer,
				`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call-slow","type":"function","function":{"name":"slow_tool","arguments":"{}"}},{"index":1,"id":"call-fast","type":"function","function":{"name":"fast_tool","arguments":"{}"}}]}}]}`,
				`{"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`,
				`[DONE]`,
			)
			return
		}
		writeSSE(t, writer,
			`{"choices":[{"delta":{"content":"done"}}]}`,
			`{"choices":[{"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`,
			`[DONE]`,
		)
	}))
	defer server.Close()

	sink := &fakeSink{}
	observer := &recordingObserver{}
	in := baseContext(t, server.URL)
	in.IsServerTool = func(name string) bool { return name == "slow_tool" || name == "fast_tool" }
	in.ExecuteTool = func(ctx context.Context, call turn.ToolCall) turn.ToolResult {
		if call.Name == "slow_tool" {
			time.Sleep(25 * time.Millisecond)
		}
		return turn.ToolResult{ID: call.ID, Name: call.Name, Result: "ok"}
	}
	in.Recorder = &recordingRecorder{}
	in.Observer = observer

	driver := New(transport.NewClient(nil), WithInactivityTimeout(500*time.Millisecond))
	outcome := driver.Run(context.Background(), in, sink)
	if outcome.Outcome != "success" {
		t.Fatalf("outcome = %q, want success", outcome.Outcome)
	}

	events := sink.wireStrings()
	fast := indexOf(events, "tool_result:call-fast:ok")
	slow := indexOf(events, "tool_result:call-slow:ok")
	if fast < 0 || slow < 0 {
		t.Fatalf("wire events = %v, want both tool results", events)
	}
	if fast > slow {
		t.Fatalf("tool results arrived slow-then-fast (%v), want out of order", events)
	}
	nextThinking := lastIndexOf(events, "status:thinking")
	if nextThinking < slow {
		t.Fatalf("next status precedes the tool results: %v", events)
	}
	waitFor(t, "two server tool observations", func() bool {
		return observer.count("server_tool:slow_tool") == 1 && observer.count("server_tool:fast_tool") == 1
	})
}

func TestDisconnectDrainsInFlightGeneration(t *testing.T) {
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		startSSE(writer)
		writeSSE(t, writer, `{"choices":[{"delta":{"content":"Hello"}}]}`)
		select {
		case <-release:
		case <-request.Context().Done():
			return
		}
		writeSSE(t, writer,
			`{"choices":[{"delta":{"content":" from upstream"}}]}`,
			`{"choices":[{"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":7,"completion_tokens":3}}`,
			`[DONE]`,
		)
	}))
	defer server.Close()

	sink := &fakeSink{}
	recorder := &recordingRecorder{}
	observer := &recordingObserver{}
	in := baseContext(t, server.URL)
	in.Recorder = recorder
	in.Observer = observer

	requestContext, cancel := context.WithCancel(context.Background())
	done := make(chan Outcome, 1)
	go func() {
		done <- New(transport.NewClient(nil)).Run(requestContext, in, sink)
	}()

	waitFor(t, "first text on the wire", func() bool { return contains(sink.wireStrings(), "text:Hello") })
	cancel()
	close(release)

	var outcome Outcome
	select {
	case outcome = <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("turn did not finish draining after disconnect")
	}

	if outcome.Outcome != "cancelled" {
		t.Fatalf("outcome = %q, want cancelled", outcome.Outcome)
	}
	if outcome.Usage.InputTokens != 7 || outcome.Usage.OutputTokens != 3 {
		t.Fatalf("usage = %+v, want the drained generation's 7/3", outcome.Usage)
	}
	wire := sink.wireStrings()
	if contains(wire, "done") || contains(wire, "error:upstream_error:LLM request failed, please retry") {
		t.Fatalf("wire events after disconnect = %v, want no terminal sends", wire)
	}
	if contains(wire, "text: from upstream") {
		t.Fatalf("wire events = %v, want the post-disconnect text muted", wire)
	}
	if !hasUndeliveredFrame(recorder) {
		t.Fatal("recorder saw no muted Frame event for the drained generation")
	}
	if !sink.hosted("trace") {
		t.Fatal("trace host effect did not run after the disconnect")
	}
	waitFor(t, "cancelled TurnCompleted", func() bool { return observer.count("turn:cancelled") == 1 })
	waitFor(t, "completed LLM call observation", func() bool { return observer.count("llm_completed") == 1 })
}

func TestSinkWriteDisconnectDrainsAndMutes(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		startSSE(writer)
		writeSSE(t, writer,
			`{"choices":[{"delta":{"content":"Hello"}}]}`,
			`{"choices":[{"delta":{"content":" from upstream"}}]}`,
			`{"choices":[{"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":7,"completion_tokens":3}}`,
			`[DONE]`,
		)
	}))
	defer server.Close()

	sink := &disconnectSink{fakeSink: &fakeSink{}}
	observer := &recordingObserver{}
	in := baseContext(t, server.URL)
	in.Recorder = &recordingRecorder{}
	in.Observer = observer

	outcome := New(transport.NewClient(nil)).Run(context.Background(), in, sink)

	if outcome.Outcome != "cancelled" {
		t.Fatalf("outcome = %q, want cancelled", outcome.Outcome)
	}
	if outcome.Usage.InputTokens != 7 || outcome.Usage.OutputTokens != 3 {
		t.Fatalf("usage = %+v, want the drained generation's 7/3", outcome.Usage)
	}
	wire := sink.wireStrings()
	if contains(wire, "text: from upstream") {
		t.Fatalf("wire events = %v, want sends muted after the sink reported disconnect", wire)
	}
	if contains(wire, "done") {
		t.Fatalf("wire events = %v, want no done after disconnect", wire)
	}
	waitFor(t, "cancelled TurnCompleted", func() bool { return observer.count("turn:cancelled") == 1 })
}

func TestConversationAppendsToolExchange(t *testing.T) {
	inherited := []protocol.Message{{Role: protocol.RoleUser, Content: protocol.Text("hi")}}
	conversation := []loop.LoopMessage{
		loop.Inherited{Role: loop.User},
		loop.AssistantToolUse{Text: "", ToolCalls: []turn.ToolCall{{ID: "call-1", Name: "read_file", Input: map[string]any{"path": "a"}}}},
		loop.ToolResultMessage{ToolCallID: "call-1", Content: "contents"},
	}

	messages := conversationMessages(inherited, conversation)
	if len(messages) != 3 {
		t.Fatalf("message count = %d, want 3", len(messages))
	}
	assistant, ok := messages[1].Content.(protocol.Blocks)
	if !ok {
		t.Fatalf("assistant content = %T, want Blocks", messages[1].Content)
	}
	if len(assistant) != 1 {
		t.Fatalf("assistant blocks = %d, want 1 (empty text contributes no block)", len(assistant))
	}
	if _, ok := assistant[0].(protocol.ToolUse); !ok {
		t.Fatalf("assistant block = %T, want ToolUse", assistant[0])
	}

	withText := conversationMessages(inherited, []loop.LoopMessage{
		loop.Inherited{Role: loop.User},
		loop.AssistantToolUse{Text: "thinking", ToolCalls: []turn.ToolCall{{ID: "call-1", Name: "read_file"}}},
	})
	blocks := withText[1].Content.(protocol.Blocks)
	if len(blocks) != 2 {
		t.Fatalf("assistant blocks = %d, want text + tool call", len(blocks))
	}
	if _, ok := blocks[0].(protocol.TextBlock); !ok {
		t.Fatalf("first block = %T, want TextBlock", blocks[0])
	}
}

// ---------------------------------------------------------------------
// Assertions
// ---------------------------------------------------------------------

func equalStrings(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	for index := range got {
		if got[index] != want[index] {
			return false
		}
	}
	return true
}

func contains(values []string, target string) bool { return indexOf(values, target) >= 0 }

func indexOf(values []string, target string) int {
	for index, value := range values {
		if value == target {
			return index
		}
	}
	return -1
}

func lastIndexOf(values []string, target string) int {
	for index := len(values) - 1; index >= 0; index-- {
		if values[index] == target {
			return index
		}
	}
	return -1
}

func countKind(recorder *recordingRecorder, kind string) int {
	recorder.mu.Lock()
	defer recorder.mu.Unlock()
	count := 0
	for _, value := range recorder.types {
		if value == kind {
			count++
		}
	}
	return count
}

func findObserver(observer *recordingObserver, kind string) observerEvent {
	for _, event := range observer.snapshot() {
		if event.kind == kind {
			return event
		}
	}
	return observerEvent{}
}

func hasUndeliveredFrame(recorder *recordingRecorder) bool {
	recorder.mu.Lock()
	defer recorder.mu.Unlock()
	for _, frame := range recorder.frames {
		if !frame.Delivered {
			return true
		}
	}
	return false
}

func intPointer(value int) *int { return &value }
