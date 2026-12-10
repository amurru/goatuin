package inspector

// P3-06 acceptance tests for the ring inspector: full request detail, the
// 200-request bound, the 1024-slot drop-OLDEST persistence queue with its
// metrics, cancelled-turn timelines, error-detail vs client-facing payloads,
// poisoned-header redaction, content=off metadata-only capture, fault
// isolation, and concurrent-turn correlation.

import (
	"context"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/amurru/goatuin/internal/domain/usage"
	"github.com/amurru/goatuin/internal/instance"
	"github.com/amurru/goatuin/internal/observability"
	"github.com/amurru/goatuin/internal/store"
	"github.com/amurru/goatuin/internal/store/sqlite"
)

// fixedTime is a stable clock for timestamp assertions.
var fixedTime = time.Date(2026, time.December, 8, 10, 30, 0, 0, time.UTC)

func fixedClock() time.Time { return fixedTime }

// fakeRecorder stands in for the persistence leg. onCall runs before the event
// is recorded, so a test can stall, panic, or observe the consumer.
type fakeRecorder struct {
	mu     sync.Mutex
	events []string
	onCall func(kind string)
}

func (f *fakeRecorder) setOnCall(hook func(kind string)) {
	f.mu.Lock()
	f.onCall = hook
	f.mu.Unlock()
}

func (f *fakeRecorder) record(kind string) {
	f.mu.Lock()
	hook := f.onCall
	f.mu.Unlock()
	if hook != nil {
		hook(kind)
	}
	f.mu.Lock()
	f.events = append(f.events, kind)
	f.mu.Unlock()
}

func (f *fakeRecorder) snapshot() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.events...)
}

func (f *fakeRecorder) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.events)
}

func (f *fakeRecorder) RequestReceived(instance.RequestEvent) { f.record("request") }

func (f *fakeRecorder) Frame(event instance.FrameEvent) {
	f.record("frame:" + event.Type + ":" + event.Payload)
}

func (f *fakeRecorder) LlmCall(event instance.LlmCallEvent) {
	f.record(fmt.Sprintf("llm:%d", event.Iteration))
}

func (f *fakeRecorder) ServerTool(event instance.ServerToolEvent) {
	f.record("tool:" + event.Name)
}

func (f *fakeRecorder) Outcome(event instance.OutcomeEvent) {
	f.record("outcome:" + event.Outcome + ":" + event.ErrorDetail)
}

var _ instance.TurnRecorder = (*fakeRecorder)(nil)

