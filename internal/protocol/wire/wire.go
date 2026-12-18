// Package wire is the JSON payload vocabulary shared by the goatuin server and
// the atuin-ai client.
//
// The server's SSE encoder (internal/httpapi/sse) writes these payloads and
// the client's stream decoder (internal/client/aiclient) reads them, so a
// field rename cannot silently drift between the two halves. It is pure data
// with no imports beyond encoding/json, so it stays a protocol leaf (ADR 0003,
// decision D27): the encoder still lives at the HTTP surface because it maps
// engine/turn types.
package wire

// SSE event names of the atuin-ai-core v0.4.0 client contract.
const (
	EventText       = "text"
	EventToolCall   = "tool_call"
	EventToolResult = "tool_result"
	EventStatus     = "status"
	EventDone       = "done"
	EventError      = "error"
)

// Text is a text delta.
type Text struct {
	Content string `json:"content"`
}

// Status is a processing status indicator.
type Status struct {
	State string `json:"state"`
}

// ToolCall is a tool invocation sent to the client. Input keeps the server's
// JSON value verbatim (it is the model's arguments object, after the
// suggest_command safety scan).
type ToolCall struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Input any    `json:"input"`
}

// ToolResult is a server-side tool result delivered inline. Remote and
// ContentLength appear only when a result-store deployment sends them; the
// standalone server always declines, so its output carries neither key.
type ToolResult struct {
	ToolUseID     string `json:"tool_use_id"`
	Content       string `json:"content"`
	IsError       bool   `json:"is_error"`
	Remote        bool   `json:"remote,omitempty"`
	ContentLength *int   `json:"content_length,omitempty"`
}

// Done is the terminal frame the client reads: it carries the server-assigned
// session ID. The server's payload also carries usage, which the client
// ignores.
type Done struct {
	SessionID string `json:"session_id"`
}

// Error is the terminal error frame.
type Error struct {
	Message string `json:"message"`
	Code    string `json:"code"`
}

// ModelInfo is one entry of the models catalog. Field order is the wire
// contract: alias, name, description (decision D7).
type ModelInfo struct {
	Alias       string `json:"alias"`
	Name        string `json:"name"`
	Description string `json:"description"`
}

// ModelList is the GET /api/cli/models body. Field order is the wire
// contract: models, then default (decision D7).
type ModelList struct {
	Models  []ModelInfo `json:"models"`
	Default string      `json:"default"`
}
