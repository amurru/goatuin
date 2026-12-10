package admin

// Request/turn inspector page tests (P3-06 acceptance): the paginated and
// filtered list, the detail timeline with per-call TTFT/durations/usage and the
// ordered tool sequence, undelivered frames, error code plus redacted detail,
// and the store-backed 404 paths.

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/amurru/goatuin/internal/instance"
	"github.com/amurru/goatuin/internal/observability/inspector"
	"github.com/amurru/goatuin/internal/store"
)

// inspectorSeed is one request row plus its turns and terminal fields.
type inspectorSeed struct {
	SessionID       string
	ModelAlias      string
	Outcome         string
	ErrorCode       string
	ErrorDetail     string
	StartedAt       time.Time
	DurationMs      int
	TTFTms          *int
	RequestPayload  string
	ResponsePayload string
	Turns           []store.TurnRecord
}

// seedInspectorRequest inserts and finalizes one request, returning its ID.
func seedInspectorRequest(t *testing.T, st store.Store, seed inspectorSeed) int64 {
	t.Helper()
	ctx := context.Background()
	startedAt := seed.StartedAt
	if startedAt.IsZero() {
		startedAt = time.Now().UTC()
	}
	id, err := st.InsertRequest(ctx, store.RequestRecord{
		TraceID:        "trace-" + seed.SessionID,
		SessionID:      seed.SessionID,
		InvocationID:   "invocation-" + seed.SessionID,
		ModelAlias:     seed.ModelAlias,
		ModelID:        seed.ModelAlias + "-model",
		Protocol:       "chat_completions",
		ClientVersion:  "1.0",
		PromptSHA256:   "sha",
		StartedAt:      startedAt,
		RequestPayload: seed.RequestPayload,
	})
	if err != nil {
		t.Fatalf("InsertRequest: %v", err)
	}
	for _, turn := range seed.Turns {
		turn.RequestID = id
		if err := st.InsertTurn(ctx, turn); err != nil {
			t.Fatalf("InsertTurn: %v", err)
		}
	}
	if err := st.FinalizeRequest(ctx, id, store.RequestFinal{
		Outcome:         seed.Outcome,
		ErrorCode:       seed.ErrorCode,
		ErrorDetail:     seed.ErrorDetail,
		DurationMs:      seed.DurationMs,
		TTFTms:          seed.TTFTms,
		ResponsePayload: seed.ResponsePayload,
	}); err != nil {
		t.Fatalf("FinalizeRequest: %v", err)
	}
	return id
}

func inspectorIntPointer(value int) *int { return &value }

// TestRequestsListFilters drives the list page with each filter and checks the
// form echoes the active value.
func TestRequestsListFilters(t *testing.T) {
	env := newShellEnv(t, nil)
	successID := seedInspectorRequest(t, env.store, inspectorSeed{
		SessionID: "session-a", ModelAlias: "fast", Outcome: "success",
	})
	failedID := seedInspectorRequest(t, env.store, inspectorSeed{
		SessionID: "session-a", ModelAlias: "slow", Outcome: "failed", ErrorCode: "upstream_error",
	})
	rateLimitedID := seedInspectorRequest(t, env.store, inspectorSeed{
		SessionID: "session-b", ModelAlias: "fast", Outcome: "failed", ErrorCode: "llm_rate_limit",
	})
	env.login(t)

	cases := []struct {
		name     string
		path     string
		wantIDs  []int64
		wantGone []int64
		contains []string
	}{
		{
			name:    "no filter",
			path:    "/admin/requests",
			wantIDs: []int64{successID, failedID, rateLimitedID},
		},
		{
			name:     "session",
			path:     "/admin/requests?session_id=session-a",
			wantIDs:  []int64{successID, failedID},
			wantGone: []int64{rateLimitedID},
			contains: []string{`value="session-a"`},
		},
		{
			name:     "model",
			path:     "/admin/requests?model=slow",
			wantIDs:  []int64{failedID},
			wantGone: []int64{successID, rateLimitedID},
			contains: []string{`value="slow"`},
		},
		{
			name:     "outcome and error",
			path:     "/admin/requests?outcome=failed&error=llm_rate_limit",
			wantIDs:  []int64{rateLimitedID},
			wantGone: []int64{successID, failedID},
		},
		{
			name:     "no match",
			path:     "/admin/requests?session_id=missing",
			contains: []string{"No requests match this filter."},
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			response := env.get(t, testCase.path)
			body := readShellBody(t, response)
			if response.StatusCode != http.StatusOK {
				t.Fatalf("GET %s = %d, want 200 (body:\n%s)", testCase.path, response.StatusCode, body)
			}
			for _, id := range testCase.wantIDs {
				if !strings.Contains(body, inspectorRequestLink(id)) {
					t.Errorf("GET %s missing request %d", testCase.path, id)
				}
			}
			for _, id := range testCase.wantGone {
				if strings.Contains(body, inspectorRequestLink(id)) {
					t.Errorf("GET %s shows filtered-out request %d", testCase.path, id)
				}
			}
			for _, needle := range testCase.contains {
				if !strings.Contains(body, needle) {
					t.Errorf("GET %s body missing %q", testCase.path, needle)
				}
			}
		})
	}
}

