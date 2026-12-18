package conversation

import (
	"strings"
	"testing"
)

func roundTrip(t *testing.T, event Event) Event {
	t.Helper()
	eventType, eventData, err := Serialize(event)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := Deserialize(eventType, eventData)
	if err != nil {
		t.Fatal(err)
	}
	return decoded
}

func TestRoundTrips(t *testing.T) {
	contentLength := 4096
	cases := map[string]Event{
		"user message":    UserMessage{Content: "hello world"},
		"text":            Text{Content: "line1\nline2\ttab \"quotes\" \\backslash 🎉"},
		"tool call":       ToolCall{ID: "tc_1", Name: "suggest_command", Input: []byte(`{"command":"ls -la","danger":"low"}`)},
		"tool result":     ToolResult{ToolUseID: "tc_1", Content: "file contents here"},
		"tool result err": ToolResult{ToolUseID: "tc_2", Content: "permission denied", IsError: true},
		"tool result remote": ToolResult{
			ToolUseID: "tc_3", Content: "ref:abc", Remote: true, ContentLength: &contentLength,
		},
		"system context": SystemContext{Content: "[system: new invocation started]"},
		"skill invocation": func() Event {
			args := "--dry-run"
			return SkillInvocation{Name: "deploy", Arguments: &args, Content: "steps"}
		}(),
		"out of band": func() Event {
			command := "/help"
			return OutOfBandOutput{Name: "System", Command: &command, Content: "help text"}
		}(),
	}
	for name, event := range cases {
		t.Run(name, func(t *testing.T) {
			decoded := roundTrip(t, event)
			switch want := event.(type) {
			case UserMessage:
				if got := decoded.(UserMessage); got != want {
					t.Fatalf("got %+v, want %+v", got, want)
				}
			case Text:
				if got := decoded.(Text); got != want {
					t.Fatalf("got %+v, want %+v", got, want)
				}
			case ToolCall:
				got := decoded.(ToolCall)
				if got.ID != want.ID || got.Name != want.Name || string(got.Input) != string(want.Input) {
					t.Fatalf("got %+v, want %+v", got, want)
				}
			case ToolResult:
				got := decoded.(ToolResult)
				if got.ToolUseID != want.ToolUseID || got.Content != want.Content ||
					got.IsError != want.IsError || got.Remote != want.Remote {
					t.Fatalf("got %+v, want %+v", got, want)
				}
				if (got.ContentLength == nil) != (want.ContentLength == nil) ||
					(got.ContentLength != nil && *got.ContentLength != *want.ContentLength) {
					t.Fatalf("content length got %v, want %v", got.ContentLength, want.ContentLength)
				}
			case OutOfBandOutput:
				got := decoded.(OutOfBandOutput)
				if got.Name != want.Name || got.Content != want.Content ||
					(got.Command == nil) != (want.Command == nil) ||
					(got.Command != nil && *got.Command != *want.Command) {
					t.Fatalf("got %+v, want %+v", got, want)
				}
			case SkillInvocation:
				got := decoded.(SkillInvocation)
				if got.Name != want.Name || got.Content != want.Content ||
					(got.Arguments == nil) != (want.Arguments == nil) ||
					(got.Arguments != nil && *got.Arguments != *want.Arguments) {
					t.Fatalf("got %+v, want %+v", got, want)
				}
			}
		})
	}
}

// TestStoredBytes pins the exact storage encoding, including null fields the
// Rust client always writes.
func TestStoredBytes(t *testing.T) {
	cases := map[string]struct {
		event     Event
		eventType string
		data      string
	}{
		"tool result": {
			ToolResult{ToolUseID: "tc_123", Content: "file contents here"},
			"tool_result",
			`{"tool_use_id":"tc_123","content":"file contents here","is_error":false,"remote":false,"content_length":null}`,
		},
		"tool result remote": func() struct {
			event     Event
			eventType string
			data      string
		} {
			length := 4096
			return struct {
				event     Event
				eventType string
				data      string
			}{
				ToolResult{ToolUseID: "tc_789", Content: "ref:abc123", Remote: true, ContentLength: &length},
				"tool_result",
				`{"tool_use_id":"tc_789","content":"ref:abc123","is_error":false,"remote":true,"content_length":4096}`,
			}
		}(),
		"out of band without command": {
			OutOfBandOutput{Name: "System", Content: "some output"},
			"out_of_band_output",
			`{"name":"System","command":null,"content":"some output"}`,
		},
		"skill without arguments": {
			SkillInvocation{Name: "deploy", Content: "steps"},
			"skill_invocation",
			`{"name":"deploy","arguments":null,"content":"steps"}`,
		},
		"user message": {
			UserMessage{Content: "hi <there> & you"},
			"user_message",
			`{"content":"hi <there> & you"}`,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			eventType, data, err := Serialize(tc.event)
			if err != nil {
				t.Fatal(err)
			}
			if eventType != tc.eventType || data != tc.data {
				t.Fatalf("got (%s, %s), want (%s, %s)", eventType, data, tc.eventType, tc.data)
			}
		})
	}
}

func TestDeserializeBackwardsCompatibility(t *testing.T) {
	event, err := Deserialize("tool_result", `{"tool_use_id":"tc_old","content":"old result","is_error":false}`)
	if err != nil {
		t.Fatal(err)
	}
	result := event.(ToolResult)
	if result.Remote || result.ContentLength != nil {
		t.Fatalf("defaults = %+v", result)
	}
}

func TestDeserializeErrors(t *testing.T) {
	cases := map[string]struct {
		eventType string
		data      string
		want      string
	}{
		"unknown type":  {"banana", "{}", "unknown event type"},
		"invalid json":  {"text", "not json", "failed to parse event_data JSON"},
		"missing field": {"text", "{}", "content"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := Deserialize(tc.eventType, tc.data)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want it to contain %q", err, tc.want)
			}
		})
	}
}
