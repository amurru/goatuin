// Package responses decodes OpenAI /v1/responses SSE streams into engine
// adapter events.
//
// This is the one provider surface with no Gleam reference implementation
// (blueprint Risk R3). The event names and field shapes below were pinned
// against the current OpenAI API reference during planning and again while
// implementing (response.output_text.delta, response.reasoning_summary_text.delta,
// response.output_item.added, response.function_call_arguments.delta/done,
// response.completed, response.failed, response.incomplete, and the top-level
// error event). No recorded captures exist, so the fixtures are hand-authored
// from that documented event set.
//
// New is the constructor a Provider implementation wires into
// provider.StreamDecoder.NewStreamDecoder:
//
//	func (p *Provider) NewStreamDecoder() provider.StreamDecoder {
//		return responses.New()
//	}
//
// The decoder itself has no net/http dependency; the transport feeds it bytes
// and the provider seam (provider.StreamDecoder) only needs Push.
package responses

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"sort"
	"strconv"
	"strings"

	"github.com/amurru/goatuin/internal/domain/usage"
	enginestream "github.com/amurru/goatuin/internal/engine/stream"
)

// Responses stream event type names.
const (
	eventOutputTextDelta       = "response.output_text.delta"
	eventReasoningSummaryDelta = "response.reasoning_summary_text.delta"
	eventOutputItemAdded       = "response.output_item.added"
	eventArgumentsDelta        = "response.function_call_arguments.delta"
	eventArgumentsDone         = "response.function_call_arguments.done"
	eventCompleted             = "response.completed"
	eventIncomplete            = "response.incomplete"
	eventFailed                = "response.failed"
	eventError                 = "error"
)

// Decoder decodes one Responses API SSE stream.
//
// It buffers partial frames across Push calls and tracks function-call
// argument accumulation per output index. A fresh decoder is required per
// stream.
type Decoder struct {
	buffer      []byte
	pendingData []string
	tools       map[int]*toolState
	logger      *slog.Logger
}

// toolState is the per-output-index function-call assembly state.
type toolState struct {
	id          string
	name        string
	accumulated string
	// pending holds argument deltas not yet emitted to the engine. The FSM is
	// append-only, so the decoder withholds deltas until
	// response.function_call_arguments.done proves whether the authoritative
	// payload agrees with them (review L8). A divergent payload then becomes
	// one authoritative input chunk instead of a second start at the same
	// index, which would leave a stale assembly behind.
	pending []string
}

// New returns a fresh decoder for one Responses API stream. A Provider
// implementation returns it from NewStreamDecoder.
func New() *Decoder {
	return NewWithLogger(nil)
}

// NewWithLogger is New with an explicit slog logger for the decoder's only
// log site: response.incomplete is treated as a completed-with-empty stream
// and warns that the response was cut short. Passing nil uses slog.Default.
//
// The provider wrapper may pass logger.Slog() (internal/observability.Logger)
// to route the warning through the operator's structured logger.
func NewWithLogger(logger *slog.Logger) *Decoder {
	if logger == nil {
		logger = slog.Default()
	}
	return &Decoder{
		tools:  make(map[int]*toolState),
		logger: logger,
	}
}

// Push feeds one transport chunk and returns the adapter events it completes
// in stream order. Frames may be split across chunks; incomplete bytes are
// buffered until the next call.
func (d *Decoder) Push(chunk []byte) ([]enginestream.AdapterEvent, error) {
	d.buffer = append(d.buffer, chunk...)

	var events []enginestream.AdapterEvent
	for {
		newline := bytes.IndexByte(d.buffer, '\n')
		if newline < 0 {
			return events, nil
		}

		line := string(bytes.TrimSuffix(d.buffer[:newline], []byte("\r")))
		d.buffer = d.buffer[newline+1:]
		events = append(events, d.handleLine(line)...)
	}
}

