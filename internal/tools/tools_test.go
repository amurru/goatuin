package tools

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/amurru/goatuin/internal/domain/capabilities"
)

// ---------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------

func readGolden(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "testdata", "golden", "tools", name+".json"))
	if err != nil {
		t.Fatalf("read golden %q: %v", name, err)
	}
	return data
}

func encodeTool(t *testing.T, definition ToolDefinition) []byte {
	t.Helper()
	encoded, err := EncodeTool(definition)
	if err != nil {
		t.Fatalf("EncodeTool(%s): %v", definition.Name, err)
	}
	return encoded
}

func encodeTools(t *testing.T, definitions []ToolDefinition) []byte {
	t.Helper()
	encoded, err := EncodeTools(definitions)
	if err != nil {
		t.Fatalf("EncodeTools: %v", err)
	}
	return encoded
}

func toolNames(definitions []ToolDefinition) []string {
	names := make([]string, len(definitions))
	for i, definition := range definitions {
		names[i] = definition.Name
	}
	return names
}

func allCapabilities() capabilities.Capabilities {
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

func goldenArray(t *testing.T, names []string) []byte {
	t.Helper()
	var buffer bytes.Buffer
	buffer.WriteByte('[')
	for i, name := range names {
		if i > 0 {
			buffer.WriteByte(',')
		}
		buffer.Write(readGolden(t, name))
	}
	buffer.WriteByte(']')
	return buffer.Bytes()
}

func marshalNoEscape(t *testing.T, value string) string {
	t.Helper()
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		t.Fatalf("encode string: %v", err)
	}
	return strings.TrimSuffix(buffer.String(), "\n")
}

type fixtureTool struct {
	Type     string `json:"type"`
	Function struct {
		Name        string          `json:"name"`
		Description string          `json:"description"`
		Parameters  json.RawMessage `json:"parameters"`
	} `json:"function"`
}

func loadFixtureTools(t *testing.T, relativePath string) (raw json.RawMessage, tools []fixtureTool) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "testdata", "openrouter", relativePath))
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	var capture struct {
		Entries []struct {
			Request struct {
				Body string `json:"body"`
			} `json:"request"`
		} `json:"entries"`
	}
	if err := json.Unmarshal(data, &capture); err != nil {
		t.Fatalf("decode fixture envelope: %v", err)
	}
	if len(capture.Entries) != 1 {
		t.Fatalf("fixture has %d entries, want 1", len(capture.Entries))
	}
	body := []byte(capture.Entries[0].Request.Body)
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(body, &envelope); err != nil {
		t.Fatalf("decode fixture body: %v", err)
	}
	raw = envelope["tools"]
	if err := json.Unmarshal(raw, &tools); err != nil {
		t.Fatalf("decode fixture tools: %v", err)
	}
	return raw, tools
}

// patchFixtureDescription replaces one tool description in the raw fixture
// tools array with the v0.4.0 source description, leaving every other byte
// untouched. It exists to document (and confine) the fixture's description
// drift; see TestFixtureToolArrayDocumentsDescriptionDrift.
func patchFixtureDescription(t *testing.T, raw []byte, oldDescription, newDescription string) []byte {
	t.Helper()
	oldQuoted := marshalNoEscape(t, oldDescription)
	newQuoted := marshalNoEscape(t, newDescription)
	if count := strings.Count(string(raw), oldQuoted); count != 1 {
		t.Fatalf("fixture description appears %d times, want 1: %q", count, oldDescription)
	}
	return []byte(strings.Replace(string(raw), oldQuoted, newQuoted, 1))
}

// ---------------------------------------------------------------------
// Capability gating and ordering - mirrors test/domain/tools_test.gleam
// ---------------------------------------------------------------------

// Mirrors tools_test.gleam: no_capabilities_means_no_client_tools_test
func TestNoCapabilitiesMeansNoClientTools(t *testing.T) {
	if got := ClientTools(capabilities.New()); len(got) != 0 {
		t.Fatalf("ClientTools(empty) = %v, want none", toolNames(got))
	}
}

