package httpapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	appconfig "github.com/amurru/goatuin/internal/config"
	domainconfig "github.com/amurru/goatuin/internal/domain/config"
	"github.com/amurru/goatuin/internal/domain/models"
	"github.com/amurru/goatuin/internal/domain/prompt"
	"github.com/amurru/goatuin/internal/domain/usage"
	"github.com/amurru/goatuin/internal/engine/driver"
	"github.com/amurru/goatuin/internal/engine/turn"
	"github.com/amurru/goatuin/internal/instance"
	"github.com/amurru/goatuin/internal/observability"
	"github.com/amurru/goatuin/internal/protocol/uuid"
	"github.com/amurru/goatuin/internal/provider"
)

const controllerTestConfig = `
endpoint = "http://127.0.0.1:11434/v1"

[[models]]
alias = "canned"
model = "canned"
`

const conciseOperatorConfig = `
endpoint = "http://127.0.0.1:11434/v1"
prompt_fn = "concise"

[[models]]
alias = "canned"
model = "canned"
`

const minimalChatBody = `{"messages":[{"role":"user","content":"hi"}]}`

const timedModelConfig = `
endpoint = "http://127.0.0.1:11434/v1"

[[models]]
alias = "canned"
model = "canned"
timeout_seconds = 45
retries = 3
`

const sampledModelConfig = `
endpoint = "http://127.0.0.1:11434/v1"

[[models]]
alias = "canned"
model = "canned"
temperature = 0.2
max_tokens = 123
`

const limitedInspectorConfig = `
endpoint = "http://127.0.0.1:11434/v1"

[inspector]
max_payload_bytes = 64

[[models]]
alias = "canned"
model = "canned"
`

func mustLoadConfig(t *testing.T, toml string) *appconfig.Config {
	t.Helper()
	cfg, err := appconfig.LoadBytes([]byte(toml))
	if err != nil {
		t.Fatalf("config.LoadBytes() error = %v", err)
	}
	return cfg
}

func mustControllerServer(t *testing.T, cfg *appconfig.Config, inst *instance.Instance, runner driver.Runner) *Server {
	t.Helper()
	controller := NewController(runner, discardLogger(t))
	server, err := New(Options{
		SnapshotSource: NewStaticSource(Snapshot{Config: cfg, Instance: inst}),
		Logger:         discardLogger(t),
		Now:            fixedNow,
		Chat:           controller,
	})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	return server
}

func instanceWithRecorder(t *testing.T, cfg *appconfig.Config, recorder instance.TurnRecorder) *instance.Instance {
	t.Helper()
	return instance.FromConfig(cfg, instance.WithRecorder(recorder))
}

type runnerFunc func(context.Context, driver.Context, driver.EventSink) driver.Outcome

func (runner runnerFunc) Run(ctx context.Context, in driver.Context, sink driver.EventSink) driver.Outcome {
	return runner(ctx, in, sink)
}

func streamDoneRunner(captured *driver.Context, u usage.Usage) driver.Runner {
	return runnerFunc(func(_ context.Context, in driver.Context, sink driver.EventSink) driver.Outcome {
		if captured != nil {
			*captured = in
		}
		sink.SendStatus("thinking")
		sink.SendText("hello")
		sink.SendDone(u)
		return driver.Outcome{Outcome: "success", LLMCalls: 1, Usage: u, Duration: 5 * time.Millisecond}
	})
}

// ---------------------------------------------------------------------
// Recording / fault-injection recorders
// ---------------------------------------------------------------------

type recordingRecorder struct {
	mu          sync.Mutex
	sequence    []string
	requests    []instance.RequestEvent
	frames      []instance.FrameEvent
	llmCalls    []instance.LlmCallEvent
	serverTools []instance.ServerToolEvent
	outcomes    []instance.OutcomeEvent
}

func (r *recordingRecorder) RequestReceived(event instance.RequestEvent) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sequence = append(r.sequence, "RequestReceived")
	r.requests = append(r.requests, event)
}

func (r *recordingRecorder) Frame(event instance.FrameEvent) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sequence = append(r.sequence, "Frame:"+event.Type)
	r.frames = append(r.frames, event)
}

func (r *recordingRecorder) LlmCall(event instance.LlmCallEvent) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sequence = append(r.sequence, "LlmCall")
	r.llmCalls = append(r.llmCalls, event)
}

func (r *recordingRecorder) ServerTool(event instance.ServerToolEvent) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sequence = append(r.sequence, "ServerTool")
	r.serverTools = append(r.serverTools, event)
}

func (r *recordingRecorder) Outcome(event instance.OutcomeEvent) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sequence = append(r.sequence, "Outcome")
	r.outcomes = append(r.outcomes, event)
}

func (r *recordingRecorder) events() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.sequence...)
}

func (r *recordingRecorder) requestEvents() []instance.RequestEvent {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]instance.RequestEvent(nil), r.requests...)
}

func (r *recordingRecorder) outcomeEvents() []instance.OutcomeEvent {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]instance.OutcomeEvent(nil), r.outcomes...)
}

func (r *recordingRecorder) frameEvents() []instance.FrameEvent {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]instance.FrameEvent(nil), r.frames...)
}

