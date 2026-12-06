package tools

import (
	"bytes"
	"encoding/json"

	"github.com/amurru/goatuin/internal/tools/jsonschema"
)

// EncodeTool renders one tool definition in the OpenAI chat-completions wire
// form:
//
//	{"type":"function","function":{"name":...,"description":...,"parameters":<schema>}}
//
// Keys appear in that order, the JSON is compact, and HTML escaping is
// disabled (descriptions carry literal '>' and non-ASCII characters).
func EncodeTool(definition ToolDefinition) ([]byte, error) {
	var buffer bytes.Buffer
	buffer.WriteString(`{"type":"function","function":{"name":`)
	if err := writeJSONString(&buffer, definition.Name); err != nil {
		return nil, err
	}
	buffer.WriteString(`,"description":`)
	if err := writeJSONString(&buffer, definition.Description); err != nil {
		return nil, err
	}
	buffer.WriteString(`,"parameters":`)
	parameters, err := jsonschema.Marshal(definition.Parameters)
	if err != nil {
		return nil, err
	}
	buffer.Write(parameters)
	buffer.WriteString(`}}`)
	return buffer.Bytes(), nil
}

// EncodeTools renders a tool list as the compact JSON array used in an
// OpenAI-compatible request's "tools" field. Order is preserved.
func EncodeTools(definitions []ToolDefinition) ([]byte, error) {
	var buffer bytes.Buffer
	buffer.WriteByte('[')
	for index, definition := range definitions {
		if index > 0 {
			buffer.WriteByte(',')
		}
		encoded, err := EncodeTool(definition)
		if err != nil {
			return nil, err
		}
		buffer.Write(encoded)
	}
	buffer.WriteByte(']')
	return buffer.Bytes(), nil
}

// ParameterBytes returns the compact JSON schema for the tool's parameters.
func (definition ToolDefinition) ParameterBytes() ([]byte, error) {
	return jsonschema.Marshal(definition.Parameters)
}

func writeJSONString(buffer *bytes.Buffer, text string) error {
	var encoded bytes.Buffer
	encoder := json.NewEncoder(&encoded)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(text); err != nil {
		return err
	}
	buffer.Write(bytes.TrimSuffix(encoded.Bytes(), []byte{'\n'}))
	return nil
}
