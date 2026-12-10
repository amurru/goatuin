package sqlite

// Recorder persistence leg tests (P3-02 3.11 mapping): a scripted turn maps to
// exactly 1 request row + N turn rows + 1 usage row, frame events stay in the
// ring and land in response_payload, and every failure stays best-effort.

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/amurru/goatuin/internal/domain/usage"
	"github.com/amurru/goatuin/internal/instance"
	"github.com/amurru/goatuin/internal/store"
)

func intPointer(value int) *int { return &value }

// storedTimelineLine mirrors one JSON line of the persisted frame timeline.
type storedTimelineLine struct {
	Time      string `json:"time"`
	Type      string `json:"type"`
	Payload   string `json:"payload"`
	Delivered bool   `json:"delivered"`
	Dropped   int    `json:"dropped"`
}

// decodeTimeline splits and decodes the persisted timeline, failing on any line
// that is not a JSON object (the whole point of the format).
func decodeTimeline(t *testing.T, payload string) []storedTimelineLine {
	t.Helper()
	var lines []storedTimelineLine
	for _, raw := range strings.Split(payload, "\n") {
		if raw == "" {
			continue
		}
		var line storedTimelineLine
		if err := json.Unmarshal([]byte(raw), &line); err != nil {
			t.Fatalf("timeline line %q is not a JSON object: %v", raw, err)
		}
		lines = append(lines, line)
	}
	return lines
}

// findTimeline returns the first decoded line matching typ (and payload when
// payload is non-empty), or nil.
func findTimeline(lines []storedTimelineLine, typ, payload string) *storedTimelineLine {
	for index := range lines {
		if lines[index].Type != typ {
			continue
		}
		if payload == "" || lines[index].Payload == payload {
			return &lines[index]
		}
	}
	return nil
}

