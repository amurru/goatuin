package openaicompat

import (
	"reflect"
	"testing"

	"github.com/amurru/goatuin/internal/protocol"
)

func obj(entries map[string]any) map[string]any { return entries }

func historyOnly(messages []protocol.Message, cachePoints []int) []Message {
	return Assemble(nil, messages, nil, cachePoints)
}

func encodeString(t *testing.T, messages []Message) string {
	t.Helper()
	encoded, err := EncodeMessages(messages)
	if err != nil {
		t.Fatalf("EncodeMessages() error = %v", err)
	}
	return string(encoded)
}

func assertMessages(t *testing.T, got, want []Message) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("messages = %#v, want %#v", got, want)
	}
}

func textPart(text string, cache CacheControl) ContentPart {
	return ContentPart{Text: text, CacheControl: cache}
}

func TestTextMessagesEncodeContentAsParts(t *testing.T) {
	messages := historyOnly([]protocol.Message{
		{Role: protocol.RoleUser, Content: protocol.Text("hello")},
	}, nil)

	assertMessages(t, messages, []Message{
		UserMessage{Content: []ContentPart{textPart("hello", NoCache)}},
	})
	if got, want := encodeString(t, messages), `[{"role":"user","content":[{"type":"text","text":"hello"}]}]`; got != want {
		t.Fatalf("encoded = %s, want %s", got, want)
	}
}

func TestAssistantToolUseBecomesMessageLevelToolCall(t *testing.T) {
	input := obj(map[string]any{"command": "ls"})
	messages := historyOnly([]protocol.Message{
		{
			Role: protocol.RoleAssistant,
			Content: protocol.Blocks([]protocol.Block{
				protocol.TextBlock("Running command"),
				protocol.ToolUse{ID: "call_1", Name: "run", Input: input},
			}),
		},
	}, nil)

	assertMessages(t, messages, []Message{
		AssistantMessage{
			Content:   optionalContent([]ContentPart{textPart("Running command", NoCache)}),
			ToolCalls: []ToolCall{{ID: "call_1", Name: "run", ArgumentsJSON: `{"command":"ls"}`}},
		},
	})
}

func TestUserToolResultBecomesToolMessageInOrder(t *testing.T) {
	messages := historyOnly([]protocol.Message{
		{
			Role: protocol.RoleUser,
			Content: protocol.Blocks([]protocol.Block{
				protocol.TextBlock("before"),
				protocol.ToolResult{ToolUseID: "call_1", Body: protocol.Inline("output")},
				protocol.TextBlock("after"),
			}),
		},
	}, nil)

	assertMessages(t, messages, []Message{
		UserMessage{Content: []ContentPart{textPart("before", NoCache)}},
		ToolMessage{ToolCallID: "call_1", Content: "output"},
		UserMessage{Content: []ContentPart{textPart("after", NoCache)}},
	})
}

// Consecutive text blocks in one user message must project in their original
// order (the Gleam prepends then reverses; appending then reversing again
// flipped them), and the cache breakpoint stays on the last text part even
// though a trailing tool_result flushes the pending text first.
func TestUserConsecutiveTextPartsKeepOrderAndCacheBreakpoint(t *testing.T) {
	messages := historyOnly([]protocol.Message{
		{
			Role: protocol.RoleUser,
			Content: protocol.Blocks([]protocol.Block{
				protocol.TextBlock("first part"),
				protocol.TextBlock("second part"),
				protocol.ToolResult{ToolUseID: "call_1", Body: protocol.Inline("output")},
			}),
		},
	}, []int{0})

	assertMessages(t, messages, []Message{
		UserMessage{Content: []ContentPart{
			textPart("first part", NoCache),
			textPart("second part", Ephemeral),
		}},
		ToolMessage{ToolCallID: "call_1", Content: "output"},
	})

	want := `[{"role":"user","content":[` +
		`{"type":"text","text":"first part"},` +
		`{"cache_control":{"type":"ephemeral"},"type":"text","text":"second part"}]},` +
		`{"role":"tool","tool_call_id":"call_1","content":"output"}]`
	if got := encodeString(t, messages); got != want {
		t.Fatalf("encoded = %s, want %s", got, want)
	}
}

