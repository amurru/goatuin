package stream

import (
	"reflect"
	"strings"
	"testing"

	"github.com/amurru/goatuin/internal/domain/usage"
	enginestream "github.com/amurru/goatuin/internal/engine/stream"
	"github.com/amurru/goatuin/internal/engine/turn"
)

// replayEvents feeds a scenario's recorded chunks through the decoder and the
// engine stream FSM, mirroring stream_test.gleam's replay_fixture. Every event
// is produced by the compiled pipeline; the fixture harness supplies only the
// recorded transport bytes.
func replayEvents(t *testing.T, name string) []enginestream.StreamEvent {
	t.Helper()

	decoder := New()
	state := enginestream.NewStream(usage.Openrouter)
	var events []enginestream.StreamEvent

	replayFixture(t, name, func(chunk []byte) error {
		adapterEvents, err := decoder.Push(chunk)
		if err != nil {
			return err
		}
		for _, adapterEvent := range adapterEvents {
			var streamEvents []enginestream.StreamEvent
			state, streamEvents = state.Update(adapterEvent)
			events = append(events, streamEvents...)
		}
		return nil
	})

	return events
}

// replayScenarioEvents is replayEvents for an explicitly loaded recording, so
// the Fireworks-keyed copies can be replayed too.
func replayScenarioEvents(t *testing.T, scenario *fixtureScenario) []enginestream.StreamEvent {
	t.Helper()

	decoder := New()
	state := enginestream.NewStream(usage.Openrouter)
	var events []enginestream.StreamEvent

	for index, chunk := range scenario.chunks() {
		adapterEvents, err := decoder.Push(chunk)
		if err != nil {
			t.Fatalf("fixture %s: chunk %d: %v", scenario.Name, index, err)
		}
		for _, adapterEvent := range adapterEvents {
			var streamEvents []enginestream.StreamEvent
			state, streamEvents = state.Update(adapterEvent)
			events = append(events, streamEvents...)
		}
	}

	return events
}

// decodeSingle runs one data payload through a fresh decoder, mirroring the
// reference helper of the same name.
func decodeSingle(t *testing.T, payload string) []enginestream.AdapterEvent {
	t.Helper()

	events, err := New().Push([]byte("data: " + payload + "\n\n"))
	if err != nil {
		t.Fatalf("Push(%q) error: %v", payload, err)
	}
	return events
}

func stringPtr(value string) *string {
	return &value
}

func lastStreamEvent(t *testing.T, events []enginestream.StreamEvent) enginestream.StreamEvent {
	t.Helper()
	if len(events) == 0 {
		t.Fatal("no stream events")
	}
	return events[len(events)-1]
}

func assertStreamFinished(t *testing.T, events []enginestream.StreamEvent) enginestream.StreamFinished {
	t.Helper()
	finished, ok := lastStreamEvent(t, events).(enginestream.StreamFinished)
	if !ok {
		t.Fatalf("last event = %#v, want StreamFinished", lastStreamEvent(t, events))
	}
	return finished
}

func assertStreamFailed(t *testing.T, events []enginestream.StreamEvent) enginestream.StreamFailedEvent {
	t.Helper()
	failed, ok := lastStreamEvent(t, events).(enginestream.StreamFailedEvent)
	if !ok {
		t.Fatalf("last event = %#v, want StreamFailedEvent", lastStreamEvent(t, events))
	}
	return failed
}

func streamedText(events []enginestream.StreamEvent) string {
	var builder strings.Builder
	for _, event := range events {
		if delta, ok := event.(enginestream.TextDelta); ok {
			builder.WriteString(string(delta))
		}
	}
	return builder.String()
}

func startedToolCall(events []enginestream.StreamEvent, id, name string) bool {
	for _, event := range events {
		started, ok := event.(enginestream.ToolCallStarted)
		if ok && started.ID == id && started.Name == name {
			return true
		}
	}
	return false
}

// Mirrors text_only_stream_test.
func TestTextOnlyStream(t *testing.T) {
	events := replayEvents(t, "text_only")

	finished := assertStreamFinished(t, events)
	if len(finished.Response.ToolCalls) != 0 {
		t.Fatalf("tool calls = %#v, want none", finished.Response.ToolCalls)
	}
	if finished.Response.Reasoning != nil {
		t.Fatalf("reasoning = %v, want absent", finished.Response.Reasoning)
	}

	streamed := streamedText(events)
	if streamed == "" {
		t.Fatal("no text deltas streamed")
	}
	if finished.Response.Text != streamed {
		t.Fatalf("text = %q, want the concatenated deltas %q", finished.Response.Text, streamed)
	}
	if finished.Usage.OutputTokens <= 0 {
		t.Fatalf("output_tokens = %d, want > 0", finished.Usage.OutputTokens)
	}
}

