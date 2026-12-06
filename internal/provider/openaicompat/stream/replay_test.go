package stream

// Spec P2-04 (fixture replay integration parity suite): replay the full
// recorded OpenRouter fixture tree - seven scenario directories, eleven files
// including the Fireworks-keyed copies and the synthetic unavailable pair -
// through the chat-completions decoder and the engine stream FSM, asserting the
// per-fixture event skeleton and key fields.
//
// The fixtures are the Gleam suite's own playback source
// (test/llm/openai_compat/stream_test.gleam scenario names below). They pin
// deterministic decoder behavior only: as recorded in P0-11/R1, they are not a
// prompt oracle (every real capture carries one user message and no system
// prompt; the unavailable captures are synthetic with empty bodies). The
// request-encoding half of P2-04 lives in
// internal/httpapi/upstream_bytes_test.go.
//
// Every file is replayed here, including both provider renderings of a
// scenario. The Fireworks copies must decode identically to the OpenRouter
// copies because they carry the same replay bytes for a different URL.

import (
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/amurru/goatuin/internal/domain/usage"
	enginestream "github.com/amurru/goatuin/internal/engine/stream"
	"github.com/amurru/goatuin/internal/engine/turn"
)

// replayScenarioOrder is the exact scenario set the reference suite replays.
// A missing or renamed scenario must fail this suite rather than silently
// shrinking coverage.
var replayScenarioOrder = []string{
	"byok_deepseek",
	"non_byok_anthropic",
	"parallel_tools",
	"suggest_command",
	"text_only",
	"unavailable",
	"web_search_call",
}

// replayExpectation is one scenario's decoded event skeleton. Counts are exact
// because the recorded chunks are deterministic; key fields pin the content.
type replayExpectation struct {
	text            string
	textDeltas      int
	reasoningDeltas int
	toolNames       []string
	toolInputDeltas int
	usageChunks     int
	providerCost    *int
	upstreamCost    *int
	unavailable     bool
	unavailableText string
}

func replayIntPtr(value int) *int { return &value }

var replayExpectations = map[string]replayExpectation{
	"text_only": {
		text:         "Hello! How can I help you today?",
		textDeltas:   3,
		usageChunks:  1,
		providerCost: replayIntPtr(13037),
	},
	"suggest_command": {
		toolNames:       []string{"suggest_command"},
		toolInputDeltas: 26,
		usageChunks:     1,
		providerCost:    replayIntPtr(15669),
	},
	"parallel_tools": {
		text:            "Sure! Let me read both files in parallel right now.",
		textDeltas:      4,
		toolNames:       []string{"read_file", "read_file"},
		toolInputDeltas: 4,
		usageChunks:     1,
		providerCost:    replayIntPtr(14597),
	},
	"web_search_call": {
		toolNames:       []string{"web_search"},
		toolInputDeltas: 2,
		usageChunks:     1,
		providerCost:    replayIntPtr(0),
		upstreamCost:    replayIntPtr(14612),
	},
	"byok_deepseek": {
		text:            "Hello! How can I help you today?",
		textDeltas:      9,
		reasoningDeltas: 18,
		usageChunks:     1,
		providerCost:    replayIntPtr(0),
		upstreamCost:    replayIntPtr(418),
	},
	"non_byok_anthropic": {
		text:         "Hello! How can I help you today?",
		textDeltas:   3,
		usageChunks:  1,
		providerCost: replayIntPtr(17565),
	},
	"unavailable": {
		unavailable:     true,
		unavailableText: "Provider unavailable",
	},
}

// replayBothFeeds feeds one recording through the decoder and the stream FSM in
// one pass, returning both event streams so assertions see the decoder output
// and the normalized lifecycle events from the same bytes.
func replayBothFeeds(t *testing.T, scenario *fixtureScenario) ([]enginestream.AdapterEvent, []enginestream.StreamEvent) {
	t.Helper()

	decoder := New()
	state := enginestream.NewStream(usage.Openrouter)

	var adapterEvents []enginestream.AdapterEvent
	var streamEvents []enginestream.StreamEvent

	for index, chunk := range scenario.chunks() {
		events, err := decoder.Push(chunk)
		if err != nil {
			t.Fatalf("fixture %s/%s: chunk %d: Push error: %v", scenario.Name, filepath.Base(scenario.File), index, err)
		}
		adapterEvents = append(adapterEvents, events...)
		for _, adapterEvent := range events {
			var produced []enginestream.StreamEvent
			state, produced = state.Update(adapterEvent)
			streamEvents = append(streamEvents, produced...)
		}
	}

	return adapterEvents, streamEvents
}

