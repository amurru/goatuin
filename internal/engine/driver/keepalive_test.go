package driver

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/amurru/goatuin/internal/provider/transport"
)

// fakeSink implements KeepaliveSink so the driver's sink-driven policy has a
// production-shaped target. The production SSE sink is covered byte-exactly in
// internal/httpapi/sink_test.go.
func (s *fakeSink) SendKeepalive() { s.add("keepalive", KeepaliveComment) }

func (s *fakeSink) LastWrite() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastWrite
}

func keepaliveCount(sink *fakeSink) int {
	count := 0
	for _, event := range sink.snapshot() {
		if event.kind == "keepalive" {
			count++
		}
	}
	return count
}

// TestKeepaliveCoversSilentUpstream scales the 45s / 15s scenario from the
// spec down to milliseconds: the upstream sends nothing until three keepalives
// have been observed, then the normal frames arrive. Exactly three comments
// must precede the first text frame.
func TestKeepaliveCoversSilentUpstream(t *testing.T) {
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		startSSE(writer)
		select {
		case <-release:
		case <-request.Context().Done():
			return
		}
		writeSSE(t, writer,
			`{"choices":[{"delta":{"content":"Hello"}}]}`,
			`{"choices":[{"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":7,"completion_tokens":3}}`,
			`[DONE]`,
		)
	}))
	defer server.Close()

	sink := &fakeSink{}
	in := baseContext(t, server.URL)
	in.Recorder = &recordingRecorder{}
	in.Observer = &recordingObserver{}

	const interval = 50 * time.Millisecond
	turn := New(transport.NewClient(nil),
		WithInactivityTimeout(5*time.Second),
		WithTotalTimeout(5*time.Second),
		WithKeepalive(interval, nil),
	)

	done := make(chan Outcome, 1)
	go func() { done <- turn.Run(context.Background(), in, sink) }()

	waitFor(t, "three keepalives during the silent upstream", func() bool {
		return keepaliveCount(sink) >= 3
	})
	close(release)

	var outcome Outcome
	select {
	case outcome = <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("turn did not finish after the upstream resumed")
	}

	if outcome.Outcome != "success" {
		t.Fatalf("outcome = %q, want success (%+v)", outcome.Outcome, outcome)
	}
	if got := keepaliveCount(sink); got != 3 {
		t.Fatalf("keepalives = %d, want exactly 3", got)
	}

	events := sink.snapshot()
	firstText := -1
	lastKeepalive := -1
	for index, event := range events {
		switch event.kind {
		case "keepalive":
			if event.value != KeepaliveComment {
				t.Fatalf("keepalive frame = %q, want byte-exact %q", event.value, KeepaliveComment)
			}
			lastKeepalive = index
		case "text":
			if firstText < 0 {
				firstText = index
			}
		}
	}
	if firstText < 0 {
		t.Fatalf("wire events = %v, want the first text frame", sink.wireStrings())
	}
	if lastKeepalive > firstText {
		t.Fatalf("keepalive after the first text frame: %v", sink.wireStrings())
	}

	// The ticker stops with the turn: no comments after done.
	count := keepaliveCount(sink)
	time.Sleep(2 * interval)
	if got := keepaliveCount(sink); got != count {
		t.Fatalf("keepalives continued after the turn ended: %d -> %d", count, got)
	}
	wire := sink.wireStrings()
	if !contains(wire, "done") {
		t.Fatalf("wire events = %v, want a done frame", wire)
	}
	if indexOf(wire, "done") < lastIndexOfKind(events, "keepalive") {
		t.Fatalf("keepalive recorded after done: %v", wire)
	}
}

// TestNoKeepaliveDuringFastTurn proves a turn that finishes inside the
// interval emits no comments at all.
func TestNoKeepaliveDuringFastTurn(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		startSSE(writer)
		writeSSE(t, writer,
			`{"choices":[{"delta":{"content":"Hello"}}]}`,
			`{"choices":[{"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`,
			`[DONE]`,
		)
	}))
	defer server.Close()

	sink := &fakeSink{}
	in := baseContext(t, server.URL)
	in.Recorder = &recordingRecorder{}
	in.Observer = &recordingObserver{}

	outcome := New(transport.NewClient(nil),
		WithInactivityTimeout(5*time.Second),
		WithTotalTimeout(5*time.Second),
		WithKeepalive(200*time.Millisecond, nil),
	).Run(context.Background(), in, sink)

	if outcome.Outcome != "success" {
		t.Fatalf("outcome = %q, want success", outcome.Outcome)
	}
	if got := keepaliveCount(sink); got != 0 {
		t.Fatalf("keepalives = %d, want 0 during a fast turn", got)
	}
}

