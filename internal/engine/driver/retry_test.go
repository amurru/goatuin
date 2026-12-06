package driver

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/amurru/goatuin/internal/provider/transport"
)

// sleepRecorder replaces the driver's real backoff sleep so retry tests do not
// wait for wall-clock backoff. It records every requested pause.
type sleepRecorder struct {
	mu     sync.Mutex
	pauses []time.Duration
}

func (r *sleepRecorder) sleep(context.Context, time.Duration) error { return nil }

func (r *sleepRecorder) record(_ context.Context, pause time.Duration) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.pauses = append(r.pauses, pause)
	return nil
}

func (r *sleepRecorder) total() time.Duration {
	r.mu.Lock()
	defer r.mu.Unlock()
	var total time.Duration
	for _, pause := range r.pauses {
		total += pause
	}
	return total
}

// instantRetries is the retry driver shape retry tests use: tiny computed
// backoff so only a provider Retry-After can make a pause long.
func instantRetries(t *testing.T) *Driver {
	t.Helper()
	return New(transport.NewClient(nil),
		WithRetryBackoff(time.Millisecond, time.Millisecond),
		WithInactivityTimeout(time.Minute),
	)
}

// SSE 200 arm shared by the retry tests: one chunk then a clean finish.
func writeSuccessfulRetryStream(t *testing.T, writer http.ResponseWriter) {
	t.Helper()
	startSSE(writer)
	writeSSE(t, writer,
		`{"choices":[{"delta":{"content":"Hello"}}]}`,
		`{"choices":[{"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":7,"completion_tokens":3}}`,
		`[DONE]`,
	)
}

// attemptCollector captures the per-attempt hook events delivered off the
// turn goroutine.
type attemptCollector struct {
	mu     sync.Mutex
	events []AttemptEvent
}

func (c *attemptCollector) add(event AttemptEvent) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.events = append(c.events, event)
}

func (c *attemptCollector) snapshot() []AttemptEvent {
	c.mu.Lock()
	defer c.mu.Unlock()
	events := make([]AttemptEvent, len(c.events))
	copy(events, c.events)
	return events
}

func TestAttemptLogRecordsPreStreamAttempts(t *testing.T) {
	t.Run("429 then 200 logs the retriable attempt only", func(t *testing.T) {
		var hits int32
		server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
			if atomic.AddInt32(&hits, 1) == 1 {
				writer.Header().Set("Retry-After", "1")
				writer.Header().Set("Content-Type", "application/json")
				writer.WriteHeader(http.StatusTooManyRequests)
				_, _ = writer.Write([]byte(`{"error":"slow down"}`))
				return
			}
			writeSuccessfulRetryStream(t, writer)
		}))
		defer server.Close()

		retries := 2
		in := baseContext(t, server.URL)
		in.Retries = &retries
		in.TimeoutSeconds = 5
		in.Recorder = &recordingRecorder{}
		in.Observer = &recordingObserver{}
		attempts := &attemptCollector{}
		in.AttemptLog = attempts.add

		driver := instantRetries(t)
		driver.sleep = (&sleepRecorder{}).sleep

		outcome := driver.Run(context.Background(), in, &fakeSink{})
		if outcome.Outcome != "success" {
			t.Fatalf("outcome = %q, want success", outcome.Outcome)
		}
		waitFor(t, "one attempt event", func() bool { return len(attempts.snapshot()) == 1 })

		events := attempts.snapshot()
		if len(events) != 1 {
			t.Fatalf("attempt events = %+v, want only the 429 pre-stream attempt", events)
		}
		if events[0].Iteration != 0 || events[0].Attempt != 1 {
			t.Fatalf("event = %+v, want iteration 0 attempt 1", events[0])
		}
		if !strings.Contains(events[0].Status, "429") {
			t.Fatalf("status = %q, want the 429 class", events[0].Status)
		}
		if strings.Contains(events[0].Status, "slow down") {
			t.Fatalf("status = %q, must not carry the upstream body", events[0].Status)
		}
		if !events[0].Retriable {
			t.Fatal("429 attempt marked non-retriable")
		}
	})

	t.Run("exhausted 5xx logs every attempt", func(t *testing.T) {
		var hits int32
		server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
			atomic.AddInt32(&hits, 1)
			writer.Header().Set("Content-Type", "application/json")
			writer.WriteHeader(http.StatusServiceUnavailable)
			_, _ = writer.Write([]byte(`{"error":"upstream down"}`))
		}))
		defer server.Close()

		retries := 2
		in := baseContext(t, server.URL)
		in.Retries = &retries
		in.TimeoutSeconds = 5
		in.Recorder = &recordingRecorder{}
		in.Observer = &recordingObserver{}
		attempts := &attemptCollector{}
		in.AttemptLog = attempts.add

		driver := instantRetries(t)
		driver.sleep = (&sleepRecorder{}).sleep

		outcome := driver.Run(context.Background(), in, &fakeSink{})
		if outcome.Outcome != "failed" || outcome.ErrorCode != "llm_unavailable" {
			t.Fatalf("outcome = %q/%q, want failed/llm_unavailable", outcome.Outcome, outcome.ErrorCode)
		}
		waitFor(t, "three attempt events", func() bool { return len(attempts.snapshot()) == 3 })

		events := attempts.snapshot()
		if len(events) != 3 {
			t.Fatalf("attempt events = %+v, want 3", events)
		}
		for index, event := range events {
			if event.Iteration != 0 || event.Attempt != index+1 {
				t.Fatalf("event %d = %+v, want iteration 0 attempt %d", index, event, index+1)
			}
			if !strings.Contains(event.Status, "503") {
				t.Fatalf("event %d status = %q, want the 503 class", index, event.Status)
			}
			if strings.Contains(event.Status, "upstream down") {
				t.Fatalf("event %d status = %q, must not carry the upstream body", index, event.Status)
			}
			if !event.Retriable {
				t.Fatalf("event %d marked non-retriable, want a 5xx class", index)
			}
		}
	})
}

