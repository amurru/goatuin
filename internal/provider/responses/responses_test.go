package responses

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/amurru/goatuin/internal/protocol"
	"github.com/amurru/goatuin/internal/provider"
	"github.com/amurru/goatuin/internal/tools"
	"github.com/amurru/goatuin/internal/tools/jsonschema"
)

func ptrString(value string) *string { return &value }

func ptrFloat(value float64) *float64 { return &value }

func ptrInt(value int) *int { return &value }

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

func headerValue(headers []Header, name string) (string, bool) {
	for _, header := range headers {
		if strings.EqualFold(header.Name, name) {
			return header.Value, true
		}
	}
	return "", false
}

func lookupTool() tools.ToolDefinition {
	return tools.ToolDefinition{
		Name:        "lookup",
		Description: "Look up a thing.",
		Parameters:  jsonschema.Object(jsonschema.Prop("q", jsonschema.String())),
	}
}

func prepare(t *testing.T, options Options, req ChatRequest) string {
	t.Helper()
	request, err := options.PrepareRequest(context.Background(), req)
	if err != nil {
		t.Fatalf("PrepareRequest() error = %v", err)
	}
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
// Endpoint URL validation (mirrors the P0-18 matrix, adapted to /responses)
// ---------------------------------------------------------------------

func TestOllamaStyleEndpoint(t *testing.T) {
	options := plainOptions(t, "http://127.0.0.1:11434/v1")

	if options.Scheme != SchemeHTTP {
		t.Fatalf("scheme = %q, want http", options.Scheme)
	}
	if options.Host != "127.0.0.1" {
		t.Fatalf("host = %q, want 127.0.0.1", options.Host)
	}
	if options.Port == nil || *options.Port != 11434 {
		t.Fatalf("port = %v, want 11434", options.Port)
	}
	if options.Path != "/v1/responses" {
		t.Fatalf("path = %q, want /v1/responses", options.Path)
	}
	if options.Query != nil {
		t.Fatalf("query = %v, want nil", options.Query)
	}
}

func TestHTTPSRootEndpoint(t *testing.T) {
	options := plainOptions(t, "https://127.0.0.1")

	if options.Scheme != SchemeHTTPS {
		t.Fatalf("scheme = %q, want https", options.Scheme)
	}
	if options.Port != nil {
		t.Fatalf("port = %v, want nil", options.Port)
	}
	if options.Path != "/responses" {
		t.Fatalf("path = %q, want /responses", options.Path)
	}
}

func TestTrailingSlashIsTolerated(t *testing.T) {
	options := plainOptions(t, "http://127.0.0.1:8000/v1/")

	if options.Path != "/v1/responses" {
		t.Fatalf("path = %q, want /v1/responses", options.Path)
	}
}

func TestFullResponsesURLIsNotDoubled(t *testing.T) {
	for _, endpoint := range []string{
		"http://127.0.0.1:11434/v1/responses",
		"http://127.0.0.1:11434/v1/responses/",
	} {
		options := plainOptions(t, endpoint)
		if options.Path != "/v1/responses" {
			t.Fatalf("%s: path = %q, want /v1/responses", endpoint, options.Path)
		}
	}
}

func TestFullChatCompletionsURLIsAdapted(t *testing.T) {
	options := plainOptions(t, "http://127.0.0.1:11434/v1/chat/completions")

	if options.Path != "/v1/responses" {
		t.Fatalf("path = %q, want /v1/responses", options.Path)
	}
}

func TestPercentEncodedPathIsPreserved(t *testing.T) {
	options := plainOptions(t, "http://127.0.0.1:11434/v1/a%2Fb")

	if options.Path != "/v1/a%2Fb/responses" {
		t.Fatalf("path = %q, want /v1/a%%2Fb/responses", options.Path)
	}
	request, err := options.PrepareRequest(context.Background(), ChatRequest{
		Messages: []protocol.Message{{Role: protocol.RoleUser, Content: protocol.Text("hello")}},
	})
	if err != nil {
		t.Fatalf("PrepareRequest() error = %v", err)
	}
	if got, want := request.URL.EscapedPath(), "/v1/a%2Fb/responses"; got != want {
		t.Fatalf("request path = %q, want %q", got, want)
	}
}

func TestQueryStringIsCarriedThrough(t *testing.T) {
	options := plainOptions(t, "https://127.0.0.1/v1/responses?api-version=2024-06-01")

	if options.Path != "/v1/responses" {
		t.Fatalf("path = %q, want /v1/responses", options.Path)
	}
	if options.Query == nil || *options.Query != "api-version=2024-06-01" {
		t.Fatalf("query = %v, want api-version=2024-06-01", options.Query)
	}
}

func TestQueryStringSurvivesSuffixAppending(t *testing.T) {
	options := plainOptions(t, "https://127.0.0.1/v1?tenant=abc")

	if options.Path != "/v1/responses" {
		t.Fatalf("path = %q, want /v1/responses", options.Path)
	}
	if options.Query == nil || *options.Query != "tenant=abc" {
		t.Fatalf("query = %v, want tenant=abc", options.Query)
	}
}

func TestMissingSchemeIsRejected(t *testing.T) {
	_, err := NewOptions("localhost:11434/v1", nil, nil, nil, "m")

	assertErrorContains(t, err, "http://")
	assertErrorEquals(t, err,
		`unsupported scheme "localhost" in endpoint URL (use http:// or https://): localhost:11434/v1`,
	)
}

func TestUnsupportedSchemeIsRejected(t *testing.T) {
	_, err := NewOptions("ftp://127.0.0.1/v1", nil, nil, nil, "m")

	assertErrorContains(t, err, "unsupported scheme")
	assertErrorEquals(t, err,
		`unsupported scheme "ftp" in endpoint URL (use http:// or https://): ftp://127.0.0.1/v1`,
	)
}

func TestMissingHostIsRejected(t *testing.T) {
	_, err := NewOptions("http:///v1", nil, nil, nil, "m")

	assertErrorContains(t, err, "host")
	assertErrorEquals(t, err, "endpoint URL must include a host: http:///v1")
}

func TestInvalidEndpointURLIsRejected(t *testing.T) {
	_, err := NewOptions("http://[::1", nil, nil, nil, "m")

	assertErrorEquals(t, err, "invalid endpoint URL: http://[::1")
}

// DEV-2 is inherited from openaiendpoint: literal metadata/link-local
// addresses are rejected by address.
func TestMetadataIPEndpointIsRejected(t *testing.T) {
	for _, endpoint := range []string{
		"http://169.254.169.254/v1",
		"http://[fd00:ec2::254]/v1",
		"http://[fe80::1%25eth0]/v1",
	} {
		_, err := NewOptions(endpoint, nil, nil, nil, "m")
		assertErrorEquals(t, err,
			`endpoint URL "`+endpoint+`" resolves to a link-local or metadata address, which is not allowed`,
		)
	}
}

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
// Reserved extra-body keys
// ---------------------------------------------------------------------

func TestReservedBodyFieldsAreRejected(t *testing.T) {
	for _, name := range ReservedBodyFields {
		_, err := NewOptions(
			"http://127.0.0.1:11434/v1",
			nil,
			nil,
			[]Field{{Name: name, Value: true}},
			"m",
		)
		assertErrorEquals(t, err,
			`request body field "`+name+`" is set by the adapter and cannot be overridden`,
		)
	}
}

func TestNonReservedExtraBodyIsAllowed(t *testing.T) {
	options, err := NewOptions(
		"http://127.0.0.1:11434/v1",
		nil,
		nil,
		[]Field{{Name: "tool_choice", Value: "auto"}},
		"m",
	)
	if err != nil {
		t.Fatalf("NewOptions() error = %v", err)
	}
	if len(options.ExtraBody) != 1 || options.ExtraBody[0].Name != "tool_choice" {
		t.Fatalf("ExtraBody = %#v, want tool_choice", options.ExtraBody)
	}
}

// ---------------------------------------------------------------------
// Header resolution (inherited P0-18 semantics)
// ---------------------------------------------------------------------

func TestNoKeyAndNoHeadersSendsOnlyContentType(t *testing.T) {
	options := plainOptions(t, "http://127.0.0.1:11434/v1")

	assertHeaders(t, options.Headers, []Header{{Name: "content-type", Value: "application/json"}})
}

func TestAPIKeyDefaultsToBearerAuth(t *testing.T) {
	options, err := NewOptions("https://127.0.0.1/v1", ptrString("sekret"), nil, nil, "m")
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
		"https://127.0.0.1/v1",
		ptrString("sekret"),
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
		"https://127.0.0.1/v1",
		ptrString("sekret"),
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
		"https://127.0.0.1/v1",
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
		"https://127.0.0.1/v1",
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
// Request preparation
// ---------------------------------------------------------------------

func TestPrepareRequestTargetsTheEndpoint(t *testing.T) {
	options := plainOptions(t, "http://127.0.0.1:11434/v1")
	request, err := options.PrepareRequest(context.Background(), ChatRequest{
		Messages: []protocol.Message{{Role: protocol.RoleUser, Content: protocol.Text("hello")}},
	})
	if err != nil {
		t.Fatalf("PrepareRequest() error = %v", err)
	}

	if request.Method != "POST" {
		t.Fatalf("method = %q, want POST", request.Method)
	}
	if request.URL.Scheme != "http" {
		t.Fatalf("scheme = %q, want http", request.URL.Scheme)
	}
	if request.URL.Hostname() != "127.0.0.1" {
		t.Fatalf("host = %q, want 127.0.0.1", request.URL.Hostname())
	}
	if request.URL.Port() != "11434" {
		t.Fatalf("port = %q, want 11434", request.URL.Port())
	}
	if request.URL.Path != "/v1/responses" {
		t.Fatalf("path = %q, want /v1/responses", request.URL.Path)
	}
	if request.URL.RawQuery != "" {
		t.Fatalf("query = %q, want empty", request.URL.RawQuery)
	}
}

func TestPrepareRequestAttachesResolvedHeaders(t *testing.T) {
	options, err := NewOptions("https://127.0.0.1/v1", ptrString("sekret"), nil, nil, "m")
	if err != nil {
		t.Fatalf("NewOptions() error = %v", err)
	}
	request, err := options.PrepareRequest(context.Background(), ChatRequest{
		Messages: []protocol.Message{{Role: protocol.RoleUser, Content: protocol.Text("hello")}},
	})
	if err != nil {
		t.Fatalf("PrepareRequest() error = %v", err)
	}
	if got := request.Header.Get("Authorization"); got != "Bearer sekret" {
		t.Fatalf("authorization = %q, want Bearer sekret", got)
	}
	if got := request.Header.Get("Content-Type"); got != "application/json" {
		t.Fatalf("content-type = %q, want application/json", got)
	}
}

func TestPrepareRequestSendsTheQueryString(t *testing.T) {
	options, err := NewOptions(
		"https://127.0.0.1/v1/responses?api-version=2024-06-01",
		ptrString("sekret"),
		[]Header{{Name: "api-key", Value: Placeholder}},
		nil,
		"gpt-x",
	)
	if err != nil {
		t.Fatalf("NewOptions() error = %v", err)
	}

	request, err := options.PrepareRequest(context.Background(), ChatRequest{
		Messages: []protocol.Message{{Role: protocol.RoleUser, Content: protocol.Text("hello")}},
	})
	if err != nil {
		t.Fatalf("PrepareRequest() error = %v", err)
	}

	if request.URL.RawQuery != "api-version=2024-06-01" {
		t.Fatalf("query = %q, want api-version=2024-06-01", request.URL.RawQuery)
	}
	if value, ok := headerValue(options.Headers, "api-key"); !ok || value != "sekret" {
		t.Fatalf("api-key header = %q (present %v), want sekret", value, ok)
	}
}

// TestGoldenOneUserMessage pins the exact one-user-message body bytes and key
// order against a hand-written golden. The golden is an expectation, not
// generated output: it is the acceptance-criteria body with the explicit
// parallel_tool_calls write the behavior bullets and D3 require when tools are
// present.
func TestGoldenOneUserMessage(t *testing.T) {
	options := plainOptions(t, "http://127.0.0.1:11434/v1")
	options.Model = "gpt-x"
	req := ChatRequest{
		System:      ptrString("<system>"),
		Messages:    []protocol.Message{{Role: protocol.RoleUser, Content: protocol.Text("hi")}},
		TurnContext: ptrString("<turn_context>pwd</turn_context>"),
		Tools:       []tools.ToolDefinition{lookupTool()},
	}

	body := prepare(t, options, req)

	golden, err := os.ReadFile("testdata/one_user_message.json")
	if err != nil {
		t.Fatalf("read golden: %v", err)
	}
	if body != string(golden) {
		t.Fatalf("body = %s\nwant = %s", body, golden)
	}
}

// TestPrepareRequestBodyExactWithoutTools pins the acceptance ordering for the
// plain one-user-message case: stream, model, instructions, input, store.
func TestPrepareRequestBodyExactWithoutTools(t *testing.T) {
	options := plainOptions(t, "http://127.0.0.1:11434/v1")
	options.Model = "gpt-x"
	req := ChatRequest{
		System:      ptrString("<system>"),
		Messages:    []protocol.Message{{Role: protocol.RoleUser, Content: protocol.Text("hi")}},
		TurnContext: ptrString("<turn_context>pwd</turn_context>"),
	}

	body := prepare(t, options, req)

	want := `{"stream":true,"model":"gpt-x","instructions":"<system>","input":[` +
		`{"role":"user","content":[{"type":"input_text","text":"<turn_context>pwd</turn_context>"}]},` +
		`{"role":"user","content":[{"type":"input_text","text":"hi"}]}],"store":false}`
	if body != want {
		t.Fatalf("body = %s\nwant = %s", body, want)
	}
}

// TestToolUseAndResultProjection proves an assistant tool_use plus user
// tool_result history projects to function_call / function_call_output items
// with call_id equal to the block ids, in order.
func TestToolUseAndResultProjection(t *testing.T) {
	options := plainOptions(t, "http://127.0.0.1:11434/v1")
	req := ChatRequest{
		Messages: []protocol.Message{
			{Role: protocol.RoleUser, Content: protocol.Text("question")},
			{
				Role: protocol.RoleAssistant,
				Content: protocol.Blocks([]protocol.Block{
					protocol.TextBlock("working"),
					protocol.ToolUse{ID: "call_1", Name: "lookup", Input: map[string]any{"q": "one"}},
					protocol.ToolUse{ID: "call_2", Name: "lookup", Input: map[string]any{"q": "two"}},
				}),
			},
			{
				Role: protocol.RoleUser,
				Content: protocol.Blocks([]protocol.Block{
					protocol.ToolResult{ToolUseID: "call_1", Body: protocol.Inline("first")},
					protocol.ToolResult{ToolUseID: "call_2", Body: protocol.Inline("second")},
				}),
			},
		},
	}

	body := prepare(t, options, req)
	items := decodeInput(t, body)

	if len(items) != 6 {
		t.Fatalf("input items = %d, want 6: %s", len(items), body)
	}
	assertTextItem(t, items[0], "user", "input_text", "question")
	assertStringContentItem(t, items[1], "assistant", "working")

	if items[2].Type != "function_call" || items[2].CallID != "call_1" ||
		items[2].Name != "lookup" || items[2].Arguments != `{"q":"one"}` {
		t.Fatalf("items[2] = %+v, want function_call call_1", items[2])
	}
	if items[3].Type != "function_call" || items[3].CallID != "call_2" ||
		items[3].Name != "lookup" || items[3].Arguments != `{"q":"two"}` {
		t.Fatalf("items[3] = %+v, want function_call call_2", items[3])
	}
	if items[4].Type != "function_call_output" || items[4].CallID != "call_1" || items[4].Output != "first" {
		t.Fatalf("items[4] = %+v, want function_call_output call_1", items[4])
	}
	if items[5].Type != "function_call_output" || items[5].CallID != "call_2" || items[5].Output != "second" {
		t.Fatalf("items[5] = %+v, want function_call_output call_2", items[5])
	}
}

// TestAssistantHistoryUsesPlainStringContent is the strict-shape guard for H2:
// assistant history is a plain role/content item with a JSON string content, not
// an output_text content part (which the input content union does not accept).
func TestAssistantHistoryUsesPlainStringContent(t *testing.T) {
	options := plainOptions(t, "http://127.0.0.1:11434/v1")
	req := ChatRequest{
		Messages: []protocol.Message{
			{Role: protocol.RoleUser, Content: protocol.Text("question")},
			{Role: protocol.RoleAssistant, Content: protocol.Text("working")},
			{Role: protocol.RoleUser, Content: protocol.Text("continue")},
		},
	}

	body := prepare(t, options, req)
	items := decodeInput(t, body)
	if len(items) != 3 {
		t.Fatalf("input items = %d, want 3: %s", len(items), body)
	}

	assistant := items[1]
	if assistant.Type != "" {
		t.Fatalf("assistant item type = %q, want the plain message shape (no type)", assistant.Type)
	}
	assertStringContentItem(t, assistant, "assistant", "working")

	// The whole input must never carry the output-message content type.
	if strings.Contains(body, `"output_text"`) {
		t.Fatalf("body = %s, want no output_text content part", body)
	}
}

// TestAssistantTextPartsAreFlattened pins the string projection for an
// assistant turn that projected more than one text part.
func TestAssistantTextPartsAreFlattened(t *testing.T) {
	options := plainOptions(t, "http://127.0.0.1:11434/v1")
	req := ChatRequest{
		Messages: []protocol.Message{
			{Role: protocol.RoleUser, Content: protocol.Text("question")},
			{
				Role: protocol.RoleAssistant,
				Content: protocol.Blocks([]protocol.Block{
					protocol.TextBlock("one"),
					protocol.TextBlock("two"),
				}),
			},
			{Role: protocol.RoleUser, Content: protocol.Text("continue")},
		},
	}

	items := decodeInput(t, prepare(t, options, req))
	assertStringContentItem(t, items[1], "assistant", "one\ntwo")
}

// TestBlankAssistantTurnIsDropped reuses the P0-16 normalization: an empty
// assistant turn never reaches the Responses input.
func TestBlankAssistantTurnIsDropped(t *testing.T) {
	options := plainOptions(t, "http://127.0.0.1:11434/v1")
	req := ChatRequest{
		Messages: []protocol.Message{
			{Role: protocol.RoleUser, Content: protocol.Text("hello")},
			{Role: protocol.RoleAssistant, Content: protocol.Text("   ")},
			{Role: protocol.RoleUser, Content: protocol.Text("are you there?")},
		},
	}

	items := decodeInput(t, prepare(t, options, req))
	if len(items) != 2 {
		t.Fatalf("input items = %+v, want the blank assistant dropped", items)
	}
	assertTextItem(t, items[0], "user", "input_text", "hello")
	assertTextItem(t, items[1], "user", "input_text", "are you there?")
}

// TestSuggestCommandAckInjection proves the P0-16 constant ack is projected as
// a function_call_output before the follow-up user message.
func TestSuggestCommandAckInjection(t *testing.T) {
	options := plainOptions(t, "http://127.0.0.1:11434/v1")
	req := ChatRequest{
		Messages: []protocol.Message{
			{Role: protocol.RoleUser, Content: protocol.Text("find large files")},
			{
				Role: protocol.RoleAssistant,
				Content: protocol.Blocks([]protocol.Block{
					protocol.ToolUse{ID: "gen_001", Name: "suggest_command", Input: map[string]any{"command": "ls"}},
				}),
			},
			{Role: protocol.RoleUser, Content: protocol.Text("sort by size too")},
		},
	}

	items := decodeInput(t, prepare(t, options, req))
	if len(items) != 4 {
		t.Fatalf("input items = %+v, want the injected ack", items)
	}
	if items[1].Type != "function_call" || items[1].CallID != "gen_001" {
		t.Fatalf("items[1] = %+v, want function_call gen_001", items[1])
	}
	if items[2].Type != "function_call_output" || items[2].CallID != "gen_001" ||
		items[2].Output != `{"success": true}` {
		t.Fatalf("items[2] = %+v, want the constant ack output", items[2])
	}
	assertTextItem(t, items[3], "user", "input_text", "sort by size too")
}

// TestToolsUseFlatResponsesShape pins the flat Responses tool object (no
// chat-completions "function" nesting) and list order.
func TestToolsUseFlatResponsesShape(t *testing.T) {
	options := plainOptions(t, "http://127.0.0.1:11434/v1")
	req := ChatRequest{
		Messages: []protocol.Message{{Role: protocol.RoleUser, Content: protocol.Text("hello")}},
		Tools: []tools.ToolDefinition{
			lookupTool(),
			tools.SuggestCommand(),
		},
	}

	body := prepare(t, options, req)
	wantPrefix := `{"tools":[{"type":"function","name":"lookup","description":"Look up a thing.","parameters":`
	if !strings.HasPrefix(body, wantPrefix) {
		t.Fatalf("body = %s, want flat tools prefix %s", body, wantPrefix)
	}
	if !strings.Contains(body, `"name":"suggest_command"`) {
		t.Fatalf("body = %s, want tools in configured order", body)
	}
	if strings.Contains(body, `"function":{`) {
		t.Fatalf("body = %s, want no chat-completions function nesting", body)
	}
	// tools, stream, model, instructions, input, store, parallel_tool_calls.
	if !strings.HasSuffix(body, `"store":false,"parallel_tool_calls":true}`) {
		t.Fatalf("body = %s, want explicit parallel_tool_calls", body)
	}
}

func TestParallelToolCallsOnlyWithTools(t *testing.T) {
	options := plainOptions(t, "http://127.0.0.1:11434/v1")
	without := prepare(t, options, ChatRequest{
		Messages: []protocol.Message{{Role: protocol.RoleUser, Content: protocol.Text("hello")}},
	})
	if strings.Contains(without, "parallel_tool_calls") {
		t.Fatalf("body = %s, want no parallel_tool_calls without tools", without)
	}

	with := prepare(t, options, ChatRequest{
		Messages: []protocol.Message{{Role: protocol.RoleUser, Content: protocol.Text("hello")}},
		Tools:    []tools.ToolDefinition{lookupTool()},
	})
	if !strings.Contains(with, `"parallel_tool_calls":true`) {
		t.Fatalf("body = %s, want parallel_tool_calls true with tools", with)
	}
}

// TestStatelessBody pins D3: store is explicitly false and
// previous_response_id is never sent.
func TestStatelessBody(t *testing.T) {
	options := plainOptions(t, "http://127.0.0.1:11434/v1")
	body := prepare(t, options, ChatRequest{
		Messages: []protocol.Message{{Role: protocol.RoleUser, Content: protocol.Text("hello")}},
	})

	if !strings.Contains(body, `"store":false`) {
		t.Fatalf("body = %s, want explicit store false", body)
	}
	if strings.Contains(body, "previous_response_id") {
		t.Fatalf("body = %s, want no previous_response_id", body)
	}
}

func TestInstructionsOmittedWithoutSystem(t *testing.T) {
	options := plainOptions(t, "http://127.0.0.1:11434/v1")
	body := prepare(t, options, ChatRequest{
		Messages: []protocol.Message{{Role: protocol.RoleUser, Content: protocol.Text("hello")}},
	})

	if strings.Contains(body, "instructions") {
		t.Fatalf("body = %s, want instructions omitted", body)
	}
}

// TestExtraBodyAppendsAfterAdapterFields pins that a non-reserved extra body
// field is merged last, after store and the per-model parameters.
func TestExtraBodyAppendsAfterAdapterFields(t *testing.T) {
	options, err := NewOptions(
		"http://127.0.0.1:11434/v1",
		nil,
		nil,
		[]Field{{Name: "tool_choice", Value: "auto"}},
		"m",
	)
	if err != nil {
		t.Fatalf("NewOptions() error = %v", err)
	}

	body := prepare(t, options, ChatRequest{
		Messages: []protocol.Message{{Role: protocol.RoleUser, Content: protocol.Text("hello")}},
	})

	want := `{"stream":true,"model":"m","input":[` +
		`{"role":"user","content":[{"type":"input_text","text":"hello"}]}],` +
		`"store":false,"tool_choice":"auto"}`
	if body != want {
		t.Fatalf("body = %s\nwant = %s", body, want)
	}
}

// ---------------------------------------------------------------------
// Per-model parameters
// ---------------------------------------------------------------------

func TestPerModelParameters(t *testing.T) {
	options := plainOptions(t, "http://127.0.0.1:11434/v1")
	options = options.WithModelParameters(
		ptrFloat(0.2),
		ptrInt(123),
		&Reasoning{Effort: "high", Summary: "auto"},
	)

	body := prepare(t, options, ChatRequest{
		Messages: []protocol.Message{{Role: protocol.RoleUser, Content: protocol.Text("hello")}},
	})

	for _, want := range []string{
		`"max_output_tokens":123`,
		`"reasoning":{"effort":"high","summary":"auto"}`,
		`"temperature":0.2`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("body = %s, want %s", body, want)
		}
	}
	maxAt := strings.Index(body, `"max_output_tokens"`)
	reasoningAt := strings.Index(body, `"reasoning"`)
	temperatureAt := strings.Index(body, `"temperature"`)
	if !(maxAt < reasoningAt && reasoningAt < temperatureAt) {
		t.Fatalf("body = %s, want max_output_tokens before reasoning before temperature", body)
	}
}

func TestRequestParametersOverrideModelDefaults(t *testing.T) {
	options := plainOptions(t, "http://127.0.0.1:11434/v1")
	options = options.WithModelParameters(ptrFloat(0.2), ptrInt(123), nil)

	body := prepare(t, options, ChatRequest{
		Messages:    []protocol.Message{{Role: protocol.RoleUser, Content: protocol.Text("hello")}},
		Temperature: ptrFloat(0.9),
		MaxTokens:   ptrInt(7),
	})

	if strings.Contains(body, `"temperature":0.2`) || !strings.Contains(body, `"temperature":0.9`) {
		t.Fatalf("body = %s, want the per-call temperature to win", body)
	}
	if strings.Contains(body, `"max_output_tokens":123`) || !strings.Contains(body, `"max_output_tokens":7`) {
		t.Fatalf("body = %s, want the per-call max tokens to win", body)
	}
}

func TestReasoningOmitsEmptyMembers(t *testing.T) {
	options := plainOptions(t, "http://127.0.0.1:11434/v1")
	options = options.WithModelParameters(nil, nil, &Reasoning{Effort: "high"})

	body := prepare(t, options, ChatRequest{
		Messages: []protocol.Message{{Role: protocol.RoleUser, Content: protocol.Text("hello")}},
	})

	if !strings.Contains(body, `"reasoning":{"effort":"high"}`) {
		t.Fatalf("body = %s, want effort-only reasoning", body)
	}
}

func TestEmptyReasoningIsTreatedAsUnset(t *testing.T) {
	options := plainOptions(t, "http://127.0.0.1:11434/v1")
	options = options.WithModelParameters(nil, nil, &Reasoning{})
	if options.Reasoning != nil {
		t.Fatalf("Reasoning = %#v, want nil for the zero value", options.Reasoning)
	}
}

func TestExtraBodyWinsOverModelParameters(t *testing.T) {
	options, err := NewOptions(
		"http://127.0.0.1:11434/v1",
		nil,
		nil,
		[]Field{
			{Name: "max_output_tokens", Value: 7},
			{Name: "reasoning", Value: []Field{{Name: "effort", Value: "low"}}},
			{Name: "temperature", Value: 0.9},
		},
		"m",
	)
	if err != nil {
		t.Fatalf("NewOptions() error = %v", err)
	}
	options = options.WithModelParameters(
		ptrFloat(0.2),
		ptrInt(123),
		&Reasoning{Effort: "high", Summary: "auto"},
	)

	body := prepare(t, options, ChatRequest{
		Messages: []protocol.Message{{Role: protocol.RoleUser, Content: protocol.Text("hello")}},
	})

	for _, name := range []string{"max_output_tokens", "reasoning", "temperature"} {
		if got := strings.Count(body, `"`+name+`"`); got != 1 {
			t.Fatalf("body = %s, %s appears %d times, want 1", body, name, got)
		}
	}
	if !strings.Contains(body, `"max_output_tokens":7`) ||
		!strings.Contains(body, `"reasoning":{"effort":"low"}`) ||
		!strings.Contains(body, `"temperature":0.9`) {
		t.Fatalf("body = %s, want the extra-body values to win", body)
	}
}

// ---------------------------------------------------------------------
// Provider seam
// ---------------------------------------------------------------------

func TestProviderIdentity(t *testing.T) {
	options := plainOptions(t, "http://127.0.0.1:11434/v1")
	adapter := NewProvider(options)

	if got := adapter.Name(); got != NameResponses {
		t.Fatalf("Name() = %q, want %q", got, NameResponses)
	}
	if got := adapter.Name(); got != "responses" {
		t.Fatalf("Name() = %q, want responses", got)
	}
	if got := adapter.Model(); got != "llama3.3" {
		t.Fatalf("Model() = %q, want llama3.3", got)
	}
	var _ provider.Provider = adapter
}

func TestProviderPrepareRequestDelegates(t *testing.T) {
	options := plainOptions(t, "http://127.0.0.1:11434/v1")
	adapter := NewProvider(options)

	request, err := adapter.PrepareRequest(context.Background(), provider.ChatRequest{
		System:      ptrString("be helpful"),
		Messages:    []protocol.Message{{Role: protocol.RoleUser, Content: protocol.Text("hello")}},
		TurnContext: ptrString("<turn_context>pwd</turn_context>"),
	})
	if err != nil {
		t.Fatalf("PrepareRequest() error = %v", err)
	}
	if request.URL.Path != "/v1/responses" {
		t.Fatalf("path = %q, want /v1/responses", request.URL.Path)
	}
	body, err := io.ReadAll(request.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	if !strings.Contains(string(body), `"instructions":"be helpful"`) {
		t.Fatalf("body = %s, want the system prompt as instructions", body)
	}
}

// TestNewStreamDecoderSeam proves the provider exposes a non-nil decoder; the
// concrete Responses decoder lands in P2-02.
func TestNewStreamDecoderSeam(t *testing.T) {
	adapter := NewProvider(plainOptions(t, "http://127.0.0.1:11434/v1"))
	if adapter.NewStreamDecoder() == nil {
		t.Fatal("NewStreamDecoder() = nil, want the P2-02 seam")
	}
}

// ---------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------

type inputItem struct {
	Type      string `json:"type"`
	Role      string `json:"role"`
	CallID    string `json:"call_id"`
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
	Output    string `json:"output"`
	// Content is the raw JSON member because a Responses plain message may
	// carry either a string (assistant history) or a content-part list (user
	// text). Keeping it raw lets a test assert which shape was emitted.
	Content json.RawMessage `json:"content"`
}

type contentPart struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// contentList decodes a message item's content array.
func (item inputItem) contentList(t *testing.T) []contentPart {
	t.Helper()
	var parts []contentPart
	if err := json.Unmarshal(item.Content, &parts); err != nil {
		t.Fatalf("item %+v: decode content list from %s: %v", item, item.Content, err)
	}
	return parts
}

// contentString decodes a message item's string content.
func (item inputItem) contentString(t *testing.T) string {
	t.Helper()
	var text string
	if err := json.Unmarshal(item.Content, &text); err != nil {
		t.Fatalf("item %+v: decode string content from %s: %v", item, item.Content, err)
	}
	return text
}

func decodeInput(t *testing.T, body string) []inputItem {
	t.Helper()
	var decoded struct {
		Input []inputItem `json:"input"`
	}
	if err := json.Unmarshal([]byte(body), &decoded); err != nil {
		t.Fatalf("decode body %q: %v", body, err)
	}
	return decoded.Input
}

func assertTextItem(t *testing.T, item inputItem, role, textType, text string) {
	t.Helper()
	if item.Role != role {
		t.Fatalf("item = %+v, want role %q", item, role)
	}
	parts := item.contentList(t)
	if len(parts) != 1 || parts[0].Type != textType || parts[0].Text != text {
		t.Fatalf("item = %+v, want one %s part %q", item, textType, text)
	}
}

// assertStringContentItem asserts the documented assistant replay shape: a
// plain role/content item whose content is a JSON string, with no output_text
// content part.
func assertStringContentItem(t *testing.T, item inputItem, role, text string) {
	t.Helper()
	if item.Role != role {
		t.Fatalf("item = %+v, want role %q", item, role)
	}
	if !strings.HasPrefix(strings.TrimSpace(string(item.Content)), `"`) {
		t.Fatalf("item content = %s, want a JSON string", item.Content)
	}
	if got := item.contentString(t); got != text {
		t.Fatalf("item content = %q, want %q", got, text)
	}
	if strings.Contains(string(item.Content), "output_text") {
		t.Fatalf("item content = %s, want no output_text member", item.Content)
	}
}
