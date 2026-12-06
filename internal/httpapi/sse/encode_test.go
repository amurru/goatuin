package sse

import (
	"bytes"
	"net/http/httptest"
	"testing"

	"github.com/amurru/goatuin/internal/domain/usage"
	"github.com/amurru/goatuin/internal/engine/turn"
)

func frame(t *testing.T, send func(*bytes.Buffer) error) string {
	t.Helper()
	var buffer bytes.Buffer
	if err := send(&buffer); err != nil {
		t.Fatalf("send error: %v", err)
	}
	return buffer.String()
}

func TestInitStreamHeaders(t *testing.T) {
	recorder := httptest.NewRecorder()
	InitStream(recorder, "session-1")

	if recorder.Code != 200 {
		t.Fatalf("status = %d, want 200", recorder.Code)
	}
	headers := recorder.Header()
	cases := map[string]string{
		"Content-Type":          "text/event-stream",
		"Cache-Control":         "no-cache",
		"X-Accel-Buffering":     "no",
		"X-Atuin-Ai-Session-Id": "session-1",
	}
	for name, want := range cases {
		if got := headers.Get(name); got != want {
			t.Fatalf("%s = %q, want %q", name, got, want)
		}
	}
	if recorder.Body.Len() != 0 {
		t.Fatalf("body = %q, want empty", recorder.Body.String())
	}
}

func TestSendEventTextFrame(t *testing.T) {
	got := frame(t, func(w *bytes.Buffer) error {
		return SendEvent(w, "text", map[string]string{"content": "hi"})
	})
	want := "event: text\ndata: {\"content\":\"hi\"}\n\n"
	if got != want {
		t.Fatalf("frame = %q, want %q", got, want)
	}
}

func TestSendStatusFrame(t *testing.T) {
	got := frame(t, func(w *bytes.Buffer) error { return SendStatus(w, "processing") })
	want := "event: status\ndata: {\"state\":\"processing\"}\n\n"
	if got != want {
		t.Fatalf("frame = %q, want %q", got, want)
	}
}

func TestSendTextFrame(t *testing.T) {
	got := frame(t, func(w *bytes.Buffer) error { return SendText(w, "Hello") })
	want := "event: text\ndata: {\"content\":\"Hello\"}\n\n"
	if got != want {
		t.Fatalf("frame = %q, want %q", got, want)
	}
}

func TestSendToolCallFrame(t *testing.T) {
	call := turn.ToolCall{
		ID:    "c1",
		Name:  "suggest_command",
		Input: map[string]any{"command": "ls -la", "danger": "low"},
	}
	got := frame(t, func(w *bytes.Buffer) error { return SendToolCall(w, call) })
	// encoding/json emits object keys in sorted order; input never escalates
	// because `ls -la` is safe.
	want := "event: tool_call\ndata: {\"id\":\"c1\",\"name\":\"suggest_command\"," +
		"\"input\":{\"command\":\"ls -la\",\"danger\":\"low\"}}\n\n"
	if got != want {
		t.Fatalf("frame = %q, want %q", got, want)
	}
}

func TestSendToolCallEscalatesDanger(t *testing.T) {
	call := turn.ToolCall{
		ID:    "c1",
		Name:  "suggest_command",
		Input: map[string]any{"command": "rm -rf /", "danger": "low"},
	}
	got := frame(t, func(w *bytes.Buffer) error { return SendToolCall(w, call) })
	want := "event: tool_call\ndata: {\"id\":\"c1\",\"name\":\"suggest_command\"," +
		"\"input\":{\"command\":\"rm -rf /\",\"danger\":\"high\"," +
		"\"danger_notes\":\"[Server Warning] Recursive delete of critical directory\"}}\n\n"
	if got != want {
		t.Fatalf("frame = %q, want %q", got, want)
	}
}

