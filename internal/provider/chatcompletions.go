package provider

import (
	"context"

	streamdecoder "github.com/amurru/goatuin/internal/provider/openaicompat/stream"
	"github.com/amurru/goatuin/internal/provider/openaiendpoint"
)

// NameChatCompletions is the Provider.Name value for OpenAI-compatible
// chat-completions upstreams.
const NameChatCompletions = "chat_completions"

// ChatCompletions is the Provider for OpenAI-compatible /chat/completions
// endpoints. It composes the existing P0 pieces: request assembly and message
// projection live in openaiendpoint/openaicompat, and stream decoding lives in
// openaicompat/stream. This type only wires them behind the Provider seam.
type ChatCompletions struct {
	options openaiendpoint.Options
}

// NewChatCompletions builds a chat-completions Provider from validated endpoint
// options. The options are immutable once built, matching the config snapshot
// they come from.
func NewChatCompletions(options openaiendpoint.Options) *ChatCompletions {
	return &ChatCompletions{options: options}
}

var _ Provider = (*ChatCompletions)(nil)

// PrepareRequest assembles the upstream request. The translation from the
// provider-agnostic ChatRequest to openaiendpoint's identical shape keeps the
// seam independent of any one adapter's package.
func (p *ChatCompletions) PrepareRequest(ctx context.Context, req ChatRequest) (*Request, error) {
	return p.options.PrepareRequest(ctx, openaiendpoint.ChatRequest{
		System:      req.System,
		Messages:    req.Messages,
		TurnContext: req.TurnContext,
		Tools:       req.Tools,
		Temperature: req.Temperature,
		MaxTokens:   req.MaxTokens,
	})
}

// NewStreamDecoder returns a fresh chat-completions SSE decoder.
func (p *ChatCompletions) NewStreamDecoder() StreamDecoder {
	return streamdecoder.New()
}

// Model returns the provider model ID sent on the wire.
func (p *ChatCompletions) Model() string {
	return p.options.Model
}

// Name returns the adapter name for logs and metrics.
func (p *ChatCompletions) Name() string {
	return NameChatCompletions
}

// Compile-time proof that the decoder satisfies the seam without an adapter
// wrapper.
var _ StreamDecoder = (*streamdecoder.Decoder)(nil)
