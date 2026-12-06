package protocol

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
)

// DecodeError describes a malformed messages payload. The controller maps it
// to the 400 invalid_request response.
type DecodeError struct {
	Reason string
}

func (e *DecodeError) Error() string {
	return "invalid chat request: " + e.Reason
}

// DecodeMessages decodes the request `messages` array. It is lenient about
// legacy shapes (top-level assistant tool_calls) but strict about shapes the
// Gleam decoder rejects: a malformed message fails the whole decode.
func DecodeMessages(data []byte) ([]Message, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()

	var raw any
	if err := dec.Decode(&raw); err != nil {
		return nil, &DecodeError{Reason: err.Error()}
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return nil, &DecodeError{Reason: "trailing data after messages"}
	}
	return DecodeMessagesValue(raw)
}

// DecodeMessagesValue decodes an already-parsed JSON value. It is exposed so
// callers that decode the whole request body once can reuse the value.
func DecodeMessagesValue(raw any) ([]Message, error) {
	list, ok := raw.([]any)
	if !ok {
		return nil, &DecodeError{Reason: "messages must be a list"}
	}

	messages := make([]Message, 0, len(list))
	for _, entry := range list {
		message, err := decodeMessage(entry)
		if err != nil {
			return nil, err
		}
		messages = append(messages, message)
	}
	return messages, nil
}

func decodeMessage(raw any) (Message, error) {
	object, ok := raw.(map[string]any)
	if !ok {
		return Message{}, &DecodeError{Reason: "message must be an object"}
	}

	roleValue, ok := object["role"]
	if !ok {
		return Message{}, &DecodeError{Reason: "message is missing role"}
	}
	roleText, ok := roleValue.(string)
	if !ok {
		return Message{}, &DecodeError{Reason: "role must be a string"}
	}
	var role Role
	switch roleText {
	case "user":
		role = RoleUser
	case "assistant":
		role = RoleAssistant
	default:
		return Message{}, &DecodeError{Reason: "role must be user or assistant"}
	}

	toolCalls := make([]Block, 0)
	if toolCallsValue, ok := object["tool_calls"]; ok {
		entries, ok := toolCallsValue.([]any)
		if !ok {
			return Message{}, &DecodeError{Reason: "tool_calls must be a list"}
		}
		for _, entry := range entries {
			block, err := decodeToolUse(entry)
			if err != nil {
				return Message{}, err
			}
			toolCalls = append(toolCalls, block)
		}
	}

	contentValue, hasContent := object["content"]
	if hasContent {
		content, err := decodeContent(contentValue)
		if err != nil {
			return Message{}, err
		}
		return Message{Role: role, Content: mergeToolCalls(content, toolCalls)}, nil
	}

	if role == RoleAssistant && len(toolCalls) > 0 {
		return Message{Role: role, Content: mergeToolCalls(Text(""), toolCalls)}, nil
	}

	return Message{}, &DecodeError{Reason: "message is missing content"}
}

func decodeContent(raw any) (Content, error) {
	switch value := raw.(type) {
	case string:
		return Text(value), nil
	case []any:
		blocks := make(Blocks, 0, len(value))
		for _, entry := range value {
			block, err := decodeBlock(entry)
			if err != nil {
				return nil, err
			}
			blocks = append(blocks, block)
		}
		return blocks, nil
	default:
		return nil, &DecodeError{Reason: "content must be a string or a list of blocks"}
	}
}

func decodeBlock(raw any) (Block, error) {
	object, ok := raw.(map[string]any)
	if !ok {
		return nil, &DecodeError{Reason: "content block must be an object"}
	}

	typeValue, ok := object["type"]
	if !ok {
		return nil, &DecodeError{Reason: "content block is missing type"}
	}
	blockType, ok := typeValue.(string)
	if !ok {
		return nil, &DecodeError{Reason: "content block type must be a string"}
	}

	switch blockType {
	case "text":
		text, err := stringField(object, "text")
		if err != nil {
			return nil, err
		}
		return TextBlock(text), nil
	case "tool_use":
		return decodeToolUse(object)
	case "tool_result":
		return decodeToolResult(object)
	default:
		return nil, &DecodeError{Reason: "unknown content block type"}
	}
}

func decodeToolUse(raw any) (Block, error) {
	object, ok := raw.(map[string]any)
	if !ok {
		return nil, &DecodeError{Reason: "tool_use must be an object"}
	}

	id, err := stringField(object, "id")
	if err != nil {
		return nil, err
	}
	name, err := stringField(object, "name")
	if err != nil {
		return nil, err
	}
	input, ok := object["input"]
	if !ok {
		return nil, &DecodeError{Reason: "tool_use is missing input"}
	}

	return ToolUse{ID: id, Name: name, Input: input}, nil
}

func decodeToolResult(raw any) (Block, error) {
	object, ok := raw.(map[string]any)
	if !ok {
		return nil, &DecodeError{Reason: "tool_result must be an object"}
	}

	toolUseID, err := stringField(object, "tool_use_id")
	if err != nil {
		return nil, err
	}

	isError := false
	if value, ok := object["is_error"]; ok {
		flag, ok := value.(bool)
		if !ok {
			return nil, &DecodeError{Reason: "is_error must be a boolean"}
		}
		isError = flag
	}

	body, err := decodeToolResultBody(object)
	if err != nil {
		return nil, err
	}

	return ToolResult{ToolUseID: toolUseID, Body: body, IsError: isError}, nil
}

func decodeToolResultBody(object map[string]any) (ToolResultBody, error) {
	remote := false
	if value, ok := object["remote"]; ok {
		flag, ok := value.(bool)
		if !ok {
			return nil, &DecodeError{Reason: "remote must be a boolean"}
		}
		remote = flag
	}

	if remote {
		var contentLength *int
		if value, ok := object["content_length"]; ok && value != nil {
			length, ok := decodeInt(value)
			if !ok {
				return nil, &DecodeError{Reason: "content_length must be an integer"}
			}
			contentLength = &length
		}
		return Remote{ContentLength: contentLength}, nil
	}

	content, err := stringField(object, "content")
	if err != nil {
		return nil, err
	}
	return Inline(content), nil
}

func stringField(object map[string]any, key string) (string, error) {
	value, ok := object[key]
	if !ok {
		return "", &DecodeError{Reason: fmt.Sprintf("missing %s", key)}
	}
	text, ok := value.(string)
	if !ok {
		return "", &DecodeError{Reason: fmt.Sprintf("%s must be a string", key)}
	}
	return text, nil
}

func decodeInt(value any) (int, bool) {
	switch number := value.(type) {
	case json.Number:
		parsed, err := strconv.ParseInt(number.String(), 10, 64)
		if err != nil {
			return 0, false
		}
		return int(parsed), true
	case int:
		return number, true
	case int64:
		return int(number), true
	case float64:
		if number != float64(int(number)) {
			return 0, false
		}
		return int(number), true
	default:
		return 0, false
	}
}

// mergeToolCalls folds legacy top-level tool calls into the message content so
// callers only see one representation. String content becomes a leading text
// block; an empty string contributes nothing.
func mergeToolCalls(content Content, toolCalls []Block) Content {
	if len(toolCalls) == 0 {
		return content
	}

	var blocks []Block
	switch value := content.(type) {
	case Text:
		if value != "" {
			blocks = []Block{TextBlock(value)}
		}
	case Blocks:
		blocks = append(blocks, value...)
	}
	blocks = append(blocks, toolCalls...)
	return Blocks(blocks)
}
