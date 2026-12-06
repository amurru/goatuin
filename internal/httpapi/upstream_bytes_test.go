package httpapi

// Spec P2-04 (fixture replay integration parity suite), request side.
//
// The recorded OpenRouter/Fireworks captures under testdata/openrouter pin the
// upstream chat-completions request shape. This suite serializes the standalone
// request for each captured scenario through the real standalone adapter
// (internal/provider/openaiendpoint) and compares:
//
//   - tools: byte-identical to the recorded array after whitespace
//     normalization and after substituting exactly the three stale fixture
//     descriptions (read_file, edit_file, atuin_output - see P0-10/R1); the
//     drift list is pinned, so a fourth stale description fails loudly;
//   - messages: structurally identical modulo the hosted-path cache_control
//     breakpoint (the fixture carries no system prompt or turn context, the
//     P0-11/R1 negative finding, so the captured user turn is the whole
//     conversation the standalone adapter projects);
//   - headers: identical minus authorization (the recorded token is redacted);
//   - parallel_tool_calls: present in the hosted captures, absent from our
//     chat-completions body (D1).
//
// No network: the endpoint Options are built directly from the recorded URL
// rather than through NewOptions, whose DEV-2 host resolution would dial DNS.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/amurru/goatuin/internal/domain/capabilities"
	"github.com/amurru/goatuin/internal/protocol"
	"github.com/amurru/goatuin/internal/provider/openaiendpoint"
	"github.com/amurru/goatuin/internal/tools"
)

// upstreamFixtureCase is one recorded file. toolCount is the recorded tools
// array length: 8 for the standalone client tool set, 10 when the web tools
// were registered (web_search_call), and 0 for the synthetic unavailable pair
// whose request body is empty.
type upstreamFixtureCase struct {
	Scenario  string
	File      string
	ToolCount int
}

// upstreamFixtureCases is the full eleven-file tree: nine recorded captures
// (including both provider renderings) plus the two synthetic unavailable
// files.
var upstreamFixtureCases = []upstreamFixtureCase{
	{"byok_deepseek", "POST_openrouter.ai__api_v1_chat_completions_4f4863.json", 8},
	{"non_byok_anthropic", "POST_openrouter.ai__api_v1_chat_completions_4f4863.json", 8},
	{"parallel_tools", "POST_openrouter.ai__api_v1_chat_completions_4f4863.json", 8},
	{"suggest_command", "POST_api.fireworks.ai__inference_v1_chat_completions_4f4863.json", 8},
	{"suggest_command", "POST_openrouter.ai__api_v1_chat_completions_4f4863.json", 8},
	{"text_only", "POST_api.fireworks.ai__inference_v1_chat_completions_4f4863.json", 8},
	{"text_only", "POST_openrouter.ai__api_v1_chat_completions_4f4863.json", 8},
	{"unavailable", "POST_api.fireworks.ai__inference_v1_chat_completions_synthetic.json", 0},
	{"unavailable", "POST_openrouter.ai__api_v1_chat_completions_synthetic.json", 0},
	{"web_search_call", "POST_api.fireworks.ai__inference_v1_chat_completions_4f4863.json", 10},
	{"web_search_call", "POST_openrouter.ai__api_v1_chat_completions_4f4863.json", 10},
}

// fixtureHeader is one recorded [name, value] header pair.
type fixtureHeader struct {
	Name  string
	Value string
}

func (h *fixtureHeader) UnmarshalJSON(data []byte) error {
	var pair []string
	if err := json.Unmarshal(data, &pair); err != nil {
		return fmt.Errorf("header is not a [name, value] pair: %w", err)
	}
	if len(pair) != 2 {
		return fmt.Errorf("header has %d fields, want 2", len(pair))
	}
	h.Name, h.Value = pair[0], pair[1]
	return nil
}

// recordedRequest is the dream_http_client request shape.
type recordedRequest struct {
	Method  string          `json:"method"`
	Scheme  string          `json:"scheme"`
	Host    string          `json:"host"`
	Port    *int            `json:"port"`
	Path    string          `json:"path"`
	Query   *string         `json:"query"`
	Headers []fixtureHeader `json:"headers"`
	Body    string          `json:"body"`
}