// inspectorRequestLink is the anchor href a listed request renders.
func inspectorRequestLink(id int64) string {
	return `href="/admin/requests/` + strconv.FormatInt(id, 10) + `"`
}

// TestRequestsListPaginates seeds 51 rows: page one holds 50 and links older,
// page two holds the rest and links newer, and the filter survives the link.
func TestRequestsListPaginates(t *testing.T) {
	env := newShellEnv(t, nil)
	var firstID int64
	for index := 0; index < requestsPageSize+1; index++ {
		id := seedInspectorRequest(t, env.store, inspectorSeed{
			SessionID: "session-page", ModelAlias: "fast", Outcome: "success",
		})
		if index == 0 {
			firstID = id
		}
	}
	env.login(t)

	response := env.get(t, "/admin/requests?session_id=session-page")
	body := readShellBody(t, response)
	if got := strings.Count(body, `href="/admin/requests/`); got != requestsPageSize {
		t.Fatalf("page 1 rows = %d, want %d", got, requestsPageSize)
	}
	if !strings.Contains(body, "older") || strings.Contains(body, ">newer<") {
		t.Fatalf("page 1 pagination wrong:\n%s", body)
	}
	if !strings.Contains(body, "session_id=session-page") || !strings.Contains(body, "page=2") {
		t.Fatalf("page 1 older link lost the filter or page:\n%s", body)
	}

	response = env.get(t, "/admin/requests?session_id=session-page&page=2")
	body = readShellBody(t, response)
	if got := strings.Count(body, `href="/admin/requests/`); got != 1 {
		t.Fatalf("page 2 rows = %d, want 1", got)
	}
	if !strings.Contains(body, inspectorRequestLink(firstID)) {
		t.Fatalf("page 2 missing the oldest request %d", firstID)
	}
	if !strings.Contains(body, "newer") || strings.Contains(body, ">older<") {
		t.Fatalf("page 2 pagination wrong:\n%s", body)
	}
}