// Mirrors suggest_command_stream_test.
func TestSuggestCommandStream(t *testing.T) {
	events := replayEvents(t, "suggest_command")

	finished := assertStreamFinished(t, events)
	if len(finished.Response.ToolCalls) != 1 {
		t.Fatalf("tool calls = %#v, want one", finished.Response.ToolCalls)
	}
	call := finished.Response.ToolCalls[0]
	if call.Name != "suggest_command" {
		t.Fatalf("tool name = %q, want suggest_command", call.Name)
	}
	if !startedToolCall(events, call.ID, call.Name) {
		t.Fatalf("no ToolCallStarted for id=%q name=%q", call.ID, call.Name)
	}
}

// Mirrors parallel_tool_calls_stream_test.
func TestParallelToolCallsStream(t *testing.T) {
	events := replayEvents(t, "parallel_tools")

	finished := assertStreamFinished(t, events)
	calls := finished.Response.ToolCalls
	if len(calls) != 2 {
		t.Fatalf("tool calls = %#v, want two", calls)
	}
	if calls[0].Name != "read_file" || calls[1].Name != "read_file" {
		t.Fatalf("tool names = %q, %q, want read_file twice", calls[0].Name, calls[1].Name)
	}
	if calls[0].ID == "" || calls[1].ID == "" || calls[0].ID == calls[1].ID {
		t.Fatalf("tool ids = %q, %q, want distinct non-empty ids", calls[0].ID, calls[1].ID)
	}

	var finishedCalls []turn.ToolCall
	for _, event := range events {
		if callFinished, ok := event.(enginestream.ToolCallFinished); ok {
			finishedCalls = append(finishedCalls, callFinished.Call)
		}
	}
	if len(finishedCalls) != 2 {
		t.Fatalf("ToolCallFinished events = %d, want 2", len(finishedCalls))
	}
	if !reflect.DeepEqual(finishedCalls[0], calls[0]) || !reflect.DeepEqual(finishedCalls[1], calls[1]) {
		t.Fatalf("finished calls = %#v, want stream order %#v", finishedCalls, calls)
	}

	// prompt_tokens (3445) minus cache-write tokens (3442) leaves the
	// uncached input; OpenRouter's exact cost survives as provider cost.
	if finished.Usage.InputTokens != 3 {
		t.Fatalf("input_tokens = %d, want 3", finished.Usage.InputTokens)
	}
	if finished.Usage.CacheCreationTokens != 3442 {
		t.Fatalf("cache_creation_tokens = %d, want 3442", finished.Usage.CacheCreationTokens)
	}
	if finished.Usage.OutputTokens != 112 {
		t.Fatalf("output_tokens = %d, want 112", finished.Usage.OutputTokens)
	}
	if finished.Usage.ProviderCost == nil {
		t.Fatal("provider_cost = nil, want recorded cost")
	}
}

// Mirrors non_byok_upstream_cost_is_not_double_counted_test.
func TestNonByokUpstreamCostIsNotDoubleCounted(t *testing.T) {
	finished := assertStreamFinished(t, replayEvents(t, "non_byok_anthropic"))

	// Routed through OpenRouter's key: cost_details merely mirrors cost, so
	// the full charge lands in provider_cost and upstream_cost stays absent.
	if finished.Usage.ProviderCost == nil || *finished.Usage.ProviderCost != 17565 {
		t.Fatalf("provider_cost = %v, want 17565", finished.Usage.ProviderCost)
	}
	if finished.Usage.UpstreamCost != nil {
		t.Fatalf("upstream_cost = %v, want absent", finished.Usage.UpstreamCost)
	}
}

// Mirrors byok_upstream_cost_lands_in_upstream_test.
func TestByokUpstreamCostLandsInUpstream(t *testing.T) {
	finished := assertStreamFinished(t, replayEvents(t, "byok_deepseek"))

	if finished.Usage.ProviderCost == nil || *finished.Usage.ProviderCost != 0 {
		t.Fatalf("provider_cost = %v, want 0", finished.Usage.ProviderCost)
	}
	if finished.Usage.UpstreamCost == nil || *finished.Usage.UpstreamCost != 418 {
		t.Fatalf("upstream_cost = %v, want 418", finished.Usage.UpstreamCost)
	}
}