// Mirrors tools_test.gleam: each_capability_gates_its_tool_test
func TestEachCapabilityGatesItsTool(t *testing.T) {
	cases := []struct {
		capability string
		tool       string
	}{
		{"client_v1_read_file", "read_file"},
		{"client_v1_edit_file", "edit_file"},
		{"client_v1_write_file", "write_file"},
		{"client_v1_atuin_history", "atuin_history"},
		{"client_v1_atuin_output", "atuin_output"},
		{"client_v1_execute_shell_command", "execute_shell_command"},
		{"client_v1_load_skill", "load_skill"},
	}
	for _, tc := range cases {
		t.Run(tc.tool, func(t *testing.T) {
			definitions := ClientTools(capabilities.FromList([]string{tc.capability}))
			if len(definitions) != 1 {
				t.Fatalf("ClientTools(%s) = %v, want exactly one", tc.capability, toolNames(definitions))
			}
			if definitions[0].Name != tc.tool {
				t.Fatalf("tool = %q, want %q", definitions[0].Name, tc.tool)
			}
		})
	}
}

// Mirrors tools_test.gleam: client_tools_keep_stable_order_test
func TestClientToolsKeepStableOrder(t *testing.T) {
	// Tool order is part of the cached prompt prefix; reordering would
	// invalidate prompt caches.
	caps := capabilities.FromList([]string{
		"client_v1_execute_shell_command",
		"client_v1_read_file",
		"client_v1_atuin_history",
	})
	want := []string{"read_file", "atuin_history", "execute_shell_command"}
	if got := toolNames(ClientTools(caps)); !reflect.DeepEqual(got, want) {
		t.Fatalf("order = %v, want %v", got, want)
	}
}

func TestClientToolsAllCapabilitiesOrder(t *testing.T) {
	want := []string{
		"read_file",
		"edit_file",
		"write_file",
		"atuin_history",
		"atuin_output",
		"execute_shell_command",
		"load_skill",
	}
	if got := toolNames(ClientTools(allCapabilities())); !reflect.DeepEqual(got, want) {
		t.Fatalf("order = %v, want %v", got, want)
	}
}

// Every capability switched off in turn removes exactly its tool and keeps the
// remaining order.
func TestCapabilityOffVariants(t *testing.T) {
	all := []struct {
		capability string
		tool       string
	}{
		{"client_v1_read_file", "read_file"},
		{"client_v1_edit_file", "edit_file"},
		{"client_v1_write_file", "write_file"},
		{"client_v1_atuin_history", "atuin_history"},
		{"client_v1_atuin_output", "atuin_output"},
		{"client_v1_execute_shell_command", "execute_shell_command"},
		{"client_v1_load_skill", "load_skill"},
	}
	for _, omitted := range all {
		t.Run("without_"+omitted.tool, func(t *testing.T) {
			enabled := make([]string, 0, len(all)-1)
			want := make([]string, 0, len(all)-1)
			for _, entry := range all {
				if entry.tool == omitted.tool {
					continue
				}
				enabled = append(enabled, entry.capability)
				want = append(want, entry.tool)
			}
			got := toolNames(ClientTools(capabilities.FromList(enabled)))
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("order = %v, want %v", got, want)
			}
		})
	}
}

// ---------------------------------------------------------------------
// Tool-list assembly - mirrors test/instance_test.gleam
// ---------------------------------------------------------------------

// Mirrors instance_test.gleam: default_instance_has_no_server_tools_test
func TestDefaultToolListHasNoServerTools(t *testing.T) {
	got := toolNames(ToolList(capabilities.New(), nil))
	want := []string{"suggest_command"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ToolList(empty) = %v, want %v", got, want)
	}
}

// Mirrors instance_test.gleam: standard_bindings_match_client_tools_test
func TestStandardBindingsMatchClientTools(t *testing.T) {
	caps := allCapabilities()
	fromBindings := ToolList(caps, nil)[1:] // drop suggest_command
	compiled := ClientTools(caps)
	if len(fromBindings) != len(compiled) {
		t.Fatalf("binding tools = %v, compiled tools = %v", toolNames(fromBindings), toolNames(compiled))
	}
	for i := range compiled {
		if !bytes.Equal(encodeTool(t, fromBindings[i]), encodeTool(t, compiled[i])) {
			t.Fatalf("tool %d differs between bindings and compiled order", i)
		}
	}
}

// Mirrors instance_test.gleam: capability_gating_test
func TestCapabilityGating(t *testing.T) {
	caps := capabilities.FromList([]string{"client_v1_read_file"})
	got := toolNames(ToolList(caps, nil))
	want := []string{"suggest_command", "read_file"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ToolList = %v, want %v", got, want)
	}
}

func echoTool() ToolDefinition {
	return ToolDefinition{
		Name:        "echo",
		Description: "Echoes.",
		Parameters:  SuggestCommand().Parameters,
	}
}