// waitForRecorder polls until condition holds. The buffered recorder flushes
// asynchronously and Close never waits (L3), so a test that inspects recorded
// events must wait for the drain goroutine instead of assuming Close flushed.
func waitForRecorder(t *testing.T, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for !condition() {
		if time.Now().After(deadline) {
			t.Fatal("recorder did not receive the expected events before the deadline")
		}
		time.Sleep(time.Millisecond)
	}
}

type panickingRecorder struct{}

func (panickingRecorder) RequestReceived(instance.RequestEvent) { panic("recorder panic") }
func (panickingRecorder) Frame(instance.FrameEvent)             { panic("recorder panic") }
func (panickingRecorder) LlmCall(instance.LlmCallEvent)         { panic("recorder panic") }
func (panickingRecorder) ServerTool(instance.ServerToolEvent)   { panic("recorder panic") }
func (panickingRecorder) Outcome(instance.OutcomeEvent)         { panic("recorder panic") }

type blockingRecorder struct {
	release chan struct{}
}

func (r *blockingRecorder) block() { <-r.release }

func (r *blockingRecorder) RequestReceived(instance.RequestEvent) { r.block() }
func (r *blockingRecorder) Frame(instance.FrameEvent)             { r.block() }
func (r *blockingRecorder) LlmCall(instance.LlmCallEvent)         { r.block() }
func (r *blockingRecorder) ServerTool(instance.ServerToolEvent)   { r.block() }
func (r *blockingRecorder) Outcome(instance.OutcomeEvent)         { r.block() }

type failingWriter struct {
	header http.Header
	status int
}

func (w *failingWriter) Header() http.Header {
	if w.header == nil {
		w.header = http.Header{}
	}
	return w.header
}

func (w *failingWriter) WriteHeader(status int) { w.status = status }

func (w *failingWriter) Write([]byte) (int, error) { return 0, errors.New("client gone") }

// ---------------------------------------------------------------------
// Acceptance
// ---------------------------------------------------------------------

func TestServeChatMissingMessages(t *testing.T) {
	for _, body := range []string{`{"messages":[]}`, `{}`} {
		t.Run(body, func(t *testing.T) {
			cfg := mustLoadConfig(t, controllerTestConfig)
			server := mustControllerServer(t, cfg, instanceWithRecorder(t, cfg, nil), streamDoneRunner(nil, usage.Zero()))

			recorder := perform(server.Handler(), http.MethodPost, RouteChat, body, nil)
			if recorder.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400", recorder.Code)
			}
			want := `{"error":"invalid_request","message":"messages field is required and must be a non-empty array"}`
			if got := strings.TrimSpace(recorder.Body.String()); got != want {
				t.Fatalf("body = %q, want %q", got, want)
			}
			if got := recorder.Header().Get("Content-Type"); got != "application/json" {
				t.Fatalf("content-type = %q, want application/json", got)
			}
		})
	}
}

func TestServeChatSessionID(t *testing.T) {
	t.Run("invalid", func(t *testing.T) {
		cfg := mustLoadConfig(t, controllerTestConfig)
		server := mustControllerServer(t, cfg, instanceWithRecorder(t, cfg, nil), streamDoneRunner(nil, usage.Zero()))

		body := `{"messages":[{"role":"user","content":"hi"}],"session_id":"not-a-uuid"}`
		recorder := perform(server.Handler(), http.MethodPost, RouteChat, body, nil)
		if recorder.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400", recorder.Code)
		}
		want := `{"error":"invalid_request","message":"Invalid session_id format - must be a valid UUID"}`
		if got := strings.TrimSpace(recorder.Body.String()); got != want {
			t.Fatalf("body = %q, want %q", got, want)
		}
	})

	t.Run("empty generates uuidv7", func(t *testing.T) {
		cfg := mustLoadConfig(t, controllerTestConfig)
		server := mustControllerServer(t, cfg, instanceWithRecorder(t, cfg, nil), streamDoneRunner(nil, usage.Zero()))

		body := `{"messages":[{"role":"user","content":"hi"}],"session_id":""}`
		recorder := perform(server.Handler(), http.MethodPost, RouteChat, body, nil)
		if recorder.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", recorder.Code)
		}
		sessionID := recorder.Header().Get("x-atuin-ai-session-id")
		if !uuid.Valid(sessionID) {
			t.Fatalf("session header = %q, want a UUID", sessionID)
		}
		if sessionID[14] != '7' {
			t.Fatalf("session header = %q, want a UUIDv7", sessionID)
		}
		if !strings.Contains(recorder.Body.String(), `"session_id":"`+sessionID+`"`) {
			t.Fatalf("done frame does not carry session %q; body = %q", sessionID, recorder.Body.String())
		}
	})
}

func TestServeChatMalformedMessages(t *testing.T) {
	cfg := mustLoadConfig(t, controllerTestConfig)
	server := mustControllerServer(t, cfg, instanceWithRecorder(t, cfg, nil), streamDoneRunner(nil, usage.Zero()))

	body := `{"messages":[{"role":"system","content":"hi"}]}`
	recorder := perform(server.Handler(), http.MethodPost, RouteChat, body, nil)
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", recorder.Code)
	}
	prefix := `{"error":"invalid_request","message":"Failed to decode request parameters: `
	if got := strings.TrimSpace(recorder.Body.String()); !strings.HasPrefix(got, prefix) {
		t.Fatalf("body = %q, want the decode-error prefix %q", got, prefix)
	}
}