func TestSendToolCallEscalationAppendsToExistingNotes(t *testing.T) {
	call := turn.ToolCall{
		ID:   "c1",
		Name: "suggest_command",
		Input: map[string]any{
			"command":      "rm -rf /",
			"danger":       "low",
			"danger_notes": "watch out",
		},
	}
	got := frame(t, func(w *bytes.Buffer) error { return SendToolCall(w, call) })
	want := "event: tool_call\ndata: {\"id\":\"c1\",\"name\":\"suggest_command\"," +
		"\"input\":{\"command\":\"rm -rf /\",\"danger\":\"high\"," +
		"\"danger_notes\":\"watch out\\n\\n[Server Warning] Recursive delete of critical directory\"}}\n\n"
	if got != want {
		t.Fatalf("frame = %q, want %q", got, want)
	}
}

func TestSendToolCallEscalationJoinsMultipleWarnings(t *testing.T) {
	call := turn.ToolCall{
		ID:    "c1",
		Name:  "suggest_command",
		Input: map[string]any{"command": "rm -rf / && dd if=/dev/zero of=/dev/sda"},
	}
	got := frame(t, func(w *bytes.Buffer) error { return SendToolCall(w, call) })
	want := "event: tool_call\ndata: {\"id\":\"c1\",\"name\":\"suggest_command\"," +
		"\"input\":{\"command\":\"rm -rf / && dd if=/dev/zero of=/dev/sda\"," +
		"\"danger\":\"high\",\"danger_notes\":\"[Server Warning] Recursive delete of " +
		"critical directory; Direct disk write - will destroy data\"}}\n\n"
	if got != want {
		t.Fatalf("frame = %q, want %q", got, want)
	}
}

func TestSendToolCallPassesThroughNonSuggest(t *testing.T) {
	call := turn.ToolCall{
		ID:    "c2",
		Name:  "read_file",
		Input: map[string]any{"path": "rm -rf /"},
	}
	got := frame(t, func(w *bytes.Buffer) error { return SendToolCall(w, call) })
	want := "event: tool_call\ndata: {\"id\":\"c2\",\"name\":\"read_file\"," +
		"\"input\":{\"path\":\"rm -rf /\"}}\n\n"
	if got != want {
		t.Fatalf("frame = %q, want %q", got, want)
	}
}

func TestSendToolCallWithoutCommandPassesThrough(t *testing.T) {
	call := turn.ToolCall{
		ID:    "c1",
		Name:  "suggest_command",
		Input: map[string]any{"danger": "low", "confidence": "high"},
	}
	got := frame(t, func(w *bytes.Buffer) error { return SendToolCall(w, call) })
	want := "event: tool_call\ndata: {\"id\":\"c1\",\"name\":\"suggest_command\"," +
		"\"input\":{\"confidence\":\"high\",\"danger\":\"low\"}}\n\n"
	if got != want {
		t.Fatalf("frame = %q, want %q", got, want)
	}
}

func TestSendToolResultFrame(t *testing.T) {
	result := turn.ToolResult{ID: "t1", Name: "web_search", Result: "ok", IsError: false}
	got := frame(t, func(w *bytes.Buffer) error { return SendToolResult(w, result) })
	want := "event: tool_result\ndata: {\"tool_use_id\":\"t1\",\"content\":\"ok\"," +
		"\"is_error\":false}\n\n"
	if got != want {
		t.Fatalf("frame = %q, want %q", got, want)
	}
}

func TestSendDoneFrame(t *testing.T) {
	got := frame(t, func(w *bytes.Buffer) error {
		return SendDone(w, "s", usage.Usage{InputTokens: 7, OutputTokens: 3, TotalTokens: 10})
	})
	want := "event: done\ndata: {\"session_id\":\"s\",\"usage\":{\"input_tokens\":7," +
		"\"output_tokens\":3,\"total_tokens\":10,\"cached_tokens\":0," +
		"\"cache_creation_tokens\":0,\"input_cost\":null,\"output_cost\":null," +
		"\"total_cost\":null,\"provider_cost\":null}}\n\n"
	if got != want {
		t.Fatalf("frame = %q, want %q", got, want)
	}
}

