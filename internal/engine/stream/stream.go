// Package stream ports the provider-adapter contract and stream assembly for
// CLI chat.
//
// Provider adapters are allowed to be provider-specific at the HTTP and wire
// parsing layer. The seam into the CLI chat lifecycle is this package's
// fine-grained event vocabulary: enough normalization for the lifecycle FSM
// to react to text, tool calls, usage, and failures as they happen, without
// collapsing the stream into a completed assistant message too early.
//
// It mirrors src/atuin_ai_core/engine/stream.gleam @ v0.4.0 and does no I/O.
package stream

import (
	"encoding/json"
	"errors"
	"io"
	"strconv"
	"strings"

	"github.com/amurru/goatuin/internal/domain/usage"
	"github.com/amurru/goatuin/internal/engine/turn"
)

// AdapterEvent is provider-adapter output. Adapters parse their native wire
// stream and feed these facts into the provider stream FSM.
type AdapterEvent interface {
	isAdapterEvent()
}

// TextChunk is a text delta from the provider.
type TextChunk string

func (TextChunk) isAdapterEvent() {}

// ToolCallStartChunk begins assembly of one tool call.
type ToolCallStartChunk struct {
	Index int
	ID    string
	Name  string
}

func (ToolCallStartChunk) isAdapterEvent() {}

// ToolCallInputChunk appends one JSON argument delta to a tool call.
type ToolCallInputChunk struct {
	Index int
	Delta string
}

func (ToolCallInputChunk) isAdapterEvent() {}

// ToolCallStopChunk closes assembly of one tool call.
type ToolCallStopChunk struct {
	Index int
}

func (ToolCallStopChunk) isAdapterEvent() {}

// UsageChunk carries one provider usage report.
type UsageChunk struct {
	Report usage.UsageReport
}

func (UsageChunk) isAdapterEvent() {}

// ReasoningChunk is a reasoning delta from the provider.
type ReasoningChunk string

func (ReasoningChunk) isAdapterEvent() {}

// StreamDone marks a clean end of stream.
type StreamDone struct{}

func (StreamDone) isAdapterEvent() {}

// StreamFailed marks a provider or transport failure.
type StreamFailed struct {
	Error ProviderError
}

func (StreamFailed) isAdapterEvent() {}

// StreamEvent is a fine-grained provider stream event consumed by the CLI
// chat lifecycle.
type StreamEvent interface {
	isStreamEvent()
}

// TextDelta is one text delta to send to the client.
type TextDelta string

func (TextDelta) isStreamEvent() {}

// ToolCallStarted announces a tool call whose arguments are still streaming.
type ToolCallStarted struct {
	ID   string
	Name string
}

func (ToolCallStarted) isStreamEvent() {}

// ToolCallInputDelta is one tool-argument delta (the id is resolved by
// index).
type ToolCallInputDelta struct {
	ID    string
	Delta string
}

func (ToolCallInputDelta) isStreamEvent() {}

// ToolCallFinished carries a completed tool call with decoded input.
type ToolCallFinished struct {
	Call turn.ToolCall
}

func (ToolCallFinished) isStreamEvent() {}

// ReasoningDelta is one reasoning delta (no wire event exists; the driver
// drops it).
type ReasoningDelta string

func (ReasoningDelta) isStreamEvent() {}

// UsageReported is a normalized usage update.
type UsageReported struct {
	Usage usage.Usage
}

func (UsageReported) isStreamEvent() {}

// StreamFinished carries the completed response and normalized usage.
type StreamFinished struct {
	Response    turn.LlmResponse
	Usage       usage.Usage
	NoUsageData bool
}

func (StreamFinished) isStreamEvent() {}

// StreamFailedEvent carries a terminal failure and any partial usage captured
// from the accumulated meta report.
type StreamFailedEvent struct {
	Error        ProviderError
	PartialUsage *usage.Usage
}

func (StreamFailedEvent) isStreamEvent() {}

// ToolAssembly is one tool call being accumulated.
type ToolAssembly struct {
	Index     int
	ID        string
	Name      string
	InputJSON string
}

// StreamState is the opaque provider stream FSM state.
type StreamState struct {
	provider    usage.Provider
	text        *string
	reasoning   *string
	inProgress  []ToolAssembly
	completed   []turn.ToolCall
	usageReport usage.UsageReport
	finished    bool
}

// NewStream creates a fresh stream state for a provider usage convention.
func NewStream(provider usage.Provider) StreamState {
	return StreamState{provider: provider}
}

// Update feeds one adapter event into the FSM. After any terminal event the
// FSM ignores further input.
func (s StreamState) Update(event AdapterEvent) (StreamState, []StreamEvent) {
	if s.finished {
		return s, nil
	}
	return s.doUpdate(event)
}