func TestServeChatNonObjectParams(t *testing.T) {
	cfg := mustLoadConfig(t, controllerTestConfig)
	server := mustControllerServer(t, cfg, instanceWithRecorder(t, cfg, nil), streamDoneRunner(nil, usage.Zero()))

	recorder := perform(server.Handler(), http.MethodPost, RouteChat, `[]`, nil)
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", recorder.Code)
	}
	want := `{"error":"invalid_request","message":"Failed to decode request parameters: expected a JSON object"}`
	if got := strings.TrimSpace(recorder.Body.String()); got != want {
		t.Fatalf("body = %q, want %q", got, want)
	}
}

func TestServeChatConversationTooLarge(t *testing.T) {
	cfg := mustLoadConfig(t, controllerTestConfig)
	server := mustControllerServer(t, cfg, instanceWithRecorder(t, cfg, nil), streamDoneRunner(nil, usage.Zero()))

	huge := strings.Repeat("a", 720_004)
	body := `{"messages":[{"role":"user","content":"` + huge + `"}]}`
	recorder := perform(server.Handler(), http.MethodPost, RouteChat, body, nil)
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", recorder.Code)
	}
	want := `{"error":"conversation_too_large","message":"Conversation exceeds maximum allowed size of 180,000 tokens"}`
	if got := strings.TrimSpace(recorder.Body.String()); got != want {
		t.Fatalf("body = %q, want %q", got, want)
	}
}

func TestServeChatUnknownAliasDecaysToDefault(t *testing.T) {
	cfg := mustLoadConfig(t, controllerTestConfig)
	recorder := &recordingRecorder{}
	var captured driver.Context
	server := mustControllerServer(t, cfg, instanceWithRecorder(t, cfg, recorder), streamDoneRunner(&captured, usage.Zero()))

	body := `{"messages":[{"role":"user","content":"hi"}],"config":{"model":"nonexistent"}}`
	response := perform(server.Handler(), http.MethodPost, RouteChat, body, nil)
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (unknown alias decays to the default)", response.Code)
	}
	if captured.Provider == nil || captured.Provider.Model() != "canned" {
		t.Fatalf("provider model = %v, want the catalog default", captured.Provider)
	}
	waitForRecorder(t, func() bool { return len(recorder.requestEvents()) == 1 })
	if requests := recorder.requestEvents(); requests[0].ModelAlias != "canned" {
		t.Fatalf("RequestReceived alias = %+v, want canned", requests)
	}
}

func TestServeChatPassesPerModelTimingToDriver(t *testing.T) {
	cfg := mustLoadConfig(t, timedModelConfig)
	var captured driver.Context
	server := mustControllerServer(t, cfg, instanceWithRecorder(t, cfg, nil), streamDoneRunner(&captured, usage.Zero()))

	response := perform(server.Handler(), http.MethodPost, RouteChat, minimalChatBody, nil)
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", response.Code)
	}
	if captured.TimeoutSeconds != 45 {
		t.Fatalf("driver TimeoutSeconds = %d, want the model's 45", captured.TimeoutSeconds)
	}
	if captured.Retries == nil || *captured.Retries != 3 {
		t.Fatalf("driver Retries = %v, want the model's 3", captured.Retries)
	}
}

func TestServeChatCatalogDefaultUnresolvable(t *testing.T) {
	cfg := mustLoadConfig(t, controllerTestConfig)
	catalog := models.Catalog{
		Models:       []models.ModelAlias{{Alias: "other", ModelID: "other", VisibleInCLI: true}},
		DefaultAlias: "missing",
	}
	inst := instance.New(catalog, func(string, string) (provider.Provider, bool) { return nil, false })
	server := mustControllerServer(t, cfg, inst, streamDoneRunner(nil, usage.Zero()))

	recorder := perform(server.Handler(), http.MethodPost, RouteChat, minimalChatBody, nil)
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", recorder.Code)
	}
	want := `{"error":"invalid_request","message":"Model not available on this server: missing"}`
	if got := strings.TrimSpace(recorder.Body.String()); got != want {
		t.Fatalf("body = %q, want %q", got, want)
	}
}

func TestServeChatMissingBackend(t *testing.T) {
	cfg := mustLoadConfig(t, controllerTestConfig)
	catalog := models.Catalog{
		Models:       []models.ModelAlias{{Alias: "ghost", ModelID: "ghost-model", VisibleInCLI: true}},
		DefaultAlias: "ghost",
	}
	inst := instance.New(catalog, func(string, string) (provider.Provider, bool) { return nil, false })
	server := mustControllerServer(t, cfg, inst, streamDoneRunner(nil, usage.Zero()))

	recorder := perform(server.Handler(), http.MethodPost, RouteChat, minimalChatBody, nil)
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", recorder.Code)
	}
	want := `{"error":"invalid_request","message":"Model not available on this server: ghost-model"}`
	if got := strings.TrimSpace(recorder.Body.String()); got != want {
		t.Fatalf("body = %q, want %q", got, want)
	}
}

