package openaiendpoint

import (
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/amurru/goatuin/internal/protocol"
	"github.com/amurru/goatuin/internal/tools"
)

// TestMain replaces the package resolver with a deterministic, network-free
// one. Tests that exercise the DEV-2 seam call newOptions with their own
// resolver instead.
func TestMain(m *testing.M) {
	resolveHost = func(host string) ([]net.IP, error) {
		if host == "localhost" {
			return []net.IP{net.IPv4(127, 0, 0, 1)}, nil
		}
		return []net.IP{net.IPv4(93, 184, 216, 34)}, nil
	}
	os.Exit(m.Run())
}

func stringPtr(value string) *string { return &value }

func plainOptions(t *testing.T, endpoint string) Options {
	t.Helper()
	options, err := NewOptions(endpoint, nil, nil, nil, "llama3.3")
	if err != nil {
		t.Fatalf("NewOptions(%q) error = %v", endpoint, err)
	}
	return options
}

func assertErrorContains(t *testing.T, err error, parts ...string) {
	t.Helper()
	if err == nil {
		t.Fatalf("NewOptions() error = nil, want an error containing %q", parts)
	}
	for _, part := range parts {
		if !strings.Contains(err.Error(), part) {
			t.Fatalf("error = %q, want it to contain %q", err.Error(), part)
		}
	}
}

func assertErrorEquals(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil {
		t.Fatalf("NewOptions() error = nil, want %q", want)
	}
	if got := err.Error(); got != want {
		t.Fatalf("error = %q, want %q", got, want)
	}
}

func assertHeaders(t *testing.T, got, want []Header) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("headers = %#v, want %#v", got, want)
	}
}

func headerValue(headers http.Header, name string) (string, bool) {
	for key, values := range headers {
		if strings.EqualFold(key, name) {
			if len(values) == 0 {
				return "", false
			}
			return values[0], true
		}
	}
	return "", false
}

func chatRequest() ChatRequest {
	return ChatRequest{
		System:      stringPtr("system prompt"),
		Messages:    []protocol.Message{{Role: protocol.RoleUser, Content: protocol.Text("hello")}},
		TurnContext: stringPtr("<turn_context>pwd</turn_context>"),
		Tools:       []tools.ToolDefinition{tools.SuggestCommand()},
	}
}

func prepare(t *testing.T, options Options, req ChatRequest) *http.Request {
	t.Helper()
	prepared, err := options.PrepareRequest(context.Background(), req)
	if err != nil {
		t.Fatalf("PrepareRequest() error = %v", err)
	}
	return prepared
}

func requestBody(t *testing.T, request *http.Request) string {
	t.Helper()
	body, err := io.ReadAll(request.Body)
	if err != nil {
		t.Fatalf("read request body: %v", err)
	}
	if err := request.Body.Close(); err != nil {
		t.Fatalf("close request body: %v", err)
	}
	return string(body)
}

// ---------------------------------------------------------------------
// Endpoint URL validation
// ---------------------------------------------------------------------

func TestOllamaStyleEndpoint(t *testing.T) {
	options := plainOptions(t, "http://localhost:11434/v1")

	if options.Scheme != SchemeHTTP {
		t.Fatalf("scheme = %q, want http", options.Scheme)
	}
	if options.Host != "localhost" {
		t.Fatalf("host = %q, want localhost", options.Host)
	}
	if options.Port == nil || *options.Port != 11434 {
		t.Fatalf("port = %v, want 11434", options.Port)
	}
	if options.Path != "/v1/chat/completions" {
		t.Fatalf("path = %q, want /v1/chat/completions", options.Path)
	}
	if options.Query != nil {
		t.Fatalf("query = %v, want nil", options.Query)
	}
}

func TestHTTPSRootEndpoint(t *testing.T) {
	options := plainOptions(t, "https://api.example.com")

	if options.Scheme != SchemeHTTPS {
		t.Fatalf("scheme = %q, want https", options.Scheme)
	}
	if options.Port != nil {
		t.Fatalf("port = %v, want nil", options.Port)
	}
	if options.Path != "/chat/completions" {
		t.Fatalf("path = %q, want /chat/completions", options.Path)
	}
}

