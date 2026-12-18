package conversation

import (
	"reflect"
	"testing"
)

func user(content string) Event { return UserMessage{Content: content} }
func text(content string) Event { return Text{Content: content} }
func toolCall(id, name string) Event {
	return ToolCall{ID: id, Name: name, Input: []byte(`{"command":"ls"}`)}
}
func toolResult(id, content string) Event {
	return ToolResult{ToolUseID: id, Content: content}
}
func systemContext(content string) Event { return SystemContext{Content: content} }
func oob(content string) Event {
	return OutOfBandOutput{Name: "test", Content: content}
}

func TestGroupIntoTurns(t *testing.T) {
	cases := map[string]struct {
		events []Event
		want   [][2]int
	}{
		"empty":          {nil, nil},
		"single user":    {[]Event{user("hello")}, [][2]int{{0, 1}}},
		"user assistant": {[]Event{user("hello"), text("hi there")}, [][2]int{{0, 2}}},
		"two turns": {
			[]Event{user("first"), text("response 1"), user("second"), text("response 2")},
			[][2]int{{0, 2}, {2, 4}},
		},
		"tool calls same turn": {
			[]Event{user("list files"), text("Let me check"), toolCall("tc1", "suggest_command"), toolResult("tc1", "file1\nfile2"), text("Here are your files")},
			[][2]int{{0, 5}},
		},
		"system context new turn": {
			[]Event{user("hello"), text("hi"), systemContext("invocation boundary"), user("next question"), text("answer")},
			[][2]int{{0, 2}, {2, 3}, {3, 5}},
		},
		"oob same turn": {
			[]Event{user("hello"), oob("some output"), text("response")},
			[][2]int{{0, 3}},
		},
		"leading text": {
			[]Event{text("orphaned"), user("hello"), text("hi")},
			[][2]int{{0, 1}, {1, 3}},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if got := groupIntoTurns(tc.events); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("turns = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestEmptyEventsProduceEmptyMessages(t *testing.T) {
	if messages := DefaultContextWindow().Build(nil); len(messages) != 0 {
		t.Fatalf("messages = %v", messages)
	}
}

func TestUnderBudgetReturnsAllMessages(t *testing.T) {
	events := []Event{user("hello"), text("hi"), user("how are you"), text("good")}
	messages := DefaultContextWindow().Build(events)
	if len(messages) != 4 {
		t.Fatalf("got %d messages", len(messages))
	}
	want := []struct{ role, content string }{
		{"user", "hello"}, {"assistant", "hi"}, {"user", "how are you"}, {"assistant", "good"},
	}
	for i, expected := range want {
		message := messages[i].(apiMessage)
		if message.Role != expected.role || message.Content != expected.content {
			t.Fatalf("message %d = %+v, want %+v", i, message, expected)
		}
	}
}

func TestOverBudgetTruncatesMiddleTurns(t *testing.T) {
	events := []Event{
		user("turn-1-user"), text("turn-1-assistant"),
		user("turn-2-user"), text("turn-2-assistant"),
		user("turn-3-user"), text("turn-3-assistant"),
		user("turn-4-user"), text("turn-4-assistant-final"),
	}

	totalChars := estimateChars(Messages(events))
	turn1 := estimateChars(Messages(events[0:2]))
	turn4 := estimateChars(Messages(events[6:8]))
	markerChars := estimateChars([]any{truncationMarker()})
	needed := turn1 + turn4 + markerChars
	if needed >= totalChars {
		t.Fatalf("test setup: needed %d should be less than total %d", needed, totalChars)
	}

	messages := NewContextWindow(needed + 10).Build(events)
	if len(messages) != 5 {
		t.Fatalf("got %d messages, want prefix + marker + tail", len(messages))
	}
	if messages[0].(apiMessage).Content != "turn-1-user" || messages[1].(apiMessage).Content != "turn-1-assistant" {
		t.Fatalf("prefix = %v", messages[:2])
	}
	if messages[2].(apiMessage).Content != truncationText {
		t.Fatalf("marker = %v", messages[2])
	}
	if messages[3].(apiMessage).Content != "turn-4-user" || messages[4].(apiMessage).Content != "turn-4-assistant-final" {
		t.Fatalf("tail = %v", messages[3:])
	}
}

func TestOverBudgetAlwaysKeepsLatestTurn(t *testing.T) {
	events := []Event{
		user("first"), text("one"),
		user("second"), text("two"),
	}
	// Budget smaller than the prefix alone.
	messages := NewContextWindow(1).Build(events)
	last := messages[len(messages)-1].(apiMessage)
	if last.Content != "two" {
		t.Fatalf("latest turn missing, last message = %+v", last)
	}
}

func TestUnderBudgetOrderIsTurnOrder(t *testing.T) {
	events := []Event{user("a"), text("b"), systemContext("c"), text("d")}
	messages := DefaultContextWindow().Build(events)
	got := make([]string, len(messages))
	for i, message := range messages {
		got[i] = message.(apiMessage).Content.(string)
	}
	want := []string{"a", "b", "c", "d"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}
