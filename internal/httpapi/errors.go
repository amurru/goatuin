package httpapi

import (
	"errors"

	"github.com/amurru/goatuin/internal/protocol"
)

// ControllerErrorKind discriminates the ported controller error union. It
// mirrors the ChatControllerError variants in http/controller.gleam.
type ControllerErrorKind uint8

const (
	// InvalidSessionID is a client-supplied session_id that is not a UUID.
	InvalidSessionID ControllerErrorKind = iota
	// MissingMessages is an absent, empty, or non-array messages value.
	MissingMessages
	// ConversationTooLarge is the >180k-token pre-stream size gate.
	ConversationTooLarge
	// Disabled is ported from the reference limiter. Unreachable under the
	// open limiter (see OpenLimiter), kept so the taxonomy is complete.
	Disabled
	// UnknownModel is an unresolvable alias or a model with no backend.
	UnknownModel
	// Disconnected is ported from the reference's failed-write path. goatuin
	// sends nothing on a disconnect, so it is unreachable on the wire.
	Disconnected
	// LimitExceeded is a limiter admission failure. Unreachable under the open
	// limiter.
	LimitExceeded
	// DecodeError wraps a messages/params shape failure.
	DecodeError
	// Unknown is the catch-all 500.
	Unknown
)

// ControllerError is the typed controller error union of blueprint 3.4. Model
// carries the unknown-model name, LimitType the limiter noun, and Detail the
// decoder or limiter detail.
type ControllerError struct {
	Kind      ControllerErrorKind
	Model     string
	LimitType string
	Detail    string
}

// Error implements error for logging and errors.As. Describe owns the
// client-visible strings; this exists only so the controller can carry the
// typed value.
func (e ControllerError) Error() string {
	switch e.Kind {
	case InvalidSessionID:
		return "invalid session id"
	case MissingMessages:
		return "missing messages"
	case ConversationTooLarge:
		return "conversation too large"
	case Disabled:
		return "feature disabled"
	case UnknownModel:
		return "unknown model: " + e.Model
	case Disconnected:
		return "client disconnected"
	case LimitExceeded:
		return "limit exceeded: " + e.LimitType
	case DecodeError:
		return "decode error: " + e.Detail
	default:
		return "unknown controller error"
	}
}

// NewInvalidSessionID returns the 400 invalid_request session-id error.
func NewInvalidSessionID() ControllerError {
	return ControllerError{Kind: InvalidSessionID}
}

// NewMissingMessages returns the 400 invalid_request missing-messages error.
func NewMissingMessages() ControllerError {
	return ControllerError{Kind: MissingMessages}
}

// NewConversationTooLarge returns the 400 conversation_too_large error.
func NewConversationTooLarge() ControllerError {
	return ControllerError{Kind: ConversationTooLarge}
}

// NewUnknownModel returns the 400 invalid_request unknown-model error.
func NewUnknownModel(model string) ControllerError {
	return ControllerError{Kind: UnknownModel, Model: model}
}

// NewLimitExceeded returns the 429 rate_limit_exceeded error. limitType is the
// raw limit_type string from the limiter (input_tokens, output_tokens,
// requests, or a passthrough noun).
func NewLimitExceeded(limitType string) ControllerError {
	return ControllerError{Kind: LimitExceeded, LimitType: limitType}
}

// NewDecodeError returns the 400 invalid_request decode error. detail is the
// P0-02 decoder's human-readable reason.
func NewDecodeError(detail string) ControllerError {
	return ControllerError{Kind: DecodeError, Detail: detail}
}

// NewUnknown returns the 500 internal_error catch-all.
func NewUnknown(detail string) ControllerError {
	return ControllerError{Kind: Unknown, Detail: detail}
}

// Describe maps a controller error to the exact ported describe_error table:
// status code, wire error code, and client-visible message (blueprint 3.4).
//
// Two rows are deliberately unreachable from goatuin paths:
//
//   - Disabled (403 feature_disabled) requires the reference limiter's
//     Disabled variant; goatuin's open limiter never returns an error.
//   - Disconnected (499 client_disconnected) is the reference's failed-write
//     path; goatuin aborts silently and writes nothing on a disconnect.
//
// They remain in the table so the taxonomy is complete and a future limiter or
// transport change knows exactly what to plug into. A unit test pins both.
//
// Decode-error wording divergence: the reference renders the structured Gleam
// DecodeError as "expected <expected>, got <found> at path <path>". The P0-02
// decoder (internal/protocol.DecodeError) exposes only a human-readable Reason,
// so the port keeps the stable "Failed to decode request parameters: " prefix
// and appends that reason. P0-02 is intentionally unchanged.
func Describe(err error) (status int, code, message string) {
	var controllerError ControllerError
	if !errors.As(err, &controllerError) {
		var pointer *ControllerError
		if errors.As(err, &pointer) && pointer != nil {
			controllerError = *pointer
		} else {
			return 500, "internal_error", "An unknown error occurred"
		}
	}

	switch controllerError.Kind {
	case InvalidSessionID:
		return 400, "invalid_request", "Invalid session_id format - must be a valid UUID"
	case MissingMessages:
		return 400, "invalid_request", "messages field is required and must be a non-empty array"
	case ConversationTooLarge:
		return 400, "conversation_too_large", "Conversation exceeds maximum allowed size of 180,000 tokens"
	case Disabled:
		return 403, "feature_disabled", "CLI chat is disabled for this account"
	case UnknownModel:
		return 400, "invalid_request", "Model not available on this server: " + controllerError.Model
	case Disconnected:
		return 499, "client_disconnected", "Client disconnected before response could be sent"
	case LimitExceeded:
		// The reference's hosted-limiter path also emits `limit`, `used`, and a
		// `retry-after` header. goatuin's open limiter never produces a typed
		// LimitCheckError today, so this 429 intentionally renders only
		// {"error","message"}. When a hosted limiter lands (P3) add the richer
		// shape here, in one place, rather than at the call site.
		return 429, "rate_limit_exceeded", limitExceededMessage(controllerError.LimitType)
	case DecodeError:
		return 400, "invalid_request", "Failed to decode request parameters: " + controllerError.Detail
	default:
		return 500, "internal_error", "An unknown error occurred"
	}
}

// limitExceededMessage ports limit_exceeded_message/1: CLI limits are enforced
// in credits (billable tokens times the alias multiplier), so the two token
// limit types read as credits while the rest pass through.
func limitExceededMessage(limitType string) string {
	noun := limitType
	switch limitType {
	case "input_tokens":
		noun = "input credit"
	case "output_tokens":
		noun = "output credit"
	case "requests":
		noun = "request"
	}
	return noun + " limit exceeded"
}

// decodeReason extracts the P0-02 reason from a messages decode error. Other
// error values decay to their Error() text so the client still gets a stable
// prefix.
func decodeReason(err error) string {
	var decodeError *protocol.DecodeError
	if errors.As(err, &decodeError) {
		return decodeError.Reason
	}
	return err.Error()
}