func (s StreamState) doUpdate(event AdapterEvent) (StreamState, []StreamEvent) {
	switch e := event.(type) {
	case TextChunk:
		text := appendText(s.text, string(e))
		s.text = &text
		return s, []StreamEvent{TextDelta(e)}

	case ToolCallStartChunk:
		tool := ToolAssembly{Index: e.Index, ID: e.ID, Name: e.Name, InputJSON: ""}
		s.inProgress = append([]ToolAssembly{tool}, s.inProgress...)
		return s, []StreamEvent{ToolCallStarted{ID: e.ID, Name: e.Name}}

	case ToolCallInputChunk:
		id := toolID(s.inProgress, e.Index)
		s.inProgress = appendToolInput(s.inProgress, e.Index, e.Delta)
		return s, []StreamEvent{ToolCallInputDelta{ID: id, Delta: e.Delta}}

	case ToolCallStopChunk:
		return s.finishToolCall(e.Index)

	case UsageChunk:
		normalized := usage.Extract(e.Report, usage.EmptyReport(), usage.EmptyReport(), s.provider)
		s.usageReport = e.Report
		return s, []StreamEvent{UsageReported{Usage: normalized.Usage}}

	case ReasoningChunk:
		reasoning := appendText(s.reasoning, string(e))
		s.reasoning = &reasoning
		return s, []StreamEvent{ReasoningDelta(e)}

	case StreamDone:
		return s.finishStream()

	case StreamFailed:
		s.finished = true
		return s, []StreamEvent{StreamFailedEvent{
			Error:        e.Error,
			PartialUsage: usage.ExtractPartial(s.usageReport, s.provider),
		}}

	default:
		return s, nil
	}
}

func (s StreamState) finishToolCall(index int) (StreamState, []StreamEvent) {
	tool, remaining, ok := takeTool(s.inProgress, index)
	if !ok {
		detail := "tool call stop for unknown index " + strconv.Itoa(index)
		s.finished = true
		return s, []StreamEvent{StreamFailedEvent{
			Error:        StreamProcessingFailed{Detail: &detail},
			PartialUsage: usage.ExtractPartial(s.usageReport, s.provider),
		}}
	}

	input, ok := decodeToolInput(tool.InputJSON)
	if !ok {
		s.inProgress = remaining
		s.finished = true
		return s, []StreamEvent{StreamFailedEvent{
			Error:        InvalidToolInput{ToolID: tool.ID, InputJSON: tool.InputJSON},
			PartialUsage: usage.ExtractPartial(s.usageReport, s.provider),
		}}
	}

	call := turn.ToolCall{ID: tool.ID, Name: tool.Name, Input: input}
	s.inProgress = remaining
	s.completed = append([]turn.ToolCall{call}, s.completed...)
	return s, []StreamEvent{ToolCallFinished{Call: call}}
}

func (s StreamState) finishStream() (StreamState, []StreamEvent) {
	normalized := usage.Extract(s.usageReport, usage.EmptyReport(), usage.EmptyReport(), s.provider)

	response := turn.LlmResponse{
		Reasoning: nonBlankText(s.reasoning),
		Text:      "",
		ToolCalls: reverse(s.completed),
	}
	if text := nonBlankText(s.text); text != nil {
		response.Text = *text
	}

	s.finished = true
	return s, []StreamEvent{StreamFinished{
		Response:    response,
		Usage:       normalized.Usage,
		NoUsageData: normalized.NoUsageData,
	}}
}

func appendText(current *string, delta string) string {
	if current == nil {
		return delta
	}
	return *current + delta
}

// nonBlankText drops whitespace-only accumulated text. The original value is
// preserved (not trimmed) when it contains anything else.
func nonBlankText(text *string) *string {
	if text == nil || strings.TrimSpace(*text) == "" {
		return nil
	}
	return text
}

func appendToolInput(tools []ToolAssembly, index int, delta string) []ToolAssembly {
	updated := make([]ToolAssembly, len(tools))
	copy(updated, tools)
	for i := range updated {
		if updated[i].Index == index {
			updated[i].InputJSON += delta
		}
	}
	return updated
}

func toolID(tools []ToolAssembly, index int) string {
	for _, tool := range tools {
		if tool.Index == index {
			return tool.ID
		}
	}
	return ""
}

func takeTool(tools []ToolAssembly, index int) (ToolAssembly, []ToolAssembly, bool) {
	for i, tool := range tools {
		if tool.Index != index {
			continue
		}
		remaining := make([]ToolAssembly, 0, len(tools)-1)
		remaining = append(remaining, tools[:i]...)
		remaining = append(remaining, tools[i+1:]...)
		return tool, remaining, true
	}
	return ToolAssembly{}, tools, false
}

// decodeToolInput decodes the accumulated argument JSON. Empty/blank input
// becomes {}; invalid JSON fails the stream.
func decodeToolInput(inputJSON string) (any, bool) {
	trimmed := strings.TrimSpace(inputJSON)
	if trimmed == "" {
		trimmed = "{}"
	}

	decoder := json.NewDecoder(strings.NewReader(trimmed))
	decoder.UseNumber()

	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, false
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return nil, false
	}
	return value, true
}

func reverse(calls []turn.ToolCall) []turn.ToolCall {
	reversed := make([]turn.ToolCall, len(calls))
	for i, call := range calls {
		reversed[len(calls)-1-i] = call
	}
	return reversed
}