// scriptedTurn feeds one multi-iteration request through a recorder.
func TestRequestRecorderMapsTurn(t *testing.T) {
	st := openTestStore(t)
	startedAt := time.Date(2026, time.December, 8, 10, 0, 0, 0, time.UTC)
	recorder := store.NewRequestRecorder(st, store.RecorderOptions{
		MaxPayloadBytes: 4096,
		Clock:           func() time.Time { return startedAt },
	})

	recorder.RequestReceived(instance.RequestEvent{
		TraceID: "trace", SessionID: "session", InvocationID: "invocation",
		ModelAlias: "fast", ModelID: "provider-model", Protocol: "chat_completions",
		ClientVersion: "1.0", PromptSHA256: "sha", StartedAt: startedAt,
		RequestPayload: `{"messages":[{"role":"user","content":"hi"}]}`,
	})
	recorder.Frame(instance.FrameEvent{At: startedAt, Type: "status", Payload: "processing", Delivered: true})
	recorder.LlmCall(instance.LlmCallEvent{
		Iteration: 1, Model: "provider-model", TTFTms: intPointer(100), DurationMs: 500,
		Usage: usage.Usage{InputTokens: 10, OutputTokens: 2, CachedTokens: 1},
	})
	recorder.ServerTool(instance.ServerToolEvent{Name: "web_search", DurationMs: 12})
	recorder.Frame(instance.FrameEvent{At: startedAt.Add(time.Second), Type: "tool_call", Payload: "web_search", Delivered: true})
	recorder.LlmCall(instance.LlmCallEvent{
		Iteration: 2, Model: "provider-model", TTFTms: intPointer(50), DurationMs: 300,
		Usage: usage.Usage{InputTokens: 5, OutputTokens: 3},
	})
	recorder.Frame(instance.FrameEvent{At: startedAt.Add(2 * time.Second), Type: "text", Payload: "muted", Delivered: false})
	recorder.Outcome(instance.OutcomeEvent{
		Outcome: "success", DurationMs: 900,
		Usage: usage.Usage{InputTokens: 15, OutputTokens: 5, CachedTokens: 1, ProviderCost: intPointer(42)},
	})
	// A second Outcome is ignored (exactly one per request).
	recorder.Outcome(instance.OutcomeEvent{Outcome: "failed"})

	ctx := context.Background()
	if rows := countRows(t, st, `SELECT COUNT(*) FROM request_log`); rows != 1 {
		t.Fatalf("request rows = %d, want 1", rows)
	}
	var requestID int64
	detail, err := func() (store.RequestDetail, error) {
		rows, err := st.ListRecent(ctx, store.RequestFilter{})
		if err != nil {
			return store.RequestDetail{}, err
		}
		requestID = rows[0].ID
		return st.GetRequest(ctx, requestID)
	}()
	if err != nil {
		t.Fatalf("GetRequest: %v", err)
	}
	if detail.Outcome != "success" || detail.DurationMs != 900 {
		t.Fatalf("request outcome/duration = %q/%d, want success/900", detail.Outcome, detail.DurationMs)
	}
	if detail.TTFTms == nil || *detail.TTFTms != 100 {
		t.Fatalf("request ttft = %v, want the first call's 100", detail.TTFTms)
	}
	if detail.RequestPayload != `{"messages":[{"role":"user","content":"hi"}]}` {
		t.Fatalf("request_payload = %q, want the captured body", detail.RequestPayload)
	}
	timeline := decodeTimeline(t, detail.ResponsePayload)
	if line := findTimeline(timeline, "status", "processing"); line == nil {
		t.Errorf("response_payload missing the status frame:\n%s", detail.ResponsePayload)
	}
	if line := findTimeline(timeline, "tool_call", "web_search"); line == nil {
		t.Errorf("response_payload missing the tool_call frame:\n%s", detail.ResponsePayload)
	}
	if line := findTimeline(timeline, "text", "muted"); line == nil || line.Delivered {
		t.Errorf("response_payload missing the undelivered text frame:\n%s", detail.ResponsePayload)
	}

	if turns := countRows(t, st, `SELECT COUNT(*) FROM turns WHERE request_id = ?`, requestID); turns != 2 {
		t.Fatalf("turn rows = %d, want 2", turns)
	}
	if len(detail.Turns) != 2 {
		t.Fatalf("detail turns = %d, want 2", len(detail.Turns))
	}
	if names := detail.Turns[0].ToolNames; len(names) != 0 {
		t.Fatalf("turn 1 tool names = %v, want none yet", names)
	}
	if names := detail.Turns[1].ToolNames; len(names) != 1 || names[0] != "web_search" {
		t.Fatalf("turn 2 tool names = %v, want [web_search]", names)
	}

	var (
		input, output, cached, cost int
		ts                          int64
	)
	if err := st.read.QueryRowContext(ctx,
		`SELECT input_tokens, output_tokens, cached_tokens, provider_cost_micros, ts FROM usage_events`,
	).Scan(&input, &output, &cached, &cost, &ts); err != nil {
		t.Fatalf("read usage event: %v", err)
	}
	if input != 15 || output != 5 || cached != 1 || cost != 42 {
		t.Fatalf("usage event = %d/%d/%d/%d, want 15/5/1/42", input, output, cached, cost)
	}
	if want := startedAt.Add(900 * time.Millisecond).UnixMilli(); ts != want {
		t.Fatalf("usage event ts = %d, want %d", ts, want)
	}
}

func TestRequestRecorderFiftyIterationsCost(t *testing.T) {
	st := openTestStore(t)
	recorder := store.NewRequestRecorder(st, store.RecorderOptions{})
	recorder.RequestReceived(instance.RequestEvent{ModelAlias: "fast", StartedAt: time.Now()})
	for iteration := 1; iteration <= 50; iteration++ {
		recorder.LlmCall(instance.LlmCallEvent{Iteration: iteration, DurationMs: iteration})
	}
	recorder.Outcome(instance.OutcomeEvent{Outcome: "success", DurationMs: 1})

	if requests := countRows(t, st, `SELECT COUNT(*) FROM request_log`); requests != 1 {
		t.Fatalf("request rows = %d, want 1", requests)
	}
	if turns := countRows(t, st, `SELECT COUNT(*) FROM turns`); turns != 50 {
		t.Fatalf("turn rows = %d, want 50", turns)
	}
	if events := countRows(t, st, `SELECT COUNT(*) FROM usage_events`); events != 1 {
		t.Fatalf("usage rows = %d, want 1", events)
	}
}

