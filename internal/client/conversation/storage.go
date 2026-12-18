package conversation

// Storage format for the conversation log: each event is stored as an
// (event_type, event_data) pair where event_data is a JSON string. The format
// is decoupled from the Go types so both can evolve independently, and it must
// stay byte-compatible with the Rust client's ai_sessions.db.
//
// Ports upstream client/src/event_serde.rs.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
)

// Event type names as stored.
const (
	TypeUserMessage     = "user_message"
	TypeText            = "text"
	TypeToolCall        = "tool_call"
	TypeToolResult      = "tool_result"
	TypeOutOfBand       = "out_of_band_output"
	TypeSystemContext   = "system_context"
	TypeSkillInvocation = "skill_invocation"
)

type storedContent struct {
	Content string `json:"content"`
}

type storedToolCall struct {
	ID    string          `json:"id"`
	Name  string          `json:"name"`
	Input json.RawMessage `json:"input"`
}

type storedToolResult struct {
	ToolUseID     string `json:"tool_use_id"`
	Content       string `json:"content"`
	IsError       bool   `json:"is_error"`
	Remote        bool   `json:"remote"`
	ContentLength *int   `json:"content_length"`
}

type storedOutOfBand struct {
	Name    string  `json:"name"`
	Command *string `json:"command"`
	Content string  `json:"content"`
}

type storedSkill struct {
	Name      string  `json:"name"`
	Arguments *string `json:"arguments"`
	Content   string  `json:"content"`
}

// Serialize converts one event to its (event_type, event_data) storage pair.
func Serialize(event Event) (string, string, error) {
	var eventType string
	var payload any
	switch typed := event.(type) {
	case UserMessage:
		eventType, payload = TypeUserMessage, storedContent{Content: typed.Content}
	case Text:
		eventType, payload = TypeText, storedContent{Content: typed.Content}
	case ToolCall:
		eventType, payload = TypeToolCall, storedToolCall{ID: typed.ID, Name: typed.Name, Input: typed.Input}
	case ToolResult:
		eventType, payload = TypeToolResult, storedToolResult{
			ToolUseID:     typed.ToolUseID,
			Content:       typed.Content,
			IsError:       typed.IsError,
			Remote:        typed.Remote,
			ContentLength: typed.ContentLength,
		}
	case OutOfBandOutput:
		eventType, payload = TypeOutOfBand, storedOutOfBand{Name: typed.Name, Command: typed.Command, Content: typed.Content}
	case SystemContext:
		eventType, payload = TypeSystemContext, storedContent{Content: typed.Content}
	case SkillInvocation:
		eventType, payload = TypeSkillInvocation, storedSkill{Name: typed.Name, Arguments: typed.Arguments, Content: typed.Content}
	default:
		return "", "", fmt.Errorf("unknown conversation event %T", event)
	}

	data, err := compactJSON(payload)
	if err != nil {
		return "", "", err
	}
	return eventType, string(data), nil
}

// Deserialize converts a stored pair back to an event.
func Deserialize(eventType, eventData string) (Event, error) {
	var data map[string]any
	if err := json.Unmarshal([]byte(eventData), &data); err != nil {
		return nil, fmt.Errorf("failed to parse event_data JSON: %w", err)
	}

	switch eventType {
	case TypeUserMessage:
		content, err := jsonString(data, "content")
		if err != nil {
			return nil, err
		}
		return UserMessage{Content: content}, nil
	case TypeText:
		content, err := jsonString(data, "content")
		if err != nil {
			return nil, err
		}
		return Text{Content: content}, nil
	case TypeToolCall:
		id, err := jsonString(data, "id")
		if err != nil {
			return nil, err
		}
		name, err := jsonString(data, "name")
		if err != nil {
			return nil, err
		}
		if _, ok := data["input"]; !ok {
			return nil, errors.New("tool_call missing 'input' field")
		}
		// Second pass keeps the input's original bytes and key order.
		var envelope struct {
			Input json.RawMessage `json:"input"`
		}
		if err := json.Unmarshal([]byte(eventData), &envelope); err != nil {
			return nil, err
		}
		return ToolCall{ID: id, Name: name, Input: envelope.Input}, nil
	case TypeToolResult:
		toolUseID, err := jsonString(data, "tool_use_id")
		if err != nil {
			return nil, err
		}
		content, err := jsonString(data, "content")
		if err != nil {
			return nil, err
		}
		isError, ok := data["is_error"].(bool)
		if !ok {
			return nil, errors.New("tool_result missing 'is_error' field")
		}
		remote, _ := data["remote"].(bool)
		var contentLength *int
		if number, ok := data["content_length"].(float64); ok && number >= 0 && number == math.Trunc(number) && number <= math.MaxInt32 {
			length := int(number)
			contentLength = &length
		}
		return ToolResult{
			ToolUseID:     toolUseID,
			Content:       content,
			IsError:       isError,
			Remote:        remote,
			ContentLength: contentLength,
		}, nil
	case TypeOutOfBand:
		name, err := jsonString(data, "name")
		if err != nil {
			return nil, err
		}
		command := optionalString(data["command"])
		content, err := jsonString(data, "content")
		if err != nil {
			return nil, err
		}
		return OutOfBandOutput{Name: name, Command: command, Content: content}, nil
	case TypeSystemContext:
		content, err := jsonString(data, "content")
		if err != nil {
			return nil, err
		}
		return SystemContext{Content: content}, nil
	case TypeSkillInvocation:
		name, err := jsonString(data, "name")
		if err != nil {
			return nil, err
		}
		arguments := optionalString(data["arguments"])
		content, err := jsonString(data, "content")
		if err != nil {
			return nil, err
		}
		return SkillInvocation{Name: name, Arguments: arguments, Content: content}, nil
	default:
		return nil, fmt.Errorf("unknown event type: %s", eventType)
	}
}

// jsonString requires a string field, with upstream's error wording.
func jsonString(data map[string]any, field string) (string, error) {
	if value, ok := data[field].(string); ok {
		return value, nil
	}
	return "", fmt.Errorf("missing or non-string field '%s'", field)
}

// optionalString maps a JSON value to *string: null (or a non-string) is nil.
func optionalString(value any) *string {
	if text, ok := value.(string); ok {
		return &text
	}
	return nil
}

// compactJSON encodes without HTML escaping and without a trailing newline,
// matching serde_json::to_string.
func compactJSON(value any) ([]byte, error) {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buffer.Bytes(), []byte("\n")), nil
}