func TestAttemptLogPerTurnHookWinsOverDriverOption(t *testing.T) {
	var hits int32
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&hits, 1)
		writer.WriteHeader(http.StatusBadRequest)
	}))
	defer server.Close()

	retries := 0
	in := baseContext(t, server.URL)
	in.Retries = &retries
	in.TimeoutSeconds = 5
	in.Recorder = &recordingRecorder{}
	in.Observer = &recordingObserver{}
	perTurn := &attemptCollector{}
	driverWide := &attemptCollector{}
	in.AttemptLog = perTurn.add

	driver := instantRetries(t)
	driver.attemptLog = driverWide.add
	driver.sleep = (&sleepRecorder{}).sleep

	driver.Run(context.Background(), in, &fakeSink{})
	waitFor(t, "per-turn attempt event", func() bool { return len(perTurn.snapshot()) == 1 })

	if got := perTurn.snapshot(); len(got) != 1 || got[0].Retriable {
		t.Fatalf("per-turn events = %+v, want one non-retriable 400", got)
	}
	if got := driverWide.snapshot(); len(got) != 0 {
		t.Fatalf("driver-wide events = %+v, want none when the turn supplies a hook", got)
	}
}

func TestRetriesRateLimitedAttemptThenSucceeds(t *testing.T) {
	var hits int32
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		if atomic.AddInt32(&hits, 1) == 1 {
			writer.Header().Set("Retry-After", "1")
			writer.Header().Set("Content-Type", "application/json")
			writer.WriteHeader(http.StatusTooManyRequests)
			_, _ = writer.Write([]byte(`{"error":"slow down"}`))
			return
		}
		writeSuccessfulRetryStream(t, writer)
	}))
	defer server.Close()

	retries := 2
	in := baseContext(t, server.URL)
	in.Retries = &retries
	in.TimeoutSeconds = 5
	in.Recorder = &recordingRecorder{}
	in.Observer = &recordingObserver{}

	driver := instantRetries(t)
	sleeps := &sleepRecorder{}
	driver.sleep = sleeps.record

	sink := &fakeSink{}
	outcome := driver.Run(context.Background(), in, sink)

	if outcome.Outcome != "success" {
		t.Fatalf("outcome = %q, want success (%+v)", outcome.Outcome, outcome)
	}
	if got := atomic.LoadInt32(&hits); got != 2 {
		t.Fatalf("upstream hits = %d, want exactly 2", got)
	}
	want := []string{"status:thinking", "text:Hello", "done"}
	if got := sink.wireStrings(); !equalStrings(got, want) {
		t.Fatalf("wire events = %v, want %v (no error frame from the 429)", got, want)
	}
	for _, event := range sink.wireStrings() {
		if strings.Contains(event, "slow down") || strings.Contains(event, "429") {
			t.Fatalf("rate-limit detail leaked into the stream: %q", event)
		}
	}
	// The provider asked for a second; the tiny computed backoff must not
	// shorten it.
	if total := sleeps.total(); total < time.Second {
		t.Fatalf("total backoff = %v, want at least the Retry-After of 1s", total)
	}
}