func TestServeChatHeadersAndMinimalStream(t *testing.T) {
	cfg := mustLoadConfig(t, controllerTestConfig)
	u := usage.Usage{InputTokens: 3, OutputTokens: 2, TotalTokens: 5}
	server := mustControllerServer(t, cfg, instanceWithRecorder(t, cfg, nil), streamDoneRunner(nil, u))

	recorder := perform(server.Handler(), http.MethodPost, RouteChat, minimalChatBody, nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", recorder.Code)
	}
	headers := recorder.Header()
	if got := headers.Get("Content-Type"); got != "text/event-stream" {
		t.Fatalf("content-type = %q, want text/event-stream", got)
	}
	if got := headers.Get("Cache-Control"); got != "no-cache" {
		t.Fatalf("cache-control = %q, want no-cache", got)
	}
	if got := headers.Get("X-Accel-Buffering"); got != "no" {
		t.Fatalf("x-accel-buffering = %q, want no", got)
	}
	if got := headers.Get("x-atuin-ai-session-id"); !uuid.Valid(got) {
		t.Fatalf("session header = %q, want a UUID", got)
	}

	body := recorder.Body.String()
	order := []string{
		`"state":"processing"`,
		`"state":"thinking"`,
		`"content":"hello"`,
		`"session_id":"`,
	}
	previous := -1
	for _, marker := range order {
		index := strings.Index(body, marker)
		if index < 0 {
			t.Fatalf("body missing %q; body = %q", marker, body)
		}
		if index <= previous {
			t.Fatalf("frame %q out of order; body = %q", marker, body)
		}
		previous = index
	}
	for _, marker := range []string{`"input_tokens":3`, `"output_tokens":2`, `"total_tokens":5`} {
		if !strings.Contains(body, marker) {
			t.Fatalf("done frame missing %q; body = %q", marker, body)
		}
	}
}

func TestServeChatRunnerNotConfigured(t *testing.T) {
	cfg := mustLoadConfig(t, controllerTestConfig)
	server := mustControllerServer(t, cfg, instanceWithRecorder(t, cfg, nil), nil)

	recorder := perform(server.Handler(), http.MethodPost, RouteChat, minimalChatBody, nil)
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", recorder.Code)
	}
	want := `{"error":"unavailable","message":"Turn runner not configured"}`
	if got := strings.TrimSpace(recorder.Body.String()); got != want {
		t.Fatalf("body = %q, want %q", got, want)
	}
}

func TestServeChatPromptSelection(t *testing.T) {
	defaultGolden := readPromptGolden(t, "default_empty")
	conciseGolden := readPromptGolden(t, "concise_empty")

	defaultConfig := domainconfig.Default()
	conciseConfig := domainconfig.Default()
	concise := "concise"
	conciseConfig.PromptFn = &concise

	tests := []struct {
		name         string
		operatorTOML string
		request      string
		want         string
	}{
		{
			name:         "concise request with operator flag off stays default",
			operatorTOML: controllerTestConfig,
			request:      `{"messages":[{"role":"user","content":"hi"}],"config":{"prompt_fn":"concise"}}`,
			want:         defaultGolden,
		},
		{
			name:         "operator concise restores a concise request",
			operatorTOML: conciseOperatorConfig,
			request:      `{"messages":[{"role":"user","content":"hi"}],"config":{"prompt_fn":"concise"}}`,
			want:         conciseGolden,
		},
		{
			name:         "operator concise leaves a default request default",
			operatorTOML: conciseOperatorConfig,
			request:      minimalChatBody,
			want:         defaultGolden,
		},
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			cfg := mustLoadConfig(t, testCase.operatorTOML)
			var captured driver.Context
			server := mustControllerServer(t, cfg, instanceWithRecorder(t, cfg, nil), streamDoneRunner(&captured, usage.Zero()))

			response := perform(server.Handler(), http.MethodPost, RouteChat, testCase.request, nil)
			if response.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200; body = %q", response.Code, response.Body.String())
			}
			if captured.System == nil {
				t.Fatal("driver.Context.System = nil")
			}
			if *captured.System != testCase.want {
				t.Fatalf("system prompt does not match golden\n got: %q\nwant: %q", *captured.System, testCase.want)
			}
		})
	}

	// The parity builders for the same inputs must agree with the captured
	// bytes (blueprint P1-05's "P0-11 builder for the same inputs").
	if got := prompt.Select(prompt.EmptyContext(), defaultConfig, prompt.Host{}); got != defaultGolden {
		t.Fatalf("default builder drifted from the golden")
	}
	if got := prompt.Select(prompt.EmptyContext(), conciseConfig, prompt.Host{}); got != conciseGolden {
		t.Fatalf("concise builder drifted from the golden")
	}
}

