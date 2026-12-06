package httpapi

// Hostile-upstream robustness suite (blueprint P2-07). Every test boots the
// real stack - config loader, instance composition, driver, controller, and
// HTTP server - against a scripted OpenAI-compatible upstream and asserts both
// the client-visible outcome and the redaction rule: provider bytes and
// operator-only failure detail never reach the SSE stream.
//
// Covered here:
//
//   - an unparseable SSE frame mid-stream is generation_failed;
//   - an upstream that ends before [DONE]/finish_reason is upstream_error;
//   - [DONE] with an open tool call defensively completes that call;
//   - tool arguments that never form valid JSON are InvalidToolInput;
//   - 50 consecutive empty responses hit the iteration cap;
//   - a client abort mid-stream drains, cancels, and leaks no goroutine;
//   - a mid-protocol 429 classifies llm_rate_limit.
//
// Only loopback sockets are used, so the suite runs without network access.

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
	"time"

	appconfig "github.com/amurru/goatuin/internal/config"
	"github.com/amurru/goatuin/internal/engine/driver"
	webtransport "github.com/amurru/goatuin/internal/httpapi/transport"
	"github.com/amurru/goatuin/internal/instance"
	"github.com/amurru/goatuin/internal/observability"
)

// Fixed client-visible failures under test. They come from the loop's
// describeError table; the detail that produced them stays server-side.
const (
	e2eRobustGenerationFailed = "event: error\ndata: {\"message\":\"Failed to process LLM response\",\"code\":\"generation_failed\"}\n\n"
	e2eRobustUpstreamError    = "event: error\ndata: {\"message\":\"LLM request failed, please retry\",\"code\":\"upstream_error\"}\n\n"
)

// e2eRobustStart builds the full serving stack with a captured operator log.
// It mirrors e2eStartStack but swaps the discard logger for one that writes
// into a thread-safe buffer, so a test can prove an error detail was logged
// (and only logged). The guarded client is the driver default (nil client).
func e2eRobustStart(t *testing.T, toml string) (*e2eStack, *e2eSyncBuffer) {
	t.Helper()

	cfg, err := appconfig.LoadBytes([]byte(toml))
	if err != nil {
		t.Fatalf("config.LoadBytes() error = %v", err)
	}

	logs := &e2eSyncBuffer{}
	logger, err := observability.New(observability.Config{
		Level:  "debug",
		Format: observability.FormatText,
		Output: logs,
	})
	if err != nil {
		t.Fatalf("observability.New() error = %v", err)
	}

	build := instance.FromConfig(cfg,
		instance.WithObserver(instance.ObserverFromLogger(logger)),
		instance.WithWebTransport(webtransport.New()),
	)

	runner := driver.New(nil,
		driver.WithTotalTimeout(10*time.Second),
		driver.WithInactivityTimeout(5*time.Second),
		driver.WithRetryBackoff(5*time.Millisecond, 5*time.Millisecond),
	)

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

	return &e2eStack{config: cfg, instance: build, handler: handler, server: server}, logs
}

// e2eAssertNoUpstreamLeak fails when any operator-only string reaches the
// client. The caller passes the raw upstream payload fragments and the fixed
// detail phrases that must stop at the log boundary.
func e2eAssertNoUpstreamLeak(t *testing.T, body string, leaks ...string) {
	t.Helper()
	for _, leak := range leaks {
		if strings.Contains(body, leak) {
			t.Fatalf("operator-only detail %q leaked into the SSE stream: %q", leak, body)
		}
	}
}

