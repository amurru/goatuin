package fsm

import (
	"encoding/json"
	"time"

	"github.com/amurru/goatuin/internal/client/permissions"
)

// ToolKind classifies a wire tool name.
type ToolKind int

const (
	// ToolUnknown is a name no descriptor knows: it is answered with an
	// error result.
	ToolUnknown ToolKind = iota
	// ToolClient is executed by this client.
	ToolClient
	// ToolServer is executed by the server, which streams its result and
	// continues the turn itself.
	ToolServer
)

// ToolRegistry recognizes and parses tool calls. The tools package implements
// it; the FSM only sees this interface.
type ToolRegistry interface {
	// Kind classifies a wire tool name.
	Kind(name string) ToolKind
	// Parse converts a client tool call. An error means the call is
	// malformed or the tool unknown; the FSM answers it with an error result.
	Parse(name string, input json.RawMessage) (ToolCall, error)
}

// ToolCall is the FSM's view of a client-side tool invocation.
type ToolCall interface {
	// Name is the wire name.
	Name() string
	// Capability is the capability the client must have advertised, or "".
	Capability() string
	// RuleName is the permission rule's tool name (e.g. "Shell").
	RuleName() string
	// ResolvedFilePath is the file the call targets, for scoped grants.
	ResolvedFilePath() (string, bool)
	// DisplayTarget is what the permission prompt names for this call: the
	// command, path, query or skill.
	DisplayTarget() string
	// ShellTimeout reports the execution timeout for shell calls.
	ShellTimeout() (time.Duration, bool)
	// MatchesRule reports whether one permission rule names this call.
	MatchesRule(rule permissions.Rule) bool
	// AllCoveredBy reports whether the rule set covers every part of the call.
	AllCoveredBy(rules []permissions.Rule) bool
}

// ToolOutcome is a finished tool's result, as the FSM needs it.
type ToolOutcome interface {
	// FormatForLLM renders the result sent to the server. reason is set when
	// the execution was interrupted.
	FormatForLLM(reason *InterruptReason) string
	// IsError reports whether the tool failed.
	IsError() bool
	// Interrupted reports a user-triggered abort.
	Interrupted() bool
}