func TestRetriesExhausted503SurfacesUnavailable(t *testing.T) {
	var hits int32
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&hits, 1)
		writer.Header().Set("Content-Type", "application/json")
		writer.WriteHeader(http.StatusServiceUnavailable)
		_, _ = writer.Write([]byte(`{"error":"upstream down"}`))
	}))
	defer server.Close()

	retries := 2
	in := baseContext(t, server.URL)
	in.Retries = &retries
	in.TimeoutSeconds = 5
	in.Recorder = &recordingRecorder{}
	observer := &recordingObserver{}
	in.Observer = observer

	driver := instantRetries(t)
	driver.sleep = (&sleepRecorder{}).sleep

	sink := &fakeSink{}
	outcome := driver.Run(context.Background(), in, sink)

	if got := atomic.LoadInt32(&hits); got != 3 {
		t.Fatalf("upstream hits = %d, want 3 (budget 2 + first attempt)", got)
	}
	if outcome.Outcome != "failed" || outcome.ErrorCode != "llm_unavailable" {
		t.Fatalf("outcome = %q/%q, want failed/llm_unavailable", outcome.Outcome, outcome.ErrorCode)
	}
	want := []string{
		"status:thinking",
		"error:llm_unavailable:LLM service temporarily unavailable",
	}
	if got := sink.wireStrings(); !equalStrings(got, want) {
		t.Fatalf("wire events = %v, want %v", got, want)
	}
	waitFor(t, "LlmCallFailed", func() bool { return observer.count("llm_failed") == 1 })
	failed := findObserver(observer, "llm_failed")
	if !strings.Contains(failed.detail, "HTTP 503 Service Unavailable") {
		t.Fatalf("failure detail = %q, want the final status", failed.detail)
	}
}

func TestMidStreamFailureIsNeverRetried(t *testing.T) {
	var hits int32
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&hits, 1)
		startSSE(writer)
		writeSSE(t, writer, `{"choices":[{"delta":{"content":"partial"}}]}`)

		hijacker, ok := writer.(http.Hijacker)
		if !ok {
			t.Error("test response writer is not a hijacker")
			return
		}
		connection, _, err := hijacker.Hijack()
		if err != nil {
			t.Errorf("hijack: %v", err)
			return
		}
		_ = connection.Close()
	}))
	defer server.Close()

	retries := 2
	in := baseContext(t, server.URL)
	in.Retries = &retries
	in.TimeoutSeconds = 5
	in.Recorder = &recordingRecorder{}
	in.Observer = &recordingObserver{}

	driver := instantRetries(t)
	driver.sleep = (&sleepRecorder{}).sleep

	sink := &fakeSink{}
	outcome := driver.Run(context.Background(), in, sink)

	if got := atomic.LoadInt32(&hits); got != 1 {
		t.Fatalf("upstream hits = %d, want exactly 1 (mid-stream failures are not retried)", got)
	}
	if outcome.Outcome != "failed" || outcome.ErrorCode != "upstream_error" {
		t.Fatalf("outcome = %q/%q, want failed/upstream_error", outcome.Outcome, outcome.ErrorCode)
	}
	wire := sink.wireStrings()
	if !contains(wire, "text:partial") {
		t.Fatalf("wire events = %v, want the partial text before the failure", wire)
	}
	if !contains(wire, "error:upstream_error:LLM request failed, please retry") {
		t.Fatalf("wire events = %v, want the fixed upstream error", wire)
	}
	if lastIndexOf(wire, "status:thinking") != 0 {
		t.Fatalf("wire events = %v, want a single status (no retry attempt)", wire)
	}
}

// errorTransport fails every request with err and counts attempts.
type errorTransport struct {
	mu    sync.Mutex
	calls int
	err   error
}

func (t *errorTransport) RoundTrip(*http.Request) (*http.Response, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.calls++
	return nil, t.err
}

func (t *errorTransport) callCount() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.calls
}

