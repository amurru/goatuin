package stream

import (
	"testing"

	"github.com/amurru/goatuin/internal/domain/usage"
)

func report(input, output int) usage.UsageReport {
	return usage.UsageReport{
		InputTokens:  &input,
		OutputTokens: &output,
		Present:      true,
	}
}

func expectedUsage(input, output int) usage.Usage {
	return usage.Usage{
		InputTokens:  input,
		OutputTokens: output,
		TotalTokens:  input + output,
	}
}

func singleEvent(t *testing.T, events []StreamEvent) StreamEvent {
	t.Helper()
	if len(events) != 1 {
		t.Fatalf("events = %#v, want exactly one", events)
	}
	return events[0]
}

func assertTextDelta(t *testing.T, event StreamEvent, want string) {
	t.Helper()
	delta, ok := event.(TextDelta)
	if !ok {
		t.Fatalf("event = %#v, want TextDelta", event)
	}
	if string(delta) != want {
		t.Fatalf("TextDelta = %q, want %q", string(delta), want)
	}
}

func assertStreamFinished(t *testing.T, event StreamEvent) StreamFinished {
	t.Helper()
	finished, ok := event.(StreamFinished)
	if !ok {
		t.Fatalf("event = %#v, want StreamFinished", event)
	}
	return finished
}

func assertStreamFailed(t *testing.T, event StreamEvent) StreamFailedEvent {
	t.Helper()
	failed, ok := event.(StreamFailedEvent)
	if !ok {
		t.Fatalf("event = %#v, want StreamFailedEvent", event)
	}
	return failed
}

// Mirrors text_stream_finishes_with_response_and_usage_test.
func TestTextStreamFinishesWithResponseAndUsage(t *testing.T) {
	state := NewStream(usage.Anthropic)

	state, events := state.Update(TextChunk("hello "))
	assertTextDelta(t, singleEvent(t, events), "hello ")

	state, events = state.Update(TextChunk("world"))
	assertTextDelta(t, singleEvent(t, events), "world")

	state, events = state.Update(UsageChunk{Report: report(12, 4)})
	reported, ok := singleEvent(t, events).(UsageReported)
	if !ok {
		t.Fatalf("event = %#v, want UsageReported", events[0])
	}
	if reported.Usage != expectedUsage(12, 4) {
		t.Fatalf("UsageReported = %#v, want %#v", reported.Usage, expectedUsage(12, 4))
	}

	_, events = state.Update(StreamDone{})
	finished := assertStreamFinished(t, singleEvent(t, events))
	if finished.Response.Text != "hello world" {
		t.Fatalf("text = %q, want hello world", finished.Response.Text)
	}
	if finished.Response.Reasoning != nil {
		t.Fatalf("reasoning = %v, want absent", finished.Response.Reasoning)
	}
	if len(finished.Response.ToolCalls) != 0 {
		t.Fatalf("tool calls = %#v, want none", finished.Response.ToolCalls)
	}
	if finished.Usage != expectedUsage(12, 4) {
		t.Fatalf("usage = %#v, want %#v", finished.Usage, expectedUsage(12, 4))
	}
	if finished.NoUsageData {
		t.Fatalf("NoUsageData = true, want false")
	}
}