// Mirrors instance_test.gleam: server_tools_precede_client_tools_test
func TestServerToolsPrecedeClientTools(t *testing.T) {
	caps := capabilities.FromList([]string{"client_v1_read_file"})
	got := toolNames(ToolList(caps, []ToolDefinition{echoTool()}))
	want := []string{"suggest_command", "echo", "read_file"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ToolList = %v, want %v", got, want)
	}
}

// Registration order is the wire order; reversing registration reverses the
// server-tool segment without disturbing suggest_command or client tools.
func TestServerToolRegistrationOrder(t *testing.T) {
	caps := capabilities.FromList([]string{"client_v1_read_file"})
	inOrder := ToolList(caps, []ToolDefinition{WebSearch(), WebScrape()})
	reversed := ToolList(caps, []ToolDefinition{WebScrape(), WebSearch()})

	wantInOrder := []string{"suggest_command", "web_search", "web_scrape", "read_file"}
	if got := toolNames(inOrder); !reflect.DeepEqual(got, wantInOrder) {
		t.Fatalf("registration order = %v, want %v", got, wantInOrder)
	}
	wantReversed := []string{"suggest_command", "web_scrape", "web_search", "read_file"}
	if got := toolNames(reversed); !reflect.DeepEqual(got, wantReversed) {
		t.Fatalf("reversed registration order = %v, want %v", got, wantReversed)
	}
}

func TestToolListAllCapabilitiesWithWeb(t *testing.T) {
	got := toolNames(ToolList(allCapabilities(), []ToolDefinition{WebSearch(), WebScrape()}))
	want := []string{
		"suggest_command",
		"web_search",
		"web_scrape",
		"read_file",
		"edit_file",
		"write_file",
		"atuin_history",
		"atuin_output",
		"execute_shell_command",
		"load_skill",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ToolList = %v, want %v", got, want)
	}
}

// The list is a pure function of capabilities and registrations: identical
// inputs give identical bytes, and mutating one result cannot affect another.
func TestToolListIsPureFunction(t *testing.T) {
	serverTools := []ToolDefinition{WebSearch(), WebScrape()}
	first := encodeTools(t, ToolList(allCapabilities(), serverTools))
	second := encodeTools(t, ToolList(allCapabilities(), serverTools))
	if !bytes.Equal(first, second) {
		t.Fatal("repeated ToolList calls produced different bytes")
	}

	firstList := ToolList(allCapabilities(), serverTools)
	firstList[0].Name = "mutated"
	if !bytes.Equal(encodeTools(t, ToolList(allCapabilities(), serverTools)), second) {
		t.Fatal("mutating a returned tool list changed later calls")
	}
}

// ---------------------------------------------------------------------
// Definitions and encoding bytes
// ---------------------------------------------------------------------

func TestEncodeToolKeyOrderAndShape(t *testing.T) {
	encoded := string(encodeTool(t, WebSearch()))
	wantPrefix := `{"type":"function","function":{"name":"web_search","description":"`
	if !strings.HasPrefix(encoded, wantPrefix) {
		t.Fatalf("encoding does not start with %q: %s", wantPrefix, encoded)
	}
	if !strings.HasSuffix(encoded, `,"parameters":{"type":"object","properties":{"query":{"description":"The search query to execute","type":"string"}},"required":["query"]}}}`) {
		t.Fatalf("unexpected encoding tail: %s", encoded)
	}
}

func TestEncodeToolsEmpty(t *testing.T) {
	if got := encodeTools(t, nil); string(got) != "[]" {
		t.Fatalf("EncodeTools(nil) = %s, want []", got)
	}
}

func TestGoldenToolDefinitions(t *testing.T) {
	cases := []struct {
		name       string
		definition ToolDefinition
	}{
		{"suggest_command", SuggestCommand()},
		{"web_search", WebSearch()},
		{"web_scrape", WebScrape()},
		{"read_file", ReadFile()},
		{"edit_file", EditFile()},
		{"write_file", WriteFile()},
		{"atuin_history", AtuinHistory()},
		{"atuin_output", AtuinOutput()},
		{"execute_shell_command", ExecuteShellCommand()},
		{"load_skill", LoadSkill()},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			want := readGolden(t, tc.name)
			got := encodeTool(t, tc.definition)
			if !bytes.Equal(got, want) {
				t.Fatalf("encoded tool differs from golden\n got: %s\nwant: %s", got, want)
			}
		})
	}
}

func TestGoldenToolArrayStandard(t *testing.T) {
	names := []string{
		"suggest_command",
		"read_file",
		"edit_file",
		"write_file",
		"atuin_history",
		"atuin_output",
		"execute_shell_command",
		"load_skill",
	}
	want := goldenArray(t, names)
	got := encodeTools(t, ToolList(allCapabilities(), nil))
	if !bytes.Equal(got, want) {
		t.Fatalf("standard tools array differs from golden\n got: %s\nwant: %s", got, want)
	}
}

