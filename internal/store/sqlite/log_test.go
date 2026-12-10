package sqlite

// Request log and turn CRUD round-trip plus request_log retention
// (P3-01/P3-02 acceptance).

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/amurru/goatuin/internal/store"
)

// seedRequest inserts one request and returns its ID.
func seedRequest(t *testing.T, st *Store, sessionID string, startedAt time.Time) int64 {
	t.Helper()
	id, err := st.InsertRequest(context.Background(), store.RequestRecord{
		TraceID:       fmt.Sprintf("trace-%d", startedAt.UnixNano()),
		SessionID:     sessionID,
		InvocationID:  "invocation",
		ModelAlias:    "model",
		ModelID:       "provider-model",
		Protocol:      "chat_completions",
		ClientVersion: "1.0",
		PromptSHA256:  "sum",
		StartedAt:     startedAt,
	})
	if err != nil {
		t.Fatalf("InsertRequest: %v", err)
	}
	return id
}

func TestRequestLogRoundTrip(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	started := time.Now().UTC().Truncate(time.Millisecond)

	id, err := st.InsertRequest(ctx, store.RequestRecord{
		TraceID:        "trace-1",
		SessionID:      "session-1",
		InvocationID:   "invocation-1",
		ModelAlias:     "fast",
		ModelID:        "provider-model-1",
		Protocol:       "chat_completions",
		ClientVersion:  "atuin-1.2.3",
		PromptSHA256:   "sha",
		StartedAt:      started,
		RequestPayload: "request body",
	})
	if err != nil {
		t.Fatalf("InsertRequest: %v", err)
	}

	ttft := 120
	if err := st.InsertTurn(ctx, store.TurnRecord{
		RequestID: id, Iteration: 1, LlmDurationMs: 400, TTFTms: &ttft,
		ToolNames: []string{"web_search"}, InputTokens: 10, OutputTokens: 20,
		CachedTokens: 3, CacheCreationTokens: 4,
	}); err != nil {
		t.Fatalf("InsertTurn 1: %v", err)
	}
	if err := st.InsertTurn(ctx, store.TurnRecord{
		RequestID: id, Iteration: 2, LlmDurationMs: 300,
		ToolNames: []string{"web_search", "read_file"}, InputTokens: 5, OutputTokens: 6,
	}); err != nil {
		t.Fatalf("InsertTurn 2: %v", err)
	}

	if err := st.FinalizeRequest(ctx, id, store.RequestFinal{
		Outcome: "success", DurationMs: 700, TTFTms: &ttft, ResponsePayload: "timeline",
	}); err != nil {
		t.Fatalf("FinalizeRequest: %v", err)
	}

	detail, err := st.GetRequest(ctx, id)
	if err != nil {
		t.Fatalf("GetRequest: %v", err)
	}
	if detail.Outcome != "success" || detail.DurationMs != 700 {
		t.Fatalf("GetRequest outcome/duration = %q/%d, want success/700", detail.Outcome, detail.DurationMs)
	}
	if detail.TTFTms == nil || *detail.TTFTms != ttft {
		t.Fatalf("GetRequest ttft = %v, want %d", detail.TTFTms, ttft)
	}
	if detail.RequestPayload != "request body" || detail.ResponsePayload != "timeline" {
		t.Fatalf("GetRequest payloads = %q/%q", detail.RequestPayload, detail.ResponsePayload)
	}
	if !detail.StartedAt.Equal(started) {
		t.Fatalf("GetRequest started_at = %v, want %v", detail.StartedAt, started)
	}
	if len(detail.Turns) != 2 {
		t.Fatalf("GetRequest turns = %d, want 2", len(detail.Turns))
	}
	if detail.Turns[0].Iteration != 1 || detail.Turns[0].TTFTms == nil || *detail.Turns[0].TTFTms != ttft {
		t.Fatalf("turn 0 = %+v", detail.Turns[0])
	}
	if got := detail.Turns[1].ToolNames; len(got) != 2 || got[0] != "web_search" || got[1] != "read_file" {
		t.Fatalf("turn 1 tool names = %v", got)
	}
}

func TestRequestLogListRecentFilters(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	now := time.Now().UTC()

	first := seedRequest(t, st, "session-a", now.Add(-3*time.Minute))
	second := seedRequest(t, st, "session-b", now.Add(-2*time.Minute))
	third := seedRequest(t, st, "session-a", now.Add(-time.Minute))

	if err := st.FinalizeRequest(ctx, second, store.RequestFinal{Outcome: "failed", ErrorCode: "llm_unavailable"}); err != nil {
		t.Fatalf("FinalizeRequest: %v", err)
	}
	if err := st.FinalizeRequest(ctx, third, store.RequestFinal{Outcome: "success"}); err != nil {
		t.Fatalf("FinalizeRequest: %v", err)
	}

	all, err := st.ListRecent(ctx, store.RequestFilter{})
	if err != nil {
		t.Fatalf("ListRecent: %v", err)
	}
	if len(all) != 3 || all[0].ID != third || all[2].ID != first {
		t.Fatalf("ListRecent order = %+v, want newest first (%d, _, %d)", all, third, first)
	}

	bySession, err := st.ListRecent(ctx, store.RequestFilter{SessionID: "session-a"})
	if err != nil {
		t.Fatalf("ListRecent by session: %v", err)
	}
	if len(bySession) != 2 {
		t.Fatalf("ListRecent(session-a) = %d rows, want 2", len(bySession))
	}

	byOutcome, err := st.ListRecent(ctx, store.RequestFilter{Outcome: "failed", ErrorCode: "llm_unavailable"})
	if err != nil {
		t.Fatalf("ListRecent by outcome: %v", err)
	}
	if len(byOutcome) != 1 || byOutcome[0].ID != second {
		t.Fatalf("ListRecent(failed) = %+v, want request %d", byOutcome, second)
	}

	page, err := st.ListRecent(ctx, store.RequestFilter{Limit: 1, Offset: 1})
	if err != nil {
		t.Fatalf("ListRecent page: %v", err)
	}
	if len(page) != 1 || page[0].ID != second {
		t.Fatalf("ListRecent page = %+v, want request %d", page, second)
	}
}

