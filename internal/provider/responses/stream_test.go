package responses

import (
	"bytes"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/amurru/goatuin/internal/domain/usage"
	enginestream "github.com/amurru/goatuin/internal/engine/stream"
	"github.com/amurru/goatuin/internal/engine/turn"
)

func stringPtr(value string) *string { return &value }
func intPtr(value int) *int          { return &value }
func boolPtr(value bool) *bool       { return &value }

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// replayFile feeds one hand-authored fixture through the decoder in a single
// Push. The fixtures are authored from the documented OpenAI event set (R3);
// no recorded captures exist.
func replayFile(t *testing.T, name string) []enginestream.AdapterEvent {
	t.Helper()

	raw, err := os.ReadFile(filepath.Join("testdata", name+".sse"))
	if err != nil {
		t.Fatalf("read fixture %s: %v", name, err)
	}
	return pushAll(t, raw)
}

func pushAll(t *testing.T, raw []byte) []enginestream.AdapterEvent {
	t.Helper()

	events, err := NewWithLogger(discardLogger()).Push(raw)
	if err != nil {
		t.Fatalf("Push() error = %v", err)
	}
	return events
}

func pushPayloads(t *testing.T, payloads ...string) []enginestream.AdapterEvent {
	t.Helper()

	var builder strings.Builder
	for _, payload := range payloads {
		builder.WriteString("data: ")
		builder.WriteString(payload)
		builder.WriteString("\n\n")
	}
	return pushAll(t, []byte(builder.String()))
}

func assertEvents(t *testing.T, got, want []enginestream.AdapterEvent) {
	t.Helper()

	if !reflect.DeepEqual(got, want) {
		t.Fatalf("adapter events = %#v, want %#v", got, want)
	}
}

func usageReport(input, output, cached, cacheWrite int) usage.UsageReport {
	return usage.UsageReport{
		InputTokens:         intPtr(input),
		OutputTokens:        intPtr(output),
		CachedTokens:        intPtr(cached),
		CacheCreationTokens: intPtr(cacheWrite),
		InputIncludesCached: boolPtr(true),
		Present:             true,
	}
}

// finish feeds adapter events through the engine stream FSM and returns the
// terminal StreamFinished. It fails the test on any other terminal event.
func finish(t *testing.T, events []enginestream.AdapterEvent) enginestream.StreamFinished {
	t.Helper()

	state := enginestream.NewStream(usage.OpenAICompatible)
	var streamEvents []enginestream.StreamEvent
	for _, event := range events {
		var produced []enginestream.StreamEvent
		state, produced = state.Update(event)
		streamEvents = append(streamEvents, produced...)
	}

	if len(streamEvents) == 0 {
		t.Fatal("no stream events")
	}
	last := streamEvents[len(streamEvents)-1]
	finished, ok := last.(enginestream.StreamFinished)
	if !ok {
		t.Fatalf("last stream event = %#v, want StreamFinished", last)
	}
	return finished
}

// completedToolCall feeds adapter events through the FSM and returns the last
// finished tool call. It is used by tests whose stream intentionally ends at a
// tool-call stop without a response.completed event.
func completedToolCall(t *testing.T, events []enginestream.AdapterEvent) turn.ToolCall {
	t.Helper()

	state := enginestream.NewStream(usage.OpenAICompatible)
	var call *turn.ToolCall
	for _, event := range events {
		var produced []enginestream.StreamEvent
		state, produced = state.Update(event)
		for _, streamEvent := range produced {
			if finished, ok := streamEvent.(enginestream.ToolCallFinished); ok {
				value := finished.Call
				call = &value
			}
		}
	}
	if call == nil {
		t.Fatal("no ToolCallFinished event")
	}
	return *call
}