func TestGoldenToolArrayWithWeb(t *testing.T) {
	names := []string{
		"suggest_command",
		"web_search",
		"web_scrape",
		"read_file",
		"edit_file",
		"write_file",
		"atuin_history",
		"atuin_output",
		"execute_shell_command",
		"load_skill",
	}
	want := goldenArray(t, names)
	got := encodeTools(t, ToolList(allCapabilities(), []ToolDefinition{WebSearch(), WebScrape()}))
	if !bytes.Equal(got, want) {
		t.Fatalf("web tools array differs from golden\n got: %s\nwant: %s", got, want)
	}
}

// Descriptions are prompt bytes: pin their distinctive literals and their
// exact length, and ensure the read_file backslash-tab stays an escaped
// backslash-t rather than becoming a tab character.
func TestDescriptionAnchors(t *testing.T) {
	cases := []struct {
		name        string
		description string
		anchor      string
	}{
		{
			name:        "suggest_command",
			description: SuggestCommand().Description,
			anchor:      "Only call this tool when you have a command to suggest.",
		},
		{
			name:        "read_file",
			description: ReadFile().Description,
			anchor:      "followed by a `\\t` (tab) character.",
		},
		{
			name:        "edit_file",
			description: EditFile().Description,
			anchor:      "Do not re-read\nfiles preemptively to guard against this error",
		},
		{
			name:        "write_file",
			description: WriteFile().Description,
			anchor:      "you MUST set overwrite to true.",
		},
		{
			name:        "atuin_history",
			description: AtuinHistory().Description,
			anchor:      "* workspace - only search commands from the current git project",
		},
		{
			name:        "atuin_output",
			description: AtuinOutput().Description,
			anchor:      "History IDs come from `atuin_history` results (the `id` field)",
		},
		{
			name:        "execute_shell_command",
			description: ExecuteShellCommand().Description,
			anchor:      "IMPORTANT: do *NOT* use this tool if simply suggesting a command",
		},
		{
			name:        "load_skill",
			description: LoadSkill().Description,
			anchor:      "Skills are user-defined instruction\nsets",
		},
		{
			name:        "web_search",
			description: WebSearch().Description,
			anchor:      "Limited to 5 searches per conversation turn.",
		},
		{
			name:        "web_scrape",
			description: WebScrape().Description,
			anchor:      "Limited to 3 scrapes per conversation turn.",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if !strings.Contains(tc.description, tc.anchor) {
				t.Fatalf("description missing anchor %q", tc.anchor)
			}
			if strings.Contains(tc.description, "\t") {
				t.Fatal("description contains a literal tab; it must contain the two characters backslash and t")
			}
		})
	}

	if strings.ContainsRune(ReadFile().Description, '\t') {
		t.Fatal("read_file description contains a literal tab")
	}
	if !strings.Contains(ReadFile().Description, "`\\t`") {
		t.Fatal("read_file description must quote a literal backslash-t")
	}
}

// ---------------------------------------------------------------------
// Recorded-fixture oracle
// ---------------------------------------------------------------------

const (
	textOnlyFixture        = "text_only/POST_openrouter.ai__api_v1_chat_completions_4f4863.json"
	webSearchCallFixture   = "web_search_call/POST_openrouter.ai__api_v1_chat_completions_4f4863.json"
	fireworksTextOnly      = "text_only/POST_api.fireworks.ai__inference_v1_chat_completions_4f4863.json"
	fireworksWebSearchCall = "web_search_call/POST_api.fireworks.ai__inference_v1_chat_completions_4f4863.json"
)