// Mirrors reasoning_stream_emits_deltas_and_final_reasoning_test.
func TestReasoningStreamEmitsDeltasAndFinalReasoning(t *testing.T) {
	state := NewStream(usage.Anthropic)

	state, events := state.Update(ReasoningChunk("thinking "))
	if delta, ok := singleEvent(t, events).(ReasoningDelta); !ok || string(delta) != "thinking " {
		t.Fatalf("event = %#v, want ReasoningDelta(\"thinking \")", events[0])
	}

	state, events = state.Update(ReasoningChunk("hard"))
	if delta, ok := singleEvent(t, events).(ReasoningDelta); !ok || string(delta) != "hard" {
		t.Fatalf("event = %#v, want ReasoningDelta(\"hard\")", events[0])
	}

	state, events = state.Update(TextChunk("answer"))
	assertTextDelta(t, singleEvent(t, events), "answer")

	_, events = state.Update(StreamDone{})
	finished := assertStreamFinished(t, singleEvent(t, events))
	if finished.Response.Text != "answer" {
		t.Fatalf("text = %q, want answer", finished.Response.Text)
	}
	if finished.Response.Reasoning == nil || *finished.Response.Reasoning != "thinking hard" {
		t.Fatalf("reasoning = %v, want thinking hard", finished.Response.Reasoning)
	}
	if len(finished.Response.ToolCalls) != 0 {
		t.Fatalf("tool calls = %#v, want none", finished.Response.ToolCalls)
	}
	if !finished.NoUsageData {
		t.Fatalf("NoUsageData = false, want true")
	}
}

// Mirrors interleaved_text_and_reasoning_accumulate_separately_test.
func TestInterleavedTextAndReasoningAccumulateSeparately(t *testing.T) {
	state := NewStream(usage.Anthropic)
	state, _ = state.Update(TextChunk("hello "))
	state, _ = state.Update(ReasoningChunk("think "))
	state, _ = state.Update(TextChunk("world"))
	state, _ = state.Update(ReasoningChunk("more"))

	_, events := state.Update(StreamDone{})
	finished := assertStreamFinished(t, singleEvent(t, events))
	if finished.Response.Text != "hello world" {
		t.Fatalf("text = %q, want hello world", finished.Response.Text)
	}
	if finished.Response.Reasoning == nil || *finished.Response.Reasoning != "think more" {
		t.Fatalf("reasoning = %v, want think more", finished.Response.Reasoning)
	}
}

// Mirrors blank_text_and_reasoning_are_dropped_on_finish_test.
func TestBlankTextAndReasoningAreDroppedOnFinish(t *testing.T) {
	state := NewStream(usage.Anthropic)
	state, _ = state.Update(TextChunk("  "))
	state, _ = state.Update(ReasoningChunk("\n"))

	_, events := state.Update(StreamDone{})
	finished := assertStreamFinished(t, singleEvent(t, events))
	if finished.Response.Text != "" {
		t.Fatalf("text = %q, want empty", finished.Response.Text)
	}
	if finished.Response.Reasoning != nil {
		t.Fatalf("reasoning = %v, want absent", finished.Response.Reasoning)
	}
}

// Mirrors tool_call_stream_emits_fine_grained_events_test.
func TestToolCallStreamEmitsFineGrainedEvents(t *testing.T) {
	state := NewStream(usage.Anthropic)

	state, events := state.Update(ToolCallStartChunk{Index: 0, ID: "toolu_1", Name: "web_search"})
	if started, ok := singleEvent(t, events).(ToolCallStarted); !ok ||
		started.ID != "toolu_1" || started.Name != "web_search" {
		t.Fatalf("event = %#v, want ToolCallStarted(toolu_1, web_search)", events[0])
	}

	state, events = state.Update(ToolCallInputChunk{Index: 0, Delta: `{"query":`})
	if delta, ok := singleEvent(t, events).(ToolCallInputDelta); !ok ||
		delta.ID != "toolu_1" || delta.Delta != `{"query":` {
		t.Fatalf("event = %#v, want ToolCallInputDelta(toolu_1, ...)", events[0])
	}

	state, events = state.Update(ToolCallInputChunk{Index: 0, Delta: `"gleam"}`})
	if delta, ok := singleEvent(t, events).(ToolCallInputDelta); !ok ||
		delta.ID != "toolu_1" || delta.Delta != `"gleam"}` {
		t.Fatalf("event = %#v, want ToolCallInputDelta(toolu_1, ...)", events[0])
	}

	state, events = state.Update(ToolCallStopChunk{Index: 0})
	finishedCall, ok := singleEvent(t, events).(ToolCallFinished)
	if !ok {
		t.Fatalf("event = %#v, want ToolCallFinished", events[0])
	}
	call := finishedCall.Call
	if call.ID != "toolu_1" || call.Name != "web_search" {
		t.Fatalf("call = %#v, want toolu_1/web_search", call)
	}
	fields, ok := call.Input.(map[string]any)
	if !ok || fields["query"] != "gleam" {
		t.Fatalf("call input = %#v, want query=gleam", call.Input)
	}

	_, events = state.Update(StreamDone{})
	finished := assertStreamFinished(t, singleEvent(t, events))
	if finished.Response.Text != "" {
		t.Fatalf("text = %q, want empty", finished.Response.Text)
	}
	if len(finished.Response.ToolCalls) != 1 || finished.Response.ToolCalls[0].ID != "toolu_1" {
		t.Fatalf("tool calls = %#v, want [toolu_1]", finished.Response.ToolCalls)
	}
}