// Mirrors byok_usage_chunk_decodes_fee_and_upstream_cost_test.
func TestByokUsageChunkDecodesFeeAndUpstreamCost(t *testing.T) {
	events := decodeSingle(t,
		`{"usage": {"prompt_tokens": 100, "completion_tokens": 5,`+
			` "cost": 0.0009, "is_byok": true,`+
			` "cost_details": {"upstream_inference_cost": 0.018}}}`)

	if len(events) != 1 {
		t.Fatalf("events = %#v, want exactly one", events)
	}
	usageChunk, ok := events[0].(enginestream.UsageChunk)
	if !ok {
		t.Fatalf("event = %#v, want UsageChunk", events[0])
	}
	report := usageChunk.Report
	if report.Cost == nil || *report.Cost != 0.0009 {
		t.Fatalf("cost = %v, want 0.0009", report.Cost)
	}
	if report.IsByok == nil || !*report.IsByok {
		t.Fatalf("is_byok = %v, want true", report.IsByok)
	}
	if report.UpstreamCost == nil || *report.UpstreamCost != 0.018 {
		t.Fatalf("upstream_cost = %v, want 0.018", report.UpstreamCost)
	}
}

// Mirrors heartbeat_comments_produce_no_events_test.
func TestHeartbeatCommentsProduceNoEvents(t *testing.T) {
	events, err := New().Push([]byte(": OPENROUTER PROCESSING\n\n"))
	if err != nil {
		t.Fatalf("Push error: %v", err)
	}
	if len(events) != 0 {
		t.Fatalf("events = %#v, want none", events)
	}
}

// Mirrors error_chunk_maps_to_stream_failed_test, plus the string-code
// tolerance from the acceptance criteria.
func TestErrorChunkMapsToStreamFailed(t *testing.T) {
	cases := []struct {
		payload string
		want    enginestream.ProviderError
	}{
		{
			`{"error": {"code": 429, "message": "slow down"}}`,
			enginestream.RateLimited{Detail: stringPtr("slow down")},
		},
		{
			`{"error": {"code": 502, "message": "bad"}}`,
			enginestream.Unavailable{Detail: stringPtr("bad")},
		},
		{
			`{"error": {"message": "nope"}}`,
			enginestream.GenerationFailed{Detail: stringPtr("nope")},
		},
		{
			`{"error": {"code": "429", "message": "slow down"}}`,
			enginestream.RateLimited{Detail: stringPtr("slow down")},
		},
	}

	for _, tc := range cases {
		events := decodeSingle(t, tc.payload)
		if len(events) != 1 {
			t.Fatalf("payload %s: events = %#v, want exactly one", tc.payload, events)
		}
		failed, ok := events[0].(enginestream.StreamFailed)
		if !ok {
			t.Fatalf("payload %s: event = %#v, want StreamFailed", tc.payload, events[0])
		}
		if !reflect.DeepEqual(failed.Error, tc.want) {
			t.Fatalf("payload %s: error = %#v, want %#v", tc.payload, failed.Error, tc.want)
		}
	}
}

// Mirrors error_chunk_detail_includes_upstream_provider_test.
func TestErrorChunkDetailIncludesUpstreamProvider(t *testing.T) {
	events := decodeSingle(t,
		`{"error": {"code": 429, "message": "slow down", `+
			`"metadata": {"provider_name": "openai"}}}`)

	if len(events) != 1 {
		t.Fatalf("events = %#v, want exactly one", events)
	}
	failed, ok := events[0].(enginestream.StreamFailed)
	if !ok {
		t.Fatalf("event = %#v, want StreamFailed", events[0])
	}
	rateLimited, ok := failed.Error.(enginestream.RateLimited)
	if !ok {
		t.Fatalf("error = %#v, want RateLimited", failed.Error)
	}
	if rateLimited.Detail == nil || *rateLimited.Detail != "openai: slow down" {
		t.Fatalf("detail = %v, want openai: slow down", rateLimited.Detail)
	}
}

// Mirrors malformed_chunk_maps_to_stream_failed_test.
func TestMalformedChunkMapsToStreamFailed(t *testing.T) {
	events := decodeSingle(t, "this is not json")

	if len(events) != 1 {
		t.Fatalf("events = %#v, want exactly one", events)
	}
	failed, ok := events[0].(enginestream.StreamFailed)
	if !ok {
		t.Fatalf("event = %#v, want StreamFailed", events[0])
	}
	processing, ok := failed.Error.(enginestream.StreamProcessingFailed)
	if !ok {
		t.Fatalf("error = %#v, want StreamProcessingFailed", failed.Error)
	}
	if processing.Detail == nil ||
		!strings.HasPrefix(*processing.Detail, "undecodable provider chunk (16 bytes): ") {
		t.Fatalf("detail = %v, want 16-byte undecodable-chunk prefix", processing.Detail)
	}
}