func TestConnectionErrorIsRetriedThenSurfaced(t *testing.T) {
	failure := &errorTransport{err: errors.New("dial tcp 127.0.0.1:1: connect: connection refused")}

	retries := 2
	in := baseContext(t, "http://127.0.0.1:1")
	in.Retries = &retries
	in.TimeoutSeconds = 5
	in.Recorder = &recordingRecorder{}
	observer := &recordingObserver{}
	in.Observer = observer

	driver := New(&http.Client{Transport: failure},
		WithRetryBackoff(time.Millisecond, time.Millisecond),
		WithInactivityTimeout(time.Minute),
	)
	driver.sleep = (&sleepRecorder{}).sleep

	sink := &fakeSink{}
	outcome := driver.Run(context.Background(), in, sink)

	if got := failure.callCount(); got != 3 {
		t.Fatalf("attempts = %d, want 3", got)
	}
	if outcome.Outcome != "failed" || outcome.ErrorCode != "upstream_error" {
		t.Fatalf("outcome = %q/%q, want failed/upstream_error", outcome.Outcome, outcome.ErrorCode)
	}
	want := []string{"status:thinking", "error:upstream_error:LLM request failed, please retry"}
	if got := sink.wireStrings(); !equalStrings(got, want) {
		t.Fatalf("wire events = %v, want %v", got, want)
	}
	waitFor(t, "LlmCallFailed", func() bool { return observer.count("llm_failed") == 1 })
	if detail := findObserver(observer, "llm_failed").detail; !strings.Contains(detail, "connection refused") {
		t.Fatalf("failure detail = %q, want the transport cause", detail)
	}
}

func TestZeroRetryBudgetDisablesRetries(t *testing.T) {
	var hits int32
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&hits, 1)
		writer.WriteHeader(http.StatusTooManyRequests)
	}))
	defer server.Close()

	retries := 0
	in := baseContext(t, server.URL)
	in.Retries = &retries
	in.TimeoutSeconds = 5
	in.Recorder = &recordingRecorder{}
	in.Observer = &recordingObserver{}

	driver := instantRetries(t)
	driver.sleep = (&sleepRecorder{}).sleep

	sink := &fakeSink{}
	outcome := driver.Run(context.Background(), in, sink)

	if got := atomic.LoadInt32(&hits); got != 1 {
		t.Fatalf("upstream hits = %d, want 1 with a zero budget", got)
	}
	if outcome.ErrorCode != "llm_rate_limit" {
		t.Fatalf("error code = %q, want llm_rate_limit", outcome.ErrorCode)
	}
}

func TestDeterministicStatusIsNotRetried(t *testing.T) {
	var hits int32
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&hits, 1)
		writer.WriteHeader(http.StatusBadRequest)
	}))
	defer server.Close()

	retries := 2
	in := baseContext(t, server.URL)
	in.Retries = &retries
	in.TimeoutSeconds = 5
	in.Recorder = &recordingRecorder{}
	in.Observer = &recordingObserver{}

	driver := instantRetries(t)
	driver.sleep = (&sleepRecorder{}).sleep

	outcome := driver.Run(context.Background(), in, &fakeSink{})
	if got := atomic.LoadInt32(&hits); got != 1 {
		t.Fatalf("upstream hits = %d, want 1 for a 400", got)
	}
	if outcome.ErrorCode != "upstream_error" {
		t.Fatalf("error code = %q, want upstream_error", outcome.ErrorCode)
	}
}

// deadlineTransport blocks until the request context ends, exposing the
// per-attempt timeout. It counts attempts.
type deadlineTransport struct {
	mu    sync.Mutex
	calls int
}

func (t *deadlineTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	t.mu.Lock()
	t.calls++
	t.mu.Unlock()
	<-request.Context().Done()
	return nil, request.Context().Err()
}

func (t *deadlineTransport) callCount() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.calls
}

