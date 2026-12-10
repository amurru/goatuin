package instance

import (
	"errors"
	"time"

	"github.com/amurru/goatuin/internal/domain/usage"
)

// ---------------------------------------------------------------------
// Limiter port
// ---------------------------------------------------------------------

// ChargeTargetKind discriminates what a turn is charged to.
type ChargeTargetKind uint8

const (
	// ChargeTargetUser charges an individual user. The standalone
	// deployment always uses this target.
	ChargeTargetUser ChargeTargetKind = iota
	// ChargeTargetOrg charges an organisation (hosted deployments only).
	ChargeTargetOrg
)

// ChargeTarget is who a turn is charged to.
type ChargeTarget struct {
	Kind ChargeTargetKind
	ID   string
}

// CreditsSnapshot is the period credit totals for a charge target. It is
// unused under the open limiter, which returns no snapshot; the fields mirror
// the reference shape so a future hosted limiter can implement the port.
type CreditsSnapshot struct {
	Period        string
	ResetsAt      string
	RequestsUsed  int
	RequestsLimit int
	InputUsed     int
	InputLimit    int
	OutputUsed    int
	OutputLimit   int
}

// LimitCheckError is a typed admission failure. It is unreachable under the
// open limiter but keeps the port usable for hosted deployments.
type LimitCheckError struct {
	Detail string
}

// Error implements error.
func (e LimitCheckError) Error() string { return e.Detail }

// Limiter is admission control for a turn. Check runs before anything
// streams; Credits builds the usage snapshot for the done event (nil omits
// the credits object, which released clients tolerate).
type Limiter struct {
	Check   func(userID string) (ChargeTarget, error)
	Credits func(target ChargeTarget) *CreditsSnapshot
}

// OpenLimiter never limits: every user is their own unlimited charge target
// and no credits snapshot exists. It mirrors instance.open_limiter in the
// reference.
func OpenLimiter() Limiter {
	return Limiter{
		Check: func(userID string) (ChargeTarget, error) {
			return ChargeTarget{Kind: ChargeTargetUser, ID: userID}, nil
		},
		Credits: func(ChargeTarget) *CreditsSnapshot {
			return nil
		},
	}
}

// ---------------------------------------------------------------------
// Tool-result store port
// ---------------------------------------------------------------------

// StoredToolResult is one server-tool result offered for persistence.
type StoredToolResult struct {
	UserID    string
	ToolUseID string
	ToolName  string
	Content   string
	IsError   bool
}

// ToolResultStore persists server-tool results. A failed Store makes the
// result stream inline to the client instead - the conversation always
// continues. Fetch hydrates remote references on replay; a miss degrades to a
// placeholder.
type ToolResultStore struct {
	Store func(result StoredToolResult) error
	Fetch func(userID, toolUseID string) (string, bool)
}

// ErrResultNotStored is the inline store's decline. It is a sentinel so a
// caller (or a test) can distinguish "stream inline" from a real storage
// failure; the engine never surfaces either to the client.
var ErrResultNotStored = errors.New("instance: tool result not stored")

// InlineToolResults persists nothing: every result streams inline and remote
// references never resolve. It mirrors instance.inline_tool_results.
func InlineToolResults() ToolResultStore {
	return ToolResultStore{
		Store: func(StoredToolResult) error { return ErrResultNotStored },
		Fetch: func(string, string) (string, bool) { return "", false },
	}
}

// ---------------------------------------------------------------------
// Recorder port (the inspector seam, blueprint 3.11)
// ---------------------------------------------------------------------

// DefaultFrameRingSize bounds one request's frame timeline in every
// TurnRecorder implementation. The in-memory ring and the persistence leg must
// agree on it: a smaller persistence bound would silently drop frames the ring
// still shows (and the terminal done/error frame with them).
const DefaultFrameRingSize = 1024

// RequestEvent is emitted once per request, after model resolution and before
// the stream starts.
type RequestEvent struct {
	TraceID       string
	SessionID     string
	InvocationID  string
	ModelAlias    string
	ModelID       string
	Protocol      string
	ClientVersion string
	// Route labels the surface that produced the turn (CLI chat or the admin
	// playground). It is a bounded enum, never a raw request path.
	Route        string
	PromptSHA256 string
	StartedAt    time.Time
	// RequestPayload is the captured raw chat request body, bounded to
	// inspector.max_payload_bytes by its producer. It is empty when payload
	// capture is off or the surface has no raw JSON body (the playground).
	// Recorder implementations that persist it are responsible for DEV-4
	// redaction; producers must not redact it themselves.
	RequestPayload string
}