// A trailing user message with two consecutive text blocks keeps its part
// order and puts the Ephemeral breakpoint on the last part.
func TestTrailingTwoTextMessageKeepsOrderAndCacheBreakpoint(t *testing.T) {
	messages := historyOnly([]protocol.Message{
		{
			Role: protocol.RoleUser,
			Content: protocol.Blocks([]protocol.Block{
				protocol.TextBlock("run it"),
				protocol.ToolResult{ToolUseID: "call_1", Body: protocol.Inline("output")},
			}),
		},
		{
			Role: protocol.RoleUser,
			Content: protocol.Blocks([]protocol.Block{
				protocol.TextBlock("third part"),
				protocol.TextBlock("fourth part"),
			}),
		},
	}, []int{-1})

	assertMessages(t, messages, []Message{
		UserMessage{Content: []ContentPart{textPart("run it", NoCache)}},
		ToolMessage{ToolCallID: "call_1", Content: "output"},
		UserMessage{Content: []ContentPart{
			textPart("third part", NoCache),
			textPart("fourth part", Ephemeral),
		}},
	})

	want := `[{"role":"user","content":[{"type":"text","text":"run it"}]},` +
		`{"role":"tool","tool_call_id":"call_1","content":"output"},` +
		`{"role":"user","content":[` +
		`{"type":"text","text":"third part"},` +
		`{"cache_control":{"type":"ephemeral"},"type":"text","text":"fourth part"}]}]`
	if got := encodeString(t, messages); got != want {
		t.Fatalf("encoded = %s, want %s", got, want)
	}
}

func TestCachePointsApplyToOriginalMessageIndices(t *testing.T) {
	messages := historyOnly([]protocol.Message{
		{Role: protocol.RoleUser, Content: protocol.Text("old")},
		{
			Role: protocol.RoleUser,
			Content: protocol.Blocks([]protocol.Block{
				protocol.TextBlock("stable 1"),
				protocol.ToolResult{ToolUseID: "call_1", Body: protocol.Inline("output")},
				protocol.TextBlock("stable 2"),
			}),
		},
		{Role: protocol.RoleUser, Content: protocol.Text("volatile")},
	}, []int{-2})

	assertMessages(t, messages, []Message{
		UserMessage{Content: []ContentPart{textPart("old", NoCache)}},
		UserMessage{Content: []ContentPart{textPart("stable 1", NoCache)}},
		ToolMessage{ToolCallID: "call_1", Content: "output"},
		UserMessage{Content: []ContentPart{textPart("stable 2", Ephemeral)}},
		UserMessage{Content: []ContentPart{textPart("volatile", NoCache)}},
	})
}

func TestCacheControlEncodesOnSelectedTextPart(t *testing.T) {
	messages := historyOnly([]protocol.Message{
		{Role: protocol.RoleUser, Content: protocol.Text("stable")},
		{Role: protocol.RoleUser, Content: protocol.Text("volatile")},
	}, []int{0})

	want := `[{"role":"user","content":[{"cache_control":{"type":"ephemeral"},` +
		`"type":"text","text":"stable"}]},` +
		`{"role":"user","content":[{"type":"text","text":"volatile"}]}]`
	if got := encodeString(t, messages); got != want {
		t.Fatalf("encoded = %s, want %s", got, want)
	}
}

func TestSystemFirstTurnContextLast(t *testing.T) {
	system := "be helpful"
	turnContext := "<turn_context>today</turn_context>"
	messages := Assemble(&system, []protocol.Message{
		{Role: protocol.RoleUser, Content: protocol.Text("hi")},
	}, &turnContext, nil)

	assertMessages(t, messages, []Message{
		SystemMessage{Content: []ContentPart{textPart("be helpful", NoCache)}},
		UserMessage{Content: []ContentPart{textPart("hi", NoCache)}},
		UserMessage{Content: []ContentPart{textPart("<turn_context>today</turn_context>", NoCache)}},
	})
}

