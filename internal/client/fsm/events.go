package fsm

import (
	"encoding/json"

	"github.com/amurru/goatuin/internal/protocol/wire"
)

// Event is one input to the FSM.
type Event interface {
	isEvent()
}

// --- User actions ---

// UserSubmit is a message submitted from the input box.
type UserSubmit struct{ Message string }

// Cancel is Esc or an equivalent cancel action.
type Cancel struct{}

// ExecuteCommand is Enter to run the suggested command (or confirm one).
type ExecuteCommand struct{}

// InsertCommand is Tab to put the suggested command on the prompt.
type InsertCommand struct{}

// Retry is the user's choice after an error.
type Retry struct{}

// InterruptTools is Ctrl+C or Esc during shell execution.
type InterruptTools struct{}

// --- Stream lifecycle ---

// SessionIDReceived carries the session ID from the response header.
type SessionIDReceived struct{ ID string }

// StreamStarted is the first frame of the stream.
type StreamStarted struct{}

// StreamChunk is a chunk of streamed text.
type StreamChunk struct{ Text string }

// StreamToolCall is a client-side tool call from the stream.
type StreamToolCall struct {
	ID    string
	Name  string
	Input json.RawMessage
}

// StreamServerToolResult is a server-side tool result (executed remotely).
type StreamServerToolResult struct {
	ToolUseID     string
	Content       string
	IsError       bool
	Remote        bool
	ContentLength *int
}

// StreamStatusChanged is a server status update.
type StreamStatusChanged struct{ Status string }

// StreamDone is a normal stream end.
type StreamDone struct{ SessionID string }

// StreamError is a stream failure.
type StreamError struct{ Message string }

// --- Suggest command (terminal tool call) ---

// SuggestCommand is the server signaling "turn complete, here's the command".
type SuggestCommand struct {
	ID    string
	Input json.RawMessage
}

// --- Tool lifecycle ---

// PermissionResolved is the permission resolver's answer.
type PermissionResolved struct {
	ToolID   string
	Response PermissionResponse
}

// PermissionUserChoice is the user's answer from the permission dialog.
type PermissionUserChoice struct {
	ToolID string
	Choice PermissionChoice
}

// ToolExecutionDone is a finished tool execution.
type ToolExecutionDone struct {
	ToolID  string
	Outcome ToolOutcome
	// Preview is driver-computed render data (diff, content, final shell).
	Preview *Preview
}

// ToolPreviewUpdate is a live preview update for an executing shell command.
type ToolPreviewUpdate struct {
	ToolID   string
	Lines    []string
	ExitCode *int
}

// --- Timers ---

// ConfirmationTimeout is an expired confirmation timer.
type ConfirmationTimeout struct{ TimeoutID uint64 }

// ToolExecutionTimeout is an expired shell execution timer.
type ToolExecutionTimeout struct {
	TimeoutID uint64
	ToolID    string
}

// --- Session management ---

// NewSession is /new: start a fresh session.
type NewSession struct{}

// --- Slash commands ---

// SlashCommand is a submitted slash command (other than /new). The driver
// resolves known commands and passes the rendered content; the FSM pushes an
// out-of-band event.
type SlashCommand struct {
	Command string
	Content string
}

// --- Model selection ---

// OpenModelPicker is /model.
type OpenModelPicker struct{}

// ModelListLoaded is the result of a model list fetch.
type ModelListLoaded struct {
	List *wire.ModelList
	Err  string
}

// ModelSelected is a model chosen from the picker.
type ModelSelected struct{ Alias string }

// --- Skills ---

// RequestSkillLoad is a /skill-name invocation; the FSM emits a LoadSkill
// effect and the driver answers with SkillLoaded.
type RequestSkillLoad struct {
	Name      string
	Arguments *string
}

// SkillLoaded is a loaded and interpolated skill. The FSM pushes it as
// out-of-band context and starts a turn.
type SkillLoaded struct {
	Name      string
	Arguments *string
	Content   string
}

// PermissionResponse is the resolver's verdict.
type PermissionResponse int

const (
	// ResponseAllowed: a rule allows the call; execute immediately.
	ResponseAllowed PermissionResponse = iota
	// ResponseDenied: a rule denies the call; reject with an error.
	ResponseDenied
	// ResponseAsk: no rule matched; ask the user.
	ResponseAsk
	// ResponseSessionGranted: a session grant exists; execute immediately.
	ResponseSessionGranted
)

// PermissionChoice is the user's dialog answer.
type PermissionChoice int

const (
	// ChoiceAllow allows this one time.
	ChoiceAllow PermissionChoice = iota
	// ChoiceAllowForSession allows this file for the rest of the session.
	ChoiceAllowForSession
	// ChoiceAlwaysAllowInProject writes an allow rule to the project file.
	ChoiceAlwaysAllowInProject
	// ChoiceAlwaysAllow writes a global allow rule scoped to the file.
	ChoiceAlwaysAllow
	// ChoiceDeny denies this call.
	ChoiceDeny
)

func (UserSubmit) isEvent()             {}
func (Cancel) isEvent()                 {}
func (ExecuteCommand) isEvent()         {}
func (InsertCommand) isEvent()          {}
func (Retry) isEvent()                  {}
func (InterruptTools) isEvent()         {}
func (SessionIDReceived) isEvent()      {}
func (StreamStarted) isEvent()          {}
func (StreamChunk) isEvent()            {}
func (StreamToolCall) isEvent()         {}
func (StreamServerToolResult) isEvent() {}
func (StreamStatusChanged) isEvent()    {}
func (StreamDone) isEvent()             {}
func (StreamError) isEvent()            {}
func (SuggestCommand) isEvent()         {}
func (PermissionResolved) isEvent()     {}
func (PermissionUserChoice) isEvent()   {}
func (ToolExecutionDone) isEvent()      {}
func (ToolPreviewUpdate) isEvent()      {}
func (ConfirmationTimeout) isEvent()    {}
func (ToolExecutionTimeout) isEvent()   {}
func (NewSession) isEvent()             {}
func (SlashCommand) isEvent()           {}
func (OpenModelPicker) isEvent()        {}
func (ModelListLoaded) isEvent()        {}
func (ModelSelected) isEvent()          {}
func (RequestSkillLoad) isEvent()       {}
func (SkillLoaded) isEvent()            {}