func TestServeChatRecorderSequence(t *testing.T) {
	cfg := mustLoadConfig(t, controllerTestConfig)
	recorder := &recordingRecorder{}
	u := usage.Usage{InputTokens: 10, OutputTokens: 5, TotalTokens: 15}

	var capturedSystem string
	runner := runnerFunc(func(_ context.Context, in driver.Context, sink driver.EventSink) driver.Outcome {
		if in.System != nil {
			capturedSystem = *in.System
		}
		sink.SendStatus("thinking")
		in.Recorder.LlmCall(instance.LlmCallEvent{
			Iteration:  0,
			Model:      "canned",
			DurationMs: 7,
			Usage:      u,
		})
		sink.SendText("hi")
		sink.SendToolCall(turn.ToolCall{ID: "call-1", Name: "web_search", Input: map[string]any{"query": "atuin"}})
		sink.SendToolResults([]turn.ToolResult{{ID: "call-1", Name: "web_search", Result: "found", IsError: false}})
		in.Recorder.ServerTool(instance.ServerToolEvent{Name: "web_search", DurationMs: 3})
		sink.SendDone(u)
		return driver.Outcome{
			Outcome:  "success",
			LLMCalls: 1,
			Usage:    u,
			Duration: 12 * time.Millisecond,
		}
	})

	server := mustControllerServer(t, cfg, instanceWithRecorder(t, cfg, recorder), runner)
	body := `{"messages":[{"role":"user","content":"hi"}],"invocation_id":"inv-1"}`
	response := perform(server.Handler(), http.MethodPost, RouteChat, body, map[string]string{
		"User-Agent": "atuin/18.17.0",
	})
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", response.Code)
	}

	wantSequence := []string{
		"RequestReceived",
		"Frame:status",
		"LlmCall",
		"Frame:text",
		"Frame:tool_call",
		"Frame:tool_result",
		"ServerTool",
		"Frame:done",
		"Outcome",
	}
	waitForRecorder(t, func() bool { return len(recorder.events()) >= len(wantSequence) })
	gotSequence := recorder.events()
	if strings.Join(gotSequence, ",") != strings.Join(wantSequence, ",") {
		t.Fatalf("recorder sequence = %v, want %v", gotSequence, wantSequence)
	}
	waitForRecorder(t, func() bool { return len(recorder.outcomeEvents()) == 1 })
	if outcomes := recorder.outcomeEvents(); len(outcomes) != 1 {
		t.Fatalf("outcome count = %d, want exactly 1", len(outcomes))
	}

	request := recorder.requestEvents()[0]
	if request.TraceID == "" {
		t.Error("RequestReceived.TraceID is empty")
	}
	if request.SessionID != response.Header().Get("x-atuin-ai-session-id") {
		t.Errorf("RequestReceived.SessionID = %q, want the response session", request.SessionID)
	}
	if request.InvocationID != "inv-1" {
		t.Errorf("RequestReceived.InvocationID = %q, want inv-1", request.InvocationID)
	}
	if request.ModelAlias != "canned" || request.ModelID != "canned" {
		t.Errorf("RequestReceived model = %q/%q, want canned/canned", request.ModelAlias, request.ModelID)
	}
	if request.Protocol != "chat_completions" {
		t.Errorf("RequestReceived.Protocol = %q, want chat_completions", request.Protocol)
	}
	if request.ClientVersion != "18.17.0" {
		t.Errorf("RequestReceived.ClientVersion = %q, want 18.17.0", request.ClientVersion)
	}
	sum := sha256.Sum256([]byte(capturedSystem))
	if request.PromptSHA256 != hex.EncodeToString(sum[:]) {
		t.Errorf("RequestReceived.PromptSHA256 = %q, want the system prompt hash", request.PromptSHA256)
	}
	if !request.StartedAt.Equal(fixedNow()) {
		t.Errorf("RequestReceived.StartedAt = %v, want %v", request.StartedAt, fixedNow())
	}

	outcome := recorder.outcomeEvents()[0]
	if outcome.Outcome != "success" || outcome.LlmCalls != 1 {
		t.Errorf("Outcome = %+v, want success/1", outcome)
	}
	if outcome.DurationMs != 12 {
		t.Errorf("Outcome.DurationMs = %d, want 12", outcome.DurationMs)
	}
	if outcome.Usage != u {
		t.Errorf("Outcome.Usage = %+v, want %+v", outcome.Usage, u)
	}
}

func TestServeChatFaultIsolation(t *testing.T) {
	tests := []struct {
		name     string
		recorder instance.TurnRecorder
		cleanup  func()
	}{
		{
			name:     "panicking recorder",
			recorder: panickingRecorder{},
			cleanup:  func() {},
		},
		{
			name:     "blocking recorder",
			recorder: &blockingRecorder{release: make(chan struct{})},
			cleanup: func() {
				// The blocking recorder is unblocked after the turn so its
				// drain goroutine can exit; Close already returned without
				// waiting.
			},
		},
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			if blocking, ok := testCase.recorder.(*blockingRecorder); ok {
				defer close(blocking.release)
			}
			cfg := mustLoadConfig(t, controllerTestConfig)
			server := mustControllerServer(t, cfg, instanceWithRecorder(t, cfg, testCase.recorder), streamDoneRunner(nil, usage.Zero()))

			started := time.Now()
			response := perform(server.Handler(), http.MethodPost, RouteChat, minimalChatBody, nil)
			elapsed := time.Since(started)

			if response.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200", response.Code)
			}
			if !strings.Contains(response.Body.String(), `"session_id":"`) {
				t.Fatalf("turn did not complete; body = %q", response.Body.String())
			}
			if elapsed > 100*time.Millisecond {
				t.Fatalf("turn delayed by a faulty recorder: %v (Close must not wait)", elapsed)
			}
		})
	}
}

// jsonLogger returns a JSON-format logger and its buffer so tests can assert
// request-scoped fields by key. (The middleware uses the same logger instance
// as the controller in production, so a child built from the scope and a child
// built from the base carry the same values.)
func jsonLogger(t *testing.T) (*observability.Logger, *bytes.Buffer) {
	t.Helper()
	var buffer bytes.Buffer
	logger, err := observability.New(observability.Config{
		Level:  "debug",
		Format: observability.FormatJSON,
		Output: &buffer,
	})
	if err != nil {
		t.Fatalf("observability.New() error = %v", err)
	}
	return logger, &buffer
}