// The production breakpoints: [0, -2] must land on the system prompt and
// the last history message, leaving the volatile turn context uncached so it
// never invalidates the prefix.
func TestProductionCachePointsMarkSystemAndLastHistory(t *testing.T) {
	system := "be helpful"
	turnContext := "<turn_context>today</turn_context>"
	messages := Assemble(&system, []protocol.Message{
		{Role: protocol.RoleUser, Content: protocol.Text("earlier")},
		{Role: protocol.RoleAssistant, Content: protocol.Text("reply")},
		{Role: protocol.RoleUser, Content: protocol.Text("latest")},
	}, &turnContext, []int{0, -2})

	assertMessages(t, messages, []Message{
		SystemMessage{Content: []ContentPart{textPart("be helpful", Ephemeral)}},
		UserMessage{Content: []ContentPart{textPart("earlier", NoCache)}},
		AssistantMessage{
			Content:   optionalContent([]ContentPart{textPart("reply", NoCache)}),
			ToolCalls: []ToolCall{},
		},
		UserMessage{Content: []ContentPart{textPart("latest", Ephemeral)}},
		UserMessage{Content: []ContentPart{textPart("<turn_context>today</turn_context>", NoCache)}},
	})
}

// A history message that expands to several wire messages (tool results) still
// counts as one cache-point unit, so -2 stays pinned to the last history
// message, not the last wire message.
func TestMultiWireMessageHistoryCountsAsOneUnit(t *testing.T) {
	system := "be helpful"
	turnContext := "<turn_context>today</turn_context>"
	messages := Assemble(&system, []protocol.Message{
		{Role: protocol.RoleUser, Content: protocol.Text("run it")},
		{
			Role: protocol.RoleUser,
			Content: protocol.Blocks([]protocol.Block{
				protocol.ToolResult{ToolUseID: "call_1", Body: protocol.Inline("output")},
				protocol.TextBlock("done"),
			}),
		},
	}, &turnContext, []int{0, -2})

	assertMessages(t, messages, []Message{
		SystemMessage{Content: []ContentPart{textPart("be helpful", Ephemeral)}},
		UserMessage{Content: []ContentPart{textPart("run it", NoCache)}},
		ToolMessage{ToolCallID: "call_1", Content: "output"},
		UserMessage{Content: []ContentPart{textPart("done", Ephemeral)}},
		UserMessage{Content: []ContentPart{textPart("<turn_context>today</turn_context>", NoCache)}},
	})
}

func TestSystemMessageEncodesWithCacheControl(t *testing.T) {
	system := "be helpful"
	messages := Assemble(&system, nil, nil, []int{0})

	want := `[{"role":"system","content":[{"cache_control":{"type":"ephemeral"},` +
		`"type":"text","text":"be helpful"}]}]`
	if got := encodeString(t, messages); got != want {
		t.Fatalf("encoded = %s, want %s", got, want)
	}
}

// Old clients echo back an empty assistant turn after a generation that
// produced no text; providers reject empty-content messages.
func TestBlankAssistantTextMessageIsDropped(t *testing.T) {
	messages := historyOnly([]protocol.Message{
		{Role: protocol.RoleUser, Content: protocol.Text("how to resume tmux session")},
		{Role: protocol.RoleAssistant, Content: protocol.Text("")},
		{Role: protocol.RoleAssistant, Content: protocol.Text("  \n")},
		{Role: protocol.RoleUser, Content: protocol.Text("are you there?")},
	}, nil)

	assertMessages(t, messages, []Message{
		UserMessage{Content: []ContentPart{textPart("how to resume tmux session", NoCache)}},
		UserMessage{Content: []ContentPart{textPart("are you there?", NoCache)}},
	})
}

func TestBlankAssistantBlocksMessageIsDropped(t *testing.T) {
	messages := historyOnly([]protocol.Message{
		{Role: protocol.RoleUser, Content: protocol.Text("hello")},
		{Role: protocol.RoleAssistant, Content: protocol.Blocks([]protocol.Block{protocol.TextBlock("  ")})},
	}, nil)

	assertMessages(t, messages, []Message{
		UserMessage{Content: []ContentPart{textPart("hello", NoCache)}},
	})
}