func TestTextOnlyStream(t *testing.T) {
	events := replayFile(t, "text_only")

	assertEvents(t, events, []enginestream.AdapterEvent{
		enginestream.TextChunk("Hello"),
		enginestream.TextChunk(" world"),
		enginestream.UsageChunk{Report: usageReport(12, 3, 4, 0)},
		enginestream.StreamDone{},
	})

	finished := finish(t, events)
	if finished.Response.Text != "Hello world" {
		t.Fatalf("text = %q, want %q", finished.Response.Text, "Hello world")
	}
	if finished.Response.Reasoning != nil {
		t.Fatalf("reasoning = %v, want absent", finished.Response.Reasoning)
	}
	if finished.NoUsageData {
		t.Fatal("NoUsageData = true, want completed usage")
	}
	// Input is normalized to the uncached base: 12 input tokens include the
	// 4 cached tokens.
	if finished.Usage.InputTokens != 8 || finished.Usage.CachedTokens != 4 || finished.Usage.OutputTokens != 3 {
		t.Fatalf("usage = %#v, want input=8 cached=4 output=3", finished.Usage)
	}
	if finished.Usage.TotalTokens != 15 {
		t.Fatalf("total tokens = %d, want 15", finished.Usage.TotalTokens)
	}
}

func TestToolCallStream(t *testing.T) {
	events := replayFile(t, "tool_call")

	assertEvents(t, events, []enginestream.AdapterEvent{
		enginestream.ToolCallStartChunk{Index: 0, ID: "call_1", Name: "suggest_command"},
		enginestream.ToolCallInputChunk{Index: 0, Delta: `{"command":`},
		enginestream.ToolCallInputChunk{Index: 0, Delta: `"ls -la"}`},
		enginestream.ToolCallStopChunk{Index: 0},
		enginestream.UsageChunk{Report: usageReport(20, 8, 5, 2)},
		enginestream.StreamDone{},
	})

	finished := finish(t, events)
	if len(finished.Response.ToolCalls) != 1 {
		t.Fatalf("tool calls = %#v, want one", finished.Response.ToolCalls)
	}
	call := finished.Response.ToolCalls[0]
	if call.ID != "call_1" || call.Name != "suggest_command" {
		t.Fatalf("tool call = %#v, want call_1/suggest_command", call)
	}
	wantInput := map[string]any{"command": "ls -la"}
	if !reflect.DeepEqual(call.Input, wantInput) {
		t.Fatalf("tool input = %#v, want %#v (decoded from done arguments)", call.Input, wantInput)
	}
}

func TestParallelToolCallsStream(t *testing.T) {
	events := replayFile(t, "parallel_tools")

	// Argument deltas are buffered until arguments.done (review L8), so each
	// tool flushes its own deltas immediately before its stop.
	assertEvents(t, events, []enginestream.AdapterEvent{
		enginestream.ToolCallStartChunk{Index: 0, ID: "call_a", Name: "read_file"},
		enginestream.ToolCallStartChunk{Index: 1, ID: "call_b", Name: "read_file"},
		enginestream.ToolCallInputChunk{Index: 0, Delta: `{"path":`},
		enginestream.ToolCallInputChunk{Index: 0, Delta: `"a.txt"}`},
		enginestream.ToolCallStopChunk{Index: 0},
		enginestream.ToolCallInputChunk{Index: 1, Delta: `{"path":`},
		enginestream.ToolCallInputChunk{Index: 1, Delta: `"b.txt"}`},
		enginestream.ToolCallStopChunk{Index: 1},
		enginestream.UsageChunk{Report: usageReport(30, 10, 0, 0)},
		enginestream.StreamDone{},
	})

	finished := finish(t, events)
	calls := finished.Response.ToolCalls
	if len(calls) != 2 {
		t.Fatalf("tool calls = %#v, want two", calls)
	}
	if calls[0].ID != "call_a" || calls[1].ID != "call_b" {
		t.Fatalf("tool ids = %q, %q, want call_a then call_b", calls[0].ID, calls[1].ID)
	}
	if !reflect.DeepEqual(calls[0].Input, map[string]any{"path": "a.txt"}) {
		t.Fatalf("call 0 input = %#v", calls[0].Input)
	}
	if !reflect.DeepEqual(calls[1].Input, map[string]any{"path": "b.txt"}) {
		t.Fatalf("call 1 input = %#v", calls[1].Input)
	}
}