func jsonLogRecords(t *testing.T, buffer *bytes.Buffer) []map[string]any {
	t.Helper()
	raw := strings.TrimSpace(buffer.String())
	if raw == "" {
		return nil
	}
	var records []map[string]any
	for _, line := range strings.Split(raw, "\n") {
		if strings.TrimSpace(line) == "" {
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

func findLogRecord(t *testing.T, records []map[string]any, message string) map[string]any {
	t.Helper()
	for _, record := range records {
		if text, ok := record["msg"].(string); ok && strings.Contains(text, message) {
			return record
		}
	}
	t.Fatalf("no log record contains %q; records = %v", message, records)
	return nil
}

func requireLogString(t *testing.T, record map[string]any, key, want string) {
	t.Helper()
	got, ok := record[key].(string)
	if !ok {
		t.Fatalf("log field %q = %v, want string %q", key, record[key], want)
	}
	if got != want {
		t.Fatalf("log field %q = %q, want %q", key, got, want)
	}
}

// namedProvider is a minimal provider.Provider whose Name is scriptable, used
// to prove the recorder reports backend.Name() rather than a hardcoded
// protocol constant (N1).
type namedProvider struct {
	name string
}

func (p namedProvider) PrepareRequest(context.Context, provider.ChatRequest) (*provider.Request, error) {
	return nil, errors.New("unused in protocol test")
}
func (p namedProvider) NewStreamDecoder() provider.StreamDecoder { return nil }
func (p namedProvider) Model() string                            { return "canned" }
func (p namedProvider) Name() string                             { return p.name }

func TestServeChatRequestScopedLogging(t *testing.T) {
	cfg := mustLoadConfig(t, controllerTestConfig)
	logger, buffer := jsonLogger(t)
	recorder := &recordingRecorder{}
	inst := instanceWithRecorder(t, cfg, recorder)

	runner := runnerFunc(func(_ context.Context, in driver.Context, sink driver.EventSink) driver.Outcome {
		if in.Observer != nil {
			in.Observer.LlmCallFailed(0, "llm_rate_limit", "boom", time.Second)
		}
		if in.AttemptLog != nil {
			in.AttemptLog(driver.AttemptEvent{
				Iteration: 0,
				Attempt:   1,
				Status:    "HTTP 429 Too Many Requests",
				Retriable: true,
			})
		}
		sink.SendDone(usage.Zero())
		return driver.Outcome{Outcome: "success", LLMCalls: 1}
	})

	controller := NewController(runner, logger)
	server, err := New(Options{
		SnapshotSource: NewStaticSource(Snapshot{Config: cfg, Instance: inst}),
		Logger:         logger,
		Now:            fixedNow,
		Chat:           controller,
	})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	body := `{"messages":[{"role":"user","content":"hi"}],"invocation_id":"inv-1"}`
	response := perform(server.Handler(), http.MethodPost, RouteChat, body, map[string]string{
		"User-Agent": "atuin/18.17.0",
	})
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", response.Code)
	}

	records := jsonLogRecords(t, buffer)
	for _, message := range []string{"llm_call_failed", "llm_attempt"} {
		record := findLogRecord(t, records, message)
		requireLogString(t, record, "model_alias", "canned")
		requireLogString(t, record, "model_id", "canned")
		requireLogString(t, record, "protocol", "chat_completions")
		requireLogString(t, record, "invocation_id", "inv-1")
		requireLogString(t, record, "user_agent_version", "18.17.0")
		if trace, _ := record["trace_id"].(string); trace == "" {
			t.Fatalf("%s log record has no trace_id: %v", message, record)
		}
		if session, _ := record["session_id"].(string); session == "" {
			t.Fatalf("%s log record has no session_id: %v", message, record)
		}
	}

	attempt := findLogRecord(t, records, "llm_attempt")
	if got := attempt["attempt"]; got != float64(1) {
		t.Fatalf("llm_attempt attempt = %v, want 1", got)
	}
	if got := attempt["retriable"]; got != true {
		t.Fatalf("llm_attempt retriable = %v, want true", got)
	}
	requireLogString(t, attempt, "status", "HTTP 429 Too Many Requests")
}

func TestServeChatPreStreamLogCarriesTraceID(t *testing.T) {
	cfg := mustLoadConfig(t, controllerTestConfig)
	logger, buffer := jsonLogger(t)
	controller := NewController(streamDoneRunner(nil, usage.Zero()), logger)
	server, err := New(Options{
		SnapshotSource: NewStaticSource(Snapshot{Config: cfg, Instance: instanceWithRecorder(t, cfg, nil)}),
		Logger:         logger,
		Now:            fixedNow,
		Chat:           controller,
	})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	response := perform(server.Handler(), http.MethodPost, RouteChat, `{}`, nil)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", response.Code)
	}

	record := findLogRecord(t, jsonLogRecords(t, buffer), "request failed (pre-stream)")
	if trace, _ := record["trace_id"].(string); trace == "" {
		t.Fatalf("pre-stream failure log has no trace_id: %v", record)
	}
}

func TestServeChatSanitizesRecorderIdentifiers(t *testing.T) {
	cfg := mustLoadConfig(t, controllerTestConfig)
	recorder := &recordingRecorder{}
	server := mustControllerServer(t, cfg, instanceWithRecorder(t, cfg, recorder), streamDoneRunner(nil, usage.Zero()))

	rawInvocation := "bad\n\x1b[31m" + strings.Repeat("x", observability.MaxIdentifierLength+20)
	rawUserAgent := "atuin/1.0\nforged-record"
	body, err := json.Marshal(map[string]any{
		"messages":      []any{map[string]any{"role": "user", "content": "hi"}},
		"invocation_id": rawInvocation,
	})
	if err != nil {
		t.Fatalf("marshal body: %v", err)
	}

	response := perform(server.Handler(), http.MethodPost, RouteChat, string(body), map[string]string{
		"User-Agent": rawUserAgent,
	})
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", response.Code)
	}

	waitForRecorder(t, func() bool { return len(recorder.requestEvents()) == 1 })
	event := recorder.requestEvents()[0]

	if want := observability.SanitizeIdentifier(rawInvocation); event.InvocationID != want {
		t.Fatalf("recorded invocation_id = %q, want SanitizeIdentifier(raw) %q", event.InvocationID, want)
	}
	if strings.ContainsAny(event.InvocationID, "\n\r\x1b") {
		t.Fatalf("recorded invocation_id = %q; control characters survived", event.InvocationID)
	}
	if len([]rune(event.InvocationID)) > observability.MaxIdentifierLength {
		t.Fatalf("recorded invocation_id length = %d, want <= %d", len([]rune(event.InvocationID)), observability.MaxIdentifierLength)
	}

	// The parsed token is everything after "atuin/" (no space in this UA).
	if want := observability.SanitizeIdentifier("1.0\nforged-record"); event.ClientVersion != want {
		t.Fatalf("recorded client version = %q, want SanitizeIdentifier(raw) %q", event.ClientVersion, want)
	}
	if strings.ContainsAny(event.ClientVersion, "\n\r\x1b") {
		t.Fatalf("recorded client version = %q; control characters survived", event.ClientVersion)
	}
}

