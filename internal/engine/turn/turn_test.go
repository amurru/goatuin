package turn

import (
	"strings"
	"testing"
	"unicode/utf8"
)

// serverTools is the test registration set: web_search and web_scrape are
// executed server-side, everything else lands on the client.
func serverTools(name string) bool {
	return name == "web_search" || name == "web_scrape"
}

func textResponse(text string) LlmResponse {
	return LlmResponse{Text: text}
}

func TestEmptyResponseForBlankText(t *testing.T) {
	if got := Classify(textResponse(""), serverTools); got != (EmptyResponse{}) {
		t.Fatalf("Classify(empty) = %#v, want EmptyResponse", got)
	}
	if got := Classify(textResponse("   \n\t"), serverTools); got != (EmptyResponse{}) {
		t.Fatalf("Classify(whitespace) = %#v, want EmptyResponse", got)
	}
}

func TestTextOnly(t *testing.T) {
	if got := Classify(textResponse("hello"), serverTools); got != (TextOnly{}) {
		t.Fatalf("Classify(text) = %#v, want TextOnly", got)
	}
}

func TestFinalSuggestWinsOverClientTools(t *testing.T) {
	response := LlmResponse{
		Text: "",
		ToolCalls: []ToolCall{
			{ID: "tc_1", Name: "suggest_command", Input: map[string]any{"command": "ls"}},
			{ID: "tc_2", Name: "read_file", Input: map[string]any{"path": "/tmp/x"}},
			{ID: "tc_3", Name: "web_search", Input: map[string]any{"query": "gleam"}},
		},
	}
	if got := Classify(response, serverTools); got != (FinalSuggest{}) {
		t.Fatalf("Classify(suggest+client+server) = %#v, want FinalSuggest", got)
	}
}

func TestNeedsClientToolsPartitionsServerAndClient(t *testing.T) {
	search := ToolCall{ID: "tc_1", Name: "web_search", Input: map[string]any{"query": "gleam"}}
	read := ToolCall{ID: "tc_2", Name: "read_file", Input: map[string]any{"path": "/tmp/x"}}
	response := LlmResponse{Text: "looking", ToolCalls: []ToolCall{search, read}}

	got, ok := Classify(response, serverTools).(NeedsClientTools)
	if !ok {
		t.Fatalf("Classify = %#v, want NeedsClientTools", Classify(response, serverTools))
	}
	if len(got.Server) != 1 || got.Server[0].Name != "web_search" {
		t.Fatalf("server partition = %#v, want [web_search]", got.Server)
	}
	if len(got.Client) != 1 || got.Client[0].Name != "read_file" {
		t.Fatalf("client partition = %#v, want [read_file]", got.Client)
	}
}

func TestServerToolsOnly(t *testing.T) {
	response := LlmResponse{
		Text:      "",
		ToolCalls: []ToolCall{{ID: "tc_1", Name: "web_search", Input: map[string]any{"query": "gleam"}}},
	}
	got, ok := Classify(response, serverTools).(ServerToolsOnly)
	if !ok {
		t.Fatalf("Classify = %#v, want ServerToolsOnly", Classify(response, serverTools))
	}
	if len(got.Server) != 1 || got.Server[0].Name != "web_search" {
		t.Fatalf("server partition = %#v, want [web_search]", got.Server)
	}
}

func TestSessionSummaryFromSuggestInput(t *testing.T) {
	calls := []ToolCall{{
		ID:    "tc_1",
		Name:  "suggest_command",
		Input: map[string]any{"command": "ls", "confidence": "high", "danger": "low"},
	}}

	summary := BuildSessionSummary(calls, 3)
	if summary.TurnCount != 3 {
		t.Fatalf("TurnCount = %d, want 3", summary.TurnCount)
	}
	if summary.Confidence == nil || *summary.Confidence != "high" {
		t.Fatalf("Confidence = %v, want high", summary.Confidence)
	}
	if summary.Danger == nil || *summary.Danger != "low" {
		t.Fatalf("Danger = %v, want low", summary.Danger)
	}
	if summary.ConfidenceNotes != nil || summary.DangerNotes != nil {
		t.Fatalf("notes = %v/%v, want both absent", summary.ConfidenceNotes, summary.DangerNotes)
	}
}

