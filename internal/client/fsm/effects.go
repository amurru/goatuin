package fsm

import (
	"time"

	"github.com/amurru/goatuin/internal/client/permissions"
)

// Effect is one side effect the driver must execute after a transition.
type Effect interface {
	isEffect()
}

// StartStream starts a streaming request to the server.
type StartStream struct {
	Messages  []any
	SessionID *string
}

// AbortStream aborts the active stream connection.
type AbortStream struct{}

// CheckPermission runs the permission resolver for a tool call.
type CheckPermission struct {
	ToolID string
	Tool   ToolCall
}

// ExecuteTool executes a tool (file read, edit, write, shell, history, skill).
type ExecuteTool struct {
	ToolID string
	Tool   ToolCall
}

// AbortTool kills a running tool.
type AbortTool struct{ ToolID string }

// LoadSkill loads a skill's content asynchronously.
type LoadSkill struct {
	Name      string
	Arguments *string
}

// FetchModels fetches the model list from the server.
type FetchModels struct{}

// Persist writes the current conversation state to disk.
type Persist struct{}

// PermissionTarget is where a permission rule is written.
type PermissionTarget int

const (
	// PermissionProject: <repo_root_or_cwd>/.atuin/permissions.ai.toml.
	PermissionProject PermissionTarget = iota
	// PermissionGlobal: ~/.atuin/permissions.ai.toml.
	PermissionGlobal
)

// WritePermissionRule writes a permanent permission rule to disk.
type WritePermissionRule struct {
	Target      PermissionTarget
	Rule        permissions.Rule
	Disposition permissions.Disposition
}

// CacheSessionGrant caches a session-scoped file permission grant.
type CacheSessionGrant struct{ Path string }

// SaveModelSelection persists the selected model alias to ai.toml.
type SaveModelSelection struct{ Alias string }

// ArchiveSession archives the current session and starts fresh (the state is
// already updated by the FSM).
type ArchiveSession struct{}

// TurnEnded marks a turn that finished cleanly. Not emitted on cancel or
// error.
type TurnEnded struct{}

// TimeoutKind classifies a scheduled timer.
type TimeoutKind int

const (
	// TimeoutConfirmation: dangerous-command dialog auto-dismiss.
	TimeoutConfirmation TimeoutKind = iota
	// TimeoutToolExecution: shell execution timeout.
	TimeoutToolExecution
)

// ScheduleTimeout schedules a timer that fires an event after Duration.
type ScheduleTimeout struct {
	TimeoutID uint64
	Duration  time.Duration
	Kind      TimeoutKind
	// ToolID is set for TimeoutToolExecution.
	ToolID string
}

// ExitAction is what to do when exiting the TUI.
type ExitAction int

const (
	// ExitCancel exits without action.
	ExitCancel ExitAction = iota
	// ExitExecute runs the suggested command.
	ExitExecute
	// ExitInsert inserts the command into the shell without running it.
	ExitInsert
)

// ExitApp exits the application with an action and optional command.
type ExitApp struct {
	Action  ExitAction
	Command string
}

func (StartStream) isEffect()         {}
func (AbortStream) isEffect()         {}
func (CheckPermission) isEffect()     {}
func (ExecuteTool) isEffect()         {}
func (AbortTool) isEffect()           {}
func (LoadSkill) isEffect()           {}
func (FetchModels) isEffect()         {}
func (Persist) isEffect()             {}
func (WritePermissionRule) isEffect() {}
func (CacheSessionGrant) isEffect()   {}
func (SaveModelSelection) isEffect()  {}
func (ArchiveSession) isEffect()      {}
func (TurnEnded) isEffect()           {}
func (ScheduleTimeout) isEffect()     {}
func (ExitApp) isEffect()             {}