// handleLine consumes one complete SSE line. Data lines accumulate until the
// blank line that dispatches the event; event/id fields and comments carry
// nothing this decoder needs.
func (d *Decoder) handleLine(line string) []enginestream.AdapterEvent {
	if line == "" {
		return d.dispatchPendingData()
	}
	if strings.HasPrefix(line, ":") {
		return nil
	}

	field, value, _ := strings.Cut(line, ":")
	if field != "data" {
		return nil
	}
	// The SSE grammar allows one optional U+0020 after the colon.
	value = strings.TrimPrefix(value, " ")
	d.pendingData = append(d.pendingData, value)
	return nil
}

func (d *Decoder) dispatchPendingData() []enginestream.AdapterEvent {
	if len(d.pendingData) == 0 {
		return nil
	}

	payload := strings.Join(d.pendingData, "\n")
	d.pendingData = d.pendingData[:0]
	return d.dispatch(payload)
}

func (d *Decoder) dispatch(payload string) []enginestream.AdapterEvent {
	trimmed := strings.TrimSpace(payload)
	// Responses streams terminate with response.completed / response.failed /
	// response.incomplete, never with [DONE]. Ignore a stray sentinel so a
	// provider that borrows the chat-completions framing does not fail.
	if trimmed == "" || trimmed == "[DONE]" {
		return nil
	}

	root, failure := parseEventJSON(trimmed)
	if failure != nil {
		detail := "undecodable provider chunk (" +
			strconv.Itoa(len([]byte(trimmed))) +
			" bytes): " +
			failure.summary
		return failedEvents(&decodeFailure{summary: detail})
	}

	object, ok := root.(map[string]any)
	if !ok {
		return failedEvents(shapeFailure("object", root))
	}

	eventType, _ := object["type"].(string)
	var events []enginestream.AdapterEvent
	switch eventType {
	case eventOutputTextDelta:
		events, failure = d.handleTextDelta(object)
	case eventReasoningSummaryDelta:
		events, failure = d.handleReasoningDelta(object)
	case eventOutputItemAdded:
		events, failure = d.handleOutputItemAdded(object)
	case eventArgumentsDelta:
		events, failure = d.handleArgumentsDelta(object)
	case eventArgumentsDone:
		events, failure = d.handleArgumentsDone(object)
	case eventCompleted:
		events, failure = d.handleCompleted(object)
	case eventIncomplete:
		events, failure = d.handleIncomplete(object)
	case eventFailed:
		events, failure = d.handleResponseFailed(object)
	case eventError:
		events, failure = d.handleError(object)
	default:
		// Forward compatibility (Risk R3): unknown event types are skipped
		// without erroring, so provider-side additions do not break the
		// stream. This includes response.created, response.in_progress,
		// output_item.done, content_part.* bookkeeping, and deltas for item
		// types other than text/reasoning.
		return nil
	}

	if failure != nil {
		return failedEvents(failure)
	}
	return events
}

func (d *Decoder) handleTextDelta(object map[string]any) ([]enginestream.AdapterEvent, *decodeFailure) {
	delta, failure := optionalString(object["delta"], []string{"delta"})
	if failure != nil {
		return nil, failure
	}
	if delta == nil || *delta == "" {
		return nil, nil
	}
	return []enginestream.AdapterEvent{enginestream.TextChunk(*delta)}, nil
}

func (d *Decoder) handleReasoningDelta(object map[string]any) ([]enginestream.AdapterEvent, *decodeFailure) {
	delta, failure := optionalString(object["delta"], []string{"delta"})
	if failure != nil {
		return nil, failure
	}
	if delta == nil || *delta == "" {
		return nil, nil
	}
	return []enginestream.AdapterEvent{enginestream.ReasoningChunk(*delta)}, nil
}