type recordedFixture struct {
	Version string `json:"version"`
	Entries []struct {
		Request recordedRequest `json:"request"`
	} `json:"entries"`
}

// recordedBody is the subset of the captured chat-completions body this suite
// asserts on.
type recordedBody struct {
	Model             string            `json:"model"`
	Stream            bool              `json:"stream"`
	Messages          []recordedMessage `json:"messages"`
	Tools             json.RawMessage   `json:"tools"`
	ParallelToolCalls *bool             `json:"parallel_tool_calls"`
}

type recordedMessage struct {
	Role    string                `json:"role"`
	Content []recordedContentPart `json:"content"`
}

type recordedContentPart struct {
	Type         string          `json:"type"`
	Text         string          `json:"text"`
	CacheControl json.RawMessage `json:"cache_control"`
}

func loadRecordedFixture(t *testing.T, tc upstreamFixtureCase) recordedFixture {
	t.Helper()
	path := filepath.Join("..", "..", "testdata", "openrouter", tc.Scenario, tc.File)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read fixture %s: %v", path, err)
	}
	var fixture recordedFixture
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatalf("decode fixture %s: %v", path, err)
	}
	if fixture.Version == "" {
		t.Fatalf("fixture %s has no version", path)
	}
	if len(fixture.Entries) != 1 {
		t.Fatalf("fixture %s has %d entries, want 1", path, len(fixture.Entries))
	}
	return fixture
}

func decodeRecordedBody(t *testing.T, raw string) recordedBody {
	t.Helper()
	var body recordedBody
	if err := json.Unmarshal([]byte(raw), &body); err != nil {
		t.Fatalf("decode recorded request body: %v", err)
	}
	return body
}

// standaloneCapabilities is the standard client capability set the recorded
// standalone captures declare (all seven client tools, no invocations).
func standaloneCapabilities() capabilities.Capabilities {
	return capabilities.FromList([]string{
		"client_v1_read_file",
		"client_v1_edit_file",
		"client_v1_write_file",
		"client_v1_atuin_history",
		"client_v1_atuin_output",
		"client_v1_execute_shell_command",
		"client_v1_load_skill",
	})
}

// standaloneToolList rebuilds the tool array the standalone adapter would
// serialize for the scenario: suggest_command first, the registered server
// tools (only web_search_call has them), then the enabled client tools.
func standaloneToolList(tc upstreamFixtureCase) []tools.ToolDefinition {
	var serverTools []tools.ToolDefinition
	if tc.ToolCount == 10 {
		serverTools = []tools.ToolDefinition{tools.WebSearch(), tools.WebScrape()}
	}
	return tools.ToolList(standaloneCapabilities(), serverTools)
}

// prepareStandaloneRequest serializes the fixture conversation through the real
// standalone adapter. Options are built directly from the recorded URL so no
// DNS resolution happens; headers are the recorded headers minus authorization
// (the recorded token is redacted and P2-04 compares headers minus auth).
func prepareStandaloneRequest(t *testing.T, request recordedRequest, body recordedBody, definitions []tools.ToolDefinition) *http.Request {
	t.Helper()

	headers := make([]openaiendpoint.Header, 0, len(request.Headers))
	for _, header := range request.Headers {
		if strings.EqualFold(header.Name, "authorization") {
			continue
		}
		headers = append(headers, openaiendpoint.Header{Name: header.Name, Value: header.Value})
	}

	options := openaiendpoint.Options{
		Scheme:  openaiendpoint.Scheme(request.Scheme),
		Host:    request.Host,
		Port:    request.Port,
		Path:    request.Path,
		Query:   request.Query,
		Headers: headers,
		Model:   body.Model,
	}

	messages := make([]protocol.Message, 0, len(body.Messages))
	for _, message := range body.Messages {
		messages = append(messages, protocol.Message{
			Role:    protocol.Role(message.Role),
			Content: projectedContent(message.Content),
		})
	}

	prepared, err := options.PrepareRequest(context.Background(), openaiendpoint.ChatRequest{
		Messages: messages,
		Tools:    definitions,
	})
	if err != nil {
		t.Fatalf("PrepareRequest: %v", err)
	}
	return prepared
}

