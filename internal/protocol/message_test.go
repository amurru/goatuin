package protocol

import (
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"
)

func intPtr(value int) *int { return &value }

func decodeAndCompare(t *testing.T, body string, want []Message) {
	t.Helper()
	got, err := DecodeMessages([]byte(body))
	if err != nil {
		t.Fatalf("DecodeMessages() error = %v", err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("DecodeMessages() = %#v, want %#v", got, want)
	}
}

func assertEstimated(t *testing.T, estimate TokenEstimate, want int) {
	t.Helper()
	value, ok := estimate.(Estimated)
	if !ok {
		t.Fatalf("EstimateTokens() = %#v, want Estimated(%d)", estimate, want)
	}
	if int(value) != want {
		t.Fatalf("EstimateTokens() = %d, want %d", value, want)
	}
}

func TestDecodesStringMessages(t *testing.T) {
	decodeAndCompare(t,
		`[{"role":"user","content":"list files"},{"role":"assistant","content":"here's how"}]`,
		[]Message{
			{Role: RoleUser, Content: Text("list files")},
			{Role: RoleAssistant, Content: Text("here's how")},
		},
	)
}

func TestDecodesEmptyBlockContent(t *testing.T) {
	decodeAndCompare(t,
		`[{"role":"user","content":[]}]`,
		[]Message{{Role: RoleUser, Content: Blocks{}}},
	)
}

func TestDecodesTextAndToolUseBlocks(t *testing.T) {
	got, err := DecodeMessages([]byte(
		`[{"role":"assistant","content":[` +
			`{"type":"text","text":"hi"},` +
			`{"type":"tool_use","id":"t1","name":"run","input":{"command":"ls"}}]}]`,
	))
	if err != nil {
		t.Fatalf("DecodeMessages() error = %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("decoded %d messages, want 1", len(got))
	}
	blocks, ok := got[0].Content.(Blocks)
	if !ok {
		t.Fatalf("content = %#v, want Blocks", got[0].Content)
	}
	if len(blocks) != 2 {
		t.Fatalf("decoded %d blocks, want 2", len(blocks))
	}
	if blocks[0] != TextBlock("hi") {
		t.Fatalf("block 0 = %#v, want TextBlock(\"hi\")", blocks[0])
	}
	tool, ok := blocks[1].(ToolUse)
	if !ok {
		t.Fatalf("block 1 = %#v, want ToolUse", blocks[1])
	}
	if tool.ID != "t1" || tool.Name != "run" {
		t.Fatalf("ToolUse = %#v, want id t1 name run", tool)
	}
	if !reflect.DeepEqual(tool.Input, map[string]any{"command": "ls"}) {
		t.Fatalf("ToolUse input = %#v", tool.Input)
	}
}

func TestDecodesInlineToolResult(t *testing.T) {
	decodeAndCompare(t,
		`[{"role":"user","content":[`+
			`{"type":"tool_result","tool_use_id":"t1","content":"output","is_error":false}]}]`,
		[]Message{{
			Role: RoleUser,
			Content: Blocks{
				ToolResult{ToolUseID: "t1", Body: Inline("output"), IsError: false},
			},
		}},
	)
}

func TestDecodesRemoteToolResult(t *testing.T) {
	decodeAndCompare(t,
		`[{"role":"user","content":[`+
			`{"type":"tool_result","tool_use_id":"t1","remote":true,"is_error":true,"content_length":42}]}]`,
		[]Message{{
			Role: RoleUser,
			Content: Blocks{
				ToolResult{ToolUseID: "t1", Body: Remote{ContentLength: intPtr(42)}, IsError: true},
			},
		}},
	)
}

func TestDecodesRemoteToolResultWithoutContentLength(t *testing.T) {
	decodeAndCompare(t,
		`[{"role":"user","content":[`+
			`{"type":"tool_result","tool_use_id":"t1","remote":true}]}]`,
		[]Message{{
			Role: RoleUser,
			Content: Blocks{
				ToolResult{ToolUseID: "t1", Body: Remote{ContentLength: nil}, IsError: false},
			},
		}},
	)
}

func TestNormalizesLegacyToolCalls(t *testing.T) {
	got, err := DecodeMessages([]byte(
		`[{"role":"assistant","content":"calling",` +
			`"tool_calls":[{"id":"t1","name":"run","input":{"a":"b"}}]}]`,
	))
	if err != nil {
		t.Fatalf("DecodeMessages() error = %v", err)
	}
	blocks, ok := got[0].Content.(Blocks)
	if !ok {
		t.Fatalf("content = %#v, want Blocks", got[0].Content)
	}
	if len(blocks) != 2 {
		t.Fatalf("decoded %d blocks, want 2", len(blocks))
	}
	if blocks[0] != TextBlock("calling") {
		t.Fatalf("block 0 = %#v, want TextBlock(\"calling\")", blocks[0])
	}
	tool, ok := blocks[1].(ToolUse)
	if !ok || tool.ID != "t1" || tool.Name != "run" {
		t.Fatalf("block 1 = %#v, want ToolUse t1/run", blocks[1])
	}
}

func TestLegacyToolCallsWithEmptyStringContent(t *testing.T) {
	// An empty string content contributes no leading text block.
	decodeAndCompare(t,
		`[{"role":"assistant","content":"","tool_calls":[{"id":"t1","name":"run","input":{}}]}]`,
		[]Message{{
			Role: RoleAssistant,
			Content: Blocks{
				ToolUse{ID: "t1", Name: "run", Input: map[string]any{}},
			},
		}},
	)
}

func TestDecodesAssistantToolCallWithoutContent(t *testing.T) {
	got, err := DecodeMessages([]byte(
		`[{"role":"assistant","tool_calls":[{"id":"t1","name":"run","input":{"a":"b"}}]}]`,
	))
	if err != nil {
		t.Fatalf("DecodeMessages() error = %v", err)
	}
	blocks, ok := got[0].Content.(Blocks)
	if !ok {
		t.Fatalf("content = %#v, want Blocks", got[0].Content)
	}
	if len(blocks) != 1 {
		t.Fatalf("decoded %d blocks, want 1", len(blocks))
	}
	tool, ok := blocks[0].(ToolUse)
	if !ok || tool.ID != "t1" || tool.Name != "run" {
		t.Fatalf("block 0 = %#v, want ToolUse t1/run", blocks[0])
	}
}

func TestRejectsMissingContent(t *testing.T) {
	if _, err := DecodeMessages([]byte(`[{"role":"user"}]`)); err == nil {
		t.Fatal("DecodeMessages() accepted a user message without content")
	}
}

func TestRejectsNonList(t *testing.T) {
	if _, err := DecodeMessages([]byte(`"nope"`)); err == nil {
		t.Fatal("DecodeMessages() accepted a non-list messages value")
	}
}

func TestRejectsNonMapMessage(t *testing.T) {
	if _, err := DecodeMessages([]byte(`["hi"]`)); err == nil {
		t.Fatal("DecodeMessages() accepted a non-object message")
	}
}

func TestRejectsMissingRole(t *testing.T) {
	if _, err := DecodeMessages([]byte(`[{"content":"hi"}]`)); err == nil {
		t.Fatal("DecodeMessages() accepted a message without role")
	}
}

func TestRejectsInvalidRole(t *testing.T) {
	if _, err := DecodeMessages([]byte(`[{"role":"system","content":"sneaky"}]`)); err == nil {
		t.Fatal("DecodeMessages() accepted an invalid role")
	}
}

func TestRejectsUnknownBlockType(t *testing.T) {
	if _, err := DecodeMessages([]byte(
		`[{"role":"user","content":[{"type":"image","url":"x"}]}]`,
	)); err == nil {
		t.Fatal("DecodeMessages() accepted an unknown content block type")
	}
}

func TestRejectsInlineToolResultWithoutContent(t *testing.T) {
	if _, err := DecodeMessages([]byte(
		`[{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1"}]}]`,
	)); err == nil {
		t.Fatal("DecodeMessages() accepted an inline tool_result without content")
	}
}

func TestEstimateCountsStringContent(t *testing.T) {
	messages := []Message{
		{Role: RoleUser, Content: Text("12345678")},
		{Role: RoleAssistant, Content: Text("12345678")},
	}
	assertEstimated(t, EstimateTokens(messages), 4)
}

func TestEstimateCountsToolUseInput(t *testing.T) {
	input := map[string]any{"a": "bc"}
	messages := []Message{{
		Role: RoleAssistant,
		Content: Blocks{
			TextBlock("1234"),
			ToolUse{ID: "t1", Name: "run", Input: input},
		},
	}}
	// 4 chars of text + 10 chars of `{"a":"bc"}` = 14 -> 3.
	assertEstimated(t, EstimateTokens(messages), 3)
}

func TestEstimateCountsInlineToolResult(t *testing.T) {
	messages := []Message{{
		Role: RoleUser,
		Content: Blocks{
			TextBlock("1234"),
			ToolResult{ToolUseID: "t1", Body: Inline("5678"), IsError: false},
		},
	}}
	assertEstimated(t, EstimateTokens(messages), 2)
}

func TestEstimateCountsRemoteContentLength(t *testing.T) {
	messages := []Message{{
		Role: RoleUser,
		Content: Blocks{
			ToolResult{ToolUseID: "t1", Body: Remote{ContentLength: intPtr(80_000)}, IsError: false},
		},
	}}
	assertEstimated(t, EstimateTokens(messages), 20_000)
}

func TestEstimateCountsAbsentRemoteContentLengthAsZero(t *testing.T) {
	messages := []Message{{
		Role: RoleUser,
		Content: Blocks{
			ToolResult{ToolUseID: "t1", Body: Remote{ContentLength: nil}, IsError: false},
		},
	}}
	assertEstimated(t, EstimateTokens(messages), 0)
}

func TestEstimateRejectsOversized(t *testing.T) {
	big := strings.Repeat("abcdefgh", 100_000)
	estimate := EstimateTokens([]Message{{Role: RoleUser, Content: Text(big)}})
	if _, ok := estimate.(ConversationTooLarge); !ok {
		t.Fatalf("EstimateTokens() = %#v, want ConversationTooLarge", estimate)
	}
}

func TestEstimateAllowsExactlyAtLimit(t *testing.T) {
	// 720,000 chars / 4 = 180,000 tokens, equal to the limit, which passes.
	atLimit := strings.Repeat("a", MaxConversationTokens*CharsPerToken)
	assertEstimated(t,
		EstimateTokens([]Message{{Role: RoleUser, Content: Text(atLimit)}}),
		MaxConversationTokens,
	)

	overLimit := atLimit + strings.Repeat("a", CharsPerToken)
	if _, ok := EstimateTokens([]Message{{Role: RoleUser, Content: Text(overLimit)}}).(ConversationTooLarge); !ok {
		t.Fatal("EstimateTokens() accepted a conversation above the limit")
	}
}

func TestEstimateCountsGraphemesNotRunes(t *testing.T) {
	// P0-02/D28 acceptance: decomposed é x8 is 8 grapheme clusters and 16
	// runes -> 8/4 = 2 tokens. The blueprint's "16 bytes" figure belongs to the
	// precomposed form; UTF-8 spells each decomposed pair as 3 bytes (e + U+0301),
	// so this fixture is 24 bytes. Either way, rune counting yields 4 tokens and
	// byte counting 6, while grapheme counting yields the required 2.
	decomposed := strings.Repeat("e\u0301", 8)
	if got := utf8.RuneCountInString(decomposed); got != 16 {
		t.Fatalf("fixture rune count = %d, want 16", got)
	}
	if got := len(decomposed); got != 24 {
		t.Fatalf("fixture byte count = %d, want 24", got)
	}
	assertEstimated(t,
		EstimateTokens([]Message{{Role: RoleUser, Content: Text(decomposed)}}),
		2,
	)

	// Precomposed é x8 is also 8 clusters, but only 8 runes: the two forms must
	// estimate identically even though a rune counter sees 8 vs 16.
	precomposed := strings.Repeat("\u00e9", 8)
	if got := utf8.RuneCountInString(precomposed); got != 8 {
		t.Fatalf("precomposed rune count = %d, want 8", got)
	}
	assertEstimated(t,
		EstimateTokens([]Message{{Role: RoleUser, Content: Text(precomposed)}}),
		2,
	)
}

func TestEstimateCountsZWJFamilyAsOneGrapheme(t *testing.T) {
	// A four-person ZWJ family is 7 runes, 1 grapheme. Eight of them are 8
	// graphemes (2 tokens); rune counting would see 56 and report 14.
	family := "\U0001F468\u200D\U0001F469\u200D\U0001F467\u200D\U0001F466"
	if got := utf8.RuneCountInString(family); got != 7 {
		t.Fatalf("fixture rune count = %d, want 7", got)
	}
	messages := []Message{{Role: RoleUser, Content: Text(strings.Repeat(family, 8))}}
	assertEstimated(t, EstimateTokens(messages), 2)
}

func TestEstimateCountsToolUseJSONGraphemes(t *testing.T) {
	// The source counts string.length(json.encode(input)). `{"a":"ééé"}` is
	// 11 graphemes (6 + 3 + 2) but 14 runes with decomposed é -> 2 vs 3 tokens.
	input := map[string]any{"a": strings.Repeat("e\u0301", 3)}
	messages := []Message{{
		Role: RoleAssistant,
		Content: Blocks{
			ToolUse{ID: "t1", Name: "run", Input: input},
		},
	}}
	assertEstimated(t, EstimateTokens(messages), 2)
}

func TestHydrateResolvesRemoteResults(t *testing.T) {
	messages := []Message{
		{Role: RoleUser, Content: Text("run it")},
		{
			Role: RoleUser,
			Content: Blocks{
				TextBlock("here"),
				ToolResult{ToolUseID: "t1", Body: Remote{ContentLength: intPtr(40)}, IsError: false},
				ToolResult{ToolUseID: "t2", Body: Inline("already inline"), IsError: false},
			},
		},
	}

	hydrated := Hydrate(messages, func(toolUseID string) (string, bool) {
		if toolUseID == "t1" {
			return "stored content", true
		}
		return "", false
	})

	want := []Message{
		{Role: RoleUser, Content: Text("run it")},
		{
			Role: RoleUser,
			Content: Blocks{
				TextBlock("here"),
				ToolResult{ToolUseID: "t1", Body: Inline("stored content"), IsError: false},
				ToolResult{ToolUseID: "t2", Body: Inline("already inline"), IsError: false},
			},
		},
	}
	if !reflect.DeepEqual(hydrated, want) {
		t.Fatalf("Hydrate() = %#v, want %#v", hydrated, want)
	}
}

func TestHydrateMissingResultDegradesToPlaceholder(t *testing.T) {
	messages := []Message{{
		Role: RoleUser,
		Content: Blocks{
			ToolResult{ToolUseID: "gone", Body: Remote{ContentLength: intPtr(10)}, IsError: true},
		},
	}}

	hydrated := Hydrate(messages, func(string) (string, bool) { return "", false })

	want := []Message{{
		Role: RoleUser,
		Content: Blocks{
			ToolResult{ToolUseID: "gone", Body: Inline(ToolResultUnavailable), IsError: true},
		},
	}}
	if !reflect.DeepEqual(hydrated, want) {
		t.Fatalf("Hydrate() = %#v, want %#v", hydrated, want)
	}
}