func (d *Decoder) handleOutputItemAdded(object map[string]any) ([]enginestream.AdapterEvent, *decodeFailure) {
	rawItem, present := object["item"]
	if !present || rawItem == nil {
		return nil, shapeFailure("object", rawItem, "item")
	}
	item, ok := rawItem.(map[string]any)
	if !ok {
		return nil, shapeFailure("object", rawItem, "item")
	}

	itemType, _ := item["type"].(string)
	if itemType != "function_call" {
		// message, reasoning, and provider-specific item types carry no
		// tool-call start here.
		return nil, nil
	}

	index, failure := optionalIntDefault(object["output_index"], 0, []string{"output_index"})
	if failure != nil {
		return nil, failure
	}
	callID, failure := optionalString(item["call_id"], []string{"item", "call_id"})
	if failure != nil {
		return nil, failure
	}
	name, failure := optionalString(item["name"], []string{"item", "name"})
	if failure != nil {
		return nil, failure
	}

	state := &toolState{id: stringOrEmpty(callID), name: stringOrEmpty(name)}
	d.tools[index] = state

	return []enginestream.AdapterEvent{enginestream.ToolCallStartChunk{
		Index: index,
		ID:    state.id,
		Name:  state.name,
	}}, nil
}

func (d *Decoder) handleArgumentsDelta(object map[string]any) ([]enginestream.AdapterEvent, *decodeFailure) {
	index, failure := optionalIntDefault(object["output_index"], 0, []string{"output_index"})
	if failure != nil {
		return nil, failure
	}
	delta, failure := optionalString(object["delta"], []string{"delta"})
	if failure != nil {
		return nil, failure
	}
	if delta == nil || *delta == "" {
		return nil, nil
	}

	if state := d.tools[index]; state != nil {
		state.accumulated += *delta
		state.pending = append(state.pending, *delta)
	}
	// Deltas are buffered until arguments.done. Emitting them early would make
	// a divergent done payload impossible to apply authoritatively, because
	// the engine FSM only appends (review L8).
	return nil, nil
}

func (d *Decoder) handleArgumentsDone(object map[string]any) ([]enginestream.AdapterEvent, *decodeFailure) {
	index, failure := optionalIntDefault(object["output_index"], 0, []string{"output_index"})
	if failure != nil {
		return nil, failure
	}
	arguments, failure := optionalString(object["arguments"], []string{"arguments"})
	if failure != nil {
		return nil, failure
	}

	state := d.tools[index]
	if state == nil {
		// No output_item.added was seen for this index: nothing to finalize.
		return nil, nil
	}
	delete(d.tools, index)

	final := state.accumulated
	if arguments != nil {
		// The done payload is authoritative (blueprint P2-02): it overrides
		// what the deltas accumulated when they disagree.
		final = *arguments
	}
	events := flushTool(index, state, final)
	return append(events, enginestream.ToolCallStopChunk{Index: index}), nil
}

// flushTool emits the buffered deltas (plus any authoritative suffix) when the
// done payload agrees with them, and a single authoritative input chunk when
// it diverges. The engine FSM is append-only, so the divergent case replaces
// the whole buffered payload in one chunk rather than appending to it or
// re-announcing the same index (review L8).
func flushTool(index int, state *toolState, final string) []enginestream.AdapterEvent {
	switch {
	case final == state.accumulated:
		return bufferedDeltas(index, state.pending)
	case strings.HasPrefix(final, state.accumulated):
		events := bufferedDeltas(index, state.pending)
		if suffix := final[len(state.accumulated):]; suffix != "" {
			events = append(events, enginestream.ToolCallInputChunk{Index: index, Delta: suffix})
		}
		return events
	default:
		return []enginestream.AdapterEvent{
			enginestream.ToolCallInputChunk{Index: index, Delta: final},
		}
	}
}

func bufferedDeltas(index int, deltas []string) []enginestream.AdapterEvent {
	if len(deltas) == 0 {
		return nil
	}
	events := make([]enginestream.AdapterEvent, 0, len(deltas))
	for _, delta := range deltas {
		events = append(events, enginestream.ToolCallInputChunk{Index: index, Delta: delta})
	}
	return events
}

func (d *Decoder) handleCompleted(object map[string]any) ([]enginestream.AdapterEvent, *decodeFailure) {
	// A provider that omits arguments.done still must not strand a tool call.
	events := d.closeOpenTools()

	report, failure := decodeUsage(object)
	if failure != nil {
		return nil, failure
	}
	events = append(events, enginestream.UsageChunk{Report: *report})
	events = append(events, enginestream.StreamDone{})
	return events, nil
}