// projectedContent rebuilds one recorded message's content. A single text part
// stays protocol.Text (matching the client's plain-string form); several text
// parts become protocol.Blocks so part boundaries survive projection.
func projectedContent(content []recordedContentPart) protocol.Content {
	texts := make([]protocol.TextBlock, 0, len(content))
	for _, part := range content {
		if part.Type != "" && part.Type != "text" {
			continue
		}
		texts = append(texts, protocol.TextBlock(part.Text))
	}
	if len(texts) == 1 {
		return protocol.Text(string(texts[0]))
	}
	blocks := make(protocol.Blocks, len(texts))
	for index, text := range texts {
		blocks[index] = text
	}
	return blocks
}

func readRequestBody(t *testing.T, request *http.Request) []byte {
	t.Helper()
	data, err := io.ReadAll(request.Body)
	if err != nil {
		t.Fatalf("read request body: %v", err)
	}
	if err := request.Body.Close(); err != nil {
		t.Fatalf("close request body: %v", err)
	}
	return data
}

// rawBodyField extracts one top-level member's raw JSON so key order and
// whitespace survive.
func rawBodyField(t *testing.T, body []byte, name string) json.RawMessage {
	t.Helper()
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(body, &envelope); err != nil {
		t.Fatalf("decode serialized body: %v", err)
	}
	raw, ok := envelope[name]
	if !ok {
		t.Fatalf("serialized body has no %q field", name)
	}
	return raw
}

// jsonQuoted renders value exactly as our encoder would (compact, HTML escaping
// disabled) for a textual substitution inside a raw JSON array.
func jsonQuoted(t *testing.T, value string) string {
	t.Helper()
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		t.Fatalf("encode string: %v", err)
	}
	return strings.TrimSuffix(buffer.String(), "\n")
}

// normalizeFixtureTools substitutes exactly the three documented stale fixture
// descriptions with the v0.4.0 source text and pins the drift list so a fourth
// drift fails loudly. Everything else (names, order, schemas, the other five
// descriptions) is left byte-for-byte untouched.
func normalizeFixtureTools(t *testing.T, rawTools []byte, definitions []tools.ToolDefinition) []byte {
	t.Helper()

	var fixtureTools []struct {
		Type     string `json:"type"`
		Function struct {
			Name        string          `json:"name"`
			Description string          `json:"description"`
			Parameters  json.RawMessage `json:"parameters"`
		} `json:"function"`
	}
	if err := json.Unmarshal(rawTools, &fixtureTools); err != nil {
		t.Fatalf("decode fixture tools: %v", err)
	}
	if len(fixtureTools) != len(definitions) {
		t.Fatalf("fixture tools = %d, want %d", len(fixtureTools), len(definitions))
	}

	sourceByName := make(map[string]tools.ToolDefinition, len(definitions))
	for _, definition := range definitions {
		sourceByName[definition.Name] = definition
	}

	adjusted := append([]byte(nil), rawTools...)
	var drifted []string
	for index, fixtureTool := range fixtureTools {
		definition, ok := sourceByName[fixtureTool.Function.Name]
		if !ok {
			t.Fatalf("fixture tool %d %q is not in the standalone tool list", index, fixtureTool.Function.Name)
		}
		if definition.Description == fixtureTool.Function.Description {
			continue
		}
		drifted = append(drifted, definition.Name)
		oldQuoted := jsonQuoted(t, fixtureTool.Function.Description)
		newQuoted := jsonQuoted(t, definition.Description)
		if count := strings.Count(string(adjusted), oldQuoted); count != 1 {
			t.Fatalf("%s stale description appears %d times, want 1", definition.Name, count)
		}
		adjusted = []byte(strings.Replace(string(adjusted), oldQuoted, newQuoted, 1))
	}

	sort.Strings(drifted)
	wantDrift := []string{"atuin_output", "edit_file", "read_file"}
	if !reflect.DeepEqual(drifted, wantDrift) {
		t.Fatalf("stale fixture descriptions = %v, want exactly %v", drifted, wantDrift)
	}
	return adjusted
}