func TestReasoningStream(t *testing.T) {
	events := replayFile(t, "reasoning")

	assertEvents(t, events, []enginestream.AdapterEvent{
		enginestream.ReasoningChunk("Let me think."),
		enginestream.ReasoningChunk(" Check the file."),
		enginestream.TextChunk("I will "),
		enginestream.TextChunk("list files."),
		enginestream.UsageChunk{Report: usageReport(40, 12, 6, 0)},
		enginestream.StreamDone{},
	})

	finished := finish(t, events)
	if finished.Response.Reasoning == nil || *finished.Response.Reasoning != "Let me think. Check the file." {
		t.Fatalf("reasoning = %v, want the two deltas accumulated separately", finished.Response.Reasoning)
	}
	if finished.Response.Text != "I will list files." {
		t.Fatalf("text = %q, want %q", finished.Response.Text, "I will list files.")
	}
}

func TestErrorEventRateLimited(t *testing.T) {
	events := replayFile(t, "error")

	assertEvents(t, events, []enginestream.AdapterEvent{
		enginestream.StreamFailed{Error: enginestream.RateLimited{
			Detail: stringPtr("Rate limit exceeded"),
		}},
	})
}

func TestResponseFailedVariantIsGenerationFailed(t *testing.T) {
	// Any ResponseError value outside the rate-limit/server subset is a
	// generation failure, including the documented billing and timeout codes.
	for _, code := range []string{"invalid_prompt", "billing_hard_limit_reached", "timeout"} {
		t.Run(code, func(t *testing.T) {
			events := pushPayloads(t,
				`{"type":"response.failed","response":{"id":"resp_failed","status":"failed","error":{"code":"`+code+`","message":"The prompt is invalid"}}}`,
			)

			assertEvents(t, events, []enginestream.AdapterEvent{
				enginestream.StreamFailed{Error: enginestream.GenerationFailed{
					Detail: stringPtr("The prompt is invalid"),
				}},
			})
		})
	}
}

func TestResponseFailedSymbolicServerCodesAreUnavailable(t *testing.T) {
	// server_is_overloaded is the documented 503 code; server_overloaded is a
	// defensive alias some compatible providers send.
	for _, code := range []string{"server_error", "server_is_overloaded", "server_overloaded"} {
		t.Run(code, func(t *testing.T) {
			events := pushPayloads(t,
				`{"type":"response.failed","response":{"id":"resp_failed","status":"failed","error":{"code":"`+code+`","message":"upstream overloaded"}}}`,
			)

			assertEvents(t, events, []enginestream.AdapterEvent{
				enginestream.StreamFailed{Error: enginestream.Unavailable{
					Detail: stringPtr("upstream overloaded"),
				}},
			})
		})
	}
}

func TestErrorEventSlowDownIsRateLimited(t *testing.T) {
	events := pushPayloads(t,
		`{"type":"error","code":"slow_down","message":"slow down"}`,
	)

	assertEvents(t, events, []enginestream.AdapterEvent{
		enginestream.StreamFailed{Error: enginestream.RateLimited{
			Detail: stringPtr("slow down"),
		}},
	})
}

func TestNumericErrorCodesRemainFallback(t *testing.T) {
	// The symbolic enum is the documented shape, but the numeric 429/5xx path
	// stays as a fallback for compatible providers.
	cases := []struct {
		name    string
		payload string
		want    enginestream.ProviderError
	}{
		{
			name:    "429 error event",
			payload: `{"type":"error","code":429,"message":"rate limit"}`,
			want:    enginestream.RateLimited{Detail: stringPtr("rate limit")},
		},
		{
			name:    "503 response.failed",
			payload: `{"type":"response.failed","response":{"id":"resp_failed","status":"failed","error":{"code":503,"message":"overloaded"}}}`,
			want:    enginestream.Unavailable{Detail: stringPtr("overloaded")},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			events := pushPayloads(t, tc.payload)
			assertEvents(t, events, []enginestream.AdapterEvent{
				enginestream.StreamFailed{Error: tc.want},
			})
		})
	}
}