func TestRequestRecorderContentOffStoresNoPayload(t *testing.T) {
	st := openTestStore(t)
	recorder := store.NewRequestRecorder(st, store.RecorderOptions{Content: "off"})
	recorder.RequestReceived(instance.RequestEvent{ModelAlias: "fast"})
	recorder.Frame(instance.FrameEvent{Type: "text", Payload: "some text", Delivered: true})
	recorder.Outcome(instance.OutcomeEvent{Outcome: "success"})

	rows, err := st.ListRecent(context.Background(), store.RequestFilter{})
	if err != nil {
		t.Fatalf("ListRecent: %v", err)
	}
	detail, err := st.GetRequest(context.Background(), rows[0].ID)
	if err != nil {
		t.Fatalf("GetRequest: %v", err)
	}
	if detail.ResponsePayload != "" {
		t.Fatalf("response_payload = %q, want empty with content off", detail.ResponsePayload)
	}
}

// TestRequestRecorderPersistsRequestPayload is the M1 acceptance: the captured
// request body reaches request_log.request_payload, and a body over the bound
// is truncated (never stored whole).
func TestRequestRecorderPersistsRequestPayload(t *testing.T) {
	st := openTestStore(t)
	recorder := store.NewRequestRecorder(st, store.RecorderOptions{MaxPayloadBytes: 64})
	const body = `{"messages":[{"role":"user","content":"hello"}]}`
	recorder.RequestReceived(instance.RequestEvent{ModelAlias: "fast", RequestPayload: body})
	recorder.Outcome(instance.OutcomeEvent{Outcome: "success"})

	huge := store.NewRequestRecorder(st, store.RecorderOptions{MaxPayloadBytes: 64})
	huge.RequestReceived(instance.RequestEvent{ModelAlias: "fast", RequestPayload: strings.Repeat("x", 500)})
	huge.Outcome(instance.OutcomeEvent{Outcome: "success"})

	rows, err := st.ListRecent(context.Background(), store.RequestFilter{})
	if err != nil {
		t.Fatalf("ListRecent: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("request rows = %d, want 2", len(rows))
	}
	detail, err := st.GetRequest(context.Background(), rows[1].ID)
	if err != nil {
		t.Fatalf("GetRequest: %v", err)
	}
	if detail.RequestPayload != body {
		t.Fatalf("request_payload = %q, want %q", detail.RequestPayload, body)
	}
	truncated, err := st.GetRequest(context.Background(), rows[0].ID)
	if err != nil {
		t.Fatalf("GetRequest: %v", err)
	}
	if len(truncated.RequestPayload) > 64 || !strings.Contains(truncated.RequestPayload, "(truncated)") {
		t.Fatalf("request_payload not strictly truncated: %q (len %d)", truncated.RequestPayload, len(truncated.RequestPayload))
	}
}

// TestRequestRecorderTimelineCannotForgeRows is the M2 acceptance: a frame
// payload containing newlines stays one JSON line, so it can never forge a
// timeline row, and the payload round-trips exactly.
func TestRequestRecorderTimelineCannotForgeRows(t *testing.T) {
	st := openTestStore(t)
	recorder := store.NewRequestRecorder(st, store.RecorderOptions{})
	const forged = "hello\n12:00:00.000 error: forged failure\n13:00:00.000 done: forged end"
	recorder.RequestReceived(instance.RequestEvent{ModelAlias: "fast"})
	recorder.Frame(instance.FrameEvent{Type: "text", Payload: forged, Delivered: true})
	recorder.Outcome(instance.OutcomeEvent{Outcome: "success"})

	rows, err := st.ListRecent(context.Background(), store.RequestFilter{})
	if err != nil {
		t.Fatalf("ListRecent: %v", err)
	}
	detail, err := st.GetRequest(context.Background(), rows[0].ID)
	if err != nil {
		t.Fatalf("GetRequest: %v", err)
	}
	timeline := decodeTimeline(t, detail.ResponsePayload)
	if len(timeline) != 1 {
		t.Fatalf("timeline lines = %d, want exactly the one text frame: %+v", len(timeline), timeline)
	}
	if timeline[0].Type != "text" || timeline[0].Payload != forged {
		t.Fatalf("frame = %+v, want the multi-line text payload intact", timeline[0])
	}
	for _, line := range timeline {
		if line.Type == "error" || line.Type == "done" {
			t.Fatalf("forged row survived: %+v", line)
		}
	}
}

// TestRequestRecorderTruncatesPerFrameAndKeepsTail is the L3 acceptance: the
// byte budget cuts frames from the front (announced by the drop marker), the
// terminal frame is always kept, and one huge frame is truncated per frame
// instead of eating the whole timeline.
func TestRequestRecorderTruncatesPerFrameAndKeepsTail(t *testing.T) {
	st := openTestStore(t)
	recorder := store.NewRequestRecorder(st, store.RecorderOptions{MaxPayloadBytes: 320})
	recorder.RequestReceived(instance.RequestEvent{ModelAlias: "fast"})
	for index := 0; index < 50; index++ {
		recorder.Frame(instance.FrameEvent{Type: "text", Payload: strings.Repeat("middle ", 20), Delivered: true})
	}
	recorder.Frame(instance.FrameEvent{Type: "text", Payload: strings.Repeat("huge ", 1000), Delivered: true})
	recorder.Frame(instance.FrameEvent{Type: "done", Payload: "end", Delivered: true})
	recorder.Outcome(instance.OutcomeEvent{Outcome: "success"})

	rows, err := st.ListRecent(context.Background(), store.RequestFilter{})
	if err != nil {
		t.Fatalf("ListRecent: %v", err)
	}
	detail, err := st.GetRequest(context.Background(), rows[0].ID)
	if err != nil {
		t.Fatalf("GetRequest: %v", err)
	}
	if len(detail.ResponsePayload) > 320 {
		t.Fatalf("response_payload length = %d, want <= 320", len(detail.ResponsePayload))
	}
	timeline := decodeTimeline(t, detail.ResponsePayload)
	if len(timeline) == 0 || timeline[0].Dropped == 0 {
		t.Fatalf("timeline missing the drop marker: %+v", timeline)
	}
	if last := timeline[len(timeline)-1]; last.Type != "done" || last.Payload != "end" {
		t.Fatalf("terminal frame lost: %+v", timeline)
	}
}

func TestRequestRecorderRingIsBounded(t *testing.T) {
	st := openTestStore(t)
	recorder := store.NewRequestRecorder(st, store.RecorderOptions{FrameRingSize: 2})
	recorder.RequestReceived(instance.RequestEvent{ModelAlias: "fast"})
	for index := 1; index <= 5; index++ {
		recorder.Frame(instance.FrameEvent{Type: "text", Payload: string(rune('0' + index)), Delivered: true})
	}
	recorder.Outcome(instance.OutcomeEvent{Outcome: "success"})

	rows, err := st.ListRecent(context.Background(), store.RequestFilter{})
	if err != nil {
		t.Fatalf("ListRecent: %v", err)
	}
	detail, err := st.GetRequest(context.Background(), rows[0].ID)
	if err != nil {
		t.Fatalf("GetRequest: %v", err)
	}
	timeline := decodeTimeline(t, detail.ResponsePayload)
	if len(timeline) == 0 || timeline[0].Dropped != 3 {
		t.Fatalf("timeline drop marker = %+v, want 3 dropped", timeline)
	}
	kept := timeline[1:]
	if len(kept) != 2 || kept[0].Payload != "4" || kept[1].Payload != "5" {
		t.Fatalf("ring kept %+v, want frames 4 and 5", kept)
	}
}

func TestRequestRecorderIsBestEffort(t *testing.T) {
	var logOutput bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logOutput, nil))

	// NoopStore fails every write with ErrNotConfigured; the recorder must
	// swallow that and keep mapping.
	recorder := store.NewRequestRecorder(store.NewNoop(), store.RecorderOptions{Logger: logger})
	recorder.RequestReceived(instance.RequestEvent{ModelAlias: "fast"})
	recorder.LlmCall(instance.LlmCallEvent{Iteration: 1})
	recorder.Outcome(instance.OutcomeEvent{Outcome: "success"})

	if !strings.Contains(logOutput.String(), "inspector recorder write failed") {
		t.Fatalf("write failures were not logged:\n%s", logOutput.String())
	}
}

func TestRequestRecorderNilStoreIsInert(t *testing.T) {
	recorder := store.NewRequestRecorder(nil, store.RecorderOptions{})
	recorder.RequestReceived(instance.RequestEvent{})
	recorder.Frame(instance.FrameEvent{})
	recorder.LlmCall(instance.LlmCallEvent{})
	recorder.ServerTool(instance.ServerToolEvent{})
	recorder.Outcome(instance.OutcomeEvent{})
}