func TestAttemptTimeoutIsPerAttempt(t *testing.T) {
	blocking := &deadlineTransport{}

	retries := 1
	in := baseContext(t, "http://127.0.0.1:1")
	in.Retries = &retries
	in.Recorder = &recordingRecorder{}
	observer := &recordingObserver{}
	in.Observer = observer

	driver := New(&http.Client{Transport: blocking},
		WithTotalTimeout(40*time.Millisecond),
		WithRetryBackoff(time.Millisecond, time.Millisecond),
		WithInactivityTimeout(time.Second),
	)
	driver.sleep = (&sleepRecorder{}).sleep

	started := time.Now()
	outcome := driver.Run(context.Background(), in, &fakeSink{})
	elapsed := time.Since(started)

	if got := blocking.callCount(); got != 2 {
		t.Fatalf("attempts = %d, want 2 (the timeout is per attempt, not per call)", got)
	}
	if outcome.Outcome != "failed" || outcome.ErrorCode != "upstream_error" {
		t.Fatalf("outcome = %q/%q, want failed/upstream_error", outcome.Outcome, outcome.ErrorCode)
	}
	if !strings.Contains(outcome.ErrorDetail, "total timeout") {
		t.Fatalf("operator detail = %q, want the timeout message", outcome.ErrorDetail)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("turn took %v, want roughly two 40ms attempts", elapsed)
	}
}

func TestRetryBackoffJitterBoundsAndCap(t *testing.T) {
	const base = 500 * time.Millisecond
	const maximum = 8 * time.Second

	bare := []time.Duration{
		500 * time.Millisecond,
		time.Second,
		2 * time.Second,
		4 * time.Second,
		8 * time.Second,
		8 * time.Second,
		8 * time.Second,
	}
	for attempt, want := range bare {
		if got := retryBackoff(attempt, base, maximum, 0); got != want {
			t.Fatalf("retryBackoff(%d, jitter=0) = %v, want %v", attempt, got, want)
		}
	}

	for attempt := 0; attempt < 8; attempt++ {
		bareDelay := retryBackoff(attempt, base, maximum, 0)
		upper := bareDelay * 2
		if upper > maximum {
			upper = maximum
		}
		for _, jitter := range []float64{0, 0.25, 0.5, 0.999, 1} {
			got := retryBackoff(attempt, base, maximum, jitter)
			if got < bareDelay {
				t.Fatalf("retryBackoff(%d, jitter=%v) = %v, below the base %v", attempt, jitter, got, bareDelay)
			}
			if got > upper {
				t.Fatalf("retryBackoff(%d, jitter=%v) = %v, above %v", attempt, jitter, got, upper)
			}
		}
	}

	if got := retryBackoff(10, base, maximum, 0.5); got != maximum {
		t.Fatalf("retryBackoff with a huge attempt = %v, want the cap %v", got, maximum)
	}
	if got := retryBackoff(-1, base, maximum, 0); got != base {
		t.Fatalf("retryBackoff(-1) = %v, want the base %v", got, base)
	}
}

func TestRetryWaitHonoursRetryAfterAboveCap(t *testing.T) {
	policy := retryPolicy{
		base:   500 * time.Millisecond,
		cap:    8 * time.Second,
		jitter: func() float64 { return 0.99 },
	}

	if got := policy.wait(0, 0); got <= 500*time.Millisecond || got >= time.Second {
		t.Fatalf("computed backoff = %v, want jittered 500ms..1s", got)
	}
	if got := policy.wait(0, time.Second); got != time.Second {
		t.Fatalf("wait with Retry-After 1s = %v, want 1s (jitter must not shorten it)", got)
	}
	if got := policy.wait(0, 10*time.Second); got != 10*time.Second {
		t.Fatalf("wait with Retry-After 10s = %v, want 10s (above the 8s cap)", got)
	}
}

func TestParseRetryAfter(t *testing.T) {
	cases := []struct {
		value string
		want  time.Duration
	}{
		{"", 0},
		{"1", time.Second},
		{" 3 ", 3 * time.Second},
		{"0", 0},
		{"-2", 0},
		{"soon", 0},
		{"Wed, 21 Oct 2015 07:28:00 GMT", 0},
	}
	for _, testCase := range cases {
		if got := parseRetryAfter(testCase.value); got != testCase.want {
			t.Fatalf("parseRetryAfter(%q) = %v, want %v", testCase.value, got, testCase.want)
		}
	}
}

func TestRetriableStatus(t *testing.T) {
	for _, status := range []int{429, 500, 502, 503, 599} {
		if !retriableStatus(status) {
			t.Fatalf("retriableStatus(%d) = false, want true", status)
		}
	}
	for _, status := range []int{400, 401, 403, 404, 408, 422, 302, 600} {
		if retriableStatus(status) {
			t.Fatalf("retriableStatus(%d) = true, want false", status)
		}
	}
}
