package conversation

import "testing"

// assertMessages encodes the projection and compares it to the exact expected
// JSON, pinning both content and key order.
func assertMessages(t *testing.T, events []Event, want string) {
	t.Helper()
	got, err := compactJSON(Messages(events))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != want {
		t.Fatalf("messages = %s\nwant       %s", got, want)
	}
}

func TestMessagesUser(t *testing.T) {
	assertMessages(t, []Event{UserMessage{Content: "list files"}},
		`[{"role":"user","content":"list files"}]`)
}

func TestMessagesText(t *testing.T) {
	assertMessages(t, []Event{Text{Content: "here it is"}},
		`[{"role":"assistant","content":"here it is"}]`)
}

func TestMessagesEmptyTextSkipped(t *testing.T) {
	assertMessages(t, []Event{Text{Content: ""}, UserMessage{Content: "x"}},
		`[{"role":"user","content":"x"}]`)
}

func TestMessagesTextThenParallelToolCalls(t *testing.T) {
	assertMessages(t, []Event{
		Text{Content: "running two"},
		ToolCall{ID: "a", Name: "read_file", Input: []byte(`{"path":"a"}`)},
		ToolCall{ID: "b", Name: "read_file", Input: []byte(`{"path":"b"}`)},
	}, `[{"role":"assistant","content":[{"type":"text","text":"running two"},{"type":"tool_use","id":"a","name":"read_file","input":{"path":"a"}},{"type":"tool_use","id":"b","name":"read_file","input":{"path":"b"}}]}]`)
}

func TestMessagesToolCallsOnly(t *testing.T) {
	assertMessages(t, []Event{
		ToolCall{ID: "a", Name: "read_file", Input: []byte(`{"path":"a"}`)},
		ToolCall{ID: "b", Name: "read_file", Input: []byte(`{"path":"b"}`)},
	}, `[{"role":"assistant","content":[{"type":"tool_use","id":"a","name":"read_file","input":{"path":"a"}},{"type":"tool_use","id":"b","name":"read_file","input":{"path":"b"}}]}]`)
}

func TestMessagesToolResult(t *testing.T) {
	assertMessages(t, []Event{
		ToolResult{ToolUseID: "a", Content: "ok"},
	}, `[{"role":"user","content":[{"type":"tool_result","tool_use_id":"a","content":"ok","is_error":false}]}]`)
}

func TestMessagesRemoteToolResult(t *testing.T) {
	length := 42
	assertMessages(t, []Event{
		ToolResult{ToolUseID: "a", Remote: true, ContentLength: &length},
	}, `[{"role":"user","content":[{"type":"tool_result","tool_use_id":"a","remote":true,"is_error":false,"content_length":42}]}]`)
}

func TestMessagesSystemContextAndSkill(t *testing.T) {
	arguments := "--dry-run"
	assertMessages(t, []Event{
		SystemContext{Content: "[note]"},
		SkillInvocation{Name: "deploy", Arguments: &arguments, Content: "steps"},
		SkillInvocation{Name: "lint", Content: "rules"},
	}, `[{"role":"user","content":"[note]"},{"role":"user","content":"[Loaded skill: deploy]\n[Arguments: --dry-run]\n\nsteps"},{"role":"user","content":"[Loaded skill: lint]\n\nrules"}]`)
}

func TestMessagesOutOfBandSkipped(t *testing.T) {
	command := "/help"
	assertMessages(t, []Event{
		OutOfBandOutput{Name: "System", Command: &command, Content: "help"},
		UserMessage{Content: "x"},
	}, `[{"role":"user","content":"x"}]`)
}

func TestMessagesEmpty(t *testing.T) {
	assertMessages(t, nil, `[]`)
}

func TestAsCommand(t *testing.T) {
	call := ToolCall{ID: "a", Name: "suggest_command", Input: []byte(`{"command":"ls -la","danger":"low"}`)}
	if command, ok := call.AsCommand(); !ok || command != "ls -la" {
		t.Fatalf("AsCommand = %q, %v", command, ok)
	}
	other := ToolCall{ID: "a", Name: "read_file", Input: []byte(`{"command":"ls"}`)}
	if _, ok := other.AsCommand(); ok {
		t.Fatal("AsCommand matched a non-suggest tool")
	}
}