func (d *Decoder) handleIncomplete(object map[string]any) ([]enginestream.AdapterEvent, *decodeFailure) {
	// Hand-made goatuin decision (blueprint P2-02, review M4): response.incomplete
	// is a truncated success, not a forced retry. Deltas that already reached
	// the FSM are kept, and usage from the event's response.usage is reported
	// when present (absent usage stays a zero-usage StreamDone as before). When
	// nothing arrived before the event the loop still sees an empty
	// StreamFinished and applies its EmptyResponse retry.
	report, failure := decodeUsage(object)
	if failure != nil {
		return nil, failure
	}
	reason := incompleteReason(object)
	d.logger.Warn("responses stream ended incomplete", "reason", reason)

	var events []enginestream.AdapterEvent
	if report.Present {
		events = append(events, enginestream.UsageChunk{Report: *report})
	}
	events = append(events, enginestream.StreamDone{})
	return events, nil
}

func (d *Decoder) handleResponseFailed(object map[string]any) ([]enginestream.AdapterEvent, *decodeFailure) {
	code, message, failure := failedErrorFields(object)
	if failure != nil {
		return nil, failure
	}
	return []enginestream.AdapterEvent{enginestream.StreamFailed{
		Error: classifyStreamError(code, message),
	}}, nil
}

func (d *Decoder) handleError(object map[string]any) ([]enginestream.AdapterEvent, *decodeFailure) {
	code, failure := decodeStreamErrorCode(object["code"], []string{"code"})
	if failure != nil {
		return nil, failure
	}
	message, failure := optionalString(object["message"], []string{"message"})
	if failure != nil {
		return nil, failure
	}
	return []enginestream.AdapterEvent{enginestream.StreamFailed{
		Error: classifyStreamError(code, message),
	}}, nil
}

// closeOpenTools emits stops for every still-open tool in ascending index
// order and clears the state. Used at response.completed for providers that
// omit arguments.done.
func (d *Decoder) closeOpenTools() []enginestream.AdapterEvent {
	if len(d.tools) == 0 {
		return nil
	}

	indexes := make([]int, 0, len(d.tools))
	for index := range d.tools {
		indexes = append(indexes, index)
	}
	sort.Ints(indexes)

	events := make([]enginestream.AdapterEvent, 0, len(indexes))
	for _, index := range indexes {
		state := d.tools[index]
		delete(d.tools, index)
		events = append(events, flushTool(index, state, state.accumulated)...)
		events = append(events, enginestream.ToolCallStopChunk{Index: index})
	}
	return events
}

// --- error mapping ----------------------------------------------------------

// streamErrorCode is a provider error code. The Responses API documents
// symbolic ResponseError values; compatible providers sometimes send an
// HTTP-ish numeric code instead, so both shapes are kept.
type streamErrorCode struct {
	symbolic string
	numeric  *int
}

// Symbolic ResponseError codes that map onto the engine's retry taxonomy.
// Verified against the OpenAI reference (Context7): ResponseError.code is the
// symbolic enum, and the 429/503 examples use slow_down/server_is_overloaded.
// server_overloaded is accepted as a defensive alias for compatible providers.
const (
	codeRateLimitExceeded  = "rate_limit_exceeded"
	codeSlowDown           = "slow_down"
	codeServerError        = "server_error"
	codeServerIsOverloaded = "server_is_overloaded"
	codeServerOverloaded   = "server_overloaded"
)

func failedErrorFields(object map[string]any) (streamErrorCode, *string, *decodeFailure) {
	if rawResponse, present := object["response"]; present && rawResponse != nil {
		response, ok := rawResponse.(map[string]any)
		if !ok {
			return streamErrorCode{}, nil, shapeFailure("object", rawResponse, "response")
		}
		if rawError, present := response["error"]; present && rawError != nil {
			return decodeErrorObject(rawError, []string{"response", "error"})
		}
	}
	if rawError, present := object["error"]; present && rawError != nil {
		return decodeErrorObject(rawError, []string{"error"})
	}

	// Some providers hoist the code/message to the event top level.
	code, failure := decodeStreamErrorCode(object["code"], []string{"code"})
	if failure != nil {
		return streamErrorCode{}, nil, failure
	}
	message, failure := optionalString(object["message"], []string{"message"})
	if failure != nil {
		return streamErrorCode{}, nil, failure
	}
	return code, message, nil
}