func TestTrailingSlashIsTolerated(t *testing.T) {
	options := plainOptions(t, "http://127.0.0.1:8000/v1/")

	if options.Path != "/v1/chat/completions" {
		t.Fatalf("path = %q, want /v1/chat/completions", options.Path)
	}
}

func TestFullChatCompletionsURLIsNotDoubled(t *testing.T) {
	options := plainOptions(t, "http://localhost:11434/v1/chat/completions")

	if options.Path != "/v1/chat/completions" {
		t.Fatalf("path = %q, want /v1/chat/completions", options.Path)
	}
}

// The reference stores the URI parser's percent-encoded path and sends it
// unchanged; the encoded slash must survive request assembly.
func TestPercentEncodedPathIsPreserved(t *testing.T) {
	options := plainOptions(t, "http://localhost:11434/v1/a%2Fb")

	if options.Path != "/v1/a%2Fb/chat/completions" {
		t.Fatalf("path = %q, want /v1/a%%2Fb/chat/completions", options.Path)
	}
	prepared := prepare(t, options, chatRequest())
	if got, want := prepared.URL.EscapedPath(), "/v1/a%2Fb/chat/completions"; got != want {
		t.Fatalf("request path = %q, want %q", got, want)
	}
}

func TestQueryStringIsCarriedThrough(t *testing.T) {
	options := plainOptions(t, "https://res.openai.azure.com/openai/deployments/gpt4/chat/completions?api-version=2024-06-01")

	if options.Path != "/openai/deployments/gpt4/chat/completions" {
		t.Fatalf("path = %q, want /openai/deployments/gpt4/chat/completions", options.Path)
	}
	if options.Query == nil || *options.Query != "api-version=2024-06-01" {
		t.Fatalf("query = %v, want api-version=2024-06-01", options.Query)
	}
}

func TestQueryStringSurvivesSuffixAppending(t *testing.T) {
	options := plainOptions(t, "https://proxy.example/v1?tenant=abc")

	if options.Path != "/v1/chat/completions" {
		t.Fatalf("path = %q, want /v1/chat/completions", options.Path)
	}
	if options.Query == nil || *options.Query != "tenant=abc" {
		t.Fatalf("query = %v, want tenant=abc", options.Query)
	}
}

func TestMissingSchemeIsRejected(t *testing.T) {
	_, err := NewOptions("localhost:11434/v1", nil, nil, nil, "llama3.3")

	assertErrorContains(t, err, "http://")
	assertErrorEquals(t, err,
		`unsupported scheme "localhost" in endpoint URL (use http:// or https://): localhost:11434/v1`,
	)
}

func TestUnsupportedSchemeIsRejected(t *testing.T) {
	_, err := NewOptions("ftp://host/v1", nil, nil, nil, "llama3.3")

	assertErrorContains(t, err, "unsupported scheme")
	assertErrorEquals(t, err,
		`unsupported scheme "ftp" in endpoint URL (use http:// or https://): ftp://host/v1`,
	)
}

func TestMissingHostIsRejected(t *testing.T) {
	_, err := NewOptions("http:///v1", nil, nil, nil, "llama3.3")

	assertErrorContains(t, err, "host")
	assertErrorEquals(t, err, "endpoint URL must include a host: http:///v1")
}

func TestInvalidEndpointURLIsRejected(t *testing.T) {
	_, err := NewOptions("http://[::1", nil, nil, nil, "llama3.3")

	assertErrorEquals(t, err, "invalid endpoint URL: http://[::1")
}

// DEV-2: a literal metadata IP is rejected by address.
func TestMetadataIPEndpointIsRejected(t *testing.T) {
	_, err := NewOptions("http://169.254.169.254/v1", nil, nil, nil, "m")

	assertErrorEquals(t, err,
		`endpoint URL "http://169.254.169.254/v1" resolves to a link-local or metadata address, which is not allowed`,
	)

	// AWS's IPv6 metadata endpoint is not link-local but is still blocked.
	_, err = NewOptions("http://[fd00:ec2::254]/v1", nil, nil, nil, "m")
	assertErrorEquals(t, err,
		`endpoint URL "http://[fd00:ec2::254]/v1" resolves to a link-local or metadata address, which is not allowed`,
	)

	// A scoped IPv6 link-local literal must not slip through as a hostname.
	_, err = NewOptions("http://[fe80::1%25eth0]/v1", nil, nil, nil, "m")
	assertErrorEquals(t, err,
		`endpoint URL "http://[fe80::1%25eth0]/v1" resolves to a link-local or metadata address, which is not allowed`,
	)
}

