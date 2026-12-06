package webtools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Method is the HTTP method of a web-tool request. It mirrors the Gleam
// web_tools.Method union.
type Method uint8

const (
	// Get is an HTTP GET request.
	Get Method = iota
	// Post is an HTTP POST request.
	Post
)

// Header is one ordered request header.
type Header struct {
	Name  string
	Value string
}

// HTTPRequest is one outbound web-tool request. Timeout is the transport
// timeout for the whole request.
type HTTPRequest struct {
	Method  Method
	URL     string
	Headers []Header
	Body    string
	Timeout time.Duration
}

// Response is the transport's status and body. Non-2xx statuses are ordinary
// responses, not errors: the executors own what an upstream error means.
type Response struct {
	Status int
	Body   string
}

// Transport performs one HTTP request. The context bounds the whole call:
// P1-06 cancels it on client disconnect, and the request's Timeout is an
// additional bound applied by the transport implementation. Transport-level
// failures (timeouts, DNS, refused connections) come back as an error message.
type Transport func(context.Context, HTTPRequest) (Response, error)

// ErrNoTransport is the explicit configuration error for an Env built without
// an injected Transport. The executors never fall back to a live client: a
// missing transport is a wiring bug, not an invitation to touch the network.
var ErrNoTransport = errors.New("webtools: no transport configured")

// Env carries the provider credentials and the injected transport. An empty
// key means unconfigured; the tool degrades to an error result rather than
// attempting an unauthenticated call. Transport is required.
type Env struct {
	BraveAPIKey     string
	FirecrawlAPIKey string
	Transport       Transport
}

const braveSearchEndpoint = "https://api.search.brave.com/res/v1/web/search?"

// maxQueryBytes is the DEV-6 cap on a model-supplied search query. It is
// counted in bytes, not runes.
const maxQueryBytes = 2048

// Search executes the web_search tool against the Brave Search API and shapes
// the result content. An error return becomes an error tool result.
func Search(ctx context.Context, env Env, input any) (string, error) {
	query, ok := requiredStringParam(input, "query")
	if !ok {
		return "", errors.New("web_search requires 'query' parameter")
	}
	if len([]byte(query)) > maxQueryBytes {
		return "", errors.New("web_search query exceeds 2048-byte limit")
	}
	if env.BraveAPIKey == "" {
		return "", errors.New("Brave API key not configured")
	}
	transport, err := transportFor(env)
	if err != nil {
		return "", err
	}

	request := HTTPRequest{
		Method: Get,
		URL: braveSearchEndpoint + encodeQuery([][2]string{
			{"q", query},
			{"count", "5"},
			{"search_lang", "en"},
		}),
		Headers: []Header{
			{Name: "X-Subscription-Token", Value: env.BraveAPIKey},
			{Name: "Accept", Value: "application/json"},
		},
		Body:    "",
		Timeout: 10 * time.Second,
	}

	response, err := transport(ctx, request)
	if err != nil {
		return "", errors.New("Search failed: " + err.Error())
	}

	switch response.Status {
	case 200:
		var decoded any
		if err := json.Unmarshal([]byte(response.Body), &decoded); err != nil {
			return "", errors.New("Search failed: invalid JSON response")
		}
		shaped, err := BraveResults(decoded)
		if err != nil {
			return "", errors.New("Search failed: unexpected response format")
		}
		return shaped, nil
	case 429:
		return "", errors.New("Rate limit exceeded")
	default:
		return "", fmt.Errorf("Search failed: HTTP %d", response.Status)
	}
}

func transportFor(env Env) (Transport, error) {
	if env.Transport == nil {
		return nil, ErrNoTransport
	}
	return env.Transport, nil
}

func requiredStringParam(input any, name string) (string, bool) {
	object, ok := input.(map[string]any)
	if !ok {
		return "", false
	}
	value, ok := object[name].(string)
	return value, ok
}

func encodeQuery(pairs [][2]string) string {
	encoded := make([]string, 0, len(pairs))
	for _, pair := range pairs {
		encoded = append(encoded, queryEscape(pair[0])+"="+queryEscape(pair[1]))
	}
	return strings.Join(encoded, "&")
}

// queryEscape percent-encodes a query component exactly like Gleam's
// uri.query_to_string: alphanumerics and !$'()*+-._~ stay literal, everything
// else becomes uppercase %XX (space is %20, never +).
func queryEscape(value string) string {
	const hexDigits = "0123456789ABCDEF"

	var builder strings.Builder
	for index := 0; index < len(value); index++ {
		char := value[index]
		if percentOK(char) {
			builder.WriteByte(char)
			continue
		}
		builder.WriteByte('%')
		builder.WriteByte(hexDigits[char>>4])
		builder.WriteByte(hexDigits[char&0x0F])
	}
	return builder.String()
}

func percentOK(char byte) bool {
	switch char {
	case '!', '$', '\'', '(', ')', '*', '+', '-', '.', '_', '~':
		return true
	}
	return char >= '0' && char <= '9' ||
		char >= 'A' && char <= 'Z' ||
		char >= 'a' && char <= 'z'
}
