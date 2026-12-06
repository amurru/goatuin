// Package turn ports the pure turn-level domain decisions: tool-call
// classification, session summaries, and human-readable tool summaries.
//
// It mirrors src/atuin_ai_core/engine/turn.gleam @ v0.4.0. Nothing here does
// I/O; the stream FSM and the loop feed it decoded values.
package turn

import (
	"strings"

	protocoltext "github.com/amurru/goatuin/internal/protocol/text"
)

// ToolCall is a tool invocation requested by the model. Input is the raw
// argument object, decoded at the boundary into a string-keyed map (or any
// other JSON value).
type ToolCall struct {
	ID    string
	Name  string
	Input any
}

// ToolResult is the outcome of executing one server-side tool.
type ToolResult struct {
	ID      string
	Name    string
	Result  string
	IsError bool
}

// LlmResponse is what the model produced for one loop iteration, decoded
// from the provider response at the boundary.
type LlmResponse struct {
	Text      string
	Reasoning *string
	ToolCalls []ToolCall
}

// Disposition is how the loop should proceed after a model response.
type Disposition interface {
	isDisposition()
}

// EmptyResponse means the model produced neither tools nor text (empty stop,
// filtered content). Completing would record a successful turn the client
// renders as silence, so the loop retries the same request instead, bounded
// by the iteration cap.
type EmptyResponse struct{}

func (EmptyResponse) isDisposition() {}

// TextOnly means a plain text response completes the turn.
type TextOnly struct{}

func (TextOnly) isDisposition() {}

// FinalSuggest means suggest_command is the final answer.
type FinalSuggest struct{}

func (FinalSuggest) isDisposition() {}

// NeedsClientTools means client-side tools need the client to execute; any
// server tools run first, before handing off.
type NeedsClientTools struct {
	Server []ToolCall
	Client []ToolCall
}

func (NeedsClientTools) isDisposition() {}

// ServerToolsOnly means only server-side tools were requested; execute them
// and continue the loop.
type ServerToolsOnly struct {
	Server []ToolCall
}

func (ServerToolsOnly) isDisposition() {}

// Classify classifies a model response by what must happen next. isServerTool
// comes from the instance's registrations - the engine has no compiled-in
// notion of which tools the server executes.
//
// The predicate order matches the reference: a suggest_command call wins even
// when server tools are also present, because suggest_command is always
// terminal.
func Classify(response LlmResponse, isServerTool func(string) bool) Disposition {
	toolCalls := response.ToolCalls

	hasSuggest := false
	for _, tool := range toolCalls {
		if tool.Name == "suggest_command" {
			hasSuggest = true
			break
		}
	}

	var server []ToolCall
	var clientOrSuggest []ToolCall
	for _, tool := range toolCalls {
		if isServerTool != nil && isServerTool(tool.Name) {
			server = append(server, tool)
		} else {
			clientOrSuggest = append(clientOrSuggest, tool)
		}
	}

	var client []ToolCall
	for _, tool := range clientOrSuggest {
		if tool.Name != "suggest_command" {
			client = append(client, tool)
		}
	}

	if len(toolCalls) == 0 {
		if strings.TrimSpace(response.Text) == "" {
			return EmptyResponse{}
		}
		return TextOnly{}
	}

	switch {
	case hasSuggest:
		return FinalSuggest{}
	case len(client) > 0:
		return NeedsClientTools{Server: server, Client: client}
	default:
		return ServerToolsOnly{Server: server}
	}
}

// SessionSummary is metadata for a completed turn. The command fields come
// from the suggest_command input when the model suggested a command; a
// text-only completion carries only the turn count.
type SessionSummary struct {
	Confidence      *string
	ConfidenceNotes *string
	Danger          *string
	DangerNotes     *string
	TurnCount       int
}

// BuildSessionSummary builds the summary from the first suggest_command call
// found. A non-string field (or a non-object input) is absent.
func BuildSessionSummary(toolCalls []ToolCall, turnCount int) SessionSummary {
	var input any
	found := false
	for _, tool := range toolCalls {
		if tool.Name == "suggest_command" {
			input = tool.Input
			found = true
			break
		}
	}

	if !found {
		return SessionSummary{TurnCount: turnCount}
	}

	return SessionSummary{
		Confidence:      inputField(input, "confidence"),
		ConfidenceNotes: inputField(input, "confidence_notes"),
		Danger:          inputField(input, "danger"),
		DangerNotes:     inputField(input, "danger_notes"),
		TurnCount:       turnCount,
	}
}

func inputField(input any, key string) *string {
	fields, ok := input.(map[string]any)
	if !ok {
		return nil
	}
	value, ok := fields[key]
	if !ok {
		return nil
	}
	text, ok := value.(string)
	if !ok {
		return nil
	}
	return &text
}

// SummarizedToolCall is a tool call with its human-readable summary attached,
// for analytics recording.
type SummarizedToolCall struct {
	Call    ToolCall
	Summary string
}

// Summarize attaches a human-readable summary to a tool call.
func Summarize(call ToolCall) SummarizedToolCall {
	return SummarizedToolCall{Call: call, Summary: toolSummary(call)}
}

// toolSummary maps each tool to a specific input key. A tool whose key is
// absent - including read_file, whose schema says file_path while the summary
// historically looked for path - falls through to the generic line. All caps
// are grapheme-cluster counts (D28).
func toolSummary(call ToolCall) string {
	switch call.Name {
	case "web_search":
		if query, ok := inputString(call.Input, "query"); ok {
			return "[TOOL] Searched for \"" + protocoltext.Truncate(query, 100) + "\""
		}
	case "web_scrape":
		if url, ok := inputString(call.Input, "url"); ok {
			return "[TOOL] Scraped " + protocoltext.Truncate(url, 100)
		}
	case "atuin_history":
		if query, ok := inputString(call.Input, "query"); ok {
			return "[TOOL] Searched history for \"" + protocoltext.Truncate(query, 100) + "\""
		}
	case "atuin_output":
		if id, ok := inputString(call.Input, "history_id"); ok {
			return "[TOOL] Read output for history #" + protocoltext.Truncate(id, 40)
		}
	case "read_file":
		if path, ok := inputString(call.Input, "path"); ok {
			return "[TOOL] Read file \"" + protocoltext.Truncate(path, 100) + "\""
		}
	case "suggest_command":
		if command, ok := inputString(call.Input, "command"); ok {
			return "[TOOL] Suggested command: " + protocoltext.Truncate(command, 500)
		}
	}
	return "[TOOL] Called " + call.Name
}

func inputString(input any, key string) (string, bool) {
	fields, ok := input.(map[string]any)
	if !ok {
		return "", false
	}
	value, ok := fields[key]
	if !ok {
		return "", false
	}
	text, ok := value.(string)
	if !ok {
		return "", false
	}
	return text, true
}