// DEV-2: a hostname is rejected when any resolved address is link-local or a
// metadata endpoint, even if another resolved address is public.
func TestHostnameResolvingToMetadataIsRejected(t *testing.T) {
	blocked := []net.IP{
		net.ParseIP("169.254.169.254"),
		net.ParseIP("169.254.1.1"),
		net.ParseIP("fe80::1"),
		net.ParseIP("fd00:ec2::254"),
	}

	for _, address := range blocked {
		resolve := func(string) ([]net.IP, error) {
			return []net.IP{net.ParseIP("93.184.216.34"), address}, nil
		}
		_, err := newOptions(resolve, "http://metadata.example/v1", nil, nil, nil, "m")

		want := `endpoint URL "http://metadata.example/v1" resolves to a link-local or metadata address, which is not allowed`
		if err == nil || err.Error() != want {
			t.Fatalf("resolved %v: error = %v, want %q", address, err, want)
		}
	}
}

// DEV-2: loopback stays allowed for local engines.
func TestLoopbackEndpointIsAccepted(t *testing.T) {
	endpoints := []string{
		"http://127.0.0.1:11434/v1",
		"http://localhost:11434/v1",
		"http://[::1]:9000/v1",
	}

	for _, endpoint := range endpoints {
		if _, err := NewOptions(endpoint, nil, nil, nil, "m"); err != nil {
			t.Fatalf("NewOptions(%q) error = %v, want accepted loopback", endpoint, err)
		}
	}
}

// DEV-2: RFC1918 ranges stay allowed for self-hosted engines.
func TestRFC1918EndpointIsAccepted(t *testing.T) {
	endpoints := []string{
		"http://10.1.2.3/v1",
		"http://172.16.0.1/v1",
		"http://192.168.1.9/v1",
	}

	for _, endpoint := range endpoints {
		if _, err := NewOptions(endpoint, nil, nil, nil, "m"); err != nil {
			t.Fatalf("NewOptions(%q) error = %v, want accepted RFC1918", endpoint, err)
		}
	}
}

// ---------------------------------------------------------------------
// Header resolution
// ---------------------------------------------------------------------

func TestNoKeyAndNoHeadersSendsOnlyContentType(t *testing.T) {
	options := plainOptions(t, "http://localhost:11434/v1")

	assertHeaders(t, options.Headers, []Header{{Name: "content-type", Value: "application/json"}})
}

func TestAPIKeyDefaultsToBearerAuth(t *testing.T) {
	options, err := NewOptions("https://api.example.com/v1", stringPtr("sekret"), nil, nil, "m")
	if err != nil {
		t.Fatalf("NewOptions() error = %v", err)
	}

	assertHeaders(t, options.Headers, []Header{
		{Name: "content-type", Value: "application/json"},
		{Name: "authorization", Value: "Bearer sekret"},
	})
}

func TestExplicitHeadersReplaceTheDefault(t *testing.T) {
	options, err := NewOptions(
		"https://res.openai.azure.com/openai/deployments/gpt4",
		stringPtr("sekret"),
		[]Header{{Name: "api-key", Value: Placeholder}},
		nil,
		"m",
	)
	if err != nil {
		t.Fatalf("NewOptions() error = %v", err)
	}

	assertHeaders(t, options.Headers, []Header{
		{Name: "content-type", Value: "application/json"},
		{Name: "api-key", Value: "sekret"},
	})
}

func TestPlaceholderExpandsInsideALargerValue(t *testing.T) {
	options, err := NewOptions(
		"https://api.example.com/v1",
		stringPtr("sekret"),
		[]Header{{Name: "authorization", Value: "Token " + Placeholder}},
		nil,
		"m",
	)
	if err != nil {
		t.Fatalf("NewOptions() error = %v", err)
	}

	assertHeaders(t, options.Headers, []Header{
		{Name: "content-type", Value: "application/json"},
		{Name: "authorization", Value: "Token sekret"},
	})
}