func decodeErrorObject(raw any, path []string) (streamErrorCode, *string, *decodeFailure) {
	object, ok := raw.(map[string]any)
	if !ok {
		return streamErrorCode{}, nil, shapeFailure("object", raw, path...)
	}
	code, failure := decodeStreamErrorCode(object["code"], appendPath(path, "code"))
	if failure != nil {
		return streamErrorCode{}, nil, failure
	}
	message, failure := optionalString(object["message"], appendPath(path, "message"))
	if failure != nil {
		return streamErrorCode{}, nil, failure
	}
	return code, message, nil
}

// classifyStreamError maps a provider error code to the engine's failure
// taxonomy. Symbolic Responses codes are the documented shape; the numeric
// 429/5xx path remains a fallback for compatible providers. Every other
// ResponseError value (invalid_prompt, image errors, billing limits, ...)
// falls through to GenerationFailed.
func classifyStreamError(code streamErrorCode, message *string) enginestream.ProviderError {
	if code.numeric != nil {
		switch {
		case *code.numeric == 429:
			return enginestream.RateLimited{Detail: message}
		case *code.numeric >= 500:
			return enginestream.Unavailable{Detail: message}
		}
	}

	switch code.symbolic {
	case codeRateLimitExceeded, codeSlowDown:
		return enginestream.RateLimited{Detail: message}
	case codeServerError, codeServerIsOverloaded, codeServerOverloaded:
		return enginestream.Unavailable{Detail: message}
	default:
		return enginestream.GenerationFailed{Detail: message}
	}
}

// --- usage decoding ---------------------------------------------------------

// decodeUsage maps response.usage to a UsageReport. A terminal event without
// response.usage yields a not-present report, matching the chat-completions
// decoder's missing-usage handling (review L4): the FSM reports NoUsageData
// instead of a present zero.
func decodeUsage(object map[string]any) (*usage.UsageReport, *decodeFailure) {
	report := usage.UsageReport{}

	rawResponse, present := object["response"]
	if !present || rawResponse == nil {
		return &report, nil
	}
	response, ok := rawResponse.(map[string]any)
	if !ok {
		return nil, shapeFailure("object", rawResponse, "response")
	}

	rawUsage, present := response["usage"]
	if !present || rawUsage == nil {
		return &report, nil
	}
	usageObject, ok := rawUsage.(map[string]any)
	if !ok {
		return nil, shapeFailure("object", rawUsage, "response", "usage")
	}

	report.Present = true
	inputIncludesCached := true
	report.InputIncludesCached = &inputIncludesCached

	var failure *decodeFailure
	if report.InputTokens, failure = optionalInt(
		usageObject["input_tokens"], []string{"response", "usage", "input_tokens"}); failure != nil {
		return nil, failure
	}
	if report.OutputTokens, failure = optionalInt(
		usageObject["output_tokens"], []string{"response", "usage", "output_tokens"}); failure != nil {
		return nil, failure
	}

	rawDetails, present := usageObject["input_tokens_details"]
	if !present || rawDetails == nil {
		return &report, nil
	}
	details, ok := rawDetails.(map[string]any)
	if !ok {
		return nil, shapeFailure("object", rawDetails, "response", "usage", "input_tokens_details")
	}
	if report.CachedTokens, failure = optionalInt(
		details["cached_tokens"], []string{"response", "usage", "input_tokens_details", "cached_tokens"}); failure != nil {
		return nil, failure
	}
	if report.CacheCreationTokens, failure = optionalInt(
		details["cache_write_tokens"], []string{"response", "usage", "input_tokens_details", "cache_write_tokens"}); failure != nil {
		return nil, failure
	}

	return &report, nil
}

