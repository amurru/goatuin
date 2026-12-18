package fsm

// Tool lifecycle management within the FSM.
//
// Each tool call goes through an independent lifecycle. The ToolManager tracks
// all tools in the current turn and provides the "all resolved" check that
// gates turn completion.
//
// Ports upstream client/src/fsm/tools.rs.

// InterruptKind is why a tool execution was interrupted.
type InterruptKind int

const (
	// InterruptUser: the user pressed Ctrl+C or Esc during execution.
	InterruptUser InterruptKind = iota
	// InterruptTimeout: the model-specified execution timeout expired.
	InterruptTimeout
)

// InterruptReason explains an interrupted execution.
type InterruptReason struct {
	Kind InterruptKind
	// TimeoutSeconds is the shell timeout, for InterruptTimeout.
	TimeoutSeconds uint64
}

// ToolState is the per-tool lifecycle state.
type ToolState int

const (
	// ToolCheckingPermission: the permission resolver is running.
	ToolCheckingPermission ToolState = iota
	// ToolAwaitingPermission: waiting for the user's decision.
	ToolAwaitingPermission
	// ToolExecuting: actively executing.
	ToolExecuting
	// ToolCompleted: execution finished; the result is in the conversation.
	ToolCompleted
	// ToolDenied: the user or a rule denied it; an error result is in the
	// conversation.
	ToolDenied
)

// ShellPreview is live shell output for rendering.
type ShellPreview struct {
	Lines       []string
	ExitCode    *int
	Interrupted *InterruptReason
}

// Preview is cached render data for a tool. Shell is the only variant the FSM
// inspects; Other carries an edit diff or write preview for the TUI.
type Preview struct {
	Shell *ShellPreview
	Other any
}

// TrackedTool is a tool call with its lifecycle state.
type TrackedTool struct {
	ID    string
	Tool  ToolCall
	State ToolState
	// Preview is cached render data, populated during or after execution.
	Preview *Preview
	// InterruptReason is set when the FSM emits AbortTool, so the done event
	// can distinguish a user interrupt from a timeout.
	InterruptReason *InterruptReason
}

// IsResolved reports a terminal state.
func (t *TrackedTool) IsResolved() bool {
	return t.State == ToolCompleted || t.State == ToolDenied
}

// ToolManager manages tool call lifecycles for a session.
type ToolManager struct {
	tools []*TrackedTool
}

// NewToolManager builds an empty manager.
func NewToolManager() *ToolManager {
	return &ToolManager{}
}

// Insert adds a tool in CheckingPermission state.
func (m *ToolManager) Insert(id string, tool ToolCall) {
	m.tools = append(m.tools, &TrackedTool{ID: id, Tool: tool, State: ToolCheckingPermission})
}

// Get looks a tool up by ID.
func (m *ToolManager) Get(id string) (*TrackedTool, bool) {
	for _, tracked := range m.tools {
		if tracked.ID == id {
			return tracked, true
		}
	}
	return nil, false
}

// AllResolved reports whether every ID in the set is terminal. It is true for
// an empty set. IDs with no tracker entry count as resolved: those calls were
// answered synchronously at receipt (unknown tool, missing capability) and
// never entered the lifecycle.
func (m *ToolManager) AllResolved(ids []string) bool {
	for _, id := range ids {
		if tracked, ok := m.Get(id); ok && !tracked.IsResolved() {
			return false
		}
	}
	return true
}

// AwaitingPermission returns the first tool awaiting the user's decision.
func (m *ToolManager) AwaitingPermission() *TrackedTool {
	for _, tracked := range m.tools {
		if tracked.State == ToolAwaitingPermission {
			return tracked
		}
	}
	return nil
}

// PendingIDs returns the IDs of all non-terminal tools.
func (m *ToolManager) PendingIDs() []string {
	var ids []string
	for _, tracked := range m.tools {
		if !tracked.IsResolved() {
			ids = append(ids, tracked.ID)
		}
	}
	return ids
}

// ExecutingIDs returns the IDs of tools currently executing.
func (m *ToolManager) ExecutingIDs() []string {
	var ids []string
	for _, tracked := range m.tools {
		if tracked.State == ToolExecuting {
			ids = append(ids, tracked.ID)
		}
	}
	return ids
}

// All returns every tracked tool, oldest first.
func (m *ToolManager) All() []*TrackedTool {
	return m.tools
}