func TestPlaceholderWithoutAPIKeyIsRejected(t *testing.T) {
	_, err := NewOptions(
		"https://api.example.com/v1",
		nil,
		[]Header{{Name: "authorization", Value: "Bearer " + Placeholder}},
		nil,
		"m",
	)

	assertErrorContains(t, err, "{{api_key}}", "no API key")
	assertErrorEquals(t, err,
		`header value "Bearer {{api_key}}" references {{api_key}} but no API key is configured`,
	)
}

func TestOperatorContentTypeIsNotDuplicated(t *testing.T) {
	options, err := NewOptions(
		"https://api.example.com/v1",
		nil,
		[]Header{{Name: "Content-Type", Value: "application/json; charset=utf-8"}},
		nil,
		"m",
	)
	if err != nil {
		t.Fatalf("NewOptions() error = %v", err)
	}

	assertHeaders(t, options.Headers, []Header{
		{Name: "Content-Type", Value: "application/json; charset=utf-8"},
	})
}

// ---------------------------------------------------------------------
// Extra body fields
// ---------------------------------------------------------------------

func TestReservedBodyFieldIsRejected(t *testing.T) {
	_, err := NewOptions(
		"http://localhost:11434/v1",
		nil,
		nil,
		[]Field{{Name: "stream", Value: false}},
		"m",
	)

	assertErrorContains(t, err, "stream", "cannot be overridden")
	assertErrorEquals(t, err,
		`request body field "stream" is set by the adapter and cannot be overridden`,
	)
}

// ---------------------------------------------------------------------
// Request preparation
// ---------------------------------------------------------------------

func TestPrepareRequestTargetsTheEndpoint(t *testing.T) {
	options := plainOptions(t, "http://localhost:11434/v1")
	prepared := prepare(t, options, chatRequest())

	if prepared.Method != http.MethodPost {
		t.Fatalf("method = %q, want POST", prepared.Method)
	}
	if prepared.URL.Scheme != "http" {
		t.Fatalf("scheme = %q, want http", prepared.URL.Scheme)
	}
	if prepared.URL.Hostname() != "localhost" {
		t.Fatalf("host = %q, want localhost", prepared.URL.Hostname())
	}
	if prepared.URL.Port() != "11434" {
		t.Fatalf("port = %q, want 11434", prepared.URL.Port())
	}
	if prepared.URL.Path != "/v1/chat/completions" {
		t.Fatalf("path = %q, want /v1/chat/completions", prepared.URL.Path)
	}
	if prepared.URL.RawQuery != "" {
		t.Fatalf("query = %q, want empty", prepared.URL.RawQuery)
	}
}

func TestPrepareRequestSendsTheQueryString(t *testing.T) {
	options, err := NewOptions(
		"https://res.openai.azure.com/openai/deployments/gpt4/chat/completions?api-version=2024-06-01",
		stringPtr("sekret"),
		[]Header{{Name: "api-key", Value: Placeholder}},
		nil,
		"gpt4",
	)
	if err != nil {
		t.Fatalf("NewOptions() error = %v", err)
	}

	prepared := prepare(t, options, chatRequest())

	if prepared.URL.RawQuery != "api-version=2024-06-01" {
		t.Fatalf("query = %q, want api-version=2024-06-01", prepared.URL.RawQuery)
	}
	if value, ok := headerValue(prepared.Header, "api-key"); !ok || value != "sekret" {
		t.Fatalf("api-key header = %q (present %v), want sekret", value, ok)
	}
}

func TestPrepareRequestOmitsAuthWithoutKey(t *testing.T) {
	options := plainOptions(t, "http://localhost:11434/v1")
	prepared := prepare(t, options, chatRequest())

	if _, ok := headerValue(prepared.Header, "authorization"); ok {
		t.Fatal("authorization header present, want none without a key")
	}
	if _, ok := headerValue(prepared.Header, "content-type"); !ok {
		t.Fatal("content-type header missing")
	}
}

func TestPrepareRequestSendsBearerAuthWithKey(t *testing.T) {
	options, err := NewOptions("https://api.example.com/v1", stringPtr("sekret"), nil, nil, "m")
	if err != nil {
		t.Fatalf("NewOptions() error = %v", err)
	}

	prepared := prepare(t, options, chatRequest())

	if value, ok := headerValue(prepared.Header, "authorization"); !ok || value != "Bearer sekret" {
		t.Fatalf("authorization header = %q (present %v), want Bearer sekret", value, ok)
	}
}