// TestReplayScenarioSetMatchesReference pins the seven scenario directories and
// the eleven files P2-04 must replay (nine recorded captures plus the
// two-file synthetic unavailable pair).
func TestReplayScenarioSetMatchesReference(t *testing.T) {
	sortedRoles := append([]string(nil), fixtureScenarioNames...)
	sort.Strings(sortedRoles)
	wantRoles := append([]string(nil), replayScenarioOrder...)
	sort.Strings(wantRoles)
	if strings.Join(sortedRoles, ",") != strings.Join(wantRoles, ",") {
		t.Fatalf("fixture scenarios = %v, want %v", sortedRoles, wantRoles)
	}

	if len(fixtureChecksums) != 11 {
		t.Fatalf("fixture files = %d, want 11", len(fixtureChecksums))
	}
	perScenario := make(map[string]int)
	for _, checksum := range fixtureChecksums {
		perScenario[checksum.Scenario]++
	}
	for _, scenario := range replayScenarioOrder {
		if perScenario[scenario] == 0 {
			t.Fatalf("scenario %q has no fixture files", scenario)
		}
	}
	total := 0
	for _, count := range perScenario {
		total += count
	}
	if total != 11 {
		t.Fatalf("files across scenarios = %d, want 11", total)
	}
}

// TestReplayEveryFixtureFile is the P2-04 acceptance test: each of the eleven
// recorded files must decode without StreamProcessingFailed and match its
// scenario's event skeleton (counts and key fields).
func TestReplayEveryFixtureFile(t *testing.T) {
	root := repoRoot(t)
	seen := make(map[string]int)

	for _, checksum := range fixtureChecksums {
		checksum := checksum
		t.Run(checksum.Scenario+"/"+checksum.File, func(t *testing.T) {
			scenario, err := readFixtureFile(root, checksum.Scenario, checksum.File)
			if err != nil {
				t.Fatalf("load fixture: %v", err)
			}

			adapterEvents, streamEvents := replayBothFeeds(t, scenario)
			assertReplayAdapterEvents(t, checksum.Scenario, adapterEvents)
			assertReplayStreamEvents(t, checksum.Scenario, streamEvents)
			seen[checksum.Scenario]++
		})
	}

	if len(seen) != len(replayScenarioOrder) {
		t.Fatalf("replayed %d scenarios, want %d: %v", len(seen), len(replayScenarioOrder), seen)
	}
}

func assertReplayAdapterEvents(t *testing.T, scenario string, events []enginestream.AdapterEvent) {
	t.Helper()

	expectation, known := replayExpectations[scenario]
	if !known {
		t.Fatalf("no replay expectation for scenario %q", scenario)
	}

	var textChunks, reasoningChunks, toolStarts, toolInputs, toolStops, usageChunks int
	var failures []enginestream.ProviderError
	var done int

	for _, event := range events {
		switch value := event.(type) {
		case enginestream.TextChunk:
			textChunks++
		case enginestream.ReasoningChunk:
			reasoningChunks++
		case enginestream.ToolCallStartChunk:
			toolStarts++
		case enginestream.ToolCallInputChunk:
			toolInputs++
		case enginestream.ToolCallStopChunk:
			toolStops++
		case enginestream.UsageChunk:
			usageChunks++
		case enginestream.StreamDone:
			done++
		case enginestream.StreamFailed:
			failures = append(failures, value.Error)
		}
	}

	// No fixture may fail structurally. The only permitted failure is the
	// unavailable scenario's provider error chunk.
	for _, failure := range failures {
		if _, isProcessing := failure.(enginestream.StreamProcessingFailed); isProcessing {
			t.Fatalf("fixture %s produced StreamProcessingFailed: %#v", scenario, failure)
		}
	}

	if expectation.unavailable {
		if len(failures) != 1 {
			t.Fatalf("fixture %s failures = %d, want 1", scenario, len(failures))
		}
		detail, ok := enginestream.Detail(failures[0])
		if !ok || detail != expectation.unavailableText {
			t.Fatalf("fixture %s failure detail = %q (%v), want %q", scenario, detail, ok, expectation.unavailableText)
		}
		if done != 0 {
			t.Fatalf("fixture %s StreamDone = %d, want 0", scenario, done)
		}
		return
	}

	if len(failures) != 0 {
		t.Fatalf("fixture %s failures = %#v, want none", scenario, failures)
	}
	if done != 1 {
		t.Fatalf("fixture %s StreamDone = %d, want 1", scenario, done)
	}
	if textChunks != expectation.textDeltas {
		t.Fatalf("fixture %s text chunks = %d, want %d", scenario, textChunks, expectation.textDeltas)
	}
	if reasoningChunks != expectation.reasoningDeltas {
		t.Fatalf("fixture %s reasoning chunks = %d, want %d", scenario, reasoningChunks, expectation.reasoningDeltas)
	}
	if usageChunks != expectation.usageChunks {
		t.Fatalf("fixture %s usage chunks = %d, want %d", scenario, usageChunks, expectation.usageChunks)
	}
	if toolStarts != len(expectation.toolNames) || toolStops != len(expectation.toolNames) {
		t.Fatalf("fixture %s tool starts/stops = %d/%d, want %d/%d",
			scenario, toolStarts, toolStops, len(expectation.toolNames), len(expectation.toolNames))
	}
	if toolInputs != expectation.toolInputDeltas {
		t.Fatalf("fixture %s tool input chunks = %d, want %d", scenario, toolInputs, expectation.toolInputDeltas)
	}
}

