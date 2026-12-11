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
//
// SearchProvider selects the web_search backend ("brave", "firecrawl",
// "searxng", "exa", or "tavily"). The empty string keeps the historical Brave
// behavior.
type Env struct {
	SearchProvider  string
	BraveAPIKey     string
	FirecrawlAPIKey string
	ExaAPIKey       string
	TavilyAPIKey    string
	SearxngURL      string
	Transport       Transport
}

const (
	braveSearchEndpoint     = "https://api.search.brave.com/res/v1/web/search?"
	firecrawlSearchEndpoint = "https://api.firecrawl.dev/v2/search"
	exaSearchEndpoint       = "https://api.exa.ai/search"
	tavilySearchEndpoint    = "https://api.tavily.com/search"
)

// maxQueryBytes is the DEV-6 cap on a model-supplied search query. It is
// counted in bytes, not runes.
const maxQueryBytes = 2048

// Search executes the web_search tool against the configured provider and
// shapes the result content. An error return becomes an error tool result.
func Search(ctx context.Context, env Env, input any) (string, error) {
	query, ok := requiredStringParam(input, "query")
	if !ok {
		return "", errors.New("web_search requires 'query' parameter")
	}
	if len([]byte(query)) > maxQueryBytes {
		return "", errors.New("web_search query exceeds 2048-byte limit")
	}

	switch strings.ToLower(env.SearchProvider) {
	case "", "brave":
		return braveSearch(ctx, env, query)
	case "firecrawl":
		return firecrawlSearch(ctx, env, query)
	case "searxng":
		return searxngSearch(ctx, env, query)
	case "exa":
		return exaSearch(ctx, env, query)
	case "tavily":
		return tavilySearch(ctx, env, query)
	case "duckduckgo":
		return duckduckgoSearch(ctx, env, query)
	default:
		return "", fmt.Errorf("unknown search provider %q", env.SearchProvider)
	}
}

func braveSearch(ctx context.Context, env Env, query string) (string, error) {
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
	return executeSearch(ctx, transport, request, BraveResults)
}

func firecrawlSearch(ctx context.Context, env Env, query string) (string, error) {
	if env.FirecrawlAPIKey == "" {
		return "", errors.New("Firecrawl API key not configured")
	}
	transport, err := transportFor(env)
	if err != nil {
		return "", err
	}

	request := HTTPRequest{
		Method: Post,
		URL:    firecrawlSearchEndpoint,
		Headers: []Header{
			{Name: "Authorization", Value: "Bearer " + env.FirecrawlAPIKey},
			{Name: "Content-Type", Value: "application/json"},
		},
		Body:    `{"query":` + jsonString(query) + `,"limit":5}`,
		Timeout: 15 * time.Second,
	}
	return executeSearch(ctx, transport, request, FirecrawlSearchResults)
}

func searxngSearch(ctx context.Context, env Env, query string) (string, error) {
	if env.SearxngURL == "" {
		return "", errors.New("SearXNG URL not configured")
	}
	transport, err := transportFor(env)
	if err != nil {
		return "", err
	}

	request := HTTPRequest{
		Method: Get,
		URL: strings.TrimSuffix(env.SearxngURL, "/") + "/search?" + encodeQuery([][2]string{
			{"q", query},
			{"format", "json"},
		}),
		Headers: []Header{
			{Name: "Accept", Value: "application/json"},
		},
		Body:    "",
		Timeout: 10 * time.Second,
	}
	return executeSearch(ctx, transport, request, SearxngResults)
}

func exaSearch(ctx context.Context, env Env, query string) (string, error) {
	if env.ExaAPIKey == "" {
		return "", errors.New("Exa API key not configured")
	}
	transport, err := transportFor(env)
	if err != nil {
		return "", err
	}

	request := HTTPRequest{
		Method: Post,
		URL:    exaSearchEndpoint,
		Headers: []Header{
			{Name: "x-api-key", Value: env.ExaAPIKey},
			{Name: "Content-Type", Value: "application/json"},
		},
		Body:    `{"query":` + jsonString(query) + `,"numResults":5}`,
		Timeout: 15 * time.Second,
	}
	return executeSearch(ctx, transport, request, ExaResults)
}

func tavilySearch(ctx context.Context, env Env, query string) (string, error) {
	if env.TavilyAPIKey == "" {
		return "", errors.New("Tavily API key not configured")
	}
	transport, err := transportFor(env)
	if err != nil {
		return "", err
	}

	request := HTTPRequest{
		Method: Post,
		URL:    tavilySearchEndpoint,
		Headers: []Header{
			{Name: "Authorization", Value: "Bearer " + env.TavilyAPIKey},
			{Name: "Content-Type", Value: "application/json"},
		},
		Body:    `{"query":` + jsonString(query) + `,"max_results":5}`,
		Timeout: 15 * time.Second,
	}
	return executeSearch(ctx, transport, request, TavilyResults)
}

// executeSearch performs one search request and maps the response onto the
// fixed client-visible shapes shared by every provider.
func executeSearch(ctx context.Context, transport Transport, request HTTPRequest, shape func(any) (string, error)) (string, error) {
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
		shaped, err := shape(decoded)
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

// duckduckgoSearchEndpoint is the no-JavaScript lite page. DuckDuckGo has no
// official search API, so this provider is best-effort HTML scraping.
const duckduckgoSearchEndpoint = "https://lite.duckduckgo.com/lite/"

// duckduckgoUserAgent is a desktop browser string; DuckDuckGo's anomaly
// challenge is more likely for obviously automated agents.
const duckduckgoUserAgent = "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/126.0.0.0 Safari/537.36"

func duckduckgoSearch(ctx context.Context, env Env, query string) (string, error) {
	transport, err := transportFor(env)
	if err != nil {
		return "", err
	}

	request := HTTPRequest{
		Method: Post,
		URL:    duckduckgoSearchEndpoint,
		Headers: []Header{
			{Name: "Content-Type", Value: "application/x-www-form-urlencoded"},
			{Name: "Accept", Value: "text/html"},
			{Name: "User-Agent", Value: duckduckgoUserAgent},
		},
		Body:    "q=" + queryEscape(query) + "&kl=us-en",
		Timeout: 10 * time.Second,
	}

	response, err := transport(ctx, request)
	if err != nil {
		return "", errors.New("Search failed: " + err.Error())
	}

	switch response.Status {
	case 200:
		if isDuckDuckGoChallenge(response.Body) {
			return "", errors.New("Search failed: DuckDuckGo returned a bot challenge")
		}
		return DuckDuckGoResults(response.Body), nil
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