func TestPrepareRequestBodyIsMinimal(t *testing.T) {
	options := plainOptions(t, "http://localhost:11434/v1")
	prepared := prepare(t, options, chatRequest())
	body := requestBody(t, prepared)

	if !strings.Contains(body, `"stream":true`) {
		t.Fatalf("body = %s, want stream true", body)
	}
	if !strings.Contains(body, `"model":"llama3.3"`) {
		t.Fatalf("body = %s, want model llama3.3", body)
	}
	if !strings.Contains(body, `"tools":`) {
		t.Fatalf("body = %s, want a tools field", body)
	}
	// The volatile turn-context block leads the conversation (automatic
	// prefix caching; see openaicompat.AssembleLeadingContext).
	beforeHello, _, found := strings.Cut(body, "hello")
	if !found {
		t.Fatalf("body = %s, want hello", body)
	}
	if !strings.Contains(beforeHello, "turn_context") {
		t.Fatalf("turn context = %q, want it before hello", beforeHello)
	}
	// Nothing OpenRouter/Anthropic-specific leaks into the body.
	if strings.Contains(body, "cache_control") {
		t.Fatalf("body = %s, want no cache_control", body)
	}
	if strings.Contains(body, "parallel_tool_calls") {
		t.Fatalf("body = %s, want no parallel_tool_calls", body)
	}
}

func TestPrepareRequestMergesExtraBodyFields(t *testing.T) {
	options, err := NewOptions(
		"http://localhost:11434/v1",
		nil,
		nil,
		[]Field{
			{Name: "special_param", Value: true},
			{Name: "num_ctx", Value: 32768},
		},
		"llama3.3",
	)
	if err != nil {
		t.Fatalf("NewOptions() error = %v", err)
	}

	prepared := prepare(t, options, chatRequest())
	body := requestBody(t, prepared)

	if !strings.Contains(body, `"special_param":true`) {
		t.Fatalf("body = %s, want special_param true", body)
	}
	if !strings.Contains(body, `"num_ctx":32768`) {
		t.Fatalf("body = %s, want num_ctx 32768", body)
	}
	if !strings.Contains(body, `"stream":true`) {
		t.Fatalf("body = %s, want stream true", body)
	}
}

// TestPrepareRequestBodyExactMinimal pins the exact minimal body bytes and key
// order: stream, model, messages (tools absent).
func TestPrepareRequestBodyExactMinimal(t *testing.T) {
	options := plainOptions(t, "http://localhost:11434/v1")
	req := ChatRequest{
		System:      stringPtr("system prompt"),
		Messages:    []protocol.Message{{Role: protocol.RoleUser, Content: protocol.Text("hello")}},
		TurnContext: stringPtr("<turn_context>pwd</turn_context>"),
	}

	body := requestBody(t, prepare(t, options, req))

	want := `{"stream":true,"model":"llama3.3","messages":[` +
		`{"role":"system","content":[{"type":"text","text":"system prompt"}]},` +
		`{"role":"user","content":[{"type":"text","text":"<turn_context>pwd</turn_context>"}]},` +
		`{"role":"user","content":[{"type":"text","text":"hello"}]}]}`
	if body != want {
		t.Fatalf("body = %s\nwant = %s", body, want)
	}
}

// TestPrepareRequestBodyExactExtraBody pins that extra body fields append after
// the adapter-owned fields, in the configured order.
func TestPrepareRequestBodyExactExtraBody(t *testing.T) {
	options, err := NewOptions(
		"http://localhost:11434/v1",
		nil,
		nil,
		[]Field{
			{Name: "special_param", Value: true},
			{Name: "num_ctx", Value: 32768},
		},
		"llama3.3",
	)
	if err != nil {
		t.Fatalf("NewOptions() error = %v", err)
	}
	req := ChatRequest{
		Messages: []protocol.Message{{Role: protocol.RoleUser, Content: protocol.Text("hello")}},
	}

	body := requestBody(t, prepare(t, options, req))

	want := `{"stream":true,"model":"llama3.3","messages":[` +
		`{"role":"user","content":[{"type":"text","text":"hello"}]}],` +
		`"special_param":true,"num_ctx":32768}`
	if body != want {
		t.Fatalf("body = %s\nwant = %s", body, want)
	}
}