func TestServeChatSessionIDNonString(t *testing.T) {
	cfg := mustLoadConfig(t, controllerTestConfig)
	server := mustControllerServer(t, cfg, instanceWithRecorder(t, cfg, nil), streamDoneRunner(nil, usage.Zero()))

	body := `{"messages":[{"role":"user","content":"hi"}],"session_id":123}`
	response := perform(server.Handler(), http.MethodPost, RouteChat, body, nil)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", response.Code)
	}
	want := `{"error":"invalid_request","message":"Failed to decode request parameters: session_id must be a string"}`
	if got := strings.TrimSpace(response.Body.String()); got != want {
		t.Fatalf("body = %q, want %q", got, want)
	}
}

func TestServeChatInvocationIDNonString(t *testing.T) {
	cfg := mustLoadConfig(t, controllerTestConfig)
	server := mustControllerServer(t, cfg, instanceWithRecorder(t, cfg, nil), streamDoneRunner(nil, usage.Zero()))

	body := `{"messages":[{"role":"user","content":"hi"}],"invocation_id":123}`
	response := perform(server.Handler(), http.MethodPost, RouteChat, body, nil)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", response.Code)
	}
	want := `{"error":"invalid_request","message":"Failed to decode request parameters: invocation_id must be a string"}`
	if got := strings.TrimSpace(response.Body.String()); got != want {
		t.Fatalf("body = %q, want %q", got, want)
	}

	// A JSON null is the reference's optional None, not a type error.
	nullBody := `{"messages":[{"role":"user","content":"hi"}],"invocation_id":null}`
	response = perform(server.Handler(), http.MethodPost, RouteChat, nullBody, nil)
	if response.Code != http.StatusOK {
		t.Fatalf("invocation_id null status = %d, want 200", response.Code)
	}
}

func TestServeChatPassesPerModelSamplingToDriver(t *testing.T) {
	cfg := mustLoadConfig(t, sampledModelConfig)
	var captured driver.Context
	server := mustControllerServer(t, cfg, instanceWithRecorder(t, cfg, nil), streamDoneRunner(&captured, usage.Zero()))

	response := perform(server.Handler(), http.MethodPost, RouteChat, minimalChatBody, nil)
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", response.Code)
	}
	if captured.Temperature == nil || *captured.Temperature != 0.2 {
		t.Fatalf("driver Temperature = %v, want the model's 0.2", captured.Temperature)
	}
	if captured.MaxTokens == nil || *captured.MaxTokens != 123 {
		t.Fatalf("driver MaxTokens = %v, want the model's 123", captured.MaxTokens)
	}
}

func TestServeChatRecordsResolvedBackendProtocol(t *testing.T) {
	cfg := mustLoadConfig(t, controllerTestConfig)
	recorder := &recordingRecorder{}
	catalog := models.Catalog{
		Models:       []models.ModelAlias{{Alias: "canned", ModelID: "canned", VisibleInCLI: true}},
		DefaultAlias: "canned",
	}
	inst := instance.New(catalog, func(string, string) (provider.Provider, bool) {
		return namedProvider{name: "responses"}, true
	}, instance.WithRecorder(recorder))
	server := mustControllerServer(t, cfg, inst, streamDoneRunner(nil, usage.Zero()))

	response := perform(server.Handler(), http.MethodPost, RouteChat, minimalChatBody, nil)
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", response.Code)
	}

	waitForRecorder(t, func() bool { return len(recorder.requestEvents()) == 1 })
	if got := recorder.requestEvents()[0].Protocol; got != "responses" {
		t.Fatalf("RequestReceived.Protocol = %q, want backend.Name() %q", got, "responses")
	}
}

