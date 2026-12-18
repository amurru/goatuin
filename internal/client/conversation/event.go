// Package conversation is the client's canonical conversation model: the
// event log the FSM owns, its projection to API messages, its storage format,
// and the context-window truncation.
//
// It ports upstream client/src/tui/state.rs, event_serde.rs and
// context_window.rs.
package conversation

import "encoding/json"

// Event is one entry of the conversation log.
type Event interface {
	isEvent()
	// APIContent reports whether the event is conversation content sent to
	// the server (as opposed to a UI-only event).
	APIContent() bool
}

// UserMessage is what the user typed.
type UserMessage struct {
	Content string
}

// Text is streamed or complete assistant text.
type Text struct {
	Content string
}

// ToolCall is a tool invocation from the assistant. Input is the raw JSON
// object, kept verbatim so it round-trips through storage and the API.
type ToolCall struct {
	ID    string
	Name  string
	Input json.RawMessage
}

// ToolResult is the outcome of a tool, from either side. Remote marks a
// server-side result stored in the database; the wire then carries an opaque
// reference plus an approximate content length instead of the content.
type ToolResult struct {
	ToolUseID     string
	Content       string
	IsError       bool
	Remote        bool
	ContentLength *int
}

// OutOfBandOutput is UI output that is not sent to the server.
type OutOfBandOutput struct {
	Name    string
	Command *string
	Content string
}

// SystemContext is context injected for the model but not rendered as a turn.
// It is sent as a user message.
type SystemContext struct {
	Content string
}

// SkillInvocation is a loaded skill: its content is sent as a user message
// while the TUI shows only the invocation line.
type SkillInvocation struct {
	Name      string
	Arguments *string
	Content   string
}

func (UserMessage) isEvent()     {}
func (Text) isEvent()            {}
func (ToolCall) isEvent()        {}
func (ToolResult) isEvent()      {}
func (OutOfBandOutput) isEvent() {}
func (SystemContext) isEvent()   {}
func (SkillInvocation) isEvent() {}

// APIContent reports whether the event is sent to the server.
func (event UserMessage) APIContent() bool { return true }

func (event Text) APIContent() bool { return true }

func (event ToolCall) APIContent() bool { return true }

func (event ToolResult) APIContent() bool { return true }

func (event OutOfBandOutput) APIContent() bool { return false }

func (event SystemContext) APIContent() bool { return false }

func (event SkillInvocation) APIContent() bool { return true }

// AsCommand extracts the command from a suggest_command tool call.
func (event ToolCall) AsCommand() (string, bool) {
	if event.Name != "suggest_command" {
		return "", false
	}
	var input struct {
		Command string `json:"command"`
	}
	if err := json.Unmarshal(event.Input, &input); err != nil || input.Command == "" {
		return "", false
	}
	return input.Command, true
}