// The decoder accepts any block type on any role, so an assistant message
// carrying only a tool_result block is reachable client input. It projects to
// zero text parts and zero tool calls; the message must be dropped instead of
// encoding an empty assistant turn ("both empty -> message dropped", P0-16).
func TestAssistantMessageWithOnlyNonTextBlocksIsDropped(t *testing.T) {
	messages := historyOnly([]protocol.Message{
		{Role: protocol.RoleUser, Content: protocol.Text("hello")},
		{
			Role: protocol.RoleAssistant,
			Content: protocol.Blocks([]protocol.Block{
				protocol.ToolResult{ToolUseID: "call_1", Body: protocol.Inline("output")},
			}),
		},
	}, nil)

	assertMessages(t, messages, []Message{
		UserMessage{Content: []ContentPart{textPart("hello", NoCache)}},
	})
}

// Assistant content parts follow the same breakpoint rule as user parts: only
// the last text block of a cached unit carries cache_control.
func TestAssistantConsecutiveTextPartsKeepCacheBreakpoint(t *testing.T) {
	messages := Assemble(nil, []protocol.Message{
		{
			Role: protocol.RoleAssistant,
			Content: protocol.Blocks([]protocol.Block{
				protocol.TextBlock("first"),
				protocol.TextBlock("second"),
			}),
		},
	}, nil, []int{0})

	assertMessages(t, messages, []Message{
		AssistantMessage{
			Content: optionalContent([]ContentPart{
				textPart("first", NoCache),
				textPart("second", Ephemeral),
			}),
			ToolCalls: []ToolCall{},
		},
	})

	want := `[{"role":"assistant","content":[` +
		`{"type":"text","text":"first"},` +
		`{"cache_control":{"type":"ephemeral"},"type":"text","text":"second"}]}]`
	if got := encodeString(t, messages); got != want {
		t.Fatalf("encoded = %s, want %s", got, want)
	}
}

func TestAssistantWithToolCallsButNoTextIsKept(t *testing.T) {
	input := obj(map[string]any{"command": "ls"})
	messages := historyOnly([]protocol.Message{
		{
			Role: protocol.RoleAssistant,
			Content: protocol.Blocks([]protocol.Block{
				protocol.TextBlock(""),
				protocol.ToolUse{ID: "call_1", Name: "run", Input: input},
			}),
		},
		{
			Role: protocol.RoleUser,
			Content: protocol.Blocks([]protocol.Block{
				protocol.ToolResult{ToolUseID: "call_1", Body: protocol.Inline("ok")},
			}),
		},
	}, nil)

	assertMessages(t, messages, []Message{
		AssistantMessage{
			Content:   nil,
			ToolCalls: []ToolCall{{ID: "call_1", Name: "run", ArgumentsJSON: `{"command":"ls"}`}},
		},
		ToolMessage{ToolCallID: "call_1", Content: "ok"},
	})
}

// Clients echo a suggest_command call back without ever sending a result for
// it; a plain user follow-up would leave the call dangling, which providers
// reject. The ack is a constant - the follow-up stays in the user's own
// message.
func TestUnansweredSuggestCommandGetsConstantAck(t *testing.T) {
	input := obj(map[string]any{"command": "find . -size +100M"})
	messages := historyOnly([]protocol.Message{
		{Role: protocol.RoleUser, Content: protocol.Text("find large files")},
		{
			Role: protocol.RoleAssistant,
			Content: protocol.Blocks([]protocol.Block{
				protocol.ToolUse{ID: "gen_001", Name: "suggest_command", Input: input},
			}),
		},
		{Role: protocol.RoleUser, Content: protocol.Text("sort by size too")},
	}, nil)

	assertMessages(t, messages, []Message{
		UserMessage{Content: []ContentPart{textPart("find large files", NoCache)}},
		AssistantMessage{
			Content: nil,
			ToolCalls: []ToolCall{{
				ID:            "gen_001",
				Name:          "suggest_command",
				ArgumentsJSON: `{"command":"find . -size +100M"}`,
			}},
		},
		ToolMessage{ToolCallID: "gen_001", Content: `{"success": true}`},
		UserMessage{Content: []ContentPart{textPart("sort by size too", NoCache)}},
	})
}

