package stream

import (
	"fmt"
	"strings"
)

// ProviderError is a provider/stream failure. The detail fields carry
// operator-facing context (provider error messages, structural decode
// failures) for logs and recorded failures. They never reach the client:
// the loop keeps client messages generic. They never carry user content -
// provider messages are provider-generated, and decode failures render field
// paths and expected types only.
type ProviderError interface {
	isProviderError()
}

// RateLimited reports a provider 429 rate limit.
type RateLimited struct {
	Detail *string
}

func (RateLimited) isProviderError() {}

// Unavailable reports a provider 5xx / service outage.
type Unavailable struct {
	Detail *string
}

func (Unavailable) isProviderError() {}

// GenerationFailed reports the model failed to produce a response.
type GenerationFailed struct {
	Detail *string
}

func (GenerationFailed) isProviderError() {}

// StreamProcessingFailed reports a structural failure in the provider stream.
type StreamProcessingFailed struct {
	Detail *string
}

func (StreamProcessingFailed) isProviderError() {}

// StreamCrashed reports that the driver itself broke.
type StreamCrashed struct{}

func (StreamCrashed) isProviderError() {}

// TransportFailed reports that the HTTP transport failed before or during the
// stream - a non-2xx response, a connect failure, or an inactivity cutoff.
// Detail is operator-facing (e.g. "HTTP 404 Not Found: model ... not found",
// which may include a provider response body snippet) and rides into the
// recorded failure.
type TransportFailed struct {
	Detail string
}

func (TransportFailed) isProviderError() {}

// InvalidToolInput reports accumulated tool arguments that are not valid JSON.
type InvalidToolInput struct {
	ToolID    string
	InputJSON string
}

func (InvalidToolInput) isProviderError() {}

// Detail returns the operator-facing detail an error carries, for logs and
// recorded failures. StreamCrashed has none - it means the driver itself
// broke.
func Detail(err ProviderError) (string, bool) {
	switch e := err.(type) {
	case RateLimited:
		return optional(e.Detail)
	case Unavailable:
		return optional(e.Detail)
	case GenerationFailed:
		return optional(e.Detail)
	case StreamProcessingFailed:
		return optional(e.Detail)
	case StreamCrashed:
		return "", false
	case TransportFailed:
		return e.Detail, true
	case InvalidToolInput:
		return fmt.Sprintf(
			"malformed tool-call input for %s (%d bytes)",
			e.ToolID,
			len(e.InputJSON),
		), true
	default:
		return "", false
	}
}

// Classify maps an error to the client-visible (code, error_type) pair. It is
// shared between the loop (client error events, recorded failures) and
// observability, so a failure measures the same way it records.
func Classify(err ProviderError) (code string, errorType string) {
	switch e := err.(type) {
	case RateLimited:
		return "llm_rate_limit", "llm_rate_limit"
	case Unavailable:
		return "llm_unavailable", "llm_unavailable"
	case GenerationFailed:
		return "generation_failed", "generation_failed"
	case StreamProcessingFailed:
		return "generation_failed", "generation_failed"
	case InvalidToolInput:
		return "generation_failed", "generation_failed"
	case StreamCrashed:
		return "internal_error", "internal_error"
	case TransportFailed:
		return classifyTransport(e.Detail)
	default:
		return "internal_error", "internal_error"
	}
}

// classifyTransport recovers the HTTP status class from the transport
// error string. Pre-stream non-2xx responses arrive as
// "HTTP <status> <phrase>: <body snippet>"; a provider 429/5xx classifies
// like its mid-stream equivalent.
func classifyTransport(detail string) (string, string) {
	switch {
	case strings.HasPrefix(detail, "HTTP 429"):
		return "llm_rate_limit", "llm_rate_limit"
	case strings.HasPrefix(detail, "HTTP 5"):
		return "llm_unavailable", "llm_unavailable"
	default:
		return "upstream_error", "upstream_error"
	}
}

func optional(value *string) (string, bool) {
	if value == nil {
		return "", false
	}
	return *value, true
}
