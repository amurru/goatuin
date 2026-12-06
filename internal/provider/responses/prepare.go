package responses

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/amurru/goatuin/internal/protocol"
	"github.com/amurru/goatuin/internal/provider/openaicompat"
	"github.com/amurru/goatuin/internal/provider/openaiendpoint"
	"github.com/amurru/goatuin/internal/tools"
)

// ChatRequest is the provider-agnostic input for one LLM call. It aliases the
// shared openaiendpoint request shape because the fields (system, messages,
// turn context, tools, sampling) are protocol-neutral; the conversion below
// projects them onto the Responses wire form.
type ChatRequest = openaiendpoint.ChatRequest

// PrepareRequest targets the configured endpoint with a POST whose body is the
// Responses object in pinned key order:
//
//	{"tools"?, "stream": true, "model": ..., "instructions"?,
//	 "input": [...], "store": false, "max_output_tokens"?,
//	 "reasoning"?, "temperature"?, "parallel_tool_calls"?, ...extraBody}
//
// `tools` leads when present and `parallel_tool_calls: true` follows the
// adapter-owned fields (the Responses default is true when tools are present;
// D3 pins the explicit write). `instructions` carries the system prompt and is
// omitted only when the request has none. `store` is always explicitly false:
// the API defaults it to true, and goatuin is stateless, so the explicit false
// is the project's privacy posture and costs nothing (D3). `previous_response_id`
// is never sent - the full conversation rides in `input`.
//
// Input uses the leading turn-context layout: the turn context is the first
// user item. History is normalized by the shared P0-16 projection (blank
// assistant turns dropped, unanswered suggest_command acks injected) and then
// projected onto Responses items.
func (options Options) PrepareRequest(ctx context.Context, req ChatRequest) (*http.Request, error) {
	body, err := options.body(req)
	if err != nil {
		return nil, err
	}

	request, err := http.NewRequestWithContext(ctx, http.MethodPost, options.endpointURL().String(), bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	for _, header := range options.Headers {
		request.Header.Add(header.Name, header.Value)
	}
	return request, nil
}

func (options Options) endpointURL() *url.URL {
	host := options.Host
	if options.Port != nil {
		host = net.JoinHostPort(options.Host, strconv.Itoa(*options.Port))
	} else if strings.Contains(host, ":") && !strings.HasPrefix(host, "[") {
		// A bare IPv6 literal needs brackets in a URL authority.
		host = "[" + host + "]"
	}

	target := &url.URL{
		Scheme: string(options.Scheme),
		Host:   host,
	}
	// Options.Path keeps the URI parser's percent-encoded spelling; rebuild
	// the decoded Path plus RawPath so URL.String preserves that spelling on
	// the wire.
	if decoded, err := url.PathUnescape(options.Path); err == nil {
		target.Path = decoded
		if decoded != options.Path {
			target.RawPath = options.Path
		}
	} else {
		target.Path = options.Path
	}
	if options.Query != nil {
		target.RawQuery = *options.Query
	}
	return target
}

func (options Options) body(req ChatRequest) ([]byte, error) {
	input, err := encodeInput(req)
	if err != nil {
		return nil, err
	}

	// Per-model parameters are the fallback; a per-call value wins. This is
	// the same "resolved config reaches the wire" rule the chat-completions
	// adapter follows for its sampling knobs.
	maxTokens := req.MaxTokens
	if maxTokens == nil {
		maxTokens = options.MaxTokens
	}
	temperature := req.Temperature
	if temperature == nil {
		temperature = options.Temperature
	}

	var buffer bytes.Buffer
	buffer.WriteByte('{')
	first := true
	writeField := func(name string, value []byte) {
		if !first {
			buffer.WriteByte(',')
		}
		first = false
		writeJSONString(&buffer, name)
		buffer.WriteByte(':')
		buffer.Write(value)
	}

	if req.Tools != nil {
		encodedTools, err := encodeTools(req.Tools)
		if err != nil {
			return nil, err
		}
		writeField("tools", encodedTools)
	}

	writeField("stream", []byte("true"))
	writeField("model", mustJSONString(options.Model))

	if req.System != nil {
		writeField("instructions", mustJSONString(*req.System))
	}

	writeField("input", input)
	writeField("store", []byte("false"))

	// Extra body explicitly wins over a resolved per-model value, mirroring
	// the P0-18 "explicit body wins" rule; the member is then never written
	// twice. These keys are deliberately not reserved.
	if maxTokens != nil && !hasExtraBodyField(options.ExtraBody, "max_output_tokens") {
		writeField("max_output_tokens", []byte(strconv.Itoa(*maxTokens)))
	}
	if options.Reasoning != nil && !hasExtraBodyField(options.ExtraBody, "reasoning") {
		encoded, ok, err := encodeReasoning(options.Reasoning)
		if err != nil {
			return nil, fmt.Errorf("encode reasoning: %w", err)
		}
		if ok {
			writeField("reasoning", encoded)
		}
	}
	if temperature != nil && !hasExtraBodyField(options.ExtraBody, "temperature") {
		value, err := encodeFieldValue(*temperature)
		if err != nil {
			return nil, fmt.Errorf("encode temperature: %w", err)
		}
		writeField("temperature", value)
	}
	if req.Tools != nil {
		writeField("parallel_tool_calls", []byte("true"))
	}

	for _, field := range options.ExtraBody {
		value, err := encodeFieldValue(field.Value)
		if err != nil {
			return nil, fmt.Errorf("encode extra body field %q: %w", field.Name, err)
		}
		writeField(field.Name, value)
	}

	buffer.WriteByte('}')
	return buffer.Bytes(), nil
}

// encodeInput builds the Responses `input` array. The turn-context block leads
// as the first user item; the remaining history goes through the shared P0-16
// normalization so blank assistant turns and suggest_command ack injection
// behave exactly as they do for chat-completions.
func encodeInput(req ChatRequest) ([]byte, error) {
	messages := req.Messages
	if req.TurnContext != nil {
		leading := make([]protocol.Message, 0, len(messages)+1)
		leading = append(leading, protocol.Message{Role: protocol.RoleUser, Content: protocol.Text(*req.TurnContext)})
		leading = append(leading, messages...)
		messages = leading
	}

	projected := openaicompat.Assemble(nil, messages, nil, nil)

	var buffer bytes.Buffer
	buffer.WriteByte('[')
	first := true
	appendItem := func(encode func(*bytes.Buffer) error) error {
		if !first {
			buffer.WriteByte(',')
		}
		first = false
		return encode(&buffer)
	}

	for _, message := range projected {
		switch value := message.(type) {
		case openaicompat.UserMessage:
			parts := value.Content
			if err := appendItem(func(target *bytes.Buffer) error {
				return encodeMessageContent(target, "user", "input_text", parts)
			}); err != nil {
				return nil, err
			}
		case openaicompat.AssistantMessage:
			if value.Content != nil && len(*value.Content) > 0 {
				parts := *value.Content
				if err := appendItem(func(target *bytes.Buffer) error {
					return encodeAssistantText(target, parts)
				}); err != nil {
					return nil, err
				}
			}
			for _, call := range value.ToolCalls {
				call := call
				if err := appendItem(func(target *bytes.Buffer) error {
					encodeFunctionCall(target, call)
					return nil
				}); err != nil {
					return nil, err
				}
			}
		case openaicompat.ToolMessage:
			if err := appendItem(func(target *bytes.Buffer) error {
				encodeFunctionCallOutput(target, value.ToolCallID, value.Content)
				return nil
			}); err != nil {
				return nil, err
			}
		}
	}

	buffer.WriteByte(']')
	return buffer.Bytes(), nil
}

// encodeAssistantText writes the assistant turn in the documented
// EasyInputMessageParam replay shape: a plain role/content message whose content
// is a JSON string.
//
//	{"role":"assistant","content":"..."}
//
// The content list of a plain role/content item accepts only
// input_text|input_image|input_file; output_text is a member of an explicit
// output-message item (which also requires type and status). A string is the
// documented way to replay assistant history, so the projected text parts are
// flattened into one string. Multiple parts (rare: distinct text blocks around
// tool calls) are joined with a newline so block boundaries survive; the shared
// P0-16 projection drops blank assistant turns before this point.
func encodeAssistantText(buffer *bytes.Buffer, parts []openaicompat.ContentPart) error {
	texts := make([]string, len(parts))
	for index, part := range parts {
		texts[index] = part.Text
	}
	buffer.WriteString(`{"role":"assistant","content":`)
	writeJSONString(buffer, strings.Join(texts, "\n"))
	buffer.WriteByte('}')
	return nil
}

// encodeMessageContent writes one user message item:
//
//	{"role":..., "content":[{"type":<textType>,"text":...}, ...]}
//
// A text part is always present for a projected message; the shared
// projection drops empty messages before this point.
func encodeMessageContent(buffer *bytes.Buffer, role, textType string, parts []openaicompat.ContentPart) error {
	buffer.WriteString(`{"role":`)
	writeJSONString(buffer, role)
	buffer.WriteString(`,"content":[`)
	for index, part := range parts {
		if index > 0 {
			buffer.WriteByte(',')
		}
		buffer.WriteString(`{"type":`)
		writeJSONString(buffer, textType)
		buffer.WriteString(`,"text":`)
		writeJSONString(buffer, part.Text)
		buffer.WriteByte('}')
	}
	buffer.WriteString(`]}`)
	return nil
}

// encodeFunctionCall writes one assistant tool call as a Responses
// function_call item. The call id is the relayed block id verbatim (R2).
func encodeFunctionCall(buffer *bytes.Buffer, call openaicompat.ToolCall) {
	buffer.WriteString(`{"type":"function_call","call_id":`)
	writeJSONString(buffer, call.ID)
	buffer.WriteString(`,"name":`)
	writeJSONString(buffer, call.Name)
	buffer.WriteString(`,"arguments":`)
	writeJSONString(buffer, call.ArgumentsJSON)
	buffer.WriteByte('}')
}

// encodeFunctionCallOutput writes one tool result as a Responses
// function_call_output item, in stream order.
func encodeFunctionCallOutput(buffer *bytes.Buffer, callID, output string) {
	buffer.WriteString(`{"type":"function_call_output","call_id":`)
	writeJSONString(buffer, callID)
	buffer.WriteString(`,"output":`)
	writeJSONString(buffer, output)
	buffer.WriteByte('}')
}

// encodeTools renders the flat Responses function-tool array:
//
//	{"type":"function","name":...,"description":...,"parameters":<schema>}
//
// The order matches the chat-completions tool list exactly; only the nesting
// differs.
func encodeTools(definitions []tools.ToolDefinition) ([]byte, error) {
	var buffer bytes.Buffer
	buffer.WriteByte('[')
	for index, definition := range definitions {
		if index > 0 {
			buffer.WriteByte(',')
		}
		buffer.WriteString(`{"type":"function","name":`)
		writeJSONString(&buffer, definition.Name)
		buffer.WriteString(`,"description":`)
		writeJSONString(&buffer, definition.Description)
		buffer.WriteString(`,"parameters":`)
		parameters, err := definition.ParameterBytes()
		if err != nil {
			return nil, err
		}
		buffer.Write(parameters)
		buffer.WriteByte('}')
	}
	buffer.WriteByte(']')
	return buffer.Bytes(), nil
}

// encodeReasoning renders {"effort":...,"summary":...}, omitting empty
// members. It reports false when there is nothing to write.
func encodeReasoning(reasoning *Reasoning) ([]byte, bool, error) {
	fields := make([]Field, 0, 2)
	if reasoning.Effort != "" {
		fields = append(fields, Field{Name: "effort", Value: reasoning.Effort})
	}
	if reasoning.Summary != "" {
		fields = append(fields, Field{Name: "summary", Value: reasoning.Summary})
	}
	if len(fields) == 0 {
		return nil, false, nil
	}

	var buffer bytes.Buffer
	if err := writeFieldObject(&buffer, fields); err != nil {
		return nil, false, err
	}
	return buffer.Bytes(), true, nil
}

func hasExtraBodyField(fields []Field, name string) bool {
	for _, field := range fields {
		if field.Name == name {
			return true
		}
	}
	return false
}

// encodeFieldValue renders an extra-body value as compact JSON without HTML
// escaping. []Field is treated as an ordered object so nested operator values
// can keep their key order (the same rule openaiendpoint applies).
func encodeFieldValue(value any) ([]byte, error) {
	if fields, ok := value.([]Field); ok {
		var buffer bytes.Buffer
		if err := writeFieldObject(&buffer, fields); err != nil {
			return nil, err
		}
		return buffer.Bytes(), nil
	}

	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buffer.Bytes(), []byte{'\n'}), nil
}

func writeFieldObject(buffer *bytes.Buffer, fields []Field) error {
	buffer.WriteByte('{')
	for index, field := range fields {
		if index > 0 {
			buffer.WriteByte(',')
		}
		writeJSONString(buffer, field.Name)
		buffer.WriteByte(':')
		value, err := encodeFieldValue(field.Value)
		if err != nil {
			return err
		}
		buffer.Write(value)
	}
	buffer.WriteByte('}')
	return nil
}

func writeJSONString(buffer *bytes.Buffer, value string) {
	buffer.Write(mustJSONString(value))
}

// mustJSONString encodes a string as compact JSON without HTML escaping. The
// encoder cannot fail for a Go string.
func mustJSONString(value string) []byte {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	_ = encoder.Encode(value)
	return bytes.TrimSuffix(buffer.Bytes(), []byte{'\n'})
}
