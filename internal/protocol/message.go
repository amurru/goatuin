package protocol

// Role is the author of a chat message. Only the two roles the CLI wire
// contract accepts are represented.
type Role string

const (
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
)

// Content is either a plain string (Text) or a list of content blocks
// (Blocks). It mirrors the Gleam `Content` union.
type Content interface {
	isContent()
}

// Text is plain string content.
type Text string

func (Text) isContent() {}

// Blocks is a list of content blocks.
type Blocks []Block

func (Blocks) isContent() {}

// Block is one entry of a Blocks content list. It mirrors the Gleam `Block`
// union: TextBlock, ToolUse, or ToolResult.
type Block interface {
	isBlock()
}

// TextBlock is a text block inside structured content.
type TextBlock string

func (TextBlock) isBlock() {}

// ToolUse is an assistant tool call. Input is the arbitrary, per-tool JSON
// value sent by the provider or client.
type ToolUse struct {
	ID    string
	Name  string
	Input any
}

func (ToolUse) isBlock() {}

// ToolResult is a tool result supplied by the client. The body is either
// inline content or a remote reference that is hydrated later.
type ToolResult struct {
	ToolUseID string
	Body      ToolResultBody
	IsError   bool
}

func (ToolResult) isBlock() {}

// ToolResultBody is either Inline content or a Remote reference.
type ToolResultBody interface {
	isToolResultBody()
}

// Inline is result content sent inline by the client.
type Inline string

func (Inline) isToolResultBody() {}

// Remote is a result stored server-side. ContentLength is the client's
// declared size when it sent one.
type Remote struct {
	ContentLength *int
}

func (Remote) isToolResultBody() {}

// Message is one chat message in the normalized representation: legacy
// top-level tool_calls have already been folded into Blocks by the decoder.
type Message struct {
	Role    Role
	Content Content
}
