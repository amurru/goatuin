// Package stream decodes OpenAI-compatible chat-completions SSE bytes into
// engine adapter events.
//
// It mirrors src/atuin_ai_core/llm/openai_compat/stream.gleam @ v0.4.0 and
// folds in the reference's external SSE scanner (the `ssevents` dependency):
// the Go StreamDecoder seam feeds transport bytes, so partial frames are
// buffered across Push calls.
//
// The decoder is stateful for one reason: OpenAI-compatible streams carry no
// per-tool-call stop signal. A tool call is complete only when the stream
// reports a finish_reason, so open tool-call indexes are tracked here and
// ToolCallStopChunks are synthesized at that point (and, defensively, at
// [DONE] if no finish_reason ever arrived).
package stream

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"sort"
	"strconv"
	"strings"

	"github.com/amurru/goatuin/internal/domain/usage"
	enginestream "github.com/amurru/goatuin/internal/engine/stream"
)

// Decoder decodes one OpenAI-compatible chat-completions SSE stream.
type Decoder struct {
	buffer          []byte
	pendingData     []string
	openToolIndexes []int
}

// New returns a fresh decoder.
func New() *Decoder {
	return &Decoder{}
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
// blank line that dispatches the event; comments and other fields carry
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
	if trimmed == "[DONE]" {
		events := d.closeOpenTools()
		return append(events, enginestream.StreamDone{})
	}

	chunk, failure := decodeChunk(trimmed)
	if failure != nil {
		detail := "undecodable provider chunk (" +
			strconv.Itoa(len([]byte(trimmed))) +
			" bytes): " +
			failure.summary
		return []enginestream.AdapterEvent{enginestream.StreamFailed{
			Error: enginestream.StreamProcessingFailed{Detail: &detail},
		}}
	}

	return d.applyChunk(chunk)
}

func (d *Decoder) applyChunk(chunk chunk) []enginestream.AdapterEvent {
	if chunk.err != nil {
		return []enginestream.AdapterEvent{
			enginestream.StreamFailed{Error: mapError(*chunk.err)},
		}
	}

	var events []enginestream.AdapterEvent

	// Reasoning is emitted before content, matching the reference's
	// text_events ordering.
	if chunk.delta.reasoning != nil {
		events = append(events, enginestream.ReasoningChunk(*chunk.delta.reasoning))
	}
	if chunk.delta.content != nil {
		events = append(events, enginestream.TextChunk(*chunk.delta.content))
	}

	for _, call := range chunk.delta.toolCalls {
		if call.id != nil && call.name != nil {
			d.openToolIndexes = append(d.openToolIndexes, call.index)
			events = append(events, enginestream.ToolCallStartChunk{
				Index: call.index,
				ID:    *call.id,
				Name:  *call.name,
			})
		}
		if call.arguments != nil && *call.arguments != "" {
			events = append(events, enginestream.ToolCallInputChunk{
				Index: call.index,
				Delta: *call.arguments,
			})
		}
	}

	if chunk.finishReason != nil {
		events = append(events, d.closeOpenTools()...)
	}

	if chunk.usage != nil {
		events = append(events, enginestream.UsageChunk{Report: *chunk.usage})
	}

	return events
}

// closeOpenTools emits stop chunks in ascending index order and clears the
// open set.
func (d *Decoder) closeOpenTools() []enginestream.AdapterEvent {
	indexes := append([]int(nil), d.openToolIndexes...)
	sort.Ints(indexes)
	d.openToolIndexes = d.openToolIndexes[:0]

	events := make([]enginestream.AdapterEvent, 0, len(indexes))
	for _, index := range indexes {
		events = append(events, enginestream.ToolCallStopChunk{Index: index})
	}
	return events
}

// --- chunk shape ------------------------------------------------------------

type chunk struct {
	err          *chunkError
	delta        delta
	finishReason *string
	usage        *usage.UsageReport
}

type chunkError struct {
	code     *int
	message  *string
	provider *string
}

type delta struct {
	content   *string
	reasoning *string
	toolCalls []toolCallDelta
}

type toolCallDelta struct {
	index     int
	id        *string
	name      *string
	arguments *string
}

type decodedChoice struct {
	delta        delta
	finishReason *string
}

