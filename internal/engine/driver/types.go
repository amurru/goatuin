package driver

// This file defines the controller-to-driver seam only. The goroutine turn
// engine itself lands in P1-06; these types are the stable boundary the
// controller (P1-05) builds and the driver consumes. P1-06 may extend them
// additively, but should not need to change their shape.

import (
	"context"
	"time"

	"github.com/amurru/goatuin/internal/domain/usage"
	"github.com/amurru/goatuin/internal/engine/loop"
	"github.com/amurru/goatuin/internal/engine/turn"
	"github.com/amurru/goatuin/internal/instance"
	"github.com/amurru/goatuin/internal/protocol"
	"github.com/amurru/goatuin/internal/provider"
	"github.com/amurru/goatuin/internal/tools"
)

// Context is the per-turn input the controller passes to the runner. It carries
// everything the driver needs to make LLM calls and execute server tools; the
// controller has already resolved the model, built the prompts, hydrated remote
// tool results, and selected the tool list.
type Context struct {
	// SessionID is the resolved session identifier (client-supplied or a new
	// UUIDv7).
	SessionID string
	// Provider is the backend that serves the resolved model.
	Provider provider.Provider
	// System is the system prompt, built once per request and byte-identical
	// across every loop iteration (the prompt-cache prefix).
	System *string
	// Messages is the hydrated client transcript.
	Messages []protocol.Message
	// TurnContext is the per-turn context block appended to every LLM call.
	TurnContext *string
	// Tools is the tool list for the turn.
	Tools []tools.ToolDefinition
	// IsServerTool reports which tool names this server executes itself.
	IsServerTool func(string) bool
	// ExecuteTool runs one server tool. The context bounds the execution; an
	// error becomes an error tool result, never a failed turn.
	ExecuteTool func(context.Context, turn.ToolCall) turn.ToolResult
	// StoreToolResult persists a server-tool result. A failure streams the
	// result inline instead and never fails the turn.
	StoreToolResult func(turn.ToolResult) error
	// Recorder receives the per-request inspector events. The controller
	// supplies its fault-isolated wrapper, so the driver may call it directly.
	Recorder instance.TurnRecorder
	// Observer receives operational observations (TTFT, throughput,
	// failures). It is best-effort and fault-isolated by the driver.
	Observer instance.Observer
	// UsageProvider optionally overrides the usage-normalization convention
	// the stream FSM applies to this turn's reports. Nil selects the
	// OpenAI-compatible convention, which every P1 chat-completions backend
	// (OpenRouter, Fireworks, self-hosted) uses. Added by P1-06; existing
	// callers may leave it unset.
	UsageProvider *usage.Provider
	// TimeoutSeconds is this turn's per-attempt upstream deadline in seconds
	// (blueprint 3.4/P1-08). Zero or negative selects the driver default
	// (300s). It is per attempt, not per call: with the default retry budget
	// the worst case is (retries + 1) attempts plus backoff.
	TimeoutSeconds int
	// Retries is this turn's pre-stream retry budget - retries after the
	// first attempt, so a budget of 2 means up to 3 attempts. Nil selects the
	// driver default (2); a non-nil zero disables retries. Only connection
	// errors and pre-stream 429/5xx are retried.
	Retries *int
	// Temperature is the resolved per-model sampling temperature forwarded to
	// the upstream request, or nil when the model did not set one.
	Temperature *float64
	// MaxTokens is the resolved per-model completion cap forwarded to the
	// upstream request, or nil when the model did not set one.
	MaxTokens *int
	// AttemptLog, when non-nil, receives one AttemptEvent per pre-stream
	// upstream attempt for this turn (each retriable and the final one). It
	// overrides the Driver-level WithAttemptLog hook. The hook is best-effort:
	// a panic or a slow callback never fails or delays the turn.
	AttemptLog func(AttemptEvent)
	// KeepaliveSeconds is the resolved keepalive cadence for this turn. Zero
	// keeps the Driver-level default; the controller fills it from the
	// captured config so a reload changes the cadence without a restart
	// (D22).
	KeepaliveSeconds int
}

// AttemptEvent describes one pre-stream upstream attempt outcome. Attempt is
// 1-based within the iteration. Status is the short class/detail already
// computed for the attempt (for example "HTTP 503 Service Unavailable" or a
// transport error) and never includes a response body. Retriable reports
// whether the retry policy would allow another attempt.
type AttemptEvent struct {
	Iteration int
	Attempt   int
	Status    string
	Retriable bool
}

// Outcome is the terminal result of one turn, in the vocabulary the inspector
// records. Outcome is one of success, paused, failed, cancelled,
// credit_exhausted, or max_tool_iterations (blueprint 3.11).
type Outcome struct {
	Outcome     string
	ErrorCode   string
	ErrorDetail string
	LLMCalls    int
	Usage       usage.Usage
	Duration    time.Duration
	// Responses is the loop's accumulated model output, for the recorder and
	// the future inspector. P1-06 fills it from loop.State.Responses.
	Responses loop.Responses
}

// EventSink is the driver's wire-write and host-effect surface (blueprint 3.3).
// The controller supplies an SSE implementation; tests supply scripted fakes.
// Every method is best-effort: a failed write must not fail the turn, and the
// implementation tracks client liveness itself.
type EventSink interface {
	SendText(string)
	SendToolCall(turn.ToolCall)
	SendToolResults([]turn.ToolResult)
	SendStatus(string)
	SendDone(usage.Usage)
	SendError(message, code string)
	HostEffect(HostEvent)
}

// FrameRecordingSink is an optional EventSink extension. A sink that records
// one FrameEvent per delivered wire write itself (the httpapi SSE sink does)
// implements this marker, and the driver then records only the wire commands a
// disconnect muted. Without the marker the driver records every command, so a
// bare test sink still gets a complete timeline. Exactly one Frame per dispatch
// command is the invariant either way.
type FrameRecordingSink interface {
	RecordsFrames()
}

// DisconnectReportingSink is an optional EventSink extension: a sink reports
// whether one of its writes has failed. The driver mutes later sends and tells
// the loop once, exactly as it does when the request context ends. Sinks that
// do not implement it rely on the request context for liveness.
type DisconnectReportingSink interface {
	Disconnected() bool
}

// HostEvent is a host-facing side effect (trace, inspect, metrics). The driver
// emits these even when the client is gone; unlike wire writes they are not
// part of the SSE frame stream.
type HostEvent struct {
	Kind    string
	Payload any
}

// Runner executes one turn. The driver implementation is P1-06; the controller
// depends only on this interface so tests can script a runner.
type Runner interface {
	Run(ctx context.Context, in Context, sink EventSink) Outcome
}