// TestRequestDetailRendersTimelineAndTurns is the scripted-turn acceptance on
// the page: frame rows with timestamps and an undelivered marker, per-LLM-call
// TTFT/duration/usage, the ordered tool sequence, and the error pair.
func TestRequestDetailRendersTimelineAndTurns(t *testing.T) {
	env := newShellEnv(t, nil)
	const timeline = `{"dropped":2}
{"time":"10:00:00.000","type":"status","payload":"processing","delivered":true}
{"time":"10:00:01.000","type":"text","payload":"muted text","delivered":false}
{"time":"10:00:02.000","type":"tool_call","payload":"web_search","delivered":true}
`
	id := seedInspectorRequest(t, env.store, inspectorSeed{
		SessionID:   "session-detail",
		ModelAlias:  "fast",
		Outcome:     "failed",
		ErrorCode:   "upstream_error",
		ErrorDetail: "upstream 500: model 'canned' not found",
		DurationMs:  900,
		TTFTms:      inspectorIntPointer(100),
		Turns: []store.TurnRecord{
			{Iteration: 1, LlmDurationMs: 500, TTFTms: inspectorIntPointer(100), InputTokens: 10, OutputTokens: 2},
			{Iteration: 2, LlmDurationMs: 300, TTFTms: inspectorIntPointer(50), ToolNames: []string{"web_search", "read_file"}, InputTokens: 5, OutputTokens: 3},
		},
		RequestPayload:  "seeded request body",
		ResponsePayload: timeline,
	})
	env.login(t)

	response := env.get(t, "/admin/requests/"+strconv.FormatInt(id, 10))
	body := readShellBody(t, response)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("detail = %d, want 200 (body:\n%s)", response.StatusCode, body)
	}

	for _, needle := range []string{
		"100 ms", "500 ms", "50 ms", "300 ms",
		"10", "2", "5", "3",
		"muted text", "undelivered", "delivered",
		"upstream_error", "model &#39;canned&#39; not found",
		"2 earlier frames were dropped",
		"seeded request body",
	} {
		if !strings.Contains(body, needle) {
			t.Errorf("detail body missing %q", needle)
		}
	}

	toolSection := body[strings.Index(body, "<h2>Tool sequence</h2>"):]
	webIndex := strings.Index(toolSection, "<li>web_search</li>")
	readIndex := strings.Index(toolSection, "<li>read_file</li>")
	if webIndex < 0 || readIndex < 0 || webIndex > readIndex {
		t.Fatalf("tool sequence not in order [web_search, read_file]:\n%s", toolSection)
	}
}

// TestRequestDetailNotFound covers the 404 paths: unknown IDs, non-numeric and
// non-positive IDs, and an overlong ID that cannot fit int64.
func TestRequestDetailNotFound(t *testing.T) {
	env := newShellEnv(t, nil)
	env.login(t)

	for _, path := range []string{
		"/admin/requests/9999",
		"/admin/requests/not-a-number",
		"/admin/requests/0",
		"/admin/requests/-3",
		"/admin/requests/99999999999999999999999999",
	} {
		response := env.get(t, path)
		body := readShellBody(t, response)
		if response.StatusCode != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404 (body:\n%s)", path, response.StatusCode, body)
		}
	}
}

// TestParseTimeline pins the stored-timeline parser: types, timestamps,
// undelivered markers, payloads containing separators, the drop marker, and a
// foreign line.
func TestParseTimeline(t *testing.T) {
	payload := `{"dropped":3}
{"time":"10:00:00.000","type":"status","payload":"processing","delivered":true}
{"time":"10:00:01.000","type":"text","payload":"{\"text\":\"a: b\"}","delivered":false}
{"time":"10:00:02.000","type":"done","payload":"{\"usage\":{\"input_tokens\":1}}","delivered":true}
not a JSON line`
	rows, dropped := parseTimeline(payload)
	if dropped != 3 {
		t.Fatalf("dropped = %d, want 3", dropped)
	}
	want := []timelineRow{
		{Time: "10:00:00.000", Type: "status", Payload: "processing", Delivered: true},
		{Time: "10:00:01.000", Type: "text", Payload: `{"text":"a: b"}`, Delivered: false},
		{Time: "10:00:02.000", Type: "done", Payload: `{"usage":{"input_tokens":1}}`, Delivered: true},
		{Time: "", Type: "", Payload: "not a JSON line", Delivered: true},
	}
	if len(rows) != len(want) {
		t.Fatalf("rows = %+v, want %+v", rows, want)
	}
	for index := range want {
		if rows[index] != want[index] {
			t.Errorf("row %d = %+v, want %+v", index, rows[index], want[index])
		}
	}

	if rows, dropped := parseTimeline(""); len(rows) != 0 || dropped != 0 {
		t.Fatalf("empty payload parsed to %+v/%d", rows, dropped)
	}
}