func TestServeChatRedactsOutcomeDetail(t *testing.T) {
	const secret = "sk-live-outcome-secret"
	cfg := mustLoadConfig(t, controllerTestConfig)
	recorder := &recordingRecorder{}
	var buffer bytes.Buffer
	logger, err := observability.New(observability.Config{Output: &buffer, Secrets: []string{secret}})
	if err != nil {
		t.Fatalf("observability.New() error = %v", err)
	}

	runner := runnerFunc(func(_ context.Context, _ driver.Context, sink driver.EventSink) driver.Outcome {
		sink.SendDone(usage.Zero())
		return driver.Outcome{
			Outcome:     "failed",
			ErrorCode:   "upstream_error",
			ErrorDetail: "upstream 500: Authorization: Bearer " + secret,
		}
	})
	controller := NewController(runner, logger)
	server, err := New(Options{
		SnapshotSource: NewStaticSource(Snapshot{Config: cfg, Instance: instanceWithRecorder(t, cfg, recorder)}),
		Logger:         logger,
		Now:            fixedNow,
		Chat:           controller,
	})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	response := perform(server.Handler(), http.MethodPost, RouteChat, minimalChatBody, nil)
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", response.Code)
	}

	waitForRecorder(t, func() bool { return len(recorder.outcomeEvents()) == 1 })
	detail := recorder.outcomeEvents()[0].ErrorDetail
	if strings.Contains(detail, secret) {
		t.Fatalf("Outcome.ErrorDetail leaked the secret: %q", detail)
	}
	if !strings.Contains(detail, observability.Redacted) {
		t.Fatalf("Outcome.ErrorDetail = %q, want the redaction marker", detail)
	}
}

func TestServeChatInspectorPayloadLimit(t *testing.T) {
	cfg := mustLoadConfig(t, limitedInspectorConfig)
	recorder := &recordingRecorder{}
	runner := runnerFunc(func(_ context.Context, _ driver.Context, sink driver.EventSink) driver.Outcome {
		sink.SendText(strings.Repeat("a", 1000))
		sink.SendDone(usage.Zero())
		return driver.Outcome{Outcome: "success", LLMCalls: 1}
	})
	server := mustControllerServer(t, cfg, instanceWithRecorder(t, cfg, recorder), runner)

	response := perform(server.Handler(), http.MethodPost, RouteChat, minimalChatBody, nil)
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", response.Code)
	}

	waitForRecorder(t, func() bool {
		for _, frame := range recorder.frameEvents() {
			if frame.Type == "text" {
				return true
			}
		}
		return false
	})
	for _, frame := range recorder.frameEvents() {
		if frame.Type != "text" {
			continue
		}
		if len(frame.Payload) > 64 {
			t.Fatalf("recorded text payload length = %d, want <= configured 64", len(frame.Payload))
		}
		if !strings.HasSuffix(frame.Payload, "...[truncated]") {
			t.Fatalf("recorded text payload = %q, want a truncation marker", frame.Payload)
		}
	}
}

func TestServeChatSilentDisconnect(t *testing.T) {
	cfg := mustLoadConfig(t, controllerTestConfig)
	inst := instanceWithRecorder(t, cfg, nil)
	controller := NewController(streamDoneRunner(nil, usage.Zero()), discardLogger(t))

	runnerCalled := false
	controller.runner = runnerFunc(func(context.Context, driver.Context, driver.EventSink) driver.Outcome {
		runnerCalled = true
		return driver.Outcome{Outcome: "success"}
	})

	scope := &Scope{
		Snapshot:    Snapshot{Config: cfg, Instance: inst},
		TraceID:     "trace-1",
		CurrentDate: prompt.FormatDate(fixedNow()),
		StartedAt:   fixedNow(),
		Params: map[string]any{
			"messages": []any{map[string]any{"role": "user", "content": "hi"}},
		},
	}
	writer := &failingWriter{}
	controller.ServeChat(writer, httptest.NewRequest(http.MethodPost, RouteChat, nil), scope)

	if runnerCalled {
		t.Fatal("runner ran even though the initial status write failed")
	}
	if writer.status != http.StatusOK {
		t.Fatalf("status = %d, want 200 headers", writer.status)
	}
	if got := writer.Header().Get("Content-Type"); got != "text/event-stream" {
		t.Fatalf("content-type = %q, want text/event-stream", got)
	}
	// A disconnect writes nothing: no 499 JSON body and no application/json.
	if got := writer.Header().Get("Content-Type"); strings.Contains(got, "application/json") {
		t.Fatalf("disconnect wrote a JSON body (content-type %q)", got)
	}
}

func readPromptGolden(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "testdata", "golden", "prompt", name+".txt"))
	if err != nil {
		t.Fatalf("read golden %s: %v", name, err)
	}
	return string(data)
}