// FrameEvent is emitted once per loop dispatch command, including sends muted
// by a client disconnect (Delivered false).
type FrameEvent struct {
	At        time.Time
	Type      string
	Payload   string
	Delivered bool
}

// LlmCallEvent is emitted once per completed (or failed) LLM call.
type LlmCallEvent struct {
	Iteration   int
	Model       string
	TTFTms      *int
	DurationMs  int
	Usage       usage.Usage
	NoUsageData bool
}

// ServerToolEvent is emitted once per completed server tool.
type ServerToolEvent struct {
	Name       string
	DurationMs int
	IsError    bool
}

// OutcomeEvent is emitted exactly once, last.
type OutcomeEvent struct {
	Outcome     string
	ErrorCode   string
	ErrorDetail string
	DurationMs  int
	LlmCalls    int
	Usage       usage.Usage
}

// TurnRecorder is the inspector seam. Every call is best-effort and
// non-blocking: implementations buffer and drain asynchronously, and a
// recorder panic or failure must never delay or fail the turn.
//
// Implementations MUST be safe for concurrent calls. The controller wraps each
// request in its own buffered recorder that drains on that request's goroutine,
// so one shared inspector recorder receives calls from several concurrent
// request drains. A shared implementation must serialize internally (a mutex,
// a channel, or its own worker); NullRecorder is trivially safe.
type TurnRecorder interface {
	RequestReceived(RequestEvent)
	Frame(FrameEvent)
	LlmCall(LlmCallEvent)
	ServerTool(ServerToolEvent)
	Outcome(OutcomeEvent)
}

// NullRecorder records nothing. It is the default route for the standalone
// deployment; the inspector replaces it.
type NullRecorder struct{}

// RequestReceived implements TurnRecorder.
func (NullRecorder) RequestReceived(RequestEvent) {}

// Frame implements TurnRecorder.
func (NullRecorder) Frame(FrameEvent) {}

// LlmCall implements TurnRecorder.
func (NullRecorder) LlmCall(LlmCallEvent) {}

// ServerTool implements TurnRecorder.
func (NullRecorder) ServerTool(ServerToolEvent) {}

// Outcome implements TurnRecorder.
func (NullRecorder) Outcome(OutcomeEvent) {}

// ---------------------------------------------------------------------
// Observer port
// ---------------------------------------------------------------------

// Observer is the operational observability port (TTFT, throughput, failure
// metrics). observability.Logger implements it; the default is a no-op so the
// pure engine never requires a logger.
type Observer interface {
	LlmCallStarted(iteration int, model string)
	LlmFirstToken(iteration int, ttft time.Duration)
	LlmCallCompleted(iteration int, duration time.Duration, ttft *time.Duration, outputTokens int)
	LlmCallFailed(iteration int, errorType, detail string, duration time.Duration)
	ServerToolCompleted(name string, duration time.Duration, isError bool)
	TurnCompleted(outcome string, llmCalls int, duration time.Duration, accrued usage.Usage)
	NoUsageData()
}

// NullObserver discards every observation.
type NullObserver struct{}

// LlmCallStarted implements Observer.
func (NullObserver) LlmCallStarted(int, string) {}

// LlmFirstToken implements Observer.
func (NullObserver) LlmFirstToken(int, time.Duration) {}

// LlmCallCompleted implements Observer.
func (NullObserver) LlmCallCompleted(int, time.Duration, *time.Duration, int) {}

// LlmCallFailed implements Observer.
func (NullObserver) LlmCallFailed(int, string, string, time.Duration) {}

// ServerToolCompleted implements Observer.
func (NullObserver) ServerToolCompleted(string, time.Duration, bool) {}

// TurnCompleted implements Observer.
func (NullObserver) TurnCompleted(string, int, time.Duration, usage.Usage) {}

// NoUsageData implements Observer.
func (NullObserver) NoUsageData() {}