func TestUnknownEventIsSkipped(t *testing.T) {
	events := pushPayloads(t,
		`{"type":"response.future.event","payload":{"anything":true}}`,
	)

	if len(events) != 0 {
		t.Fatalf("adapter events = %#v, want none for an unknown event type", events)
	}
}

func TestSSECommentsAreIgnored(t *testing.T) {
	events := pushAll(t, []byte(": keepalive\n\n: another heartbeat\n\n"))
	if len(events) != 0 {
		t.Fatalf("adapter events = %#v, want none for comment-only SSE", events)
	}
}

func TestDoneSentinelIsIgnored(t *testing.T) {
	// Responses streams end with response.completed, never [DONE]. A borrowed
	// sentinel must not synthesize a terminal event the driver did not see.
	events := pushPayloads(t, "[DONE]")
	if len(events) != 0 {
		t.Fatalf("adapter events = %#v, want none for [DONE]", events)
	}
}

func TestEOFWithoutTerminalProducesNoTerminalEvent(t *testing.T) {
	events := pushPayloads(t,
		`{"type":"response.created","response":{"id":"resp_open","status":"in_progress"}}`,
	)
	if len(events) != 0 {
		t.Fatalf("adapter events = %#v, want none before a terminal event", events)
	}
	// The driver turns a transport EOF here into its "stream ended before the
	// response completed" failure; the decoder must not invent StreamDone.
}

func TestSplitChunksMatchWholeStream(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "text_only.sse"))
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}

	whole := pushAll(t, raw)
	decoder := NewWithLogger(discardLogger())
	var split []enginestream.AdapterEvent
	for _, b := range raw {
		events, err := decoder.Push([]byte{b})
		if err != nil {
			t.Fatalf("Push(byte) error = %v", err)
		}
		split = append(split, events...)
	}

	if !reflect.DeepEqual(split, whole) {
		t.Fatalf("byte-by-byte events = %#v, want %#v", split, whole)
	}
}

func TestArgumentsDoneExtendsDeltas(t *testing.T) {
	events := pushPayloads(t,
		`{"type":"response.output_item.added","output_index":0,"item":{"type":"function_call","id":"fc_x","call_id":"call_x","name":"tool_x","arguments":""}}`,
		`{"type":"response.function_call_arguments.delta","output_index":0,"delta":"{\"a\":\"1\""}`,
		`{"type":"response.function_call_arguments.done","output_index":0,"arguments":"{\"a\":\"1\",\"b\":\"2\"}"}`,
	)

	assertEvents(t, events, []enginestream.AdapterEvent{
		enginestream.ToolCallStartChunk{Index: 0, ID: "call_x", Name: "tool_x"},
		enginestream.ToolCallInputChunk{Index: 0, Delta: `{"a":"1"`},
		enginestream.ToolCallInputChunk{Index: 0, Delta: `,"b":"2"}`},
		enginestream.ToolCallStopChunk{Index: 0},
	})

	call := completedToolCall(t, events)
	want := map[string]any{"a": "1", "b": "2"}
	if !reflect.DeepEqual(call.Input, want) {
		t.Fatalf("tool input = %#v, want %#v", call.Input, want)
	}
}