func mapError(chunkErr chunkError) enginestream.ProviderError {
	var detail *string
	switch {
	case chunkErr.provider != nil && chunkErr.message != nil:
		value := *chunkErr.provider + ": " + *chunkErr.message
		detail = &value
	case chunkErr.message != nil:
		detail = chunkErr.message
	}

	if chunkErr.code != nil {
		switch {
		case *chunkErr.code == 429:
			return enginestream.RateLimited{Detail: detail}
		case *chunkErr.code >= 500:
			return enginestream.Unavailable{Detail: detail}
		}
	}
	return enginestream.GenerationFailed{Detail: detail}
}

// --- lenient chunk decoding -------------------------------------------------

type chunkDecodeFailure struct {
	summary string
}

func decodeChunk(payload string) (chunk, *chunkDecodeFailure) {
	root, failure := parseChunkJSON(payload)
	if failure != nil {
		return chunk{}, failure
	}

	object, ok := root.(map[string]any)
	if !ok {
		return chunk{}, shapeFailure("object", root)
	}

	result := chunk{}

	if raw, present := object["error"]; present {
		chunkErr, failure := decodeChunkError(raw, []string{"error"})
		if failure != nil {
			return chunk{}, failure
		}
		result.err = chunkErr
	}

	if raw, present := object["choices"]; present {
		choices, ok := raw.([]any)
		if !ok {
			return chunk{}, shapeFailure("array", raw, "choices")
		}
		for i, rawChoice := range choices {
			choice, failure := decodeChoice(rawChoice, []string{"choices", strconv.Itoa(i)})
			if failure != nil {
				return chunk{}, failure
			}
			if i == 0 {
				result.delta = choice.delta
				result.finishReason = choice.finishReason
			}
		}
	}

	// usage is nullable: Fireworks sends `usage: null` on every non-final
	// chunk, while OpenRouter omits the key entirely.
	if raw, present := object["usage"]; present && raw != nil {
		report, failure := decodeUsage(raw, []string{"usage"})
		if failure != nil {
			return chunk{}, failure
		}
		result.usage = report
	}

	return result, nil
}

func decodeChunkError(raw any, path []string) (*chunkError, *chunkDecodeFailure) {
	object, ok := raw.(map[string]any)
	if !ok {
		return nil, shapeFailure("object", raw, path...)
	}

	result := &chunkError{}

	if rawCode, present := object["code"]; present {
		if code, ok := lenientCode(rawCode); ok {
			result.code = &code
		}
	}

	if rawMessage, present := object["message"]; present {
		message, failure := optionalString(rawMessage, appendPath(path, "message"))
		if failure != nil {
			return nil, failure
		}
		result.message = message
	}

	if rawMetadata, present := object["metadata"]; present && rawMetadata != nil {
		metadata, ok := rawMetadata.(map[string]any)
		if !ok {
			return nil, shapeFailure("object", rawMetadata, appendPath(path, "metadata")...)
		}
		if rawProvider, present := metadata["provider_name"]; present {
			provider, failure := optionalString(rawProvider, appendPath(path, "metadata", "provider_name"))
			if failure != nil {
				return nil, failure
			}
			result.provider = provider
		}
	}

	return result, nil
}

func decodeChoice(raw any, path []string) (decodedChoice, *chunkDecodeFailure) {
	object, ok := raw.(map[string]any)
	if !ok {
		return decodedChoice{}, shapeFailure("object", raw, path...)
	}

	result := decodedChoice{}

	if rawDelta, present := object["delta"]; present {
		decoded, failure := decodeDelta(rawDelta, appendPath(path, "delta"))
		if failure != nil {
			return decodedChoice{}, failure
		}
		result.delta = decoded
	}

	if rawFinish, present := object["finish_reason"]; present {
		finish, failure := optionalString(rawFinish, appendPath(path, "finish_reason"))
		if failure != nil {
			return decodedChoice{}, failure
		}
		result.finishReason = finish
	}

	return result, nil
}

