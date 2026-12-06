package responses

import (
	"context"
	"log/slog"

	"github.com/amurru/goatuin/internal/provider"
)

// NameResponses is the Provider.Name value for OpenAI /v1/responses
// upstreams.
const NameResponses = "responses"

// Provider is the provider.Provider adapter for the Responses API. It composes
// the validated endpoint options with the request conversion in prepare.go,
// and wires the P2-02 stream decoder.
type Provider struct {
	options Options
	logger  *slog.Logger
}

// NewProvider builds a Responses Provider from validated endpoint options. The
// options are immutable once built, matching the config snapshot they come
// from. The decoder logs through slog.Default; use NewProviderWithLogger to
// route its warnings through the operator logger.
func NewProvider(options Options) *Provider {
	return NewProviderWithLogger(options, nil)
}

// NewProviderWithLogger is NewProvider with an explicit slog logger, used by
// the composition root to route the response.incomplete warning through the
// operator's structured, redacting logger. Passing nil falls back to
// slog.Default.
func NewProviderWithLogger(options Options, logger *slog.Logger) *Provider {
	return &Provider{options: options, logger: logger}
}

var _ provider.Provider = (*Provider)(nil)

// PrepareRequest assembles the upstream /v1/responses request from the
// provider-agnostic chat request.
func (p *Provider) PrepareRequest(ctx context.Context, req provider.ChatRequest) (*provider.Request, error) {
	return p.options.PrepareRequest(ctx, ChatRequest{
		System:      req.System,
		Messages:    req.Messages,
		TurnContext: req.TurnContext,
		Tools:       req.Tools,
		Temperature: req.Temperature,
		MaxTokens:   req.MaxTokens,
	})
}

// NewStreamDecoder returns a fresh incremental decoder for one upstream SSE
// stream. It delegates to the P2-02 decoder; a fresh instance is required per
// stream because it holds partial-frame and open-tool-call state.
func (p *Provider) NewStreamDecoder() provider.StreamDecoder {
	return NewWithLogger(p.logger)
}

// Model returns the provider model ID sent on the wire.
func (p *Provider) Model() string {
	return p.options.Model
}

// Name returns the adapter name for logs and metrics.
func (p *Provider) Name() string {
	return NameResponses
}