// The undecodable-chunk detail counts the trimmed SSE data payload, matching
// the reference's string.trim/byte_size behavior, so surrounding whitespace
// does not contribute to the byte count.
func TestUndecodableChunkDetailCountsTrimmedPayload(t *testing.T) {
	events, err := New().Push([]byte("data:   not json  \n\n"))
	if err != nil {
		t.Fatalf("Push error: %v", err)
	}

	if len(events) != 1 {
		t.Fatalf("events = %#v, want exactly one", events)
	}
	failed, ok := events[0].(enginestream.StreamFailed)
	if !ok {
		t.Fatalf("event = %#v, want StreamFailed", events[0])
	}
	processing, ok := failed.Error.(enginestream.StreamProcessingFailed)
	if !ok {
		t.Fatalf("error = %#v, want StreamProcessingFailed", failed.Error)
	}
	// The event data is "  not json  ". After trimming, "not json" is 8 bytes;
	// the surrounding whitespace must not be counted.
	if processing.Detail == nil ||
		!strings.HasPrefix(*processing.Detail, "undecodable provider chunk (8 bytes): ") {
		t.Fatalf("detail = %v, want 8-byte trimmed undecodable-chunk prefix", processing.Detail)
	}
}

// Mirrors fireworks_usage_null_chunk_decodes_test.
func TestFireworksUsageNullChunkDecodes(t *testing.T) {
	events := decodeSingle(t,
		`{"choices":[{"index":0,"delta":{"content":"hi"},`+
			`"finish_reason":null,"raw_output":null}],"usage":null}`)

	want := []enginestream.AdapterEvent{enginestream.TextChunk("hi")}
	if !reflect.DeepEqual(events, want) {
		t.Fatalf("events = %#v, want %#v", events, want)
	}
}

// Mirrors fireworks_reasoning_content_maps_to_reasoning_test.
func TestFireworksReasoningContentMapsToReasoning(t *testing.T) {
	events := decodeSingle(t,
		`{"choices":[{"index":0,"delta":{"reasoning_content":"The user"},`+
			`"finish_reason":null}],"usage":null}`)

	want := []enginestream.AdapterEvent{enginestream.ReasoningChunk("The user")}
	if !reflect.DeepEqual(events, want) {
		t.Fatalf("events = %#v, want %#v", events, want)
	}
}

// Mirrors fireworks_final_usage_chunk_has_empty_choices_test.
func TestFireworksFinalUsageChunkHasEmptyChoices(t *testing.T) {
	events := decodeSingle(t,
		`{"choices":[],"usage":{"prompt_tokens":284,"total_tokens":315,`+
			`"completion_tokens":31,"prompt_tokens_details":{"cached_tokens":0}}}`)

	if len(events) != 1 {
		t.Fatalf("events = %#v, want exactly one", events)
	}
	usageChunk, ok := events[0].(enginestream.UsageChunk)
	if !ok {
		t.Fatalf("event = %#v, want UsageChunk", events[0])
	}
	report := usageChunk.Report
	if report.InputTokens == nil || *report.InputTokens != 284 {
		t.Fatalf("input_tokens = %v, want 284", report.InputTokens)
	}
	if report.OutputTokens == nil || *report.OutputTokens != 31 {
		t.Fatalf("output_tokens = %v, want 31", report.OutputTokens)
	}
	if !report.Present {
		t.Fatal("usage report Present = false, want true")
	}
}

// The web_search_call capture is one of the seven recorded scenarios but has
// no direct counterpart in stream_test.gleam; replay it end to end.
func TestWebSearchCallFixtureReplays(t *testing.T) {
	finished := assertStreamFinished(t, replayEvents(t, "web_search_call"))

	calls := finished.Response.ToolCalls
	if len(calls) != 1 {
		t.Fatalf("tool calls = %#v, want one", calls)
	}
	call := calls[0]
	if call.Name != "web_search" {
		t.Fatalf("tool name = %q, want web_search", call.Name)
	}
	fields, ok := call.Input.(map[string]any)
	if !ok {
		t.Fatalf("tool input = %#v, want an object", call.Input)
	}
	query, ok := fields["query"].(string)
	if !ok || !strings.Contains(query, "gleam") {
		t.Fatalf("query = %#v, want it to mention gleam", fields["query"])
	}
	if finished.Usage.ProviderCost == nil || *finished.Usage.ProviderCost != 0 {
		t.Fatalf("provider_cost = %v, want 0", finished.Usage.ProviderCost)
	}
	if finished.Usage.UpstreamCost == nil {
		t.Fatal("upstream_cost = nil, want the BYOK inference cost")
	}
}