func decodeDelta(raw any, path []string) (delta, *chunkDecodeFailure) {
	object, ok := raw.(map[string]any)
	if !ok {
		return delta{}, shapeFailure("object", raw, path...)
	}

	result := delta{}

	if rawContent, present := object["content"]; present {
		content, failure := maybeText(rawContent, appendPath(path, "content"))
		if failure != nil {
			return delta{}, failure
		}
		result.content = content
	}

	if rawReasoning, present := object["reasoning"]; present {
		reasoning, failure := maybeText(rawReasoning, appendPath(path, "reasoning"))
		if failure != nil {
			return delta{}, failure
		}
		result.reasoning = reasoning
	}

	// Fireworks' spelling of the reasoning delta; the first present spelling
	// wins, exactly like option.or in the reference.
	if rawReasoning, present := object["reasoning_content"]; present {
		reasoning, failure := maybeText(rawReasoning, appendPath(path, "reasoning_content"))
		if failure != nil {
			return delta{}, failure
		}
		if result.reasoning == nil {
			result.reasoning = reasoning
		}
	}

	if rawCalls, present := object["tool_calls"]; present {
		calls, ok := rawCalls.([]any)
		if !ok {
			return delta{}, shapeFailure("array", rawCalls, appendPath(path, "tool_calls")...)
		}
		for i, rawCall := range calls {
			call, failure := decodeToolCallDelta(rawCall, appendPath(path, "tool_calls", strconv.Itoa(i)))
			if failure != nil {
				return delta{}, failure
			}
			result.toolCalls = append(result.toolCalls, call)
		}
	}

	return result, nil
}

func decodeToolCallDelta(raw any, path []string) (toolCallDelta, *chunkDecodeFailure) {
	object, ok := raw.(map[string]any)
	if !ok {
		return toolCallDelta{}, shapeFailure("object", raw, path...)
	}

	result := toolCallDelta{}

	if rawIndex, present := object["index"]; present {
		index, ok := integer(rawIndex)
		if !ok {
			return toolCallDelta{}, shapeFailure("integer", rawIndex, appendPath(path, "index")...)
		}
		result.index = index
	}

	if rawID, present := object["id"]; present {
		id, failure := optionalString(rawID, appendPath(path, "id"))
		if failure != nil {
			return toolCallDelta{}, failure
		}
		result.id = id
	}

	if rawFunction, present := object["function"]; present {
		function, ok := rawFunction.(map[string]any)
		if !ok {
			return toolCallDelta{}, shapeFailure("object", rawFunction, appendPath(path, "function")...)
		}
		if rawName, present := function["name"]; present {
			name, failure := optionalString(rawName, appendPath(path, "function", "name"))
			if failure != nil {
				return toolCallDelta{}, failure
			}
			result.name = name
		}
		if rawArguments, present := function["arguments"]; present {
			arguments, failure := optionalString(rawArguments, appendPath(path, "function", "arguments"))
			if failure != nil {
				return toolCallDelta{}, failure
			}
			result.arguments = arguments
		}
	}

	return result, nil
}

func decodeUsage(raw any, path []string) (*usage.UsageReport, *chunkDecodeFailure) {
	object, ok := raw.(map[string]any)
	if !ok {
		return nil, shapeFailure("object", raw, path...)
	}

	report := usage.UsageReport{Present: true}
	inputIncludesCached := true
	report.InputIncludesCached = &inputIncludesCached

	if rawTokens, present := object["prompt_tokens"]; present {
		input, failure := optionalInt(rawTokens, appendPath(path, "prompt_tokens"))
		if failure != nil {
			return nil, failure
		}
		report.InputTokens = input
	}

	if rawTokens, present := object["completion_tokens"]; present {
		output, failure := optionalInt(rawTokens, appendPath(path, "completion_tokens"))
		if failure != nil {
			return nil, failure
		}
		report.OutputTokens = output
	}

	if rawDetails, present := object["prompt_tokens_details"]; present {
		details, ok := rawDetails.(map[string]any)
		if !ok {
			return nil, shapeFailure("object", rawDetails, appendPath(path, "prompt_tokens_details")...)
		}
		if rawCached, present := details["cached_tokens"]; present {
			cached, failure := optionalInt(rawCached, appendPath(path, "prompt_tokens_details", "cached_tokens"))
			if failure != nil {
				return nil, failure
			}
			report.CachedTokens = cached
		}
		if rawWrite, present := details["cache_write_tokens"]; present {
			write, failure := optionalInt(rawWrite, appendPath(path, "prompt_tokens_details", "cache_write_tokens"))
			if failure != nil {
				return nil, failure
			}
			report.CacheCreationTokens = write
		}
	}

	if rawCost, present := object["cost"]; present {
		cost, failure := optionalNumber(rawCost, appendPath(path, "cost"))
		if failure != nil {
			return nil, failure
		}
		report.Cost = cost
	}

	if rawByok, present := object["is_byok"]; present {
		byok, failure := optionalBool(rawByok, appendPath(path, "is_byok"))
		if failure != nil {
			return nil, failure
		}
		report.IsByok = byok
	}

	if rawDetails, present := object["cost_details"]; present {
		details, ok := rawDetails.(map[string]any)
		if !ok {
			return nil, shapeFailure("object", rawDetails, appendPath(path, "cost_details")...)
		}
		if rawUpstream, present := details["upstream_inference_cost"]; present {
			upstream, failure := optionalNumber(rawUpstream, appendPath(path, "cost_details", "upstream_inference_cost"))
			if failure != nil {
				return nil, failure
			}
			report.UpstreamCost = upstream
		}
	}

	return &report, nil
}

