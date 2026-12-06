// Package openaiendpoint ports the custom OpenAI-compatible chat-completions
// adapter from atuin-ai-core's llm/openai_endpoint.gleam. It owns where the
// request goes and how it authenticates; message projection and wire encoding
// are shared with the other adapters via openaicompat.
//
// The request body is deliberately minimal (stream, model, messages, tools)
// because strict servers reject fields they do not recognise. Operators add
// engine-specific fields through ExtraBody. goatuin additionally writes the
// configured sampling knobs (temperature, max_completion_tokens) when the
// ChatRequest carries them, following the hosted OpenRouter path; the pinned
// reference custom endpoint does not send them, but goatuin documents the
// config keys as live and SECURITY.md relies on max_tokens.
package openaiendpoint

import (
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
)

// Scheme is the transport scheme of the upstream endpoint.
type Scheme string

const (
	// SchemeHTTP sends plain HTTP.
	SchemeHTTP Scheme = "http"
	// SchemeHTTPS sends TLS-protected HTTP.
	SchemeHTTPS Scheme = "https"
)

// Header is one ordered request header template. Values may reference
// Placeholder, which is expanded from the configured API key.
type Header struct {
	Name  string
	Value string
}

// Field is one ordered JSON object member. It is used both for operator
// supplied extra request-body fields and for nested JSON objects, so callers
// can preserve key order where the upstream wire shape requires it.
type Field struct {
	Name  string
	Value any
}

// Options is a validated endpoint configuration. Build it with NewOptions;
// the fields are exported for the driver's introspection, not for direct
// construction.
type Options struct {
	// Scheme is http or https.
	Scheme Scheme
	// Host is the endpoint host without a port.
	Host string
	// Port is nil when the scheme default (80/443) applies.
	Port *int
	// Path is the full request path, ending in "/chat/completions".
	Path string
	// Query is the endpoint URL's query string, sent through verbatim
	// (for example Azure's api-version).
	Query *string
	// Headers is fully resolved: Placeholder is expanded and a content-type
	// header is ensured.
	Headers []Header
	// Model is sent verbatim as the body's model field.
	Model string
	// ExtraBody is merged into the request body after the adapter-owned
	// fields.
	ExtraBody []Field
}

// String renders a redacted summary. Header values are omitted because they
// may carry a resolved API key (the default auth template is expanded by
// NewOptions); use the fields directly when a caller genuinely needs them.
// Config/Model formatting uses its own redacted forms, but this keeps a bare
// Options safe under %v/%+v too.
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
	out.WriteByte('}')
	return out.String()
}

// GoString keeps %#v from printing expanded header values.
func (options Options) GoString() string {
	return options.String()
}

// ReservedBodyFields are owned by the adapter; ExtraBody may not override
// them. Mirrors reserved_body_fields in openai_endpoint.gleam. The goatuin
// sampling fields (max_completion_tokens, temperature) are deliberately not
// reserved: an explicit extra_body value wins over the resolved config value,
// so PrepareRequest skips its own write instead of rejecting the config.
var ReservedBodyFields = []string{"stream", "model", "messages", "tools"}

// Placeholder is the API-key template token expanded inside header values.
const Placeholder = "{{api_key}}"

// hostResolver resolves a hostname to the addresses checked for link-local
// and cloud-metadata destinations. It is a package variable so tests can
// substitute a deterministic resolver and never touch the network.
type hostResolver func(host string) ([]net.IP, error)

var resolveHost hostResolver = net.LookupIP

// NewOptions validates an endpoint URL (with or without the trailing
// "/chat/completions") into Options. Errors are operator-facing configuration
// messages.
//
// headers values may reference Placeholder. A nil headers slice means the
// default: Authorization: Bearer {{api_key}} when an API key is configured, and
// no auth header otherwise (local engines such as Ollama). An explicit list
// replaces the default entirely; the operator controls exactly what is sent.
//
// Endpoint hosts resolving to link-local addresses or known cloud-metadata
// endpoints are rejected (DEV-2); loopback and RFC1918/private addresses stay
// allowed for self-hosted engines.
//
// The source calls this function options; Go cannot give a function and its
// result type the same name, so the constructor is NewOptions.
func NewOptions(endpoint string, apiKey *string, headers []Header, extraBody []Field, model string) (Options, error) {
	return newOptions(resolveHost, endpoint, apiKey, headers, extraBody, model)
}