// The unavailable captures (both synthetic) are provider error chunks; they
// must surface as an Unavailable stream failure, not a decode failure.
func TestUnavailableFixtureReplays(t *testing.T) {
	failed := assertStreamFailed(t, replayEvents(t, "unavailable"))

	if _, ok := failed.Error.(enginestream.Unavailable); !ok {
		t.Fatalf("error = %#v, want Unavailable", failed.Error)
	}
	detail, ok := enginestream.Detail(failed.Error)
	if !ok || detail != "Provider unavailable" {
		t.Fatalf("detail = %q, %v, want Provider unavailable", detail, ok)
	}
	if failed.PartialUsage != nil {
		t.Fatalf("partial usage = %#v, want nil", failed.PartialUsage)
	}
}

// TestAllFixtureFilesReplay consumes every recorded file in
// testdata/openrouter - seven scenarios, eleven files including both
// Fireworks-keyed copies - and asserts the resulting event stream per
// scenario.
func TestAllFixtureFilesReplay(t *testing.T) {
	root := repoRoot(t)

	for _, checksum := range fixtureChecksums {
		checksum := checksum
		t.Run(checksum.Scenario+"/"+checksum.File, func(t *testing.T) {
			scenario, err := readFixtureFile(root, checksum.Scenario, checksum.File)
			if err != nil {
				t.Fatalf("load fixture: %v", err)
			}

			events := replayScenarioEvents(t, scenario)
			assertScenarioOutcome(t, checksum.Scenario, events)
		})
	}
}

func assertScenarioOutcome(t *testing.T, scenario string, events []enginestream.StreamEvent) {
	t.Helper()

	for _, event := range events {
		if failed, ok := event.(enginestream.StreamFailedEvent); ok && scenario != "unavailable" {
			t.Fatalf("unexpected stream failure: %#v", failed.Error)
		}
	}

	if scenario == "unavailable" {
		failed := assertStreamFailed(t, events)
		if _, ok := failed.Error.(enginestream.Unavailable); !ok {
			t.Fatalf("error = %#v, want Unavailable", failed.Error)
		}
		return
	}

	finished := assertStreamFinished(t, events)

	switch scenario {
	case "text_only", "non_byok_anthropic":
		if finished.Response.Text != "Hello! How can I help you today?" {
			t.Fatalf("text = %q, want the recorded greeting", finished.Response.Text)
		}
	case "byok_deepseek":
		if finished.Response.Text != "Hello! How can I help you today?" {
			t.Fatalf("text = %q, want the recorded greeting", finished.Response.Text)
		}
		if finished.Response.Reasoning == nil || *finished.Response.Reasoning == "" {
			t.Fatal("reasoning = empty, want recorded reasoning deltas")
		}
	case "suggest_command":
		if len(finished.Response.ToolCalls) != 1 ||
			finished.Response.ToolCalls[0].Name != "suggest_command" {
			t.Fatalf("tool calls = %#v, want one suggest_command", finished.Response.ToolCalls)
		}
	case "parallel_tools":
		calls := finished.Response.ToolCalls
		if len(calls) != 2 || calls[0].Name != "read_file" || calls[1].Name != "read_file" {
			t.Fatalf("tool calls = %#v, want two read_file calls", calls)
		}
	case "web_search_call":
		if len(finished.Response.ToolCalls) != 1 ||
			finished.Response.ToolCalls[0].Name != "web_search" {
			t.Fatalf("tool calls = %#v, want one web_search", finished.Response.ToolCalls)
		}
	default:
		t.Fatalf("unhandled fixture scenario %q", scenario)
	}
}

// A transport chunk may split an SSE frame anywhere; partial bytes must be
// buffered until the frame is complete.
func TestPushReassemblesSplitFrames(t *testing.T) {
	decoder := New()

	first := []byte(`data: {"choices":[{"index":0,"delta":{"content":"hel`)
	second := []byte(`lo"},"finish_reason":null}],"usage":null}` + "\n\n")

	if events, err := decoder.Push(first); err != nil || len(events) != 0 {
		t.Fatalf("first Push = (%#v, %v), want no events and no error", events, err)
	}

	events, err := decoder.Push(second)
	if err != nil {
		t.Fatalf("second Push error: %v", err)
	}
	want := []enginestream.AdapterEvent{enginestream.TextChunk("hello")}
	if !reflect.DeepEqual(events, want) {
		t.Fatalf("events = %#v, want %#v", events, want)
	}
}