// stripJSONWhitespace removes insignificant whitespace outside JSON strings so
// the comparison is insensitive to formatting without touching string bytes.
func stripJSONWhitespace(data []byte) []byte {
	out := make([]byte, 0, len(data))
	inString := false
	escaped := false
	for _, char := range data {
		if inString {
			out = append(out, char)
			switch {
			case escaped:
				escaped = false
			case char == '\\':
				escaped = true
			case char == '"':
				inString = false
			}
			continue
		}
		switch char {
		case '"':
			inString = true
			out = append(out, char)
		case ' ', '\t', '\n', '\r':
			continue
		default:
			out = append(out, char)
		}
	}
	return out
}

// TestUpstreamToolsBytesMatchRecordedCaptures is the P2-04 request-side oracle:
// our standalone tools array is byte-identical to every recorded capture after
// whitespace normalization and the three-description normalization.
func TestUpstreamToolsBytesMatchRecordedCaptures(t *testing.T) {
	for _, tc := range upstreamFixtureCases {
		tc := tc
		t.Run(tc.Scenario+"/"+tc.File, func(t *testing.T) {
			fixture := loadRecordedFixture(t, tc)
			request := fixture.Entries[0].Request
			if request.Body == "" {
				if tc.ToolCount != 0 {
					t.Fatalf("capture has an empty request body but toolCount = %d", tc.ToolCount)
				}
				return
			}

			body := decodeRecordedBody(t, request.Body)
			definitions := standaloneToolList(tc)

			prepared := prepareStandaloneRequest(t, request, body, definitions)
			gotBody := readRequestBody(t, prepared)
			gotTools := rawBodyField(t, gotBody, "tools")

			var fixtureTools []any
			if err := json.Unmarshal(body.Tools, &fixtureTools); err != nil {
				t.Fatalf("decode fixture tools: %v", err)
			}
			if len(fixtureTools) != tc.ToolCount {
				t.Fatalf("fixture tools = %d, want %d", len(fixtureTools), tc.ToolCount)
			}

			wantTools := normalizeFixtureTools(t, body.Tools, definitions)
			got := stripJSONWhitespace(gotTools)
			want := stripJSONWhitespace(wantTools)
			if !bytes.Equal(got, want) {
				t.Fatalf("tools array differs after normalization\n got: %s\nwant: %s", got, want)
			}
		})
	}
}

// TestUpstreamBodyOmitsParallelToolCalls pins D1: parallel_tool_calls is a
// hosted-path field present in the captured bodies but never sent by our
// chat-completions body.
func TestUpstreamBodyOmitsParallelToolCalls(t *testing.T) {
	for _, tc := range upstreamFixtureCases {
		tc := tc
		t.Run(tc.Scenario+"/"+tc.File, func(t *testing.T) {
			fixture := loadRecordedFixture(t, tc)
			request := fixture.Entries[0].Request
			if request.Body == "" {
				return
			}

			body := decodeRecordedBody(t, request.Body)
			if body.ParallelToolCalls == nil || !*body.ParallelToolCalls {
				t.Fatalf("recorded capture does not carry parallel_tool_calls: true; D1 assertion would be vacuous")
			}

			prepared := prepareStandaloneRequest(t, request, body, standaloneToolList(tc))
			serialized := readRequestBody(t, prepared)
			if bytes.Contains(serialized, []byte("parallel_tool_calls")) {
				t.Fatalf("serialized body carries parallel_tool_calls: %s", serialized)
			}
		})
	}
}