func assertReplayStreamEvents(t *testing.T, scenario string, events []enginestream.StreamEvent) {
	t.Helper()

	expectation, known := replayExpectations[scenario]
	if !known {
		t.Fatalf("no replay expectation for scenario %q", scenario)
	}

	var textDeltas, reasoningDeltas, toolStarts, toolInputs, toolFinished, usageReports int
	var failures []enginestream.ProviderError
	var finished *enginestream.StreamFinished

	for _, event := range events {
		switch value := event.(type) {
		case enginestream.TextDelta:
			textDeltas++
		case enginestream.ReasoningDelta:
			reasoningDeltas++
		case enginestream.ToolCallStarted:
			toolStarts++
		case enginestream.ToolCallInputDelta:
			toolInputs++
		case enginestream.ToolCallFinished:
			toolFinished++
		case enginestream.UsageReported:
			usageReports++
		case enginestream.StreamFinished:
			copied := value
			finished = &copied
		case enginestream.StreamFailedEvent:
			failures = append(failures, value.Error)
		}
	}

	for _, failure := range failures {
		if _, isProcessing := failure.(enginestream.StreamProcessingFailed); isProcessing {
			t.Fatalf("fixture %s stream produced StreamProcessingFailed: %#v", scenario, failure)
		}
	}

	if expectation.unavailable {
		if len(failures) != 1 {
			t.Fatalf("fixture %s stream failures = %d, want 1", scenario, len(failures))
		}
		if _, ok := failures[0].(enginestream.Unavailable); !ok {
			t.Fatalf("fixture %s stream error = %#v, want Unavailable", scenario, failures[0])
		}
		if finished != nil {
			t.Fatalf("fixture %s stream finished despite failure", scenario)
		}
		return
	}

	if len(failures) != 0 {
		t.Fatalf("fixture %s stream failures = %#v, want none", scenario, failures)
	}
	if finished == nil {
		t.Fatalf("fixture %s did not finish", scenario)
	}
	if textDeltas != expectation.textDeltas {
		t.Fatalf("fixture %s text deltas = %d, want %d", scenario, textDeltas, expectation.textDeltas)
	}
	if reasoningDeltas != expectation.reasoningDeltas {
		t.Fatalf("fixture %s reasoning deltas = %d, want %d", scenario, reasoningDeltas, expectation.reasoningDeltas)
	}
	if usageReports != expectation.usageChunks {
		t.Fatalf("fixture %s usage reports = %d, want %d", scenario, usageReports, expectation.usageChunks)
	}
	if toolStarts != len(expectation.toolNames) || toolFinished != len(expectation.toolNames) {
		t.Fatalf("fixture %s started/finished tools = %d/%d, want %d/%d",
			scenario, toolStarts, toolFinished, len(expectation.toolNames), len(expectation.toolNames))
	}
	if toolInputs != expectation.toolInputDeltas {
		t.Fatalf("fixture %s tool input deltas = %d, want %d", scenario, toolInputs, expectation.toolInputDeltas)
	}
	if finished.Response.Text != expectation.text {
		t.Fatalf("fixture %s text = %q, want %q", scenario, finished.Response.Text, expectation.text)
	}
	if got, want := replayToolNames(finished.Response.ToolCalls), strings.Join(expectation.toolNames, ","); got != want {
		t.Fatalf("fixture %s tool names = %q, want %q", scenario, got, want)
	}
	assertReplayCost(t, scenario, "provider", expectation.providerCost, finished.Usage.ProviderCost)
	assertReplayCost(t, scenario, "upstream", expectation.upstreamCost, finished.Usage.UpstreamCost)
}

func replayToolNames(calls []turn.ToolCall) string {
	names := make([]string, len(calls))
	for index, call := range calls {
		names[index] = call.Name
	}
	return strings.Join(names, ",")
}

func assertReplayCost(t *testing.T, scenario, kind string, want, got *int) {
	t.Helper()
	switch {
	case want == nil && got != nil:
		t.Fatalf("fixture %s %s cost = %d, want absent", scenario, kind, *got)
	case want != nil && got == nil:
		t.Fatalf("fixture %s %s cost = absent, want %d", scenario, kind, *want)
	case want != nil && got != nil && *want != *got:
		t.Fatalf("fixture %s %s cost = %d, want %d", scenario, kind, *got, *want)
	}
}