// TestE2ERobustnessUnparseableFrameIsGenerationFailed sends a valid text chunk
// followed by a frame that is not JSON. The decoder's StreamProcessingFailed
// becomes the fixed generation_failed client error; the undecodable-chunk
// detail (byte count and summary) stays in the operator log.
func TestE2ERobustnessUnparseableFrameIsGenerationFailed(t *testing.T) {
	const rawFrame = "this is not json"

	upstream := e2eNewUpstream(t, func(writer http.ResponseWriter, _ *http.Request, _ []byte) {
		e2eStartSSE(writer)
		e2eWriteSSE(t, writer,
			`{"choices":[{"delta":{"content":"partial text"}}]}`,
			rawFrame,
		)
	})
	stack, logs := e2eRobustStart(t, e2eConfigTOML(upstream.endpoint(), nil, e2eModels(5, 2)))

	response, body := e2eChat(t, stack, e2eChatBody)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200 (the SSE stream starts before the malformed frame)", response.StatusCode)
	}
	if !strings.Contains(body, `"content":"partial text"`) {
		t.Fatalf("body missing the text streamed before the malformed frame; body = %q", body)
	}
	if !strings.Contains(body, e2eRobustGenerationFailed) {
		t.Fatalf("body missing the fixed generation_failed error; body = %q", body)
	}
	e2eAssertOrder(t, body, `"content":"partial text"`, "event: error")
	if strings.Contains(body, "event: done") {
		t.Fatalf("a decode failure produced a done frame; body = %q", body)
	}
	e2eAssertNoUpstreamLeak(t, body,
		rawFrame,
		"undecodable provider chunk",
		"StreamProcessingFailed",
	)
	if got := upstream.count(); got != 1 {
		t.Fatalf("upstream hits = %d, want 1 (a mid-stream decode failure is terminal)", got)
	}

	// The detail is not lost: it is an operator log line.
	e2eWaitFor(t, "operator log detail for the undecodable frame", func() bool {
		return strings.Contains(logs.String(), "undecodable provider chunk")
	})
	if got := logs.String(); !strings.Contains(got, "llm_call_failed") {
		t.Fatalf("operator log missing llm_call_failed; log = %q", got)
	}
}

// TestE2ERobustnessUpstreamCloseBeforeDoneIsUpstreamError ends the upstream
// response after one text chunk, with no finish_reason and no [DONE]. The
// driver's transport failure ("the LLM stream ended before the response
// completed") classifies as upstream_error; the detail is log-only.
func TestE2ERobustnessUpstreamCloseBeforeDoneIsUpstreamError(t *testing.T) {
	const upstreamDetail = "the LLM stream ended before the response completed"

	upstream := e2eNewUpstream(t, func(writer http.ResponseWriter, _ *http.Request, _ []byte) {
		e2eStartSSE(writer)
		e2eWriteSSE(t, writer,
			`{"choices":[{"delta":{"content":"truncated text"}}]}`,
		)
		// Returning closes the response body without a finish_reason or
		// [DONE]: the driver sees EOF mid-stream.
	})
	stack, logs := e2eRobustStart(t, e2eConfigTOML(upstream.endpoint(), nil, e2eModels(5, 2)))

	response, body := e2eChat(t, stack, e2eChatBody)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200 (the SSE stream starts before the upstream ends)", response.StatusCode)
	}
	if !strings.Contains(body, `"content":"truncated text"`) {
		t.Fatalf("body missing the text streamed before the close; body = %q", body)
	}
	if !strings.Contains(body, e2eRobustUpstreamError) {
		t.Fatalf("body missing the fixed upstream_error; body = %q", body)
	}
	e2eAssertOrder(t, body, `"content":"truncated text"`, "event: error")
	if strings.Contains(body, "event: done") {
		t.Fatalf("an early close produced a done frame; body = %q", body)
	}
	e2eAssertNoUpstreamLeak(t, body,
		upstreamDetail,
		"finish_reason",
		"[DONE]",
	)
	if got := upstream.count(); got != 1 {
		t.Fatalf("upstream hits = %d, want 1 (a mid-stream close is not retried)", got)
	}

	e2eWaitFor(t, "operator log detail for the truncated stream", func() bool {
		return strings.Contains(logs.String(), upstreamDetail)
	})
}

// TestE2ERobustnessDoneWithoutFinishClosesOpenToolCall proves the decoder's
// defensive close: [DONE] arrives with no finish_reason while a tool call is
// still open, so the tool completes from its accumulated argument bytes and the
// turn hands off to the client with the decoded input.
func TestE2ERobustnessDoneWithoutFinishClosesOpenToolCall(t *testing.T) {
	upstream := e2eNewUpstream(t, func(writer http.ResponseWriter, _ *http.Request, _ []byte) {
		e2eStartSSE(writer)
		e2eWriteSSE(t, writer,
			// Open the call; the arguments arrive split across two frames.
			`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_defensive","type":"function","function":{"name":"read_file","arguments":"{\"path\":"}}]}}]}`,
			`{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"notes.txt\"}"}}]}}]}`,
			// No finish_reason ever arrives. The defensive close must fire.
			`[DONE]`,
		)
	})
	stack, _ := e2eRobustStart(t, e2eConfigTOML(upstream.endpoint(), nil, e2eModels(5, 2)))

	response, body := e2eChat(t, stack, e2eChatBody)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", response.StatusCode)
	}

	// The tool call completed from the accumulated argument bytes; read_file
	// is a client tool, so the turn pauses for the client to execute it.
	const wantToolCall = "event: tool_call\ndata: {\"id\":\"call_defensive\",\"name\":\"read_file\",\"input\":{\"path\":\"notes.txt\"}}\n\n"
	if !strings.Contains(body, wantToolCall) {
		t.Fatalf("body missing the defensively closed tool call; body = %q", body)
	}
	e2eAssertOrder(t, body,
		"event: tool_call",
		"event: status\ndata: {\"state\":\"waiting_for_tools\"}\n\n",
		"event: done",
	)
	if strings.Contains(body, "event: error") {
		t.Fatalf("defensive close emitted an error frame; body = %q", body)
	}
	e2eAssertNoUpstreamLeak(t, body,
		`"tool_calls"`,
		`"index":0`,
		`"arguments"`,
		`"finish_reason"`,
		"[DONE]",
	)
	if got := upstream.count(); got != 1 {
		t.Fatalf("upstream hits = %d, want 1", got)
	}
}

