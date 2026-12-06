package openaicompat

import (
	"bytes"
	"encoding/json"
)

// EncodeMessages renders the projected message list as the compact JSON array
// used in an OpenAI-compatible chat-completions request body. Key order is
// pinned by the upstream encoder: cache_control before type/text, tool_calls
// before role/content, and compact JSON with HTML escaping disabled.
func EncodeMessages(messages []Message) ([]byte, error) {
	var buffer bytes.Buffer
	buffer.WriteByte('[')
	for index, message := range messages {
		if index > 0 {
			buffer.WriteByte(',')
		}
		if err := encodeMessage(&buffer, message); err != nil {
			return nil, err
		}
	}
	buffer.WriteByte(']')
	return buffer.Bytes(), nil
}

// EncodeMessage renders one projected message as compact JSON.
func EncodeMessage(message Message) ([]byte, error) {
	var buffer bytes.Buffer
	if err := encodeMessage(&buffer, message); err != nil {
		return nil, err
	}
	return buffer.Bytes(), nil
}

func encodeMessage(buffer *bytes.Buffer, message Message) error {
	switch value := message.(type) {
	case SystemMessage:
		buffer.WriteString(`{"role":"system","content":`)
		if err := encodeContent(buffer, value.Content); err != nil {
			return err
		}
		buffer.WriteByte('}')
		return nil
	case UserMessage:
		buffer.WriteString(`{"role":"user","content":`)
		if err := encodeContent(buffer, value.Content); err != nil {
			return err
		}
		buffer.WriteByte('}')
		return nil
	case AssistantMessage:
		if len(value.ToolCalls) > 0 {
			buffer.WriteString(`{"tool_calls":`)
			if err := encodeToolCalls(buffer, value.ToolCalls); err != nil {
				return err
			}
			buffer.WriteString(`,"role":"assistant","content":`)
		} else {
			buffer.WriteString(`{"role":"assistant","content":`)
		}
		if value.Content == nil {
			buffer.WriteString("null}")
			return nil
		}
		if err := encodeContent(buffer, *value.Content); err != nil {
			return err
		}
		buffer.WriteByte('}')
		return nil
	case ToolMessage:
		buffer.WriteString(`{"role":"tool","tool_call_id":`)
		if err := writeJSONString(buffer, value.ToolCallID); err != nil {
			return err
		}
		buffer.WriteString(`,"content":`)
		if err := writeJSONString(buffer, value.Content); err != nil {
			return err
		}
		buffer.WriteByte('}')
		return nil
	default:
		buffer.WriteString("null")
		return nil
	}
}

func encodeContent(buffer *bytes.Buffer, content []ContentPart) error {
	buffer.WriteByte('[')
	for index, part := range content {
		if index > 0 {
			buffer.WriteByte(',')
		}
		if err := encodeContentPart(buffer, part); err != nil {
			return err
		}
	}
	buffer.WriteByte(']')
	return nil
}

func encodeContentPart(buffer *bytes.Buffer, part ContentPart) error {
	buffer.WriteByte('{')
	if part.CacheControl == Ephemeral {
		buffer.WriteString(`"cache_control":{"type":"ephemeral"},`)
	}
	buffer.WriteString(`"type":"text","text":`)
	if err := writeJSONString(buffer, part.Text); err != nil {
		return err
	}
	buffer.WriteByte('}')
	return nil
}

func encodeToolCalls(buffer *bytes.Buffer, calls []ToolCall) error {
	buffer.WriteByte('[')
	for index, call := range calls {
		if index > 0 {
			buffer.WriteByte(',')
		}
		buffer.WriteString(`{"id":`)
		if err := writeJSONString(buffer, call.ID); err != nil {
			return err
		}
		buffer.WriteString(`,"type":"function","function":{"name":`)
		if err := writeJSONString(buffer, call.Name); err != nil {
			return err
		}
		buffer.WriteString(`,"arguments":`)
		if err := writeJSONString(buffer, call.ArgumentsJSON); err != nil {
			return err
		}
		buffer.WriteString(`}}`)
	}
	buffer.WriteByte(']')
	return nil
}

func writeJSONString(buffer *bytes.Buffer, text string) error {
	encoded, err := marshalNoEscape(text)
	if err != nil {
		return err
	}
	buffer.Write(encoded)
	return nil
}

// marshalNoEscape encodes a value as compact JSON without HTML escaping and
// without the trailing newline that json.Encoder adds.
func marshalNoEscape(value any) ([]byte, error) {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buffer.Bytes(), []byte{'\n'}), nil
}

func encodeToolInput(input any) string {
	encoded, err := marshalNoEscape(input)
	if err != nil {
		return "null"
	}
	return string(encoded)
}