func TestAnsweredSuggestCommandGetsNoAck(t *testing.T) {
	input := obj(map[string]any{"command": "ls"})
	messages := historyOnly([]protocol.Message{
		{
			Role: protocol.RoleAssistant,
			Content: protocol.Blocks([]protocol.Block{
				protocol.ToolUse{ID: "gen_1", Name: "suggest_command", Input: input},
			}),
		},
		{
			Role: protocol.RoleUser,
			Content: protocol.Blocks([]protocol.Block{
				protocol.ToolResult{ToolUseID: "gen_1", Body: protocol.Inline("ran it")},
			}),
		},
	}, nil)

	assertMessages(t, messages, []Message{
		AssistantMessage{
			Content: nil,
			ToolCalls: []ToolCall{{
				ID:            "gen_1",
				Name:          "suggest_command",
				ArgumentsJSON: `{"command":"ls"}`,
			}},
		},
		ToolMessage{ToolCallID: "gen_1", Content: "ran it"},
	})
}

func TestNonSuggestToolCallsGetNoAck(t *testing.T) {
	input := obj(map[string]any{"query": "gleam"})
	messages := historyOnly([]protocol.Message{
		{
			Role: protocol.RoleAssistant,
			Content: protocol.Blocks([]protocol.Block{
				protocol.ToolUse{ID: "ws_1", Name: "web_search", Input: input},
			}),
		},
		{Role: protocol.RoleUser, Content: protocol.Text("never mind")},
	}, nil)

	assertMessages(t, messages, []Message{
		AssistantMessage{
			Content: nil,
			ToolCalls: []ToolCall{{
				ID:            "ws_1",
				Name:          "web_search",
				ArgumentsJSON: `{"query":"gleam"}`,
			}},
		},
		UserMessage{Content: []ContentPart{textPart("never mind", NoCache)}},
	})
}

// -2 must keep pointing at the final history message (the user follow-up);
// the injected ack lands before it as its own unit.
func TestInjectedAckDoesNotShiftTrailingCachePoint(t *testing.T) {
	input := obj(map[string]any{"command": "ls"})
	messages := historyOnly([]protocol.Message{
		{
			Role: protocol.RoleAssistant,
			Content: protocol.Blocks([]protocol.Block{
				protocol.ToolUse{ID: "gen_1", Name: "suggest_command", Input: input},
			}),
		},
		{Role: protocol.RoleUser, Content: protocol.Text("thanks")},
	}, []int{-1})

	assertMessages(t, messages, []Message{
		AssistantMessage{
			Content: nil,
			ToolCalls: []ToolCall{{
				ID:            "gen_1",
				Name:          "suggest_command",
				ArgumentsJSON: `{"command":"ls"}`,
			}},
		},
		ToolMessage{ToolCallID: "gen_1", Content: `{"success": true}`},
		UserMessage{Content: []ContentPart{textPart("thanks", Ephemeral)}},
	})
}

func TestAssembleLeadingContextPrependsTurnContextWithoutCache(t *testing.T) {
	system := "be helpful"
	turnContext := "<turn_context>today</turn_context>"
	messages := AssembleLeadingContext(&system, []protocol.Message{
		{Role: protocol.RoleUser, Content: protocol.Text("hi")},
	}, &turnContext)

	assertMessages(t, messages, []Message{
		SystemMessage{Content: []ContentPart{textPart("be helpful", NoCache)}},
		UserMessage{Content: []ContentPart{textPart("<turn_context>today</turn_context>", NoCache)}},
		UserMessage{Content: []ContentPart{textPart("hi", NoCache)}},
	})
}

func TestRemoteToolResultEncodesDefensivePlaceholder(t *testing.T) {
	messages := historyOnly([]protocol.Message{
		{
			Role: protocol.RoleUser,
			Content: protocol.Blocks([]protocol.Block{
				protocol.ToolResult{ToolUseID: "call_1", Body: protocol.Remote{}},
			}),
		},
	}, nil)

	assertMessages(t, messages, []Message{
		ToolMessage{ToolCallID: "call_1", Content: "TODO: fetch remote content"},
	})
}