// Mirrors provider_failure_reports_partial_usage_test.
func TestProviderFailureReportsPartialUsage(t *testing.T) {
	state := NewStream(usage.Anthropic)
	state, _ = state.Update(UsageChunk{Report: report(10, 2)})

	_, events := state.Update(StreamFailed{Error: Unavailable{}})
	failed := assertStreamFailed(t, singleEvent(t, events))
	if _, ok := failed.Error.(Unavailable); !ok {
		t.Fatalf("error = %#v, want Unavailable", failed.Error)
	}
	if failed.PartialUsage == nil {
		t.Fatalf("partial usage = nil, want %#v", expectedUsage(10, 2))
	}
	if *failed.PartialUsage != expectedUsage(10, 2) {
		t.Fatalf("partial usage = %#v, want %#v", *failed.PartialUsage, expectedUsage(10, 2))
	}
}

// Mirrors invalid_tool_input_fails_stream_test.
func TestInvalidToolInputFailsStream(t *testing.T) {
	state := NewStream(usage.Anthropic)
	state, _ = state.Update(ToolCallStartChunk{Index: 0, ID: "toolu_1", Name: "web_search"})
	state, _ = state.Update(ToolCallInputChunk{Index: 0, Delta: `{"`})

	state, events := state.Update(ToolCallStopChunk{Index: 0})
	failed := assertStreamFailed(t, singleEvent(t, events))
	invalid, ok := failed.Error.(InvalidToolInput)
	if !ok {
		t.Fatalf("error = %#v, want InvalidToolInput", failed.Error)
	}
	if invalid.ToolID != "toolu_1" || invalid.InputJSON != `{"` {
		t.Fatalf("invalid input = %#v, want toolu_1/{\"", invalid)
	}
	if detail, _ := Detail(invalid); detail != `malformed tool-call input for toolu_1 (2 bytes)` {
		t.Fatalf("detail = %q, want 2-byte detail", detail)
	}
	if failed.PartialUsage != nil {
		t.Fatalf("partial usage = %#v, want nil", failed.PartialUsage)
	}

	_, events = state.Update(TextChunk("ignored"))
	if len(events) != 0 {
		t.Fatalf("events after terminal = %#v, want none", events)
	}
}

// Mirrors classify_maps_errors_to_wire_code_and_type_test.
func TestClassifyMapsErrorsToWireCodeAndType(t *testing.T) {
	cases := []struct {
		err   ProviderError
		code  string
		etype string
	}{
		{RateLimited{}, "llm_rate_limit", "llm_rate_limit"},
		{Unavailable{}, "llm_unavailable", "llm_unavailable"},
		{GenerationFailed{}, "generation_failed", "generation_failed"},
		{StreamProcessingFailed{}, "generation_failed", "generation_failed"},
		{InvalidToolInput{ToolID: "tc_1", InputJSON: "{"}, "generation_failed", "generation_failed"},
		{StreamCrashed{}, "internal_error", "internal_error"},
		{TransportFailed{Detail: "HTTP 429 Too Many Requests: x"}, "llm_rate_limit", "llm_rate_limit"},
		{TransportFailed{Detail: "HTTP 503 Service Unavailable: x"}, "llm_unavailable", "llm_unavailable"},
		{TransportFailed{Detail: "HTTP 400 Bad Request: x"}, "upstream_error", "upstream_error"},
		{TransportFailed{Detail: "connection refused"}, "upstream_error", "upstream_error"},
	}
	for _, tc := range cases {
		code, errorType := Classify(tc.err)
		if code != tc.code || errorType != tc.etype {
			t.Fatalf("Classify(%#v) = (%q, %q), want (%q, %q)",
				tc.err, code, errorType, tc.code, tc.etype)
		}
	}
}

