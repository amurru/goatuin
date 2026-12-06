package openaiendpoint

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
	"github.com/amurru/goatuin/internal/tools"
)

// Request is the HTTP request type PrepareRequest returns. It is an alias
// rather than a new type so the net/http-free provider seam (internal/provider)
// can name the exact same *http.Request without importing net/http, which
// blueprint 3.2 confines to the HTTP surface and this package. See the
// Provider interface in internal/provider.
type Request = http.Request

// ChatRequest is the provider-agnostic input for one LLM call. System and
// TurnContext stay separate from Messages because they are per-call framing,
// not conversation history.
type ChatRequest struct {
	System      *string
	Messages    []protocol.Message
	TurnContext *string
	// Tools is nil when the request carries no tool definitions. A non-nil
	// empty slice still emits "tools":[].
	Tools []tools.ToolDefinition
	// Temperature, when non-nil, is written as the body's temperature. It is a
	// goatuin addition to the deliberately minimal reference adapter: the
	// config documents the knob as live (and the hosted path applies it).
	Temperature *float64
	// MaxTokens, when non-nil, is written as max_completion_tokens (the hosted
	// path's key) so the operator's memory ceiling is enforced upstream.
	MaxTokens *int
}

// HTTPDoer executes a prepared request. It is the small injectable seam the
// P1 driver uses for real calls and tests use to capture request bytes without
// a live upstream. Retries, deadlines, and streaming live above this seam.
type HTTPDoer interface {
	Do(request *http.Request) (*http.Response, error)
}

// PrepareRequest targets the configured endpoint with a POST whose body is the
// chat-completions object in pinned key order:
//
//	{"tools"?, "stream": true, "model": ..., "messages": [...],
//	 "max_completion_tokens"?, "temperature"?, ...extraBody}
//
// Messages use the leading-turn-context layout (turn context first, no
// cache_control); tools use the shared encoder. The two sampling fields are
// written only when the request carries them; an operator ExtraBody field with
// the same name wins (see body). The caller supplies the context that bounds
// the eventual upstream call.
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
	// Options.Path keeps the URI parser's percent-encoded spelling, matching
	// the reference's path field. Rebuild the decoded Path plus RawPath so
	// URL.String preserves that spelling on the wire.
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
	messages := openaicompat.AssembleLeadingContext(req.System, req.Messages, req.TurnContext)
	encodedMessages, err := openaicompat.EncodeMessages(messages)
	if err != nil {
		return nil, err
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
		encodedTools, err := tools.EncodeTools(req.Tools)
		if err != nil {
			return nil, err
		}
		writeField("tools", encodedTools)
	}

	writeField("stream", []byte("true"))
	writeField("model", mustJSONString(options.Model))
	writeField("messages", encodedMessages)

	// Sampling overrides are a goatuin application of the hosted OpenRouter
	// path. They are written in a pinned order (max_completion_tokens before
	// temperature) and only when set. ReservedBodyFields deliberately does not
	// include them: an explicit operator ExtraBody field with the same name
	// wins over the resolved config value (the same "explicit body wins" rule
	// mergeBody uses), and the sampled key is simply skipped so the body never
	// carries the member twice.
	if req.MaxTokens != nil && !hasExtraBodyField(options.ExtraBody, "max_completion_tokens") {
		writeField("max_completion_tokens", []byte(strconv.Itoa(*req.MaxTokens)))
	}
	if req.Temperature != nil && !hasExtraBodyField(options.ExtraBody, "temperature") {
		value, err := encodeFieldValue(*req.Temperature)
		if err != nil {
			return nil, fmt.Errorf("encode temperature: %w", err)
		}
		writeField("temperature", value)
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

// hasExtraBodyField reports whether the operator's extra body already carries
// name. A duplicate is intentionally not rejected: the explicit body wins and
// body skips its own write.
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
// can keep their key order.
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
