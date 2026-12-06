// Package sse ports the chat-stream SSE senders byte-exactly.
//
// Event names and data shapes are the wire contract with released CLI
// clients; they must match the reference `http/streaming.gleam` @ v0.4.0.
//
// It lives at the HTTP surface (internal/httpapi/sse) because encoding
// consumes engine/turn types and calls domain/safety, which is not protocol
// material (D27).
package sse

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"github.com/amurru/goatuin/internal/domain/safety"
	"github.com/amurru/goatuin/internal/domain/usage"
	"github.com/amurru/goatuin/internal/engine/turn"
)

// InitStream writes the baseline SSE response headers and status 200.
func InitStream(w http.ResponseWriter, sessionID string) {
	header := w.Header()
	header.Set("content-type", "text/event-stream")
	header.Set("cache-control", "no-cache")
	header.Set("x-accel-buffering", "no")
	header.Set("x-atuin-ai-session-id", sessionID)
	w.WriteHeader(http.StatusOK)
}

// SendEvent writes one SSE frame: "event: <type>\ndata: <json>\n\n".
// JSON encoding disables HTML escaping and preserves struct field order.
func SendEvent(w io.Writer, eventType string, data any) error {
	payload, err := marshal(data)
	if err != nil {
		return err
	}

	var frame bytes.Buffer
	frame.WriteString("event: ")
	frame.WriteString(eventType)
	frame.WriteString("\ndata: ")
	frame.Write(payload)
	frame.WriteString("\n\n")

	_, err = w.Write(frame.Bytes())
	return err
}

// SendText sends a text delta.
func SendText(w io.Writer, text string) error {
	return SendEvent(w, "text", textData{Content: text})
}

// SendStatus sends a processing status.
func SendStatus(w io.Writer, status string) error {
	return SendEvent(w, "status", statusData{State: status})
}

// SendToolCall sends a tool call to the client. For suggest_command the input
// passes through the server-side safety scan first, which may override the
// model's danger assessment.
func SendToolCall(w io.Writer, call turn.ToolCall) error {
	input := call.Input
	if call.Name == "suggest_command" {
		input = applySafetyCheck(input)
	}

	return SendEvent(w, "tool_call", toolCallData{
		ID:    call.ID,
		Name:  call.Name,
		Input: input,
	})
}

// SendToolResult sends a server-tool result inline. The standalone
// deployment's result store always declines, so the inline shape is the only
// one the reference path emits.
func SendToolResult(w io.Writer, result turn.ToolResult) error {
	return SendEvent(w, "tool_result", toolResultData{
		ToolUseID: result.ID,
		Content:   result.Result,
		IsError:   result.IsError,
	})
}

// SendDone sends the terminal done frame. Credits are never emitted: goatuin
// has no billing backend and the open limiter never supplies a snapshot.
func SendDone(w io.Writer, sessionID string, u usage.Usage) error {
	return SendEvent(w, "done", doneData{
		SessionID: sessionID,
		Usage: doneUsage{
			InputTokens:         u.InputTokens,
			OutputTokens:        u.OutputTokens,
			TotalTokens:         u.TotalTokens,
			CachedTokens:        u.CachedTokens,
			CacheCreationTokens: u.CacheCreationTokens,
			InputCost:           u.InputCost,
			OutputCost:          u.OutputCost,
			TotalCost:           u.TotalCost,
			ProviderCost:        u.ProviderCost,
		},
	})
}

// SendError sends a terminal error frame. An empty code defaults to
// "internal_error".
func SendError(w io.Writer, message, code string) error {
	if code == "" {
		code = "internal_error"
	}
	return SendEvent(w, "error", errorData{Message: message, Code: code})
}

// applySafetyCheck escalates a suggest_command whose command our own keyword
// scan flags: the LLM's self-assessment alone must not be able to present a
// destructive command as safe. No command field (conversation-only turn)
// passes through untouched.
func applySafetyCheck(input any) any {
	fields, ok := input.(map[string]any)
	if !ok {
		return input
	}
	command, ok := fields["command"].(string)
	if !ok {
		return input
	}

	switch verdict := safety.CheckSafety(command).(type) {
	case safety.Unsafe:
		return escalateDanger(fields, verdict.Warnings)
	default:
		return input
	}
}

func escalateDanger(fields map[string]any, warnings []safety.Warning) any {
	messages := make([]string, len(warnings))
	for i, warning := range warnings {
		messages[i] = warning.Message
	}
	warningMessages := strings.Join(messages, "; ")

	existingNotes := ""
	if value, ok := fields["danger_notes"].(string); ok {
		existingNotes = value
	}

	updatedNotes := "[Server Warning] " + warningMessages
	if existingNotes != "" {
		updatedNotes = existingNotes + "\n\n[Server Warning] " + warningMessages
	}

	// Preserve every other input key verbatim.
	escalated := make(map[string]any, len(fields)+2)
	for key, value := range fields {
		escalated[key] = value
	}
	escalated["danger"] = "high"
	escalated["danger_notes"] = updatedNotes
	return escalated
}

type textData struct {
	Content string `json:"content"`
}

type statusData struct {
	State string `json:"state"`
}

type toolCallData struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Input any    `json:"input"`
}

type toolResultData struct {
	ToolUseID string `json:"tool_use_id"`
	Content   string `json:"content"`
	IsError   bool   `json:"is_error"`
}

type doneData struct {
	SessionID string    `json:"session_id"`
	Usage     doneUsage `json:"usage"`
}

// doneUsage pins the wire field order and omits upstream_cost (accounting
// only) and credits (never present under the open limiter).
type doneUsage struct {
	InputTokens         int      `json:"input_tokens"`
	OutputTokens        int      `json:"output_tokens"`
	TotalTokens         int      `json:"total_tokens"`
	CachedTokens        int      `json:"cached_tokens"`
	CacheCreationTokens int      `json:"cache_creation_tokens"`
	InputCost           *float64 `json:"input_cost"`
	OutputCost          *float64 `json:"output_cost"`
	TotalCost           *float64 `json:"total_cost"`
	ProviderCost        *int     `json:"provider_cost"`
}

type errorData struct {
	Message string `json:"message"`
	Code    string `json:"code"`
}

func marshal(data any) ([]byte, error) {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(data); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buffer.Bytes(), []byte("\n")), nil
}