func TestSessionSummaryAbsentWithoutSuggest(t *testing.T) {
	for _, calls := range [][]ToolCall{nil, {{ID: "tc_1", Name: "read_file"}}} {
		summary := BuildSessionSummary(calls, 1)
		if summary.Confidence != nil || summary.ConfidenceNotes != nil ||
			summary.Danger != nil || summary.DangerNotes != nil {
			t.Fatalf("summary for %#v = %#v, want all command fields absent", calls, summary)
		}
		if summary.TurnCount != 1 {
			t.Fatalf("TurnCount = %d, want 1", summary.TurnCount)
		}
	}
}

func TestSessionSummaryIgnoresNonStringFields(t *testing.T) {
	calls := []ToolCall{{
		ID:    "tc_1",
		Name:  "suggest_command",
		Input: map[string]any{"confidence": 1, "danger_notes": []any{"x"}},
	}}
	summary := BuildSessionSummary(calls, 1)
	if summary.Confidence != nil || summary.DangerNotes != nil {
		t.Fatalf("summary = %#v, want non-string fields absent", summary)
	}
}

func TestSummarizeToolTable(t *testing.T) {
	cases := []struct {
		name  string
		input any
		want  string
	}{
		{"web_search", map[string]any{"query": "gleam"}, `[TOOL] Searched for "gleam"`},
		{"web_scrape", map[string]any{"url": "https://example.com"}, `[TOOL] Scraped https://example.com`},
		{"atuin_history", map[string]any{"query": "git"}, `[TOOL] Searched history for "git"`},
		{"atuin_output", map[string]any{"history_id": "42"}, `[TOOL] Read output for history #42`},
		{"read_file", map[string]any{"path": "/tmp/x"}, `[TOOL] Read file "/tmp/x"`},
		{"suggest_command", map[string]any{"command": "ls -la"}, `[TOOL] Suggested command: ls -la`},
		{"edit_file", map[string]any{"path": "/tmp/x"}, `[TOOL] Called edit_file`},
	}
	for _, tc := range cases {
		got := Summarize(ToolCall{ID: "tc_1", Name: tc.name, Input: tc.input})
		if got.Summary != tc.want {
			t.Fatalf("Summarize(%s) = %q, want %q", tc.name, got.Summary, tc.want)
		}
	}
}

func TestSummarizeReadFileUsesPathKeyOnly(t *testing.T) {
	// Historical quirk: the schema says file_path, the summary looks for path.
	got := Summarize(ToolCall{
		ID:    "tc_1",
		Name:  "read_file",
		Input: map[string]any{"file_path": "/tmp/x"},
	})
	if got.Summary != "[TOOL] Called read_file" {
		t.Fatalf("Summarize(file_path) = %q, want generic line", got.Summary)
	}
}

func TestSummarizeMissingKeyFallsThrough(t *testing.T) {
	got := Summarize(ToolCall{ID: "tc_1", Name: "web_search", Input: map[string]any{}})
	if got.Summary != "[TOOL] Called web_search" {
		t.Fatalf("Summarize(no query) = %q, want generic line", got.Summary)
	}
}

