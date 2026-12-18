// Package fsm is the agent conversation state machine: a pure state machine
// that returns effects as data, with the driver executing them and feeding
// events back.
//
// It ports upstream client/src/fsm/ (mod.rs, events.rs, effects.rs, tools.rs).
// The FSM owns the conversation event log and tool lifecycle state; it never
// performs I/O. Tool implementations enter through narrow interfaces
// (ToolRegistry, ToolCall, ToolOutcome) so the state machine stays independent
// of the tools package.
package fsm

import (
	"time"

	"github.com/amurru/goatuin/internal/client/conversation"
	"github.com/amurru/goatuin/internal/protocol/wire"
)

// Results for tool calls the FSM resolves without executing them. They are
// persisted in the event log, and the transcript view matches on them to
// label the failure, so they are constants.
const (
	ResultUserCancelled = "Error: user cancelled this operation"
	ResultDeniedByRules = "Permission denied on the user's system"
	ResultDeniedByUser  = "Permission denied by the user"
	ResultStreamFailed  = "Error: the response stream failed before this tool call finished"
)

// AgentState is the discrete FSM state. Kind selects the variant; the other
// fields are meaningful per variant (Confirmation in Idle, Stream/Status in
// Turn, Err in Error).
type AgentState struct {
	Kind         StateKind
	Confirmation *PendingConfirmation
	Stream       StreamPhase
	Status       *StreamingStatus
	Err          string
}

// StateKind names the AgentState variant.
type StateKind int

const (
	StateIdle StateKind = iota
	StateTurn
	StateError
)

// IsIdle reports the Idle variant.
func (s AgentState) IsIdle() bool { return s.Kind == StateIdle }

// IsTurn reports the Turn variant.
func (s AgentState) IsTurn() bool { return s.Kind == StateTurn }

// IsError reports the Error variant.
func (s AgentState) IsError() bool { return s.Kind == StateError }

// StreamPhase is the stream connection lifecycle within a Turn.
type StreamPhase int

const (
	// PhaseConnecting: request sent, awaiting the first stream frame.
	PhaseConnecting StreamPhase = iota
	// PhaseStreaming: actively receiving the streamed response.
	PhaseStreaming
	// PhaseDone: the stream connection ended (done received).
	PhaseDone
)

// StreamingStatus is the server's status indicator.
type StreamingStatus string

const (
	StatusProcessing      StreamingStatus = "processing"
	StatusSearching       StreamingStatus = "searching"
	StatusThinking        StreamingStatus = "thinking"
	StatusWaitingForTools StreamingStatus = "waiting_for_tools"
)

// StatusFromString maps the wire value; unknown values are "thinking".
func StatusFromString(value string) StreamingStatus {
	switch value {
	case "processing":
		return StatusProcessing
	case "searching":
		return StatusSearching
	case "waiting_for_tools":
		return StatusWaitingForTools
	default:
		return StatusThinking
	}
}

// PendingConfirmation is the dangerous-command confirmation state.
type PendingConfirmation struct {
	Command   string
	TimeoutID uint64
}

// ModelPicker is the /model picker. While loading the input box stays
// visible; a ready list swaps it for the selection list.
type ModelPicker struct {
	// Loading is true while the list is being fetched.
	Loading bool
	// List is set once loaded.
	List *wire.ModelList
}

// AgentContext is the shared context the FSM owns.
type AgentContext struct {
	// Events is the full conversation event log (source of truth for the API
	// and for persistence).
	Events []conversation.Event
	// SessionID is the server-assigned session ID.
	SessionID *string
	// CurrentResponse is the accumulating text of the current stream,
	// committed to Events on a tool call or at stream end.
	CurrentResponse string
	// Tools is the per-tool lifecycle state and cached render data; tools
	// persist across turns for rendering history.
	Tools *ToolManager
	// currentTurnToolIDs are the tools of the current turn, cleared when a
	// continuation starts; their resolution gates turn completion.
	currentTurnToolIDs []string
	// ToolTimeoutIDs maps timeout IDs to tool IDs for active executions.
	ToolTimeoutIDs map[uint64]string
	// NextTimeoutID is the unique timeout counter.
	NextTimeoutID uint64
	// Capabilities advertised to the server.
	Capabilities []string
	// InvocationID is unique for this CLI invocation.
	InvocationID string
	// Model is the alias sent with chat requests; nil means the server
	// default. Seeded from ai.toml and updated by the picker.
	Model *string
	// ModelsCache is the model list fetched this invocation.
	ModelsCache *wire.ModelList
	// ModelPicker is the open picker, if any.
	ModelPicker *ModelPicker
	// ViewStartIndex is where the current TUI invocation starts in Events:
	// earlier events are API context but not rendered.
	ViewStartIndex int
	// IsResumed reports a session resumed from a prior invocation.
	IsResumed bool
	// LastEventTime is the last event time of a previous invocation.
	LastEventTime *time.Time
	// ArchivedEvents are events of archived sessions still rendered.
	ArchivedEvents []conversation.Event
}

func (c *AgentContext) nextTimeoutID() uint64 {
	id := c.NextTimeoutID
	c.NextTimeoutID++
	return id
}

// CurrentTurnToolIDs returns a copy of the current turn's tool IDs.
func (c *AgentContext) CurrentTurnToolIDs() []string {
	return append([]string(nil), c.currentTurnToolIDs...)
}

// AgentFsm is the agent state machine.
type AgentFsm struct {
	State AgentState
	Ctx   AgentContext
	// Registry recognizes and parses tool calls. It is injected by the driver;
	// tests provide a fake so the FSM stays independent of the tools package.
	Registry ToolRegistry
}

// New creates an FSM in Idle state.
func New(capabilities []string, invocationID string) *AgentFsm {
	return &AgentFsm{
		State: idleState(),
		Ctx: AgentContext{
			Tools:          NewToolManager(),
			ToolTimeoutIDs: map[uint64]string{},
			Capabilities:   capabilities,
			InvocationID:   invocationID,
		},
	}
}

// FromSession creates an FSM resumed from saved session state.
func FromSession(events []conversation.Event, sessionID *string, capabilities []string, invocationID string, viewStartIndex int, isResumed bool, lastEventTime *time.Time) *AgentFsm {
	return &AgentFsm{
		State: idleState(),
		Ctx: AgentContext{
			Events:         events,
			SessionID:      sessionID,
			Tools:          NewToolManager(),
			ToolTimeoutIDs: map[uint64]string{},
			Capabilities:   capabilities,
			InvocationID:   invocationID,
			ViewStartIndex: viewStartIndex,
			IsResumed:      isResumed,
			LastEventTime:  lastEventTime,
		},
	}
}

func idleState() AgentState { return AgentState{Kind: StateIdle} }

func turnConnecting() AgentState { return AgentState{Kind: StateTurn, Stream: PhaseConnecting} }

func turnStreaming(status *StreamingStatus) AgentState {
	return AgentState{Kind: StateTurn, Stream: PhaseStreaming, Status: status}
}

func turnDone() AgentState { return AgentState{Kind: StateTurn, Stream: PhaseDone} }

func errorState(message string) AgentState { return AgentState{Kind: StateError, Err: message} }