func newOptions(resolve hostResolver, endpoint string, apiKey *string, headers []Header, extraBody []Field, model string) (Options, error) {
	parsed, err := url.Parse(endpoint)
	if err != nil {
		return Options{}, fmt.Errorf("invalid endpoint URL: %s", endpoint)
	}

	// uri.parse lowercases the scheme before openai_endpoint inspects it.
	schemeName := strings.ToLower(parsed.Scheme)
	var scheme Scheme
	switch schemeName {
	case "http":
		scheme = SchemeHTTP
	case "https":
		scheme = SchemeHTTPS
	case "":
		return Options{}, fmt.Errorf("endpoint URL must include http:// or https://: %s", endpoint)
	default:
		return Options{}, fmt.Errorf(
			"unsupported scheme %q in endpoint URL (use http:// or https://): %s",
			schemeName,
			endpoint,
		)
	}

	host := parsed.Hostname()
	if host == "" {
		return Options{}, fmt.Errorf("endpoint URL must include a host: %s", endpoint)
	}

	if err := checkEndpointHost(resolve, host, endpoint); err != nil {
		return Options{}, err
	}

	var port *int
	if value := parsed.Port(); value != "" {
		number, err := strconv.Atoi(value)
		if err != nil {
			return Options{}, fmt.Errorf("invalid endpoint URL: %s", endpoint)
		}
		port = &number
	}

	resolvedHeaders, err := resolveHeaders(headers, apiKey)
	if err != nil {
		return Options{}, err
	}

	checkedBody, err := checkReservedFields(extraBody)
	if err != nil {
		return Options{}, err
	}

	var query *string
	if parsed.RawQuery != "" || parsed.ForceQuery {
		value := parsed.RawQuery
		query = &value
	}

	return Options{
		Scheme:    scheme,
		Host:      host,
		Port:      port,
		Path:      chatCompletionsPath(parsed.EscapedPath()),
		Query:     query,
		Headers:   resolvedHeaders,
		Model:     model,
		ExtraBody: checkedBody,
	}, nil
}

// metadataIPv4 and metadataIPv6 are the named cloud-metadata endpoints.
// 169.254.169.254 is already inside the link-local range but is kept explicit;
// fd00:ec2::254 is AWS's IPv6 metadata endpoint and is not link-local.
var (
	metadataIPv4 = net.ParseIP("169.254.169.254")
	metadataIPv6 = net.ParseIP("fd00:ec2::254")
)

// checkEndpointHost rejects a literal IP or any address a hostname resolves to
// that is link-local or a known cloud-metadata endpoint.
func checkEndpointHost(resolve hostResolver, host, endpoint string) error {
	// A bracketed IPv6 literal may carry a zone ("fe80::1%eth0"); parse the
	// address part so it is still classified as an IP rather than looked up.
	candidate := host
	if zone := strings.LastIndexByte(candidate, '%'); zone >= 0 {
		candidate = candidate[:zone]
	}
	if ip := net.ParseIP(candidate); ip != nil {
		if isBlockedEndpointIP(ip) {
			return blockedEndpointError(endpoint)
		}
		return nil
	}

	addresses, err := resolve(host)
	if err != nil {
		// An unresolvable host cannot be classified here; leave the
		// reachability failure to request time rather than rejecting a
		// configuration whose hostname may resolve later (container DNS
		// often does).
		return nil
	}
	for _, ip := range addresses {
		if isBlockedEndpointIP(ip) {
			return blockedEndpointError(endpoint)
		}
	}
	return nil
}

// isBlockedEndpointIP reports link-local addresses (169.254.0.0/16, fe80::/10)
// and the named metadata endpoints. Loopback and RFC1918/unique-local addresses
// are intentionally allowed so local engines keep working.
func isBlockedEndpointIP(ip net.IP) bool {
	if ip.IsLinkLocalUnicast() {
		return true
	}
	return ip.Equal(metadataIPv4) || ip.Equal(metadataIPv6)
}

func blockedEndpointError(endpoint string) error {
	return fmt.Errorf(
		"endpoint URL %q resolves to a link-local or metadata address, which is not allowed",
		endpoint,
	)
}

// chatCompletionsPath appends "/chat/completions" unless the operator already
// pasted the full endpoint URL including it.
func chatCompletionsPath(path string) string {
	base := strings.TrimSuffix(path, "/")
	if strings.HasSuffix(base, "/chat/completions") {
		return base
	}
	return base + "/chat/completions"
}

func resolveHeaders(headers []Header, apiKey *string) ([]Header, error) {
	templates := headers
	if headers == nil {
		if apiKey != nil {
			templates = []Header{{Name: "authorization", Value: "Bearer " + Placeholder}}
		} else {
			templates = nil
		}
	}

	expanded := make([]Header, 0, len(templates)+1)
	for _, header := range templates {
		value, err := expandAPIKey(header.Value, apiKey)
		if err != nil {
			return nil, err
		}
		expanded = append(expanded, Header{Name: header.Name, Value: value})
	}

	return ensureContentType(expanded), nil
}

func expandAPIKey(value string, apiKey *string) (string, error) {
	if !strings.Contains(value, Placeholder) {
		return value, nil
	}
	if apiKey == nil {
		return "", fmt.Errorf(
			"header value %q references %s but no API key is configured",
			value,
			Placeholder,
		)
	}
	return strings.ReplaceAll(value, Placeholder, *apiKey), nil
}

func ensureContentType(headers []Header) []Header {
	for _, header := range headers {
		if strings.ToLower(header.Name) == "content-type" {
			return headers
		}
	}
	return append([]Header{{Name: "content-type", Value: "application/json"}}, headers...)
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
