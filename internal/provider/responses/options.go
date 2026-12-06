// Package responses implements the OpenAI /v1/responses adapter: endpoint
// validation in the openaiendpoint (P0-18) family plus conversion of the
// internal chat request into the Responses API request body.
//
// Unlike the chat-completions adapter there is no Gleam reference for this
// surface; the OpenAI Responses API reference is the oracle. Request field and
// item-type names were checked against the current reference with Context7
// during implementation: the body accepts model, instructions, input, tools,
// store, parallel_tool_calls, max_output_tokens, temperature and reasoning
// ({effort, summary}); input items are user messages with input_text content,
// assistant history as a plain string content item ({role, content}), function
// call items ({type, call_id, name, arguments}), and function_call_output items
// ({type, call_id, output}); function tools use the flat
// {type, name, description, parameters} shape (no chat-completions "function"
// nesting).
//
// Streaming is P2-02's file; this package's Provider leaves that seam in
// provider.go.
package responses

import (
	"fmt"
	"strings"

	"github.com/amurru/goatuin/internal/provider/openaiendpoint"
)

// Scheme is the transport scheme of the upstream endpoint. It aliases the
// shared openaiendpoint vocabulary so both adapters validate identically.
type Scheme = openaiendpoint.Scheme

const (
	// SchemeHTTP sends plain HTTP.
	SchemeHTTP = openaiendpoint.SchemeHTTP
	// SchemeHTTPS sends TLS-protected HTTP.
	SchemeHTTPS = openaiendpoint.SchemeHTTPS
)

// Header is one ordered request header template. Values may reference
// Placeholder, which is expanded from the configured API key.
type Header = openaiendpoint.Header

// Field is one ordered JSON object member, used for operator-supplied extra
// request-body fields (and for nested objects, preserving key order).
type Field = openaiendpoint.Field

// Placeholder is the API-key template token expanded inside header values.
const Placeholder = openaiendpoint.Placeholder

// Reasoning is the per-model Responses reasoning override. The zero value
// means "unset"; a field is written only when non-empty.
type Reasoning struct {
	Effort  string
	Summary string
}

// IsZero reports whether no reasoning field is configured.
func (reasoning Reasoning) IsZero() bool {
	return reasoning.Effort == "" && reasoning.Summary == ""
}

// Options is a validated Responses endpoint configuration. Build it with
// NewOptions (or via the config composition root); the fields are exported for
// the driver's introspection, not for direct construction.
type Options struct {
	// Scheme is http or https.
	Scheme Scheme
	// Host is the endpoint host without a port.
	Host string
	// Port is nil when the scheme default (80/443) applies.
	Port *int
	// Path is the full request path, ending in "/responses".
	Path string
	// Query is the endpoint URL's query string, sent through verbatim.
	Query *string
	// Headers is fully resolved: Placeholder is expanded and a content-type
	// header is ensured.
	Headers []Header
	// Model is sent verbatim as the body's model field.
	Model string
	// ExtraBody is merged into the request body after the adapter-owned
	// fields.
	ExtraBody []Field

	// Temperature, MaxTokens, and Reasoning are the resolved per-model
	// parameters. PrepareRequest prefers a per-call request value and falls
	// back to these when the call leaves one unset (the Responses driver path
	// carries its parameters through this immutable per-model snapshot).
	Temperature *float64
	MaxTokens   *int
	Reasoning   *Reasoning
}

// String renders a redacted summary. Header values are omitted because they
// may carry a resolved API key; use the fields directly when a caller
// genuinely needs them.
func (options Options) String() string {
	var out strings.Builder
	fmt.Fprintf(&out, "Options{scheme:%s host:%s path:%s model:%s headers:[",
		options.Scheme, options.Host, options.Path, options.Model)
	for index, header := range options.Headers {
		if index > 0 {
			out.WriteByte(' ')
		}
		out.WriteString(header.Name)
	}
	out.WriteByte(']')
	if options.Port != nil {
		fmt.Fprintf(&out, " port:%d", *options.Port)
	}
	if options.Query != nil {
		fmt.Fprintf(&out, " query:%q", *options.Query)
	}
	if options.Reasoning != nil {
		fmt.Fprintf(&out, " reasoning:%s/%s", options.Reasoning.Effort, options.Reasoning.Summary)
	}
	out.WriteByte('}')
	return out.String()
}

