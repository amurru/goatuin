package provider

import (
	"context"

	enginestream "github.com/amurru/goatuin/internal/engine/stream"
	"github.com/amurru/goatuin/internal/protocol"
	"github.com/amurru/goatuin/internal/provider/openaiendpoint"
	"github.com/amurru/goatuin/internal/tools"
)

// Request is the prepared upstream HTTP request. It is an alias, not a new
// type: the Provider seam must expose exactly *http.Request (blueprint 3.3)
// while this package stays net/http-free (blueprint 3.2 confines net/http to
// internal/provider/openaiendpoint and the other HTTP-surface packages). The
// alias itself lives in openaiendpoint, which is allowed to import net/http.
type Request = openaiendpoint.Request

// ChatRequest is the provider-agnostic input for one LLM call. System and
// TurnContext stay separate from Messages because they are per-call framing,
// not conversation history. It mirrors openaiendpoint.ChatRequest; adapters
// translate this boundary type into their own request shape.
type ChatRequest struct {
	System      *string
	Messages    []protocol.Message
	TurnContext *string
	// Tools is nil when the request carries no tool definitions. A non-nil
	// empty slice still emits "tools":[].
	Tools []tools.ToolDefinition
	// Temperature is the per-model sampling temperature, or nil when unset.
	// The reference custom-endpoint adapter stays minimal, but goatuin
	// documents temperature as live, so the resolved config value must reach
	// the upstream request (the hosted OpenRouter path applies the same field).
	Temperature *float64
	// MaxTokens is the per-model completion cap, or nil when unset. It maps to
	// the chat-completions "max_completion_tokens" body field, matching the
	// hosted path; SECURITY.md relies on it as the operator's memory ceiling.
	MaxTokens *int
}

// StreamDecoder decodes one upstream stream into engine adapter events. A
// fresh decoder is required per stream because decoders hold partial-frame and
// open-tool-call state.
type StreamDecoder interface {
	// Push feeds one transport chunk and returns the adapter events it
	// completes in stream order.
	Push(chunk []byte) ([]enginestream.AdapterEvent, error)
}

// Provider adapts goatuin's internal chat requests to one upstream protocol.
// It is the seam the engine driver consumes; nothing below it knows which
// protocol is upstream.
type Provider interface {
	// PrepareRequest builds the upstream HTTP request for one LLM call. It
	// never emits client-visible errors: failures are returned for the driver
	// to classify (see engine/stream.TransportFailed).
	PrepareRequest(ctx context.Context, req ChatRequest) (*Request, error)
	// NewStreamDecoder returns a fresh incremental decoder for one upstream
	// SSE stream.
	NewStreamDecoder() StreamDecoder
	// Model returns the provider model ID, for logs and metrics.
	Model() string
	// Name returns "chat_completions" or "responses".
	Name() string
}