// TestSinkKeepaliveDoesNotResetWatchdog pins the P1-06 invariant on the new
// sink-driven path: idle upstream still fails at the inactivity timeout even
// though keepalives are being written.
func TestSinkKeepaliveDoesNotResetWatchdog(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		startSSE(writer)
		<-request.Context().Done()
	}))
	defer server.Close()

	sink := &fakeSink{}
	in := baseContext(t, server.URL)
	in.Recorder = &recordingRecorder{}
	in.Observer = &recordingObserver{}

	turn := New(transport.NewClient(nil),
		WithInactivityTimeout(80*time.Millisecond),
		WithTotalTimeout(5*time.Second),
		WithKeepalive(20*time.Millisecond, nil),
	)

	started := time.Now()
	outcome := turn.Run(context.Background(), in, sink)
	elapsed := time.Since(started)

	if outcome.Outcome != "failed" {
		t.Fatalf("outcome = %q, want failed", outcome.Outcome)
	}
	if !strings.Contains(outcome.ErrorDetail, "no activity from the LLM stream within 80ms") {
		t.Fatalf("operator detail = %q, want the inactivity message", outcome.ErrorDetail)
	}
	if elapsed < 60*time.Millisecond || elapsed > 2*time.Second {
		t.Fatalf("watchdog fired after %v, want ~80ms despite keepalives", elapsed)
	}
	if got := keepaliveCount(sink); got < 1 {
		t.Fatalf("keepalives = %d, want at least one before the watchdog", got)
	}
	got := make([]string, 0, 2)
	for _, event := range sink.wireStrings() {
		if strings.HasPrefix(event, "keepalive:") {
			continue
		}
		got = append(got, event)
	}
	want := []string{"status:thinking", "error:upstream_error:LLM request failed, please retry"}
	if !equalStrings(got, want) {
		t.Fatalf("non-keepalive wire events = %v, want %v", got, want)
	}
}

// TestWithKeepaliveSecondsExposesConfigCadence covers the plumbing P1-11/cmd
// will use to pass config.Config.KeepaliveSeconds into driver construction.
func TestWithKeepaliveSecondsExposesConfigCadence(t *testing.T) {
	turn := New(nil, WithKeepaliveSeconds(15))
	if turn.keepaliveInterval != 15*time.Second {
		t.Fatalf("keepalive interval = %v, want 15s", turn.keepaliveInterval)
	}
	if turn.keepaliveWrite != nil {
		t.Fatal("sink-driven keepalive should not install a write hook")
	}

	turn = New(nil, WithKeepaliveSeconds(0))
	if turn.keepaliveInterval != 0 {
		t.Fatalf("keepalive interval = %v, want disabled", turn.keepaliveInterval)
	}
}

func lastIndexOfKind(events []wireEvent, kind string) int {
	for index := len(events) - 1; index >= 0; index-- {
		if events[index].kind == kind {
			return index
		}
	}
	return -1
}

// policySink is a minimal KeepaliveSink whose clock is fully controlled, so
// the reset rule can be tested without wall-clock timing.
type policySink struct {
	nopSink
	now    *time.Time
	last   time.Time
	writes int
}

func (s *policySink) SendKeepalive() {
	s.writes++
	s.last = *s.now
}

func (s *policySink) LastWrite() time.Time { return s.last }

func TestKeepaliveResetsOnAnyWrite(t *testing.T) {
	now := time.Unix(0, 0)
	sink := &policySink{now: &now, last: now}
	policy := NewKeepalive(15*time.Second, sink, func() time.Time { return now })

	now = now.Add(10 * time.Second)
	policy.Tick()
	if sink.writes != 0 {
		t.Fatalf("keepalive after 10s idle = %d writes, want 0", sink.writes)
	}

	// A regular wire frame at t=10s resets the idle clock.
	sink.last = now
	now = now.Add(14 * time.Second)
	policy.Tick()
	if sink.writes != 0 {
		t.Fatalf("keepalive 14s after the last write = %d writes, want 0", sink.writes)
	}

	now = now.Add(time.Second)
	policy.Tick()
	if sink.writes != 1 {
		t.Fatalf("keepalive 15s after the last write = %d writes, want 1", sink.writes)
	}
}