func TestSummarizeTruncatesByGraphemes(t *testing.T) {
	family := "\U0001F468\u200D\U0001F469\u200D\U0001F467\u200D\U0001F466"
	flag := "\U0001F1FA\U0001F1F8"
	cases := []struct {
		name string
		call ToolCall
		want string
	}{
		{
			name: "web_search precomposed accent",
			call: ToolCall{Name: "web_search", Input: map[string]any{"query": strings.Repeat("é", 101)}},
			want: `[TOOL] Searched for "` + strings.Repeat("é", 100) + `..."`,
		},
		{
			name: "web_scrape decomposed accent",
			call: ToolCall{Name: "web_scrape", Input: map[string]any{"url": strings.Repeat("e\u0301", 101)}},
			want: "[TOOL] Scraped " + strings.Repeat("e\u0301", 100) + "...",
		},
		{
			name: "atuin_history zwj family",
			call: ToolCall{Name: "atuin_history", Input: map[string]any{"query": strings.Repeat(family, 101)}},
			want: `[TOOL] Searched history for "` + strings.Repeat(family, 100) + `..."`,
		},
		{
			name: "atuin_output combining marks",
			call: ToolCall{Name: "atuin_output", Input: map[string]any{"history_id": strings.Repeat("e\u0301\u0302", 41)}},
			want: "[TOOL] Read output for history #" + strings.Repeat("e\u0301\u0302", 40) + "...",
		},
		{
			name: "read_file flag",
			call: ToolCall{Name: "read_file", Input: map[string]any{"path": strings.Repeat(flag, 101)}},
			want: `[TOOL] Read file "` + strings.Repeat(flag, 100) + `..."`,
		},
		{
			name: "suggest_command decomposed accent",
			call: ToolCall{Name: "suggest_command", Input: map[string]any{"command": strings.Repeat("e\u0301", 501)}},
			want: "[TOOL] Suggested command: " + strings.Repeat("e\u0301", 500) + "...",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := Summarize(tc.call)
			if got.Summary != tc.want {
				t.Fatalf("Summarize(%s) = %q, want %q", tc.call.Name, got.Summary, tc.want)
			}
			if !utf8.ValidString(got.Summary) {
				t.Fatalf("Summarize(%s) produced invalid UTF-8", tc.call.Name)
			}
		})
	}
}

// Mirrors loop_test.gleam responses_accumulate_for_analytics_test: the
// analytics summary for a web_search response is the query line.
func TestResponsesAccumulateForAnalytics(t *testing.T) {
	response := LlmResponse{
		Text:      "looking",
		ToolCalls: []ToolCall{{ID: "tc_s", Name: "web_search", Input: map[string]any{"query": "gleam"}}},
	}
	var summaries []SummarizedToolCall
	for _, call := range response.ToolCalls {
		summaries = append(summaries, Summarize(call))
	}
	if len(summaries) != 1 {
		t.Fatalf("summaries = %#v, want 1", summaries)
	}
	if summaries[0].Summary != `[TOOL] Searched for "gleam"` {
		t.Fatalf("summary = %q, want %q", summaries[0].Summary, `[TOOL] Searched for "gleam"`)
	}
}

// Mirrors loop_test.gleam final_suggest_sends_tool_calls_and_summary_test:
// a suggest_command final response carries confidence/danger but no notes.
func TestFinalSuggestSummaryShape(t *testing.T) {
	response := LlmResponse{
		Text: "",
		ToolCalls: []ToolCall{{
			ID:    "tc_1",
			Name:  "suggest_command",
			Input: map[string]any{"command": "ls", "confidence": "high", "danger": "low"},
		}},
	}
	if got := Classify(response, serverTools); got != (FinalSuggest{}) {
		t.Fatalf("Classify = %#v, want FinalSuggest", got)
	}
	summary := BuildSessionSummary(response.ToolCalls, 2)
	if summary.Confidence == nil || *summary.Confidence != "high" {
		t.Fatalf("Confidence = %v, want high", summary.Confidence)
	}
	if summary.Danger == nil || *summary.Danger != "low" {
		t.Fatalf("Danger = %v, want low", summary.Danger)
	}
	if summary.ConfidenceNotes != nil {
		t.Fatalf("ConfidenceNotes = %v, want absent", summary.ConfidenceNotes)
	}
}