func TestRequestLogErrors(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()

	if _, err := st.GetRequest(ctx, 99); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("GetRequest(missing) error = %v, want ErrNotFound", err)
	}
	if err := st.FinalizeRequest(ctx, 99, store.RequestFinal{}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("FinalizeRequest(missing) error = %v, want ErrNotFound", err)
	}
	if err := st.InsertTurn(ctx, store.TurnRecord{RequestID: 99}); err == nil {
		t.Fatal("InsertTurn with an unknown request succeeded, want a foreign-key error")
	}
}

// seedRequestLog bulk-inserts count request rows with the given started_at
// through one transaction (11,000 single-row inserts would dominate the test).
func seedRequestLog(t *testing.T, st *Store, count int, startedAt func(index int) time.Time) {
	t.Helper()
	ctx := context.Background()
	transaction, err := st.write.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("begin seed: %v", err)
	}
	statement, err := transaction.PrepareContext(ctx,
		`INSERT INTO request_log (trace_id, session_id, invocation_id, model_alias, model_id,
		    protocol, client_version, started_at, prompt_sha256)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		t.Fatalf("prepare seed: %v", err)
	}
	for index := 0; index < count; index++ {
		at := startedAt(index)
		if _, err := statement.ExecContext(ctx,
			fmt.Sprintf("trace-%d", index), "session", "invocation", "model", "provider-model",
			"chat_completions", "1.0", at.UnixMilli(), "sha",
		); err != nil {
			t.Fatalf("seed row %d: %v", index, err)
		}
	}
	if err := statement.Close(); err != nil {
		t.Fatalf("close seed statement: %v", err)
	}
	if err := transaction.Commit(); err != nil {
		t.Fatalf("commit seed: %v", err)
	}
}

func TestPruneRequestLogRowCap(t *testing.T) {
	st := openTestStore(t)
	now := time.Now().UTC()
	// 11,000 rows inside the 30-day window: only the row cap applies.
	seedRequestLog(t, st, 11000, func(int) time.Time { return now.Add(-time.Hour) })

	result, err := st.Prune(context.Background(), store.RetentionPolicy{
		RequestLogMaxRows: store.DefaultRequestLogMaxRows,
	})
	if err != nil {
		t.Fatalf("Prune: %v", err)
	}
	if result.RequestLogDeleted != 1000 {
		t.Fatalf("RequestLogDeleted = %d, want 1000", result.RequestLogDeleted)
	}
	remaining := countRows(t, st, `SELECT COUNT(*) FROM request_log`)
	if remaining > store.DefaultRequestLogMaxRows {
		t.Fatalf("request_log rows after prune = %d, want <= %d", remaining, store.DefaultRequestLogMaxRows)
	}
	// The newest rows survive: IDs above 1000.
	if oldest := countRows(t, st, `SELECT MIN(id) FROM request_log`); oldest != 1001 {
		t.Fatalf("oldest surviving request id = %d, want 1001", oldest)
	}
}

func TestPruneRequestLogAge(t *testing.T) {
	st := openTestStore(t)
	now := time.Now().UTC()
	seedRequestLog(t, st, 10, func(index int) time.Time {
		if index < 5 {
			return now.Add(-31 * 24 * time.Hour) // older than the 30-day window
		}
		return now.Add(-time.Hour)
	})

	result, err := st.Prune(context.Background(), store.RetentionPolicy{
		RequestLogMaxAge: store.DefaultRequestLogMaxAge,
	})
	if err != nil {
		t.Fatalf("Prune: %v", err)
	}
	if result.RequestLogDeleted != 5 {
		t.Fatalf("RequestLogDeleted = %d, want 5", result.RequestLogDeleted)
	}
	if remaining := countRows(t, st, `SELECT COUNT(*) FROM request_log`); remaining != 5 {
		t.Fatalf("request_log rows = %d, want 5", remaining)
	}
}

func TestPruneRequestLogCascadesTurns(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	id := seedRequest(t, st, "session", time.Now().Add(-31*24*time.Hour))
	if err := st.InsertTurn(ctx, store.TurnRecord{RequestID: id, Iteration: 1}); err != nil {
		t.Fatalf("InsertTurn: %v", err)
	}

	if _, err := st.Prune(ctx, store.RetentionPolicy{RequestLogMaxAge: store.DefaultRequestLogMaxAge}); err != nil {
		t.Fatalf("Prune: %v", err)
	}
	if turns := countRows(t, st, `SELECT COUNT(*) FROM turns`); turns != 0 {
		t.Fatalf("turns after pruning their request = %d, want 0 (foreign key cascade)", turns)
	}
}
