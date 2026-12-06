package httpapi

import (
	"errors"
	"testing"

	"github.com/amurru/goatuin/internal/instance"
	"github.com/amurru/goatuin/internal/protocol"
)

// TestDescribeErrorTable pins every ported describe_error row, including the
// two rows goatuin cannot reach on the wire (Disabled and Disconnected).
func TestDescribeErrorTable(t *testing.T) {
	tests := []struct {
		name        string
		err         error
		wantStatus  int
		wantCode    string
		wantMessage string
	}{
		{
			name:        "invalid session id",
			err:         NewInvalidSessionID(),
			wantStatus:  400,
			wantCode:    "invalid_request",
			wantMessage: "Invalid session_id format - must be a valid UUID",
		},
		{
			name:        "missing messages",
			err:         NewMissingMessages(),
			wantStatus:  400,
			wantCode:    "invalid_request",
			wantMessage: "messages field is required and must be a non-empty array",
		},
		{
			name:        "conversation too large",
			err:         NewConversationTooLarge(),
			wantStatus:  400,
			wantCode:    "conversation_too_large",
			wantMessage: "Conversation exceeds maximum allowed size of 180,000 tokens",
		},
		{
			name:        "disabled",
			err:         ControllerError{Kind: Disabled},
			wantStatus:  403,
			wantCode:    "feature_disabled",
			wantMessage: "CLI chat is disabled for this account",
		},
		{
			name:        "unknown model",
			err:         NewUnknownModel("max"),
			wantStatus:  400,
			wantCode:    "invalid_request",
			wantMessage: "Model not available on this server: max",
		},
		{
			name:        "disconnected",
			err:         ControllerError{Kind: Disconnected},
			wantStatus:  499,
			wantCode:    "client_disconnected",
			wantMessage: "Client disconnected before response could be sent",
		},
		{
			name:        "limit exceeded input credit",
			err:         NewLimitExceeded("input_tokens"),
			wantStatus:  429,
			wantCode:    "rate_limit_exceeded",
			wantMessage: "input credit limit exceeded",
		},
		{
			name:        "limit exceeded output credit",
			err:         NewLimitExceeded("output_tokens"),
			wantStatus:  429,
			wantCode:    "rate_limit_exceeded",
			wantMessage: "output credit limit exceeded",
		},
		{
			name:        "limit exceeded requests",
			err:         NewLimitExceeded("requests"),
			wantStatus:  429,
			wantCode:    "rate_limit_exceeded",
			wantMessage: "request limit exceeded",
		},
		{
			name:        "limit exceeded passthrough",
			err:         NewLimitExceeded("custom_noun"),
			wantStatus:  429,
			wantCode:    "rate_limit_exceeded",
			wantMessage: "custom_noun limit exceeded",
		},
		{
			name:        "decode error",
			err:         NewDecodeError("messages must be a list"),
			wantStatus:  400,
			wantCode:    "invalid_request",
			wantMessage: "Failed to decode request parameters: messages must be a list",
		},
		{
			name:        "unknown",
			err:         NewUnknown("boom"),
			wantStatus:  500,
			wantCode:    "internal_error",
			wantMessage: "An unknown error occurred",
		},
		{
			name:        "non-controller error decays to unknown",
			err:         errors.New("not a controller error"),
			wantStatus:  500,
			wantCode:    "internal_error",
			wantMessage: "An unknown error occurred",
		},
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			status, code, message := Describe(testCase.err)
			if status != testCase.wantStatus || code != testCase.wantCode || message != testCase.wantMessage {
				t.Fatalf("Describe() = (%d, %q, %q), want (%d, %q, %q)",
					status, code, message,
					testCase.wantStatus, testCase.wantCode, testCase.wantMessage)
			}
		})
	}
}

// TestOpenLimiterCannotProduceDisabled pins the reason Disabled is unreachable:
// the open limiter never returns an error, so the controller never maps a
// limiter failure to feature_disabled.
func TestOpenLimiterCannotProduceDisabled(t *testing.T) {
	if _, err := instance.OpenLimiter().Check("standalone"); err != nil {
		t.Fatalf("OpenLimiter().Check() error = %v, want nil; Disabled must stay unreachable", err)
	}
}

// TestDecodeReasonUsesProtocolReason pins the documented wording divergence:
// the Go decoder supplies a human-readable reason rather than the reference's
// expected/found/path triple.
func TestDecodeReasonUsesProtocolReason(t *testing.T) {
	err := &protocol.DecodeError{Reason: "messages must be a list"}
	if got := decodeReason(err); got != "messages must be a list" {
		t.Fatalf("decodeReason() = %q, want the P0-02 reason", got)
	}
}