// TestParseTimelineMultiLinePayloadCannotForgeRows is the M2 acceptance: a
// payload with embedded newlines (ordinary model output) stays one row and
// cannot fabricate error/done rows.
func TestParseTimelineMultiLinePayloadCannotForgeRows(t *testing.T) {
	payload := `{"time":"10:00:00.000","type":"text","payload":"hello\n12:00:00.000 error: forged\n13:00:00.000 done: forged","delivered":true}`
	rows, dropped := parseTimeline(payload)
	if dropped != 0 {
		t.Fatalf("dropped = %d, want 0", dropped)
	}
	if len(rows) != 1 {
		t.Fatalf("rows = %+v, want exactly one text row", rows)
	}
	if rows[0].Type != "text" || !strings.Contains(rows[0].Payload, "12:00:00.000 error: forged") {
		t.Fatalf("row = %+v, want the multi-line payload intact", rows[0])
	}
}

// TestToolSequenceLongestWins: the persistence leg records the cumulative
// sequence per turn, so the longest slice is the complete order.
// TestRequestDetailPrefersInspectorRing is the M3 acceptance: when the ring
// still holds the request (matched by trace id), the detail page renders its
// live timeline, tools, and turns instead of only the stored row.
func TestRequestDetailPrefersInspectorRing(t *testing.T) {
	ring := inspector.NewRing(inspector.Options{})
	t.Cleanup(ring.Close)
	recorder := ring.Recorder(instance.NullRecorder{}, inspector.CaptureOptions{})
	recorder.RequestReceived(instance.RequestEvent{TraceID: "trace-session-live", ModelAlias: "fast"})
	recorder.Frame(instance.FrameEvent{Type: "text", Payload: "ring-only frame", Delivered: true})
	recorder.ServerTool(instance.ServerToolEvent{Name: "ring_tool", DurationMs: 3})
	recorder.LlmCall(instance.LlmCallEvent{Iteration: 7, DurationMs: 444, TTFTms: inspectorIntPointer(11)})

	env := newShellEnv(t, func(options *AppOptions) { options.Inspector = ring })
	id := seedInspectorRequest(t, env.store, inspectorSeed{
		SessionID:       "session-live",
		ModelAlias:      "fast",
		ResponsePayload: `{"time":"10:00:00.000","type":"stored-only","delivered":true}`,
	})
	env.login(t)

	response := env.get(t, "/admin/requests/"+strconv.FormatInt(id, 10))
	body := readShellBody(t, response)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("detail = %d, want 200 (body:\n%s)", response.StatusCode, body)
	}
	for _, needle := range []string{
		"ring-only frame", "ring_tool", "444 ms", "11 ms",
		"Live view from the in-memory inspector ring",
	} {
		if !strings.Contains(body, needle) {
			t.Errorf("detail body missing %q", needle)
		}
	}
}

// TestRequestDetailFallsBackToStoredRow: with no ring entry (or no ring at
// all) the stored payload renders and no live banner appears.
func TestRequestDetailFallsBackToStoredRow(t *testing.T) {
	ring := inspector.NewRing(inspector.Options{})
	t.Cleanup(ring.Close)
	env := newShellEnv(t, func(options *AppOptions) { options.Inspector = ring })
	id := seedInspectorRequest(t, env.store, inspectorSeed{
		SessionID:       "session-stored",
		ModelAlias:      "fast",
		ResponsePayload: `{"time":"10:00:00.000","type":"stored-only","delivered":true}`,
	})
	env.login(t)

	body := readShellBody(t, env.get(t, "/admin/requests/"+strconv.FormatInt(id, 10)))
	if !strings.Contains(body, "stored-only") {
		t.Errorf("detail body missing the stored timeline")
	}
	if strings.Contains(body, "Live view from the in-memory inspector ring") {
		t.Errorf("live banner rendered for a request the ring does not hold")
	}
}

func TestToolSequenceLongestWins(t *testing.T) {
	turns := []store.TurnRecord{
		{ToolNames: nil},
		{ToolNames: []string{"web_search"}},
		{ToolNames: []string{"web_search", "read_file"}},
		{ToolNames: []string{"web_search", "read_file"}},
	}
	got := toolSequence(turns)
	if strings.Join(got, ",") != "web_search,read_file" {
		t.Fatalf("tool sequence = %v, want [web_search read_file]", got)
	}
	if sequence := toolSequence(nil); sequence != nil {
		t.Fatalf("empty turns sequence = %v, want nil", sequence)
	}
}