// Mirrors the finish_reason-less stop case: a stop for an index that was
// never started fails the stream with the reference detail.
func TestUnknownToolStopIndexFailsStream(t *testing.T) {
	state := NewStream(usage.Anthropic)
	_, events := state.Update(ToolCallStopChunk{Index: 7})

	failed := assertStreamFailed(t, singleEvent(t, events))
	processing, ok := failed.Error.(StreamProcessingFailed)
	if !ok {
		t.Fatalf("error = %#v, want StreamProcessingFailed", failed.Error)
	}
	if processing.Detail == nil || *processing.Detail != "tool call stop for unknown index 7" {
		t.Fatalf("detail = %v, want tool call stop for unknown index 7", processing.Detail)
	}
}

// A blank-but-present text with tool calls drops the text but keeps the
// calls.
func TestBlankTextWithToolCallsKeepsToolCalls(t *testing.T) {
	state := NewStream(usage.Anthropic)
	state, _ = state.Update(TextChunk("   "))
	state, _ = state.Update(ToolCallStartChunk{Index: 0, ID: "toolu_1", Name: "read_file"})
	state, _ = state.Update(ToolCallStopChunk{Index: 0})

	_, events := state.Update(StreamDone{})
	finished := assertStreamFinished(t, singleEvent(t, events))
	if finished.Response.Text != "" {
		t.Fatalf("text = %q, want empty", finished.Response.Text)
	}
	if len(finished.Response.ToolCalls) != 1 {
		t.Fatalf("tool calls = %#v, want one call", finished.Response.ToolCalls)
	}
}

// A tool call with no argument bytes decodes to an empty object.
func TestEmptyToolInputBecomesEmptyObject(t *testing.T) {
	state := NewStream(usage.Anthropic)
	state, _ = state.Update(ToolCallStartChunk{Index: 0, ID: "toolu_1", Name: "read_file"})
	_, events := state.Update(ToolCallStopChunk{Index: 0})

	finishedCall, ok := singleEvent(t, events).(ToolCallFinished)
	if !ok {
		t.Fatalf("event = %#v, want ToolCallFinished", events[0])
	}
	fields, ok := finishedCall.Call.Input.(map[string]any)
	if !ok || len(fields) != 0 {
		t.Fatalf("input = %#v, want empty object", finishedCall.Call.Input)
	}
}

// Completed calls are emitted in stream order, which the reference gets by
// reversing the prepend stack (and so is stop order).
func TestToolCallsEmittedInStreamOrder(t *testing.T) {
	state := NewStream(usage.Anthropic)
	state, _ = state.Update(ToolCallStartChunk{Index: 0, ID: "a", Name: "one"})
	state, _ = state.Update(ToolCallStartChunk{Index: 1, ID: "b", Name: "two"})
	state, _ = state.Update(ToolCallStopChunk{Index: 0})
	state, _ = state.Update(ToolCallStopChunk{Index: 1})

	_, events := state.Update(StreamDone{})
	finished := assertStreamFinished(t, singleEvent(t, events))
	if len(finished.Response.ToolCalls) != 2 {
		t.Fatalf("tool calls = %#v, want 2", finished.Response.ToolCalls)
	}
	if finished.Response.ToolCalls[0].ID != "a" || finished.Response.ToolCalls[1].ID != "b" {
		t.Fatalf("tool call order = %q, %q, want a, b",
			finished.Response.ToolCalls[0].ID, finished.Response.ToolCalls[1].ID)
	}
}