func TestCompletedClosesOpenToolUsingBufferedDeltas(t *testing.T) {
	// A provider that omits arguments.done must still finalize the tool from
	// the deltas the decoder buffered.
	events := pushPayloads(t,
		`{"type":"response.output_item.added","output_index":0,"item":{"type":"function_call","id":"fc_x","call_id":"call_x","name":"tool_x","arguments":""}}`,
		`{"type":"response.function_call_arguments.delta","output_index":0,"delta":"{\"a\":\"1\"}"}`,
		`{"type":"response.completed","response":{"id":"resp_c","status":"completed"}}`,
	)

	assertEvents(t, events, []enginestream.AdapterEvent{
		enginestream.ToolCallStartChunk{Index: 0, ID: "call_x", Name: "tool_x"},
		enginestream.ToolCallInputChunk{Index: 0, Delta: `{"a":"1"}`},
		enginestream.ToolCallStopChunk{Index: 0},
		enginestream.UsageChunk{Report: usage.UsageReport{}},
		enginestream.StreamDone{},
	})

	finished := finish(t, events)
	if len(finished.Response.ToolCalls) != 1 {
		t.Fatalf("tool calls = %#v, want one", finished.Response.ToolCalls)
	}
	want := map[string]any{"a": "1"}
	if !reflect.DeepEqual(finished.Response.ToolCalls[0].Input, want) {
		t.Fatalf("tool input = %#v, want %#v", finished.Response.ToolCalls[0].Input, want)
	}
}

func TestArgumentsDoneOverridesDivergentDeltas(t *testing.T) {
	// The done payload is authoritative even when the streamed deltas do not
	// prefix it. Deltas are buffered until done, so a divergent payload is a
	// single authoritative input chunk: no second start at the same index and
	// no stale assembly left in the FSM (review L8).
	events := pushPayloads(t,
		`{"type":"response.output_item.added","output_index":0,"item":{"type":"function_call","id":"fc_x","call_id":"call_x","name":"tool_x","arguments":""}}`,
		`{"type":"response.function_call_arguments.delta","output_index":0,"delta":"{\"a\":\"old\"}"}`,
		`{"type":"response.function_call_arguments.done","output_index":0,"arguments":"{\"a\":\"new\"}"}`,
	)

	assertEvents(t, events, []enginestream.AdapterEvent{
		enginestream.ToolCallStartChunk{Index: 0, ID: "call_x", Name: "tool_x"},
		enginestream.ToolCallInputChunk{Index: 0, Delta: `{"a":"new"}`},
		enginestream.ToolCallStopChunk{Index: 0},
	})

	call := completedToolCall(t, events)
	want := map[string]any{"a": "new"}
	if !reflect.DeepEqual(call.Input, want) {
		t.Fatalf("tool input = %#v, want %#v (done payload wins)", call.Input, want)
	}
}

func TestIncompleteAfterDeltasKeepsTextAndReportsUsage(t *testing.T) {
	// Hand-made goatuin decision (P2-02, review M4): response.incomplete is a
	// truncated success, not a forced retry. Deltas that already arrived stay,
	// and usage from the event's response.usage is reported.
	var logBuffer bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuffer, &slog.HandlerOptions{Level: slog.LevelWarn}))

	events, err := NewWithLogger(logger).Push([]byte(
		"data: {\"type\":\"response.output_text.delta\",\"delta\":\"partial\"}\n\n" +
			"data: {\"type\":\"response.incomplete\",\"response\":{\"id\":\"resp_i\",\"status\":\"incomplete\",\"incomplete_details\":{\"reason\":\"max_output_tokens\"},\"usage\":{\"input_tokens\":9,\"output_tokens\":1,\"input_tokens_details\":{\"cached_tokens\":0,\"cache_write_tokens\":0}}}}\n\n",
	))
	if err != nil {
		t.Fatalf("Push() error = %v", err)
	}

	assertEvents(t, events, []enginestream.AdapterEvent{
		enginestream.TextChunk("partial"),
		enginestream.UsageChunk{Report: usageReport(9, 1, 0, 0)},
		enginestream.StreamDone{},
	})
	if !strings.Contains(logBuffer.String(), "incomplete") {
		t.Fatalf("warning log = %q, want an incomplete warning", logBuffer.String())
	}

	finished := finish(t, events)
	if finished.Response.Text != "partial" {
		t.Fatalf("text = %q, want the accumulated delta kept", finished.Response.Text)
	}
	if finished.NoUsageData {
		t.Fatal("NoUsageData = true, want the incomplete event's usage")
	}
	if finished.Usage.InputTokens != 9 || finished.Usage.OutputTokens != 1 || finished.Usage.TotalTokens != 10 {
		t.Fatalf("usage = %#v, want input=9 output=1 total=10", finished.Usage)
	}
}