func TestSendDoneFrameWithCosts(t *testing.T) {
	inputCost := 0.1
	outputCost := 0.2
	totalCost := 0.3
	providerCost := 123
	got := frame(t, func(w *bytes.Buffer) error {
		return SendDone(w, "s", usage.Usage{
			InputTokens:         1,
			OutputTokens:        2,
			TotalTokens:         3,
			CachedTokens:        4,
			CacheCreationTokens: 5,
			InputCost:           &inputCost,
			OutputCost:          &outputCost,
			TotalCost:           &totalCost,
			ProviderCost:        &providerCost,
			UpstreamCost:        &providerCost,
		})
	})
	want := "event: done\ndata: {\"session_id\":\"s\",\"usage\":{\"input_tokens\":1," +
		"\"output_tokens\":2,\"total_tokens\":3,\"cached_tokens\":4," +
		"\"cache_creation_tokens\":5,\"input_cost\":0.1,\"output_cost\":0.2," +
		"\"total_cost\":0.3,\"provider_cost\":123}}\n\n"
	if got != want {
		t.Fatalf("frame = %q, want %q", got, want)
	}
}

func TestSendErrorFrameDefaultsToInternal(t *testing.T) {
	got := frame(t, func(w *bytes.Buffer) error { return SendError(w, "boom", "") })
	want := "event: error\ndata: {\"message\":\"boom\",\"code\":\"internal_error\"}\n\n"
	if got != want {
		t.Fatalf("frame = %q, want %q", got, want)
	}
}

func TestSendErrorFrameWithCode(t *testing.T) {
	got := frame(t, func(w *bytes.Buffer) error {
		return SendError(w, "LLM service temporarily unavailable", "llm_unavailable")
	})
	want := "event: error\ndata: {\"message\":\"LLM service temporarily unavailable\"," +
		"\"code\":\"llm_unavailable\"}\n\n"
	if got != want {
		t.Fatalf("frame = %q, want %q", got, want)
	}
}

func TestNoHTMLEscaping(t *testing.T) {
	got := frame(t, func(w *bytes.Buffer) error { return SendText(w, "<>&") })
	want := "event: text\ndata: {\"content\":\"<>&\"}\n\n"
	if got != want {
		t.Fatalf("frame = %q, want raw UTF-8 %q", got, want)
	}
}

func TestEscalationPreservesOtherInputKeys(t *testing.T) {
	call := turn.ToolCall{
		ID:   "c1",
		Name: "suggest_command",
		Input: map[string]any{
			"command":          "rm -rf /",
			"description":      "clean up",
			"confidence":       "high",
			"confidence_notes": "certain",
		},
	}
	got := frame(t, func(w *bytes.Buffer) error { return SendToolCall(w, call) })
	want := "event: tool_call\ndata: {\"id\":\"c1\",\"name\":\"suggest_command\"," +
		"\"input\":{\"command\":\"rm -rf /\",\"confidence\":\"high\"," +
		"\"confidence_notes\":\"certain\",\"danger\":\"high\"," +
		"\"danger_notes\":\"[Server Warning] Recursive delete of critical directory\"," +
		"\"description\":\"clean up\"}}\n\n"
	if got != want {
		t.Fatalf("frame = %q, want %q", got, want)
	}
}

func TestEscalationOnlyReplacesNonStringNotes(t *testing.T) {
	call := turn.ToolCall{
		ID:   "c1",
		Name: "suggest_command",
		Input: map[string]any{
			"command":      "rm -rf /",
			"danger_notes": 42,
		},
	}
	got := frame(t, func(w *bytes.Buffer) error { return SendToolCall(w, call) })
	want := "event: tool_call\ndata: {\"id\":\"c1\",\"name\":\"suggest_command\"," +
		"\"input\":{\"command\":\"rm -rf /\",\"danger\":\"high\"," +
		"\"danger_notes\":\"[Server Warning] Recursive delete of critical directory\"}}\n\n"
	if got != want {
		t.Fatalf("frame = %q, want %q", got, want)
	}
}