// TestUpstreamMessagesMatchRecordedModuloVolatileFields compares the message
// projection structurally. The captured conversations carry no system prompt or
// turn context (P0-11/R1); the only hosted-path addition is per-part
// cache_control, which is stripped before comparison.
func TestUpstreamMessagesMatchRecordedModuloVolatileFields(t *testing.T) {
	for _, tc := range upstreamFixtureCases {
		tc := tc
		t.Run(tc.Scenario+"/"+tc.File, func(t *testing.T) {
			fixture := loadRecordedFixture(t, tc)
			request := fixture.Entries[0].Request
			if request.Body == "" {
				return
			}

			body := decodeRecordedBody(t, request.Body)
			prepared := prepareStandaloneRequest(t, request, body, standaloneToolList(tc))
			serialized := readRequestBody(t, prepared)

			var fixtureEnvelope map[string]any
			if err := json.Unmarshal([]byte(request.Body), &fixtureEnvelope); err != nil {
				t.Fatalf("decode recorded body: %v", err)
			}
			var ourEnvelope map[string]any
			if err := json.Unmarshal(serialized, &ourEnvelope); err != nil {
				t.Fatalf("decode serialized body: %v", err)
			}

			fixtureMessages := stripVolatileMessageFields(t, fixtureEnvelope["messages"])
			ourMessages := stripVolatileMessageFields(t, ourEnvelope["messages"])
			if !reflect.DeepEqual(ourMessages, fixtureMessages) {
				t.Fatalf("messages differ after volatile-field normalization\n got: %#v\nwant: %#v", ourMessages, fixtureMessages)
			}
		})
	}
}

// stripVolatileMessageFields removes cache_control (a hosted-path prompt-cache
// breakpoint the standalone adapter does not send) and no other content.
func stripVolatileMessageFields(t *testing.T, value any) any {
	t.Helper()
	switch typed := value.(type) {
	case map[string]any:
		out := make(map[string]any, len(typed))
		for key, entry := range typed {
			if key == "cache_control" {
				continue
			}
			out[key] = stripVolatileMessageFields(t, entry)
		}
		return out
	case []any:
		out := make([]any, len(typed))
		for index, entry := range typed {
			out[index] = stripVolatileMessageFields(t, entry)
		}
		return out
	default:
		return value
	}
}

// TestUpstreamHeadersMatchRecordedMinusAuth compares the prepared request
// headers to the recorded headers with authorization excluded (the recorded
// token is redacted). The standalone adapter adds only what is configured, so
// an unconfigured auth header must not appear either.
func TestUpstreamHeadersMatchRecordedMinusAuth(t *testing.T) {
	for _, tc := range upstreamFixtureCases {
		tc := tc
		t.Run(tc.Scenario+"/"+tc.File, func(t *testing.T) {
			fixture := loadRecordedFixture(t, tc)
			request := fixture.Entries[0].Request
			if request.Body == "" {
				return
			}

			body := decodeRecordedBody(t, request.Body)
			prepared := prepareStandaloneRequest(t, request, body, standaloneToolList(tc))

			got := headerSet(prepared.Header)
			if values, present := got["authorization"]; present {
				t.Fatalf("standalone request sent an authorization header without a configured key: %v", values)
			}

			want := recordedHeaderSet(t, request.Headers)
			delete(want, "authorization")

			if !reflect.DeepEqual(got, want) {
				t.Fatalf("headers minus auth = %#v, want %#v", got, want)
			}
		})
	}
}

func headerSet(headers http.Header) map[string][]string {
	out := make(map[string][]string, len(headers))
	for name, values := range headers {
		copied := append([]string(nil), values...)
		sort.Strings(copied)
		out[strings.ToLower(name)] = copied
	}
	return out
}

func recordedHeaderSet(t *testing.T, headers []fixtureHeader) map[string][]string {
	t.Helper()
	out := make(map[string][]string)
	for _, header := range headers {
		name := strings.ToLower(header.Name)
		out[name] = append(out[name], header.Value)
	}
	for name := range out {
		sort.Strings(out[name])
	}
	return out
}

// TestUnavailableCapturesHaveEmptyRequestBodies records the P0-11/R1 negative
// finding: the two unavailable fixtures are synthetic provider-error chunks and
// carry no request at all, so they contribute decoder coverage only.
func TestUnavailableCapturesHaveEmptyRequestBodies(t *testing.T) {
	for _, tc := range upstreamFixtureCases {
		if tc.Scenario != "unavailable" {
			continue
		}
		tc := tc
		t.Run(tc.File, func(t *testing.T) {
			fixture := loadRecordedFixture(t, tc)
			if body := fixture.Entries[0].Request.Body; body != "" {
				t.Fatalf("synthetic unavailable request body = %q, want empty", body)
			}
		})
	}
}