// GoString keeps %#v from printing expanded header values.
func (options Options) GoString() string {
	return options.String()
}

// ReservedBodyFields are owned by the adapter; ExtraBody may not override
// them. `store` is reserved so an operator cannot re-enable provider-side
// retention (D3/review item 9); the stateless layout also owns the whole
// conversation input and the tools/instruction framing.
var ReservedBodyFields = []string{
	"stream",
	"model",
	"input",
	"instructions",
	"tools",
	"parallel_tool_calls",
	"previous_response_id",
	"store",
}

// NewOptions validates an endpoint URL (with or without a trailing
// "/responses", and also tolerating a full "/chat/completions" URL as the
// base) into Options.
//
// It delegates scheme, host, DEV-2 link-local/metadata rejection, header
// resolution and content-type handling to openaiendpoint, so the Responses
// adapter inherits exactly the P0-18 validation family; it then adapts the
// path suffix and enforces the Responses-specific reserved body keys.
//
// headers values may reference Placeholder. A nil headers slice means the
// default: Authorization: Bearer {{api_key}} when an API key is configured,
// and no auth header otherwise. An explicit list replaces the default
// entirely.
func NewOptions(endpoint string, apiKey *string, headers []Header, extraBody []Field, model string) (Options, error) {
	// The base validation is the shared P0-18 family. Passing nil extra body
	// keeps its chat-completions reserved-key check out of the way; the
	// Responses reserved set is enforced below.
	base, err := openaiendpoint.NewOptions(endpoint, apiKey, headers, nil, model)
	if err != nil {
		return Options{}, err
	}

	checkedBody, err := checkReservedFields(extraBody)
	if err != nil {
		return Options{}, err
	}

	return Options{
		Scheme:    base.Scheme,
		Host:      base.Host,
		Port:      base.Port,
		Path:      responsesPath(base.Path),
		Query:     base.Query,
		Headers:   base.Headers,
		Model:     base.Model,
		ExtraBody: checkedBody,
	}, nil
}

// WithModelParameters returns a copy carrying the resolved per-model sampling
// and reasoning parameters. A reasoning value with both fields empty is
// treated as unset.
func (options Options) WithModelParameters(temperature *float64, maxTokens *int, reasoning *Reasoning) Options {
	options.Temperature = temperature
	options.MaxTokens = maxTokens
	if reasoning != nil && reasoning.IsZero() {
		reasoning = nil
	}
	options.Reasoning = reasoning
	return options
}

// responsesPath adapts the chat-completions-shaped validated path: it removes
// the "/chat/completions" suffix openaiendpoint appended and appends
// "/responses" unless the operator's base path already ends with it. That
// makes a base URL, a full /chat/completions URL, and a full /responses URL
// all resolve without doubling.
func responsesPath(chatCompletionsPath string) string {
	const chatSuffix = "/chat/completions"
	base := strings.TrimSuffix(chatCompletionsPath, chatSuffix)
	if strings.HasSuffix(base, "/responses") {
		return base
	}
	return base + "/responses"
}

// CheckReservedFields reports whether an extra-body field list overrides a key
// the Responses adapter owns. It exposes the same check NewOptions enforces so
// config load can fail boot for a misconfigured protocol="responses" model
// instead of the instance silently dropping it at runtime.
func CheckReservedFields(extraBody []Field) error {
	_, err := checkReservedFields(extraBody)
	return err
}

func checkReservedFields(extraBody []Field) ([]Field, error) {
	for _, field := range extraBody {
		if isReservedField(field.Name) {
			return nil, fmt.Errorf(
				"request body field %q is set by the adapter and cannot be overridden",
				field.Name,
			)
		}
	}
	return extraBody, nil
}

func isReservedField(name string) bool {
	for _, reserved := range ReservedBodyFields {
		if name == reserved {
			return true
		}
	}
	return false
}