// --- JSON helpers -----------------------------------------------------------

func parseChunkJSON(payload string) (any, *chunkDecodeFailure) {
	decoder := json.NewDecoder(strings.NewReader(payload))
	decoder.UseNumber()

	var root any
	if err := decoder.Decode(&root); err != nil {
		return nil, syntaxFailure(err)
	}

	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return nil, &chunkDecodeFailure{summary: "invalid JSON"}
	}

	return root, nil
}

func syntaxFailure(err error) *chunkDecodeFailure {
	if errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) {
		return &chunkDecodeFailure{summary: "truncated JSON"}
	}
	if strings.Contains(err.Error(), "unexpected end of JSON input") {
		return &chunkDecodeFailure{summary: "truncated JSON"}
	}
	return &chunkDecodeFailure{summary: "invalid JSON"}
}

func shapeFailure(expected string, found any, path ...string) *chunkDecodeFailure {
	location := ""
	if len(path) > 0 {
		location = " at " + strings.Join(path, ".")
	}
	return &chunkDecodeFailure{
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

func lenientCode(raw any) (int, bool) {
	switch value := raw.(type) {
	case json.Number:
		code, err := strconv.Atoi(value.String())
		if err != nil {
			return 0, false
		}
		return code, true
	case string:
		code, err := strconv.Atoi(value)
		if err != nil {
			return 0, false
		}
		return code, true
	default:
		return 0, false
	}
}

func optionalString(raw any, path []string) (*string, *chunkDecodeFailure) {
	if raw == nil {
		return nil, nil
	}
	value, ok := raw.(string)
	if !ok {
		return nil, shapeFailure("string", raw, path...)
	}
	return &value, nil
}

func maybeText(raw any, path []string) (*string, *chunkDecodeFailure) {
	value, failure := optionalString(raw, path)
	if failure != nil {
		return nil, failure
	}
	if value != nil && *value == "" {
		return nil, nil
	}
	return value, nil
}

func optionalInt(raw any, path []string) (*int, *chunkDecodeFailure) {
	if raw == nil {
		return nil, nil
	}
	value, ok := integer(raw)
	if !ok {
		return nil, shapeFailure("integer", raw, path...)
	}
	return &value, nil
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

func optionalNumber(raw any, path []string) (*float64, *chunkDecodeFailure) {
	if raw == nil {
		return nil, nil
	}
	number, ok := raw.(json.Number)
	if !ok {
		return nil, shapeFailure("number", raw, path...)
	}
	value, err := strconv.ParseFloat(number.String(), 64)
	if err != nil {
		return nil, shapeFailure("number", raw, path...)
	}
	return &value, nil
}

func optionalBool(raw any, path []string) (*bool, *chunkDecodeFailure) {
	if raw == nil {
		return nil, nil
	}
	value, ok := raw.(bool)
	if !ok {
		return nil, shapeFailure("boolean", raw, path...)
	}
	return &value, nil
}