// TestE2ERobustnessInvalidToolArgumentsIsGenerationFailed closes a tool call
// whose accumulated arguments never form valid JSON. The stream FSM reports
// InvalidToolInput, which the loop renders as the fixed generation_failed
// client error; the tool id and argument bytes stay operator-side.
func TestE2ERobustnessInvalidToolArgumentsIsGenerationFailed(t *testing.T) {
	upstream := e2eNewUpstream(t, func(writer http.ResponseWriter, _ *http.Request, _ []byte) {
		e2eStartSSE(writer)
		e2eWriteSSE(t, writer,
			// Arguments are missing their closing brace for good.
			`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_bad","function":{"name":"read_file","arguments":"{\"path\": \"leaky.txt\""}}]}}]}`,
			`{"choices":[{"delta":{},"finish_reason":"stop"}]}`,
			`[DONE]`,
		)
	})
	stack, logs := e2eRobustStart(t, e2eConfigTOML(upstream.endpoint(), nil, e2eModels(5, 2)))

	response, body := e2eChat(t, stack, e2eChatBody)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200 (the SSE stream starts before the tool completes)", response.StatusCode)
	}
	if !strings.Contains(body, e2eRobustGenerationFailed) {
		t.Fatalf("body missing the fixed generation_failed error; body = %q", body)
	}
	e2eAssertNoUpstreamLeak(t, body,
		"leaky.txt",
		"call_bad",
		"malformed tool-call input",
		"InvalidToolInput",
	)
	// The invalid tool call never becomes a client-visible handoff.
	if strings.Contains(body, "event: tool_call") || strings.Contains(body, "waiting_for_tools") {
		t.Fatalf("invalid tool input produced a tool frame; body = %q", body)
	}
	if strings.Contains(body, "event: done") {
		t.Fatalf("invalid tool input produced a done frame; body = %q", body)
	}
	if got := upstream.count(); got != 1 {
		t.Fatalf("upstream hits = %d, want 1", got)
	}

	e2eWaitFor(t, "operator log detail for the malformed tool input", func() bool {
		return strings.Contains(logs.String(), "malformed tool-call input")
	})
}

// TestE2ERobustnessEmptyResponsesHitIterationCap streams fifty consecutive
// empty finishes. The loop retries each empty response; the fifty-first
// iteration would exceed MaxToolIterations, so the turn ends with the fixed
// "Max tool execution limit reached" / generation_failed error and never a
// done frame.
func TestE2ERobustnessEmptyResponsesHitIterationCap(t *testing.T) {
	upstream := e2eNewUpstream(t, func(writer http.ResponseWriter, _ *http.Request, _ []byte) {
		e2eStartSSE(writer)
		e2eWriteSSE(t, writer, `{"choices":[{"delta":{},"finish_reason":"stop"}]}`)
		_, _ = fmt.Fprint(writer, "data: [DONE]\n\n")
	})
	stack, _ := e2eRobustStart(t, e2eConfigTOML(upstream.endpoint(), nil, e2eModels(5, 2)))

	response, body := e2eChat(t, stack, e2eChatBody)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", response.StatusCode)
	}
	want := "event: error\ndata: {\"message\":\"Max tool execution limit reached\",\"code\":\"generation_failed\"}\n\n"
	if !strings.Contains(body, want) {
		t.Fatalf("body missing the iteration-cap error; body = %q", body)
	}
	if strings.Contains(body, "event: done") {
		t.Fatalf("capped turn produced a done frame; body = %q", body)
	}
	if got := upstream.count(); got != 50 {
		t.Fatalf("upstream hits = %d, want 50 (one per iteration)", got)
	}
	e2eAssertNoUpstreamLeak(t, body, "finish_reason")
}