func TestBareIncompleteIsEmptyDoneWithNoUsage(t *testing.T) {
	// With no earlier deltas and no usage on the event, incomplete keeps the
	// old zero-usage StreamDone shape, so the loop's EmptyResponse retry still
	// applies.
	var logBuffer bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuffer, &slog.HandlerOptions{Level: slog.LevelWarn}))

	events, err := NewWithLogger(logger).Push([]byte(
		"data: {\"type\":\"response.incomplete\",\"response\":{\"id\":\"resp_i\",\"status\":\"incomplete\",\"incomplete_details\":{\"reason\":\"max_output_tokens\"}}}\n\n",
	))
	if err != nil {
		t.Fatalf("Push() error = %v", err)
	}

	assertEvents(t, events, []enginestream.AdapterEvent{enginestream.StreamDone{}})
	if !strings.Contains(logBuffer.String(), "incomplete") {
		t.Fatalf("warning log = %q, want an incomplete warning", logBuffer.String())
	}

	finished := finish(t, events)
	if !finished.NoUsageData {
		t.Fatal("NoUsageData = false, want true (zero usage)")
	}
	if finished.Usage != usage.Zero() {
		t.Fatalf("usage = %#v, want zero", finished.Usage)
	}
	if finished.Response.Text != "" {
		t.Fatalf("text = %q, want empty so the retry applies", finished.Response.Text)
	}
}

func TestCompletedWithoutUsageIsNotPresent(t *testing.T) {
	// Missing response.usage on a completed event is not-present usage, the
	// same edge chat-completions reports as NoUsageData (review L4).
	events := pushPayloads(t,
		`{"type":"response.completed","response":{"id":"resp_c","status":"completed"}}`,
	)

	assertEvents(t, events, []enginestream.AdapterEvent{
		enginestream.UsageChunk{Report: usage.UsageReport{}},
		enginestream.StreamDone{},
	})

	finished := finish(t, events)
	if !finished.NoUsageData {
		t.Fatal("NoUsageData = false, want true for a completed event without usage")
	}
	if finished.Usage != usage.Zero() {
		t.Fatalf("usage = %#v, want zero", finished.Usage)
	}
}

func TestProviderIncompleteWarningReachesConfiguredLogger(t *testing.T) {
	options, err := NewOptions("http://127.0.0.1:11434/v1", nil, nil, nil, "llama3.3")
	if err != nil {
		t.Fatalf("NewOptions() error = %v", err)
	}

	var logBuffer bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuffer, &slog.HandlerOptions{Level: slog.LevelWarn}))
	adapter := NewProviderWithLogger(options, logger)

	decoder := adapter.NewStreamDecoder()
	if _, err := decoder.Push([]byte(
		"data: {\"type\":\"response.incomplete\",\"response\":{\"id\":\"resp_i\",\"status\":\"incomplete\",\"incomplete_details\":{\"reason\":\"max_output_tokens\"}}}\n\n",
	)); err != nil {
		t.Fatalf("Push() error = %v", err)
	}

	if !strings.Contains(logBuffer.String(), "incomplete") {
		t.Fatalf("warning log = %q, want the provider's configured logger to receive it", logBuffer.String())
	}
}

func TestMalformedChunkFailsTheStream(t *testing.T) {
	events := pushAll(t, []byte("data: {not json}\n\n"))

	if len(events) != 1 {
		t.Fatalf("adapter events = %#v, want one StreamFailed", events)
	}
	failed, ok := events[0].(enginestream.StreamFailed)
	if !ok {
		t.Fatalf("event = %#v, want StreamFailed", events[0])
	}
	processing, ok := failed.Error.(enginestream.StreamProcessingFailed)
	if !ok {
		t.Fatalf("provider error = %#v, want StreamProcessingFailed", failed.Error)
	}
	if processing.Detail == nil || !strings.Contains(*processing.Detail, "invalid JSON") {
		t.Fatalf("detail = %v, want invalid JSON", processing.Detail)
	}
}