// TestPrepareRequestBodyExactSamplingFields pins the goatuin sampling fields:
// max_completion_tokens (int) then temperature (number), written after messages
// and before any extra-body field.
func TestPrepareRequestBodyExactSamplingFields(t *testing.T) {
	options := plainOptions(t, "http://localhost:11434/v1")
	temperature := 0.2
	maxTokens := 123
	req := ChatRequest{
		Messages:    []protocol.Message{{Role: protocol.RoleUser, Content: protocol.Text("hello")}},
		Temperature: &temperature,
		MaxTokens:   &maxTokens,
	}

	body := requestBody(t, prepare(t, options, req))

	want := `{"stream":true,"model":"llama3.3","messages":[` +
		`{"role":"user","content":[{"type":"text","text":"hello"}]}],` +
		`"max_completion_tokens":123,"temperature":0.2}`
	if body != want {
		t.Fatalf("body = %s\nwant = %s", body, want)
	}
}

// TestPrepareRequestBodyExtraBodyWinsOverSampling pins the reserved-fields
// choice: max_completion_tokens and temperature are not reserved, so an
// explicit operator extra_body field with either name wins and the resolved
// value is skipped (the member never appears twice).
func TestPrepareRequestBodyExtraBodyWinsOverSampling(t *testing.T) {
	options, err := NewOptions(
		"http://localhost:11434/v1",
		nil,
		nil,
		[]Field{
			{Name: "temperature", Value: 0.9},
			{Name: "max_completion_tokens", Value: 7},
		},
		"llama3.3",
	)
	if err != nil {
		t.Fatalf("NewOptions() error = %v", err)
	}
	temperature := 0.2
	maxTokens := 123
	req := ChatRequest{
		Messages:    []protocol.Message{{Role: protocol.RoleUser, Content: protocol.Text("hello")}},
		Temperature: &temperature,
		MaxTokens:   &maxTokens,
	}

	body := requestBody(t, prepare(t, options, req))

	if got := strings.Count(body, `"temperature"`); got != 1 {
		t.Fatalf("body = %s, temperature appears %d times, want 1", body, got)
	}
	if got := strings.Count(body, `"max_completion_tokens"`); got != 1 {
		t.Fatalf("body = %s, max_completion_tokens appears %d times, want 1", body, got)
	}
	if !strings.Contains(body, `"temperature":0.9`) || strings.Contains(body, `"temperature":0.2`) {
		t.Fatalf("body = %s, want the extra-body temperature 0.9 to win", body)
	}
	if !strings.Contains(body, `"max_completion_tokens":7`) || strings.Contains(body, `"max_completion_tokens":123`) {
		t.Fatalf("body = %s, want the extra-body max_completion_tokens 7 to win", body)
	}
}

// TestPrepareRequestBodyToolsFirst pins that a present tools array is the first
// body key, ahead of stream/model/messages.
func TestPrepareRequestBodyToolsFirst(t *testing.T) {
	options := plainOptions(t, "http://localhost:11434/v1")

	body := requestBody(t, prepare(t, options, chatRequest()))

	if !strings.HasPrefix(body, `{"tools":[`) {
		t.Fatalf("body = %s, want a leading tools field", body)
	}
	if !strings.Contains(body, `],"stream":true,"model":"llama3.3","messages":[`) {
		t.Fatalf("body = %s, want tools before stream/model/messages", body)
	}
}

// TestStreamOptionsExtraBodyIsAllowed pins that stream_options is not a
// reserved key: operators configure it through extra body, and nested objects
// keep their key order.
func TestStreamOptionsExtraBodyIsAllowed(t *testing.T) {
	options, err := NewOptions(
		"http://localhost:11434/v1",
		nil,
		nil,
		[]Field{{
			Name:  "stream_options",
			Value: []Field{{Name: "include_usage", Value: true}},
		}},
		"m",
	)
	if err != nil {
		t.Fatalf("NewOptions() error = %v", err)
	}
	req := ChatRequest{
		Messages: []protocol.Message{{Role: protocol.RoleUser, Content: protocol.Text("hello")}},
	}

	body := requestBody(t, prepare(t, options, req))

	want := `{"stream":true,"model":"m","messages":[` +
		`{"role":"user","content":[{"type":"text","text":"hello"}]}],` +
		`"stream_options":{"include_usage":true}}`
	if body != want {
		t.Fatalf("body = %s\nwant = %s", body, want)
	}
}