func incompleteReason(object map[string]any) string {
	rawResponse, present := object["response"]
	if !present || rawResponse == nil {
		return ""
	}
	response, ok := rawResponse.(map[string]any)
	if !ok {
		return ""
	}
	rawDetails, present := response["incomplete_details"]
	if !present || rawDetails == nil {
		return ""
	}
	details, ok := rawDetails.(map[string]any)
	if !ok {
		return ""
	}
	reason, _ := details["reason"].(string)
	return reason
}

// --- JSON helpers -----------------------------------------------------------

type decodeFailure struct {
	summary string
}

func failedEvents(failure *decodeFailure) []enginestream.AdapterEvent {
	detail := failure.summary
	return []enginestream.AdapterEvent{enginestream.StreamFailed{
		Error: enginestream.StreamProcessingFailed{Detail: &detail},
	}}
}

func parseEventJSON(payload string) (any, *decodeFailure) {
	decoder := json.NewDecoder(strings.NewReader(payload))
	decoder.UseNumber()

	var root any
	if err := decoder.Decode(&root); err != nil {
		return nil, syntaxFailure(err)
	}

	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return nil, &decodeFailure{summary: "invalid JSON"}
	}

	return root, nil
}

func syntaxFailure(err error) *decodeFailure {
	if errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) {
		return &decodeFailure{summary: "truncated JSON"}
	}
	if strings.Contains(err.Error(), "unexpected end of JSON input") {
		return &decodeFailure{summary: "truncated JSON"}
	}
	return &decodeFailure{summary: "invalid JSON"}
}

func shapeFailure(expected string, found any, path ...string) *decodeFailure {
	location := ""
	if len(path) > 0 {
		location = " at " + strings.Join(path, ".")
	}
	return &decodeFailure{
		summary: "expected " + expected + ", found " + typeName(found) + location,
	}
}

func typeName(value any) string {
	switch value.(type) {
	case nil:
		return "null"
	case bool:
		return "boolean"
	case string:
		return "string"
	case json.Number:
		return "number"
	case []any:
		return "array"
	case map[string]any:
		return "object"
	default:
		return "value"
	}
}

func appendPath(path []string, parts ...string) []string {
	result := make([]string, 0, len(path)+len(parts))
	result = append(result, path...)
	result = append(result, parts...)
	return result
}

func stringOrEmpty(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func optionalString(raw any, path []string) (*string, *decodeFailure) {
	if raw == nil {
		return nil, nil
	}
	value, ok := raw.(string)
	if !ok {
		return nil, shapeFailure("string", raw, path...)
	}
	return &value, nil
}

func optionalInt(raw any, path []string) (*int, *decodeFailure) {
	if raw == nil {
		return nil, nil
	}
	value, ok := integer(raw)
	if !ok {
		return nil, shapeFailure("integer", raw, path...)
	}
	return &value, nil
}

func optionalIntDefault(raw any, fallback int, path []string) (int, *decodeFailure) {
	value, failure := optionalInt(raw, path)
	if failure != nil {
		return 0, failure
	}
	if value == nil {
		return fallback, nil
	}
	return *value, nil
}

func integer(raw any) (int, bool) {
	number, ok := raw.(json.Number)
	if !ok {
		return 0, false
	}
	value, err := strconv.Atoi(number.String())
	if err != nil {
		return 0, false
	}
	return value, true
}

// decodeStreamErrorCode accepts both the documented symbolic ResponseError
// codes and the HTTP-ish integer codes compatible providers send (429, 5xx),
// including numeric codes encoded as strings. A malformed type fails the
// stream shape check; an unrecognised symbolic value is carried through so
// classification can fall to GenerationFailed.
func decodeStreamErrorCode(raw any, path []string) (streamErrorCode, *decodeFailure) {
	if raw == nil {
		return streamErrorCode{}, nil
	}
	switch value := raw.(type) {
	case json.Number:
		code, err := strconv.Atoi(value.String())
		if err != nil {
			return streamErrorCode{}, nil
		}
		return streamErrorCode{numeric: &code}, nil
	case string:
		if code, err := strconv.Atoi(value); err == nil {
			return streamErrorCode{numeric: &code}, nil
		}
		return streamErrorCode{symbolic: value}, nil
	default:
		return streamErrorCode{}, shapeFailure("string or number", raw, path...)
	}
}