// waitFor polls a condition with a deadline; the queue is asynchronous so
// every cross-goroutine assertion goes through it.
func waitFor(t *testing.T, what string, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func newTestRing(t *testing.T, options Options) (*Ring, *observability.Metrics) {
	t.Helper()
	metrics := observability.NewMetrics(observability.MetricsOptions{Version: "test"})
	if options.Metrics == nil {
		options.Metrics = metrics
	}
	if options.Clock == nil {
		options.Clock = fixedClock
	}
	if options.Scrubber == nil {
		options.Scrubber = observability.NewScrubber()
	}
	ring := NewRing(options)
	t.Cleanup(ring.Close)
	return ring, metrics
}

// metricValue reads one unlabelled family from the Prometheus text exposition.
func metricValue(t *testing.T, metrics *observability.Metrics, name string) float64 {
	t.Helper()
	for _, line := range strings.Split(metrics.Text(), "\n") {
		if !strings.HasPrefix(line, name+" ") {
			continue
		}
		value, err := strconv.ParseFloat(strings.TrimSpace(strings.TrimPrefix(line, name)), 64)
		if err != nil {
			t.Fatalf("parse %q: %v", line, err)
		}
		return value
	}
	t.Fatalf("metric %s not found in:\n%s", name, metrics.Text())
	return 0
}

func intPointer(value int) *int { return &value }

// scriptedTurn feeds one multi-iteration turn: two LLM calls, two server
// tools, delivered and muted frames, then the terminal outcome.
func scriptedTurn(recorder *RingInspector) {
	recorder.RequestReceived(instance.RequestEvent{
		TraceID:       "trace-1",
		SessionID:     "session-1",
		InvocationID:  "invocation-1",
		ModelAlias:    "fast",
		ModelID:       "provider/model",
		Protocol:      "chat_completions",
		ClientVersion: "1.2.3",
		PromptSHA256:  "abcdef",
		StartedAt:     fixedTime,
	})
	recorder.Frame(instance.FrameEvent{At: fixedTime, Type: "status", Payload: `{"state":"processing"}`, Delivered: true})
	recorder.LlmCall(instance.LlmCallEvent{
		Iteration: 1, Model: "provider/model", TTFTms: intPointer(100), DurationMs: 500,
		Usage: usage.Usage{InputTokens: 10, OutputTokens: 2, CachedTokens: 1},
	})
	recorder.ServerTool(instance.ServerToolEvent{Name: "web_search", DurationMs: 12})
	recorder.Frame(instance.FrameEvent{At: fixedTime.Add(time.Second), Type: "tool_call", Payload: `{"name":"web_search"}`, Delivered: true})
	recorder.LlmCall(instance.LlmCallEvent{
		Iteration: 2, Model: "provider/model", TTFTms: intPointer(50), DurationMs: 300,
		Usage: usage.Usage{InputTokens: 5, OutputTokens: 3},
	})
	recorder.ServerTool(instance.ServerToolEvent{Name: "read_file", DurationMs: 4})
	recorder.LlmCall(instance.LlmCallEvent{
		Iteration: 3, Model: "provider/model", TTFTms: intPointer(25), DurationMs: 100,
		Usage: usage.Usage{InputTokens: 2, OutputTokens: 1},
	})
	recorder.Frame(instance.FrameEvent{At: fixedTime.Add(2 * time.Second), Type: "text", Payload: `{"text":"muted"}`, Delivered: false})
	recorder.Outcome(instance.OutcomeEvent{
		Outcome: "success", DurationMs: 900,
		Usage: usage.Usage{InputTokens: 15, OutputTokens: 5, CachedTokens: 1},
	})
}

// TestRingKeepsFullRequestDetail is the scripted multi-iteration acceptance:
// the timeline, per-call TTFT/durations/usage, and the tool sequence in order.
func TestRingKeepsFullRequestDetail(t *testing.T) {
	ring, _ := newTestRing(t, Options{})
	next := &fakeRecorder{}
	recorder := ring.Recorder(next, CaptureOptions{})

	scriptedTurn(recorder)

	waitFor(t, "the persistence leg to drain", func() bool { return next.count() == 10 })

	snapshot := ring.Snapshot()
	if len(snapshot) != 1 {
		t.Fatalf("ring entries = %d, want 1", len(snapshot))
	}
	entry := snapshot[0]
	if entry.Request.TraceID != "trace-1" || entry.Request.ModelAlias != "fast" {
		t.Fatalf("request metadata = %+v", entry.Request)
	}
	if !entry.StartedAt.Equal(fixedTime) {
		t.Fatalf("started at = %v, want %v", entry.StartedAt, fixedTime)
	}

	if len(entry.Frames) != 3 {
		t.Fatalf("frames = %d, want 3", len(entry.Frames))
	}
	for index, want := range []struct {
		typ       string
		delivered bool
	}{
		{"status", true},
		{"tool_call", true},
		{"text", false},
	} {
		frame := entry.Frames[index]
		if frame.Type != want.typ || frame.Delivered != want.delivered {
			t.Errorf("frame %d = %s delivered=%t, want %s delivered=%t",
				index, frame.Type, frame.Delivered, want.typ, want.delivered)
		}
		if !frame.At.Equal(fixedTime.Add(time.Duration(index) * time.Second)) {
			t.Errorf("frame %d at = %v, want the emitted timestamp", index, frame.At)
		}
	}

	if len(entry.LlmCalls) != 3 {
		t.Fatalf("llm calls = %d, want 3", len(entry.LlmCalls))
	}
	first, second, third := entry.LlmCalls[0], entry.LlmCalls[1], entry.LlmCalls[2]
	if first.Iteration != 1 || first.TTFTms == nil || *first.TTFTms != 100 || first.DurationMs != 500 {
		t.Errorf("call 1 = %+v, want iteration 1 ttft 100 duration 500", first)
	}
	if first.Usage.InputTokens != 10 || first.Usage.OutputTokens != 2 || first.Usage.CachedTokens != 1 {
		t.Errorf("call 1 usage = %+v", first.Usage)
	}
	if second.Iteration != 2 || second.TTFTms == nil || *second.TTFTms != 50 || second.DurationMs != 300 {
		t.Errorf("call 2 = %+v, want iteration 2 ttft 50 duration 300", second)
	}
	if third.Iteration != 3 || third.TTFTms == nil || *third.TTFTms != 25 || third.DurationMs != 100 {
		t.Errorf("call 3 = %+v, want iteration 3 ttft 25 duration 100", third)
	}

	if len(entry.ServerTools) != 2 || entry.ServerTools[0].Name != "web_search" || entry.ServerTools[1].Name != "read_file" {
		t.Fatalf("tool sequence = %+v, want [web_search, read_file]", entry.ServerTools)
	}

	if entry.Outcome == nil {
		t.Fatal("outcome not recorded")
	}
	if entry.Outcome.Outcome != "success" || entry.Outcome.DurationMs != 900 {
		t.Fatalf("outcome = %+v, want success/900", entry.Outcome)
	}
	if entry.Outcome.Usage.InputTokens != 15 || entry.Outcome.Usage.OutputTokens != 5 {
		t.Fatalf("outcome usage = %+v", entry.Outcome.Usage)
	}

	// The persistence leg saw the same ordered stream.
	got := next.snapshot()
	want := []string{
		"request",
		"frame:status:" + `{"state":"processing"}`,
		"llm:1",
		"tool:web_search",
		"frame:tool_call:" + `{"name":"web_search"}`,
		"llm:2",
		"tool:read_file",
		"llm:3",
		"frame:text:" + `{"text":"muted"}`,
		"outcome:success:",
	}
	for index := range want {
		if index >= len(got) || got[index] != want[index] {
			t.Fatalf("persistence events = %v, want %v", got, want)
		}
	}
}

// TestRingIsBoundedToTwoHundred pins "last 200 requests".
func TestRingIsBoundedToTwoHundred(t *testing.T) {
	ring, _ := newTestRing(t, Options{})
	for index := 0; index < 250; index++ {
		recorder := ring.Recorder(instance.NullRecorder{}, CaptureOptions{})
		recorder.RequestReceived(instance.RequestEvent{TraceID: fmt.Sprintf("trace-%d", index)})
	}

	if got := ring.Len(); got != DefaultRingSize {
		t.Fatalf("ring length = %d, want %d", got, DefaultRingSize)
	}
	snapshot := ring.Snapshot()
	if snapshot[0].Request.TraceID != "trace-249" {
		t.Fatalf("newest = %q, want trace-249", snapshot[0].Request.TraceID)
	}
	if last := snapshot[len(snapshot)-1].Request.TraceID; last != "trace-50" {
		t.Fatalf("oldest = %q, want trace-50 (the first 50 evicted)", last)
	}
}

// TestQueueDropsOldestWhenFull pins the D20 policy exactly with a small queue:
// the oldest events are the ones lost.
func TestQueueDropsOldestWhenFull(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var startedOnce sync.Once

	next := &fakeRecorder{}
	next.setOnCall(func(string) {
		startedOnce.Do(func() { close(started) })
		<-release
	})

	ring, metrics := newTestRing(t, Options{QueueSize: 4})
	recorder := ring.Recorder(next, CaptureOptions{})
	recorder.RequestReceived(instance.RequestEvent{TraceID: "trace"})
	<-started

	for index := 1; index <= 6; index++ {
		recorder.Frame(instance.FrameEvent{Type: "text", Payload: fmt.Sprintf("f%d", index), Delivered: true})
	}
	if depth := ring.QueueDepth(); depth != 4 {
		t.Fatalf("queue depth = %d, want the 4-slot bound", depth)
	}
	if dropped := metricValue(t, metrics, "goatuin_inspector_dropped_total"); dropped != 2 {
		t.Fatalf("dropped = %v, want 2 (f1 and f2)", dropped)
	}

	close(release)
	ring.Close()
	waitFor(t, "the queue to drain", func() bool { return ring.QueueDepth() == 0 && next.count() == 5 })

	got := next.snapshot()
	want := []string{
		"request",
		"frame:text:f3",
		"frame:text:f4",
		"frame:text:f5",
		"frame:text:f6",
	}
	for index := range want {
		if got[index] != want[index] {
			t.Fatalf("persistence events = %v, want %v", got, want)
		}
	}
}

// TestStalledStoreDropsOverAThousandAndKeepsRing is the stalled-store
// acceptance: the turn completes, >1024 queued records drop, the counter
// increments, and the ring still shows the turn.
func TestStalledStoreDropsOverAThousandAndKeepsRing(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var startedOnce sync.Once

	next := &fakeRecorder{}
	next.setOnCall(func(string) {
		startedOnce.Do(func() { close(started) })
		<-release
	})

	ring, metrics := newTestRing(t, Options{})
	recorder := ring.Recorder(next, CaptureOptions{})
	recorder.RequestReceived(instance.RequestEvent{TraceID: "stalled"})
	<-started

	const frames = 2050
	for index := 0; index < frames; index++ {
		recorder.Frame(instance.FrameEvent{Type: "text", Payload: fmt.Sprintf("payload-%d", index), Delivered: true})
	}
	// Every call returned: the turn path never waits for the stalled store.

	waitFor(t, "the queue to fill", func() bool { return ring.QueueDepth() == DefaultQueueSize })
	dropped := metricValue(t, metrics, "goatuin_inspector_dropped_total")
	if dropped <= float64(DefaultQueueSize) {
		t.Fatalf("dropped = %v, want > %d", dropped, DefaultQueueSize)
	}
	if depth := metricValue(t, metrics, "goatuin_inspector_queue_depth"); depth != float64(DefaultQueueSize) {
		t.Fatalf("queue depth metric = %v, want %d", depth, DefaultQueueSize)
	}

	snapshot := ring.Snapshot()
	if len(snapshot) != 1 || snapshot[0].Request.TraceID != "stalled" {
		t.Fatalf("ring lost the turn: %+v", snapshot)
	}
	if len(snapshot[0].Frames) == 0 {
		t.Fatal("ring has no frames for the turn")
	}
	if snapshot[0].Outcome != nil {
		t.Fatal("unexpected outcome before it was emitted")
	}

	close(release)
	ring.Close()
	waitFor(t, "the queue to drain", func() bool { return ring.QueueDepth() == 0 })
}

// TestCancelledTurnKeepsCompleteTimeline: muted frames are recorded, never
// filtered - a disconnected turn keeps its whole frame timeline.
func TestCancelledTurnKeepsCompleteTimeline(t *testing.T) {
	ring, _ := newTestRing(t, Options{})
	next := &fakeRecorder{}
	recorder := ring.Recorder(next, CaptureOptions{})

	recorder.RequestReceived(instance.RequestEvent{TraceID: "cancelled", StartedAt: fixedTime})
	frames := []instance.FrameEvent{
		{At: fixedTime, Type: "status", Payload: "processing", Delivered: true},
		{At: fixedTime, Type: "text", Payload: "partial", Delivered: true},
		{At: fixedTime, Type: "text", Payload: "muted-1", Delivered: false},
		{At: fixedTime, Type: "tool_call", Payload: "muted-2", Delivered: false},
		{At: fixedTime, Type: "done", Payload: "muted-3", Delivered: false},
	}
	for _, frame := range frames {
		recorder.Frame(frame)
	}
	recorder.Outcome(instance.OutcomeEvent{Outcome: "cancelled", DurationMs: 10})

	entry := ring.Snapshot()[0]
	if len(entry.Frames) != len(frames) {
		t.Fatalf("frames = %d, want all %d (undelivered included)", len(entry.Frames), len(frames))
	}
	for index, want := range frames {
		got := entry.Frames[index]
		if got.Delivered != want.Delivered || got.Payload != want.Payload || got.Type != want.Type {
			t.Errorf("frame %d = %+v, want %+v", index, got, want)
		}
	}

	waitFor(t, "the persistence leg", func() bool { return next.count() == len(frames)+2 })
}

// TestErrorDetailKeepsUpstreamBodyFramesStayGeneric: the operator-side detail
// carries the upstream body; the client-facing frame payloads stay generic.
func TestErrorDetailKeepsUpstreamBodyFramesStayGeneric(t *testing.T) {
	ring, _ := newTestRing(t, Options{})
	recorder := ring.Recorder(&fakeRecorder{}, CaptureOptions{})

	recorder.RequestReceived(instance.RequestEvent{TraceID: "failed"})
	recorder.Frame(instance.FrameEvent{Type: "error", Payload: `{"message":"The upstream provider failed."}`, Delivered: true})
	recorder.Outcome(instance.OutcomeEvent{
		Outcome:     "failed",
		ErrorCode:   "upstream_error",
		ErrorDetail: `upstream 500: model 'canned' not found`,
	})

	entry := ring.Snapshot()[0]
	if entry.Outcome == nil || !strings.Contains(entry.Outcome.ErrorDetail, "model 'canned' not found") {
		t.Fatalf("error detail = %+v, want the upstream body", entry.Outcome)
	}
	if entry.Outcome.ErrorCode != "upstream_error" {
		t.Fatalf("error code = %q", entry.Outcome.ErrorCode)
	}
	for _, frame := range entry.Frames {
		if strings.Contains(frame.Payload, "canned") {
			t.Fatalf("client-facing frame leaked the upstream body: %q", frame.Payload)
		}
	}
}

// TestPoisonedAuthorizationHeaderNeverStored: a literal credential in a header
// (or a configured secret anywhere) never reaches the ring or the DB leg.
func TestPoisonedAuthorizationHeaderNeverStored(t *testing.T) {
	const poison = "sk-live-poison-abc123"
	ring, _ := newTestRing(t, Options{Scrubber: observability.NewScrubber(poison)})
	next := &fakeRecorder{}
	recorder := ring.Recorder(next, CaptureOptions{})

	recorder.RequestReceived(instance.RequestEvent{
		TraceID:   "trace\r\ninjected",
		SessionID: strings.Repeat("s", 400),
	})
	recorder.Frame(instance.FrameEvent{
		Type: "text", Payload: "Authorization: Bearer " + poison, Delivered: true,
	})
	recorder.Frame(instance.FrameEvent{
		Type: "text", Payload: "query key=" + poison, Delivered: true,
	})
	recorder.Outcome(instance.OutcomeEvent{
		Outcome: "failed", ErrorCode: "upstream_error",
		ErrorDetail: "sent Authorization: Bearer " + poison,
	})

	entry := ring.Snapshot()[0]
	for _, frame := range entry.Frames {
		if strings.Contains(frame.Payload, poison) {
			t.Fatalf("ring frame leaked the poisoned credential: %q", frame.Payload)
		}
	}
	if entry.Outcome == nil || strings.Contains(entry.Outcome.ErrorDetail, poison) {
		t.Fatalf("ring error detail leaked the poisoned credential: %+v", entry.Outcome)
	}
	if strings.Contains(entry.Request.TraceID, "\n") || strings.Contains(entry.Request.TraceID, "\r") {
		t.Fatalf("trace id not single-line-escaped: %q", entry.Request.TraceID)
	}
	if len([]rune(entry.Request.SessionID)) > observability.MaxIdentifierLength {
		t.Fatalf("session id length = %d, want <= %d", len([]rune(entry.Request.SessionID)), observability.MaxIdentifierLength)
	}

	waitFor(t, "the persistence leg", func() bool { return next.count() == 4 })
	for _, event := range next.snapshot() {
		if strings.Contains(event, poison) {
			t.Fatalf("persistence event leaked the poisoned credential: %q", event)
		}
	}
}

// TestContentOffStoresMetadataOnly: off keeps sizes and shapes, never payload
// bytes, on either leg.
func TestContentOffStoresMetadataOnly(t *testing.T) {
	ring, _ := newTestRing(t, Options{})
	next := &fakeRecorder{}
	recorder := ring.Recorder(next, CaptureOptions{Content: ContentOff})

	const body = "some conversation text"
	recorder.RequestReceived(instance.RequestEvent{TraceID: "off"})
	recorder.Frame(instance.FrameEvent{Type: "text", Payload: body, Delivered: true})
	recorder.Frame(instance.FrameEvent{Type: "text", Payload: "muted", Delivered: false})
	recorder.Outcome(instance.OutcomeEvent{Outcome: "success"})

	entry := ring.Snapshot()[0]
	if len(entry.Frames) != 2 {
		t.Fatalf("frames = %d, want 2", len(entry.Frames))
	}
	for index, frame := range entry.Frames {
		if frame.Payload != "" {
			t.Errorf("frame %d payload = %q, want empty with content off", index, frame.Payload)
		}
	}
	if entry.Frames[0].Size != len(body) {
		t.Errorf("frame 0 size = %d, want %d", entry.Frames[0].Size, len(body))
	}
	if entry.Frames[0].Type != "text" || !entry.Frames[0].Delivered {
		t.Errorf("frame 0 metadata = %+v, want type/delivered preserved", entry.Frames[0])
	}

	waitFor(t, "the persistence leg", func() bool { return next.count() == 4 })
	for _, event := range next.snapshot() {
		if strings.Contains(event, body) {
			t.Fatalf("content off persisted payload bytes: %q", event)
		}
	}
}

// TestPayloadsAreTruncated: D8's per-payload cap applies to frames and to the
// operator error detail, on a UTF-8 boundary.
func TestPayloadsAreTruncated(t *testing.T) {
	ring, _ := newTestRing(t, Options{})
	recorder := ring.Recorder(&fakeRecorder{}, CaptureOptions{MaxPayloadBytes: 16})

	recorder.RequestReceived(instance.RequestEvent{TraceID: "trunc"})
	recorder.Frame(instance.FrameEvent{Type: "text", Payload: strings.Repeat("é", 40), Delivered: true})
	recorder.Outcome(instance.OutcomeEvent{Outcome: "failed", ErrorDetail: strings.Repeat("x", 100)})

	entry := ring.Snapshot()[0]
	if payload := entry.Frames[0].Payload; len(payload) > 16 || !strings.HasSuffix(payload, truncationMarker) {
		t.Fatalf("frame payload = %q (len %d), want <= 16 bytes ending in the marker", payload, len(payload))
	}
	if !utf8Valid(entry.Frames[0].Payload) {
		t.Fatalf("truncation split a UTF-8 sequence: %q", entry.Frames[0].Payload)
	}
	if detail := entry.Outcome.ErrorDetail; len(detail) > 16 {
		t.Fatalf("error detail length = %d, want <= 16", len(detail))
	}
}

func utf8Valid(value string) bool {
	for _, runeValue := range value {
		if runeValue == '\uFFFD' {
			return false
		}
	}
	return true
}

// TestRecorderFailuresNeverEscape injects faults at the ring, at the queue, and
// in the persistence leg: the turn keeps going and the other leg still works.
func TestRecorderFailuresNeverEscape(t *testing.T) {
	ring, _ := newTestRing(t, Options{})
	next := &fakeRecorder{}
	recorder := ring.Recorder(next, CaptureOptions{})
	recorder.RequestReceived(instance.RequestEvent{TraceID: "faults"})

	// Fault at the ring: the DB leg still receives the frame.
	ring.fault = func(operation string) {
		if operation == "frame.ring" {
			panic("injected ring fault")
		}
	}
	recorder.Frame(instance.FrameEvent{Type: "text", Payload: "ring-fault", Delivered: true})
	waitFor(t, "the queued frame", func() bool { return next.count() == 2 })

	// Fault at the queue: the ring still records the frame.
	ring.fault = func(operation string) {
		if operation == "frame.queue" {
			panic("injected queue fault")
		}
	}
	recorder.Frame(instance.FrameEvent{Type: "text", Payload: "queue-fault", Delivered: true})
	entry := ring.Snapshot()[0]
	if len(entry.Frames) != 1 || entry.Frames[0].Payload != "queue-fault" {
		t.Fatalf("ring frames = %+v, want the queue-fault frame recorded", entry.Frames)
	}
	ring.fault = nil

	// Fault in the persistence leg: the worker recovers and keeps draining.
	next.setOnCall(func(kind string) {
		if strings.HasPrefix(kind, "frame:") && strings.Contains(kind, "boom") {
			panic("injected store fault")
		}
	})
	recorder.Frame(instance.FrameEvent{Type: "text", Payload: "boom", Delivered: true})
	recorder.Frame(instance.FrameEvent{Type: "text", Payload: "after", Delivered: true})
	waitFor(t, "the worker to survive", func() bool {
		events := next.snapshot()
		return len(events) > 0 && events[len(events)-1] == "frame:text:after"
	})

	// A closed ring never panics on later events; the ring still records.
	ring.Close()
	recorder.Frame(instance.FrameEvent{Type: "text", Payload: "after-close", Delivered: true})
	if frames := ring.Snapshot()[0].Frames; frames[len(frames)-1].Payload != "after-close" {
		t.Fatalf("ring stopped recording after Close: %+v", frames)
	}
}

// TestConcurrentTurnsStayCorrelated: each request's recorder is its own view,
// so interleaved turns never mix frames even though the ring is shared.
func TestConcurrentTurnsStayCorrelated(t *testing.T) {
	ring, _ := newTestRing(t, Options{})

	const turns = 8
	const frames = 50
	var wait sync.WaitGroup
	for turn := 0; turn < turns; turn++ {
		wait.Add(1)
		go func(turn int) {
			defer wait.Done()
			recorder := ring.Recorder(instance.NullRecorder{}, CaptureOptions{})
			trace := fmt.Sprintf("trace-%d", turn)
			recorder.RequestReceived(instance.RequestEvent{TraceID: trace})
			for index := 0; index < frames; index++ {
				recorder.Frame(instance.FrameEvent{Type: "text", Payload: trace, Delivered: true})
			}
			recorder.Outcome(instance.OutcomeEvent{Outcome: "success"})
		}(turn)
	}
	wait.Wait()

	snapshot := ring.Snapshot()
	if len(snapshot) != turns {
		t.Fatalf("ring entries = %d, want %d", len(snapshot), turns)
	}
	for _, entry := range snapshot {
		if len(entry.Frames) != frames {
			t.Fatalf("%s frames = %d, want %d", entry.Request.TraceID, len(entry.Frames), frames)
		}
		for _, frame := range entry.Frames {
			if frame.Payload != entry.Request.TraceID {
				t.Fatalf("%s received a frame from another turn: %q", entry.Request.TraceID, frame.Payload)
			}
		}
	}
}

// TestSecondOutcomeIgnored: exactly one outcome is kept (3.11 contract).
func TestSecondOutcomeIgnored(t *testing.T) {
	ring, _ := newTestRing(t, Options{})
	recorder := ring.Recorder(instance.NullRecorder{}, CaptureOptions{})
	recorder.RequestReceived(instance.RequestEvent{TraceID: "once"})
	recorder.Outcome(instance.OutcomeEvent{Outcome: "success", DurationMs: 5})
	recorder.Outcome(instance.OutcomeEvent{Outcome: "failed", DurationMs: 99})

	entry := ring.Snapshot()[0]
	if entry.Outcome == nil || entry.Outcome.Outcome != "success" || entry.Outcome.DurationMs != 5 {
		t.Fatalf("outcome = %+v, want the first one (success/5)", entry.Outcome)
	}
}

// TestQueuedPersistenceLegWritesStore composes the real stack - ring, bounded
// queue, SQLite-backed store recorder - and reads the persisted request back:
// the queued DB leg maps the same scripted turn the ring saw.
func TestQueuedPersistenceLegWritesStore(t *testing.T) {
	st, err := sqlite.Open(filepath.Join(t.TempDir(), "inspector.db"))
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	if err := st.Migrate(); err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	ring, _ := newTestRing(t, Options{})
	recorder := ring.Recorder(
		store.NewRequestRecorder(st, store.RecorderOptions{MaxPayloadBytes: 4096, Clock: fixedClock}),
		CaptureOptions{},
	)

	scriptedTurn(recorder)

	ctx := context.Background()
	waitFor(t, "the queued request row", func() bool {
		rows, err := st.ListRecent(ctx, store.RequestFilter{})
		return err == nil && len(rows) == 1 && rows[0].Outcome == "success"
	})
	rows, err := st.ListRecent(ctx, store.RequestFilter{})
	if err != nil {
		t.Fatalf("ListRecent: %v", err)
	}
	detail, err := st.GetRequest(ctx, rows[0].ID)
	if err != nil {
		t.Fatalf("GetRequest: %v", err)
	}
	if len(detail.Turns) != 3 {
		t.Fatalf("persisted turns = %d, want 3", len(detail.Turns))
	}
	if detail.TTFTms == nil || *detail.TTFTms != 100 {
		t.Fatalf("persisted request ttft = %v, want the first call's 100", detail.TTFTms)
	}
	names := detail.Turns[len(detail.Turns)-1].ToolNames
	if strings.Join(names, ",") != "web_search,read_file" {
		t.Fatalf("persisted tool sequence = %v, want [web_search read_file]", names)
	}
	if !strings.Contains(detail.ResponsePayload, `"delivered":false`) {
		t.Fatalf("persisted timeline lost the muted frame:\n%s", detail.ResponsePayload)
	}

	waitFor(t, "the queue to drain", func() bool { return ring.QueueDepth() == 0 })
}

// TestRequestPayloadRedactedTruncatedAcrossLegs is the M1 acceptance on the
// real stack: the captured request body is stored, DEV-4-redacted by the
// inspector, and strictly truncated - in the ring and in request_log.
func TestRequestPayloadRedactedTruncatedAcrossLegs(t *testing.T) {
	st, err := sqlite.Open(filepath.Join(t.TempDir(), "payload.db"))
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	if err := st.Migrate(); err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	const poison = "sk-live-request-secret"
	ring, _ := newTestRing(t, Options{Scrubber: observability.NewScrubber(poison)})
	recorder := ring.Recorder(
		store.NewRequestRecorder(st, store.RecorderOptions{MaxPayloadBytes: 96}),
		CaptureOptions{MaxPayloadBytes: 96},
	)
	body := `{"messages":[{"role":"user","content":"` + poison + ` ` + strings.Repeat("x", 400) + `"}]}`
	recorder.RequestReceived(instance.RequestEvent{TraceID: "payload", ModelAlias: "fast", RequestPayload: body})
	recorder.Outcome(instance.OutcomeEvent{Outcome: "success"})

	entry := ring.Snapshot()[0]
	if strings.Contains(entry.Request.RequestPayload, poison) {
		t.Fatalf("ring request payload leaked the credential: %q", entry.Request.RequestPayload)
	}
	if len(entry.Request.RequestPayload) > 96 || !strings.HasSuffix(entry.Request.RequestPayload, truncationMarker) {
		t.Fatalf("ring request payload = %q (len %d), want <= 96 ending in the marker",
			entry.Request.RequestPayload, len(entry.Request.RequestPayload))
	}

	ctx := context.Background()
	waitFor(t, "the persisted request row", func() bool {
		rows, err := st.ListRecent(ctx, store.RequestFilter{})
		return err == nil && len(rows) == 1
	})
	rows, err := st.ListRecent(ctx, store.RequestFilter{})
	if err != nil {
		t.Fatalf("ListRecent: %v", err)
	}
	detail, err := st.GetRequest(ctx, rows[0].ID)
	if err != nil {
		t.Fatalf("GetRequest: %v", err)
	}
	if strings.Contains(detail.RequestPayload, poison) {
		t.Fatalf("stored request payload leaked the credential: %q", detail.RequestPayload)
	}
	if len(detail.RequestPayload) > 96 || !strings.HasSuffix(detail.RequestPayload, truncationMarker) {
		t.Fatalf("stored request payload = %q (len %d), want <= 96 ending in the marker",
			detail.RequestPayload, len(detail.RequestPayload))
	}
}

// TestQueueDroppingRequestStartDropsWholeRequestOnce is the L1 acceptance:
// evicting a request's first event discards the rest of that request, counts
// one drop for it, and later events are suppressed rather than silently
// no-oping against a row that will never exist.
func TestQueueDroppingRequestStartDropsWholeRequestOnce(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var startedOnce sync.Once

	next := &fakeRecorder{}
	next.setOnCall(func(string) {
		startedOnce.Do(func() { close(started) })
		<-release
	})

	ring, metrics := newTestRing(t, Options{QueueSize: 4})
	// A sentinel request occupies the consumer so everything below queues.
	sentinel := ring.Recorder(next, CaptureOptions{})
	sentinel.RequestReceived(instance.RequestEvent{TraceID: "sentinel"})
	<-started

	victim := ring.Recorder(next, CaptureOptions{})
	victim.RequestReceived(instance.RequestEvent{TraceID: "victim"})
	victim.Frame(instance.FrameEvent{Type: "text", Payload: "victim-1", Delivered: true})
	victim.Frame(instance.FrameEvent{Type: "text", Payload: "victim-2", Delivered: true})
	other := ring.Recorder(next, CaptureOptions{})
	other.RequestReceived(instance.RequestEvent{TraceID: "other"})
	// The queue is full; this evicts the victim's RequestReceived.
	newcomer := ring.Recorder(next, CaptureOptions{})
	newcomer.RequestReceived(instance.RequestEvent{TraceID: "newcomer"})
	// The victim is dropped as a unit: this is suppressed.
	victim.Frame(instance.FrameEvent{Type: "text", Payload: "victim-3", Delivered: true})

	if dropped := metricValue(t, metrics, "goatuin_inspector_dropped_total"); dropped != 1 {
		t.Fatalf("dropped = %v, want 1 (one request, not one per event)", dropped)
	}

	close(release)
	ring.Close()
	waitFor(t, "the queue to drain", func() bool { return ring.QueueDepth() == 0 })

	got := next.snapshot()
	for _, event := range got {
		if strings.Contains(event, "victim") {
			t.Fatalf("victim event persisted after its request start was dropped: %v", got)
		}
	}
	if len(got) != 3 {
		t.Fatalf("persistence events = %v, want the three surviving request starts", got)
	}
}

// TestRingLookupByTraceID pins the read path the admin detail page uses to
// prefer the live ring over the stored row (M3).
func TestRingLookupByTraceID(t *testing.T) {
	ring, _ := newTestRing(t, Options{})
	recorder := ring.Recorder(instance.NullRecorder{}, CaptureOptions{})
	recorder.RequestReceived(instance.RequestEvent{TraceID: "lookup-me", ModelAlias: "fast"})

	if _, ok := ring.Lookup("missing"); ok {
		t.Fatal("Lookup found a request that was never recorded")
	}
	if _, ok := ring.Lookup(""); ok {
		t.Fatal("Lookup matched the empty trace id")
	}
	entry, ok := ring.Lookup("lookup-me")
	if !ok || entry.Request.TraceID != "lookup-me" || entry.Request.ModelAlias != "fast" {
		t.Fatalf("Lookup = %+v/%v, want the recorded entry", entry, ok)
	}
}