// TestE2ERobustnessClientAbortDrainsAndCancels cancels the client request
// mid-stream. The server drains the in-flight upstream generation (it
// completes), the turn outcome is cancelled with no further wire writes, and
// no goroutine is left behind.
func TestE2ERobustnessClientAbortDrainsAndCancels(t *testing.T) {
	upstreamDone := make(chan struct{})
	upstream := e2eNewUpstream(t, func(writer http.ResponseWriter, _ *http.Request, _ []byte) {
		defer close(upstreamDone)
		e2eStartSSE(writer)
		e2eWriteSSE(t, writer, `{"choices":[{"delta":{"content":"partial"}}]}`)
		time.Sleep(3 * time.Second)
		e2eWriteSSE(t, writer, `{"choices":[{"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`)
		_, _ = fmt.Fprint(writer, "data: [DONE]\n\n")
	})
	stack, _ := e2eRobustStart(t, e2eConfigTOML(upstream.endpoint(), nil, e2eModels(5, 2)))

	before := runtime.NumGoroutine()

	ctx, cancel := context.WithCancel(context.Background())
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, stack.server.URL+RouteChat, strings.NewReader(e2eChatBody))
	if err != nil {
		t.Fatalf("NewRequestWithContext error = %v", err)
	}
	request.Header.Set("Content-Type", "application/json")

	type result struct {
		data string
		err  error
	}
	done := make(chan result, 1)
	go func() {
		response, err := stack.server.Client().Do(request)
		if err != nil {
			done <- result{err: err}
			return
		}
		defer func() { _ = response.Body.Close() }()
		data, err := io.ReadAll(response.Body)
		done <- result{data: string(data), err: err}
	}()

	time.Sleep(500 * time.Millisecond)
	cancel()

	select {
	case <-upstreamDone:
	case <-time.After(10 * time.Second):
		t.Fatal("fake upstream did not finish draining after the client abort")
	}

	select {
	case res := <-done:
		if res.err == nil && res.data != "" {
			t.Fatalf("aborted turn wrote %q after disconnect; expected nothing further", res.data)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("aborted client request did not terminate")
	}

	deadline := time.Now().Add(10 * time.Second)
	for runtime.NumGoroutine() > before+3 && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if got := runtime.NumGoroutine(); got > before+3 {
		t.Fatalf("goroutines = %d, baseline = %d: turn goroutines leaked after abort", got, before)
	}
}

// TestE2ERobustnessMidProtocol429IsRateLimited sends a text delta followed by
// a 429 error chunk. The mid-stream failure is terminal (never retried) and
// classifies llm_rate_limit with the generic rate-limit message; the provider
// code and message stay out of the stream.
func TestE2ERobustnessMidProtocol429IsRateLimited(t *testing.T) {
	upstream := e2eNewUpstream(t, func(writer http.ResponseWriter, _ *http.Request, _ []byte) {
		e2eStartSSE(writer)
		e2eWriteSSE(t, writer,
			`{"choices":[{"delta":{"content":"partial"}}]}`,
			`{"error": {"code": 429, "message": "slow down", "type": "rate_limit_error"}}`,
		)
	})
	stack, logs := e2eRobustStart(t, e2eConfigTOML(upstream.endpoint(), nil, e2eModels(5, 2)))

	response, body := e2eChat(t, stack, e2eChatBody)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", response.StatusCode)
	}
	want := "event: error\ndata: {\"message\":\"LLM rate limit exceeded, please retry\",\"code\":\"llm_rate_limit\"}\n\n"
	if !strings.Contains(body, want) {
		t.Fatalf("body missing the rate-limit error; body = %q", body)
	}
	if strings.Contains(body, "event: done") {
		t.Fatalf("rate-limited turn produced a done frame; body = %q", body)
	}
	if got := upstream.count(); got != 1 {
		t.Fatalf("upstream hits = %d, want 1 (mid-stream failures are never retried)", got)
	}
	e2eAssertNoUpstreamLeak(t, body,
		"slow down",
		"rate_limit_error",
		"429",
	)
	e2eWaitFor(t, "operator log detail for the rate limit", func() bool {
		return strings.Contains(logs.String(), "slow down")
	})
}