// The recorded captures pin tool names, order, and parameter-schema bytes
// exactly. Three descriptions in the capture predate the v0.4.0 source
// (read_file, edit_file, atuin_output); this test documents that drift rather
// than hiding it. See TestFixtureToolArrayMatchesSourceAfterDocumentedDrift
// for the byte-equality assertion.
func TestFixtureToolArrayDocumentsDescriptionDrift(t *testing.T) {
	_, fixtureTools := loadFixtureTools(t, textOnlyFixture)
	if len(fixtureTools) != 8 {
		t.Fatalf("fixture has %d tools, want 8", len(fixtureTools))
	}

	definitions := ToolList(allCapabilities(), nil)
	if got, want := len(definitions), len(fixtureTools); got != want {
		t.Fatalf("tool count = %d, want %d", got, want)
	}

	drifted := map[string]bool{
		"read_file":    true,
		"edit_file":    true,
		"atuin_output": true,
	}
	for i, fixture := range fixtureTools {
		definition := definitions[i]
		if definition.Name != fixture.Function.Name {
			t.Fatalf("tool %d name = %q, fixture = %q", i, definition.Name, fixture.Function.Name)
		}
		parameters, err := definition.ParameterBytes()
		if err != nil {
			t.Fatalf("%s parameters: %v", definition.Name, err)
		}
		if !bytes.Equal(parameters, fixture.Function.Parameters) {
			t.Fatalf("%s parameter bytes differ from fixture\n got: %s\nwant: %s", definition.Name, parameters, fixture.Function.Parameters)
		}
		if drifted[definition.Name] {
			if definition.Description == fixture.Function.Description {
				t.Fatalf("%s description unexpectedly matches the stale fixture; update this test's drift list", definition.Name)
			}
		} else if definition.Description != fixture.Function.Description {
			t.Fatalf("%s description differs from fixture", definition.Name)
		}
	}
}

// Byte oracle: normalize the three stale fixture descriptions to the v0.4.0
// source text and compare the full tools array byte-for-byte. Everything else
// (names, order, parameter schemas, the other five descriptions) is asserted
// untouched against the recorded bytes.
func TestFixtureToolArrayMatchesSourceAfterDocumentedDrift(t *testing.T) {
	raw, fixtureTools := loadFixtureTools(t, textOnlyFixture)
	fixtureByName := make(map[string]fixtureTool, len(fixtureTools))
	for _, tool := range fixtureTools {
		fixtureByName[tool.Function.Name] = tool
	}

	readFile := fixtureByName["read_file"]
	editFile := fixtureByName["edit_file"]
	atuinOutput := fixtureByName["atuin_output"]

	adjusted := patchFixtureDescription(t, raw, readFile.Function.Description, ReadFile().Description)
	adjusted = patchFixtureDescription(t, adjusted, editFile.Function.Description, EditFile().Description)
	adjusted = patchFixtureDescription(t, adjusted, atuinOutput.Function.Description, AtuinOutput().Description)

	got := encodeTools(t, ToolList(allCapabilities(), nil))
	if !bytes.Equal(got, adjusted) {
		t.Fatalf("source-adjusted fixture tools array differs\n got: %s\nwant: %s", got, adjusted)
	}
}

// The web_search_call capture additionally pins server-tool registration order:
// suggest_command, web_search, web_scrape, then the client tools.
func TestFixtureWebSearchToolArrayMatchesSourceAfterDocumentedDrift(t *testing.T) {
	raw, fixtureTools := loadFixtureTools(t, webSearchCallFixture)
	if len(fixtureTools) != 10 {
		t.Fatalf("fixture has %d tools, want 10", len(fixtureTools))
	}
	fixtureByName := make(map[string]fixtureTool, len(fixtureTools))
	for _, tool := range fixtureTools {
		fixtureByName[tool.Function.Name] = tool
	}

	adjusted := patchFixtureDescription(t, raw, fixtureByName["read_file"].Function.Description, ReadFile().Description)
	adjusted = patchFixtureDescription(t, adjusted, fixtureByName["edit_file"].Function.Description, EditFile().Description)
	adjusted = patchFixtureDescription(t, adjusted, fixtureByName["atuin_output"].Function.Description, AtuinOutput().Description)

	got := encodeTools(t, ToolList(allCapabilities(), []ToolDefinition{WebSearch(), WebScrape()}))
	if !bytes.Equal(got, adjusted) {
		t.Fatalf("source-adjusted web tools array differs\n got: %s\nwant: %s", got, adjusted)
	}
}

// The Fireworks captures are the same engine request rendered for another
// provider; their tools array must match the OpenRouter capture exactly.
func TestFireworksToolArraysMatchOpenRouter(t *testing.T) {
	for _, pair := range []struct {
		name      string
		openRoute string
		fireworks string
	}{
		{"text_only", textOnlyFixture, fireworksTextOnly},
		{"web_search_call", webSearchCallFixture, fireworksWebSearchCall},
	} {
		t.Run(pair.name, func(t *testing.T) {
			_, openRouterTools := loadFixtureTools(t, pair.openRoute)
			_, fireworksTools := loadFixtureTools(t, pair.fireworks)
			if !reflect.DeepEqual(openRouterTools, fireworksTools) {
				t.Fatal("Fireworks fixture tools differ from OpenRouter fixture tools")
			}
		})
	}
}