// Out-of-order stops pin the prepend/reverse behavior exactly.
func TestToolCallsOutOfOrderStops(t *testing.T) {
	state := NewStream(usage.Anthropic)
	state, _ = state.Update(ToolCallStartChunk{Index: 0, ID: "a", Name: "one"})
	state, _ = state.Update(ToolCallStartChunk{Index: 1, ID: "b", Name: "two"})
	state, _ = state.Update(ToolCallStopChunk{Index: 1})
	state, _ = state.Update(ToolCallStopChunk{Index: 0})

	_, events := state.Update(StreamDone{})
	finished := assertStreamFinished(t, singleEvent(t, events))
	if finished.Response.ToolCalls[0].ID != "b" || finished.Response.ToolCalls[1].ID != "a" {
		t.Fatalf("tool call order = %q, %q, want b, a",
			finished.Response.ToolCalls[0].ID, finished.Response.ToolCalls[1].ID)
	}
}

// UsageChunk normalizes per the provider convention (OpenAI-style input is
// inclusive of cached tokens).
func TestUsageChunkNormalizesInclusiveInput(t *testing.T) {
	cached := 40
	input := 100
	output := 5
	state := NewStream(usage.OpenAICompatible)
	_, events := state.Update(UsageChunk{Report: usage.UsageReport{
		InputTokens:  &input,
		OutputTokens: &output,
		CachedTokens: &cached,
		Present:      true,
	}})

	reported, ok := singleEvent(t, events).(UsageReported)
	if !ok {
		t.Fatalf("event = %#v, want UsageReported", events[0])
	}
	if reported.Usage.InputTokens != 60 || reported.Usage.CachedTokens != 40 ||
		reported.Usage.TotalTokens != 105 {
		t.Fatalf("usage = %#v, want input 60 cached 40 total 105", reported.Usage)
	}
}

// A terminal event stops all further processing.
func TestTerminalEventIgnoresFurtherInput(t *testing.T) {
	state := NewStream(usage.Anthropic)
	state, _ = state.Update(StreamDone{})

	for _, event := range []AdapterEvent{
		TextChunk("ignored"),
		UsageChunk{Report: report(1, 1)},
		StreamFailed{Error: StreamCrashed{}},
	} {
		_, events := state.Update(event)
		if len(events) != 0 {
			t.Fatalf("events after finish = %#v, want none", events)
		}
	}
}

func TestDetailForMalformedToolInput(t *testing.T) {
	detail, ok := Detail(InvalidToolInput{ToolID: "tc_1", InputJSON: "{"})
	if !ok {
		t.Fatalf("Detail ok = false, want true")
	}
	if detail != "malformed tool-call input for tc_1 (1 bytes)" {
		t.Fatalf("detail = %q, want malformed tool-call input for tc_1 (1 bytes)", detail)
	}
}

func TestDetailOptionalVariants(t *testing.T) {
	value := "boom"
	cases := []struct {
		err     ProviderError
		want    string
		present bool
	}{
		{RateLimited{Detail: &value}, "boom", true},
		{Unavailable{Detail: &value}, "boom", true},
		{GenerationFailed{Detail: &value}, "boom", true},
		{StreamProcessingFailed{Detail: &value}, "boom", true},
		{RateLimited{}, "", false},
		{StreamCrashed{}, "", false},
		{TransportFailed{Detail: "HTTP 500: x"}, "HTTP 500: x", true},
	}
	for _, tc := range cases {
		detail, present := Detail(tc.err)
		if detail != tc.want || present != tc.present {
			t.Fatalf("Detail(%#v) = (%q, %v), want (%q, %v)",
				tc.err, detail, present, tc.want, tc.present)
		}
	}
}
