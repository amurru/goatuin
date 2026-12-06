package stream

// Fixture port and replay harness for the seven recorded OpenRouter captures
// vendored under testdata/openrouter/.
//
// The recordings are dream_http_client captures copied byte-for-byte from
// atuinsh/atuin-ai-core@v0.4.0 test/fixtures/openrouter/. Each file holds a
// request and an ordered list of response chunks. Tests concatenate the
// chunks (ignoring delay_ms unless a test opts into timing) and feed the
// resulting SSE byte stream to a decoder.
//
// The loader is deliberately strict: a missing directory, an ambiguous or
// absent OpenRouter recording, malformed JSON, a missing version, empty
// chunks or a chunk without a "data" field all fail the test loudly instead
// of silently producing an empty replay.
//
// Blueprint P0-11/R1 negative finding, recorded here as a test: none of the
// seven captures contains a system-prompt oracle. Each real capture carries
// exactly one user message; the two "unavailable" captures are synthetic
// with empty request bodies. The hand-transcribed prompt goldens therefore
// remain the only prompt-bytes oracle. The request bodies still pin the
// tools array (8 of 10 definitions, plus all 10 in web_search_call) and the
// response chunks pin deterministic decoder replay.

import (
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"
)

// fixtureScenarioNames is the full recorded set. Every name is a directory
// under testdata/openrouter.
var fixtureScenarioNames = []string{
	"byok_deepseek",
	"non_byok_anthropic",
	"parallel_tools",
	"suggest_command",
	"text_only",
	"unavailable",
	"web_search_call",
}

// fixtureFileChecksum pins the vendored bytes to the upstream git blobs.
// The SHA-1 values were verified against the GitHub contents API at
// v0.4.0 when the fixtures were ported.
type fixtureFileChecksum struct {
	Scenario string
	File     string
	Size     int
	GitBlob  string
}

var fixtureChecksums = []fixtureFileChecksum{
	{"byok_deepseek", "POST_openrouter.ai__api_v1_chat_completions_4f4863.json", 26957, "f5f80a5e20668526e9eeaaaa2e2d68b638627fee"},
	{"non_byok_anthropic", "POST_openrouter.ai__api_v1_chat_completions_4f4863.json", 15025, "02ec879c22e9baab4c6be59e0b862fe656cd9043"},
	{"parallel_tools", "POST_openrouter.ai__api_v1_chat_completions_4f4863.json", 20122, "e646a3eaa164b6515b2be1153bde8b8c57c0ee32"},
	{"suggest_command", "POST_api.fireworks.ai__inference_v1_chat_completions_4f4863.json", 28316, "aefe5b0bcabe922ba4e1dee65b172194b8083439"},
	{"suggest_command", "POST_openrouter.ai__api_v1_chat_completions_4f4863.json", 28307, "cbe2bdd205d088e7cfe9724db1d983026ac0fa48"},
	{"text_only", "POST_api.fireworks.ai__inference_v1_chat_completions_4f4863.json", 15622, "71b988816c900d6f092797cb6b364fe284b357d7"},
	{"text_only", "POST_openrouter.ai__api_v1_chat_completions_4f4863.json", 15613, "6d71b98c76a3e1c51a10111d8c2bf4fd389fe512"},
	{"unavailable", "POST_api.fireworks.ai__inference_v1_chat_completions_synthetic.json", 788, "04bc06bd08ea709917e08cbce0d48c6fcdb10989"},
	{"unavailable", "POST_openrouter.ai__api_v1_chat_completions_synthetic.json", 780, "20ce5e249ec19287793ac004cc48505a4e0b4f0e"},
	{"web_search_call", "POST_api.fireworks.ai__inference_v1_chat_completions_4f4863.json", 17393, "3ec6e3e5dd9b17aec18608f0035e8c0c9c1ae6ff"},
	{"web_search_call", "POST_openrouter.ai__api_v1_chat_completions_4f4863.json", 17385, "ea06ae132ab937b9cb0bfecfdc125cda73e71ca2"},
}

// fixtureRecording is the dream_http_client recording shape.
type fixtureRecording struct {
	Version string         `json:"version"`
	Entries []fixtureEntry `json:"entries"`
}

type fixtureEntry struct {
	Request  fixtureRequest  `json:"request"`
	Response fixtureResponse `json:"response"`
}

type fixtureRequest struct {
	Method  string          `json:"method"`
	Scheme  string          `json:"scheme"`
	Host    string          `json:"host"`
	Port    *int            `json:"port"`
	Path    string          `json:"path"`
	Query   *string         `json:"query"`
	Headers []fixtureHeader `json:"headers"`
	Body    string          `json:"body"`
}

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

type fixtureResponse struct {
	Mode    string          `json:"mode"`
	Status  int             `json:"status"`
	Headers []fixtureHeader `json:"headers"`
	Chunks  []fixtureChunk  `json:"chunks"`
}

type fixtureChunk struct {
	// Data is a pointer so a missing "data" field is distinguishable from
	// an intentionally empty SSE chunk.
	Data    *string `json:"data"`
	DelayMS int     `json:"delay_ms"`
}

// fixtureScenario is one loaded recording.
type fixtureScenario struct {
	Name      string
	Dir       string
	File      string
	Raw       []byte
	Recording fixtureRecording
}

// repoRoot locates the module root from this source file, independent of the
// test working directory.
func repoRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed; cannot locate repository root")
	}
	dir := filepath.Dir(file)
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatalf("could not find go.mod above %s", filepath.Dir(file))
		}
		dir = parent
	}
}

// readFixtureScenario loads and validates one scenario. It returns an error
// rather than failing the test so the failure modes can be exercised with
// temp directories.
func readFixtureScenario(root, name string) (*fixtureScenario, error) {
	dir := filepath.Join(root, "testdata", "openrouter", name)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("fixture scenario %q: %w", name, err)
	}

	var matches []string
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		if strings.HasPrefix(entry.Name(), "POST_openrouter.ai") {
			matches = append(matches, entry.Name())
		}
	}
	if len(matches) == 0 {
		return nil, fmt.Errorf("fixture scenario %q: no POST_openrouter.ai recording", name)
	}
	if len(matches) > 1 {
		sort.Strings(matches)
		return nil, fmt.Errorf("fixture scenario %q: ambiguous recordings %v", name, matches)
	}
	return readFixtureFile(root, name, matches[0])
}

// readFixtureFile loads and validates one named recording inside a scenario.
// It exists alongside readFixtureScenario so callers that replay by host
// (the Fireworks-keyed copies are kept for controller URL-matched playback)
// can select the file explicitly.
func readFixtureFile(root, name, file string) (*fixtureScenario, error) {
	dir := filepath.Join(root, "testdata", "openrouter", name)
	path := filepath.Join(dir, file)
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("fixture scenario %q: read %s: %w", name, file, err)
	}

	var recording fixtureRecording
	if err := json.Unmarshal(raw, &recording); err != nil {
		return nil, fmt.Errorf("fixture scenario %q: malformed JSON in %s: %w", name, file, err)
	}
	if err := validateFixtureRecording(name, file, &recording); err != nil {
		return nil, err
	}

	return &fixtureScenario{
		Name:      name,
		Dir:       dir,
		File:      path,
		Raw:       raw,
		Recording: recording,
	}, nil
}

func validateFixtureRecording(name, file string, recording *fixtureRecording) error {
	if recording.Version == "" {
		return fmt.Errorf("fixture scenario %q (%s): missing version", name, file)
	}
	if len(recording.Entries) == 0 {
		return fmt.Errorf("fixture scenario %q (%s): no entries", name, file)
	}
	synthetic := strings.Contains(file, "synthetic")
	for i, entry := range recording.Entries {
		if entry.Request.Method == "" || entry.Request.Host == "" || entry.Request.Path == "" {
			return fmt.Errorf("fixture scenario %q (%s): entry %d has an incomplete request", name, file, i)
		}
		if entry.Request.Body != "" && !json.Valid([]byte(entry.Request.Body)) {
			return fmt.Errorf("fixture scenario %q (%s): entry %d request body is not valid JSON", name, file, i)
		}
		if entry.Request.Body == "" && !synthetic {
			return fmt.Errorf("fixture scenario %q (%s): entry %d has an empty request body", name, file, i)
		}
		if entry.Response.Status == 0 {
			return fmt.Errorf("fixture scenario %q (%s): entry %d has no response status", name, file, i)
		}
		if len(entry.Response.Chunks) == 0 {
			return fmt.Errorf("fixture scenario %q (%s): entry %d has no response chunks", name, file, i)
		}
		for j, chunk := range entry.Response.Chunks {
			if chunk.Data == nil {
				return fmt.Errorf("fixture scenario %q (%s): entry %d chunk %d has no data field", name, file, i, j)
			}
		}
	}
	return nil
}

// mustLoadFixtureScenario loads a scenario or fails the test.
func mustLoadFixtureScenario(t *testing.T, name string) *fixtureScenario {
	t.Helper()
	scenario, err := readFixtureScenario(repoRoot(t), name)
	if err != nil {
		t.Fatal(err)
	}
	return scenario
}

// chunks returns the ordered response chunk bytes.
func (s *fixtureScenario) chunks() [][]byte {
	var out [][]byte
	for _, entry := range s.Recording.Entries {
		for _, chunk := range entry.Response.Chunks {
			out = append(out, []byte(*chunk.Data))
		}
	}
	return out
}

// concatenatedChunks joins the response chunks exactly as a transport would
// deliver them. Frames split across chunk boundaries are reassembled by the
// SSE scan.
func (s *fixtureScenario) concatenatedChunks() []byte {
	var builder strings.Builder
	for _, chunk := range s.chunks() {
		builder.Write(chunk)
	}
	return []byte(builder.String())
}

// replayFixture feeds a scenario's response chunks to push in transport
// order. It is the single replay entry point for decoder tests: an error from
// push fails the test with the scenario and chunk index, and no network is
// involved.
func replayFixture(t *testing.T, name string, push func(chunk []byte) error) {
	t.Helper()
	scenario := mustLoadFixtureScenario(t, name)
	for index, chunk := range scenario.chunks() {
		if err := push(chunk); err != nil {
			t.Fatalf("fixture %s: chunk %d: %v", name, index, err)
		}
	}
}

// fixtureSSEFrame is one SSE frame: optional comment lines plus zero or more
// data lines. Data lines are joined with "\n" per the SSE grammar.
type fixtureSSEFrame struct {
	Comments []string
	Data     []string
}

func (f fixtureSSEFrame) payload() string {
	return strings.Join(f.Data, "\n")
}

// scanFixtureSSE splits a raw SSE byte stream into frames. Only comment and
// data lines matter to the replay; event/id/retry fields are ignored.
func scanFixtureSSE(raw []byte) []fixtureSSEFrame {
	var frames []fixtureSSEFrame
	var current fixtureSSEFrame
	hasContent := false
	flush := func() {
		if !hasContent {
			return
		}
		frames = append(frames, current)
		current = fixtureSSEFrame{}
		hasContent = false
	}
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSuffix(line, "\r")
		if line == "" {
			flush()
			continue
		}
		hasContent = true
		switch {
		case strings.HasPrefix(line, ":"):
			current.Comments = append(current.Comments, strings.TrimPrefix(line, ":"))
		case strings.HasPrefix(line, "data:"):
			value := strings.TrimPrefix(line, "data:")
			value = strings.TrimPrefix(value, " ")
			current.Data = append(current.Data, value)
		}
	}
	flush()
	return frames
}

// fixtureStream is a scenario replayed at the wire level: parsed JSON chunks,
// heartbeats and [DONE].
type fixtureStream struct {
	Scenario   string
	Frames     []fixtureSSEFrame
	Objects    []map[string]any
	Heartbeats int
	Done       bool
}

func parseFixtureStream(t *testing.T, name string) *fixtureStream {
	t.Helper()
	scenario := mustLoadFixtureScenario(t, name)
	stream := &fixtureStream{
		Scenario: name,
		Frames:   scanFixtureSSE(scenario.concatenatedChunks()),
	}
	for _, frame := range stream.Frames {
		for _, comment := range frame.Comments {
			if strings.Contains(comment, "OPENROUTER PROCESSING") {
				stream.Heartbeats++
			}
		}
		if len(frame.Data) == 0 {
			continue
		}
		payload := frame.payload()
		switch payload {
		case "":
			continue
		case "[DONE]":
			stream.Done = true
			continue
		}
		var object map[string]any
		if err := json.Unmarshal([]byte(payload), &object); err != nil {
			t.Fatalf("fixture %s: data frame is not a JSON object: %v\npayload: %s", name, err, payload)
		}
		stream.Objects = append(stream.Objects, object)
	}
	return stream
}

// --- small typed accessors over decoded JSON -------------------------------

func fixtureMap(t *testing.T, value any, what string) map[string]any {
	t.Helper()
	object, ok := value.(map[string]any)
	if !ok {
		t.Fatalf("%s is %T, want object", what, value)
	}
	return object
}

func fixtureSlice(t *testing.T, value any, what string) []any {
	t.Helper()
	slice, ok := value.([]any)
	if !ok {
		t.Fatalf("%s is %T, want array", what, value)
	}
	return slice
}

func fixtureNumber(t *testing.T, object map[string]any, key string) float64 {
	t.Helper()
	value, ok := object[key]
	if !ok {
		t.Fatalf("missing numeric field %q", key)
	}
	number, ok := value.(float64)
	if !ok {
		t.Fatalf("field %q is %T, want number", key, value)
	}
	return number
}

func fixtureString(t *testing.T, object map[string]any, key string) string {
	t.Helper()
	value, ok := object[key]
	if !ok {
		t.Fatalf("missing string field %q", key)
	}
	text, ok := value.(string)
	if !ok {
		t.Fatalf("field %q is %T, want string", key, value)
	}
	return text
}

func fixtureContains(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

// contentDeltas returns every non-empty delta.content in stream order.
func (s *fixtureStream) contentDeltas(t *testing.T) []string {
	t.Helper()
	var out []string
	for _, object := range s.Objects {
		choices, ok := object["choices"].([]any)
		if !ok {
			continue
		}
		for _, rawChoice := range choices {
			choice := fixtureMap(t, rawChoice, "choice")
			delta := fixtureMap(t, choice["delta"], "choice.delta")
			if content, ok := delta["content"].(string); ok && content != "" {
				out = append(out, content)
			}
		}
	}
	return out
}

// reasoningDeltas returns every non-empty reasoning delta, accepting both the
// OpenRouter "reasoning" and Fireworks "reasoning_content" spellings.
func (s *fixtureStream) reasoningDeltas(t *testing.T) []string {
	t.Helper()
	var out []string
	for _, object := range s.Objects {
		choices, ok := object["choices"].([]any)
		if !ok {
			continue
		}
		for _, rawChoice := range choices {
			choice := fixtureMap(t, rawChoice, "choice")
			delta := fixtureMap(t, choice["delta"], "choice.delta")
			for _, key := range []string{"reasoning", "reasoning_content"} {
				if text, ok := delta[key].(string); ok && text != "" {
					out = append(out, text)
				}
			}
		}
	}
	return out
}

// fixtureToolCall is an assembled tool call fragment set.
type fixtureToolCall struct {
	Index     int
	ID        string
	Name      string
	Arguments string
}

func (s *fixtureStream) toolCalls(t *testing.T) []fixtureToolCall {
	t.Helper()
	var order []int
	byIndex := make(map[int]*fixtureToolCall)
	for _, object := range s.Objects {
		choices, ok := object["choices"].([]any)
		if !ok {
			continue
		}
		for _, rawChoice := range choices {
			choice := fixtureMap(t, rawChoice, "choice")
			delta := fixtureMap(t, choice["delta"], "choice.delta")
			rawCalls, ok := delta["tool_calls"].([]any)
			if !ok {
				continue
			}
			for _, rawCall := range rawCalls {
				call := fixtureMap(t, rawCall, "tool_call")
				index := int(fixtureNumber(t, call, "index"))
				assembled, known := byIndex[index]
				if !known {
					assembled = &fixtureToolCall{Index: index}
					byIndex[index] = assembled
					order = append(order, index)
				}
				if id, ok := call["id"].(string); ok && id != "" {
					assembled.ID = id
				}
				if rawFunction, ok := call["function"].(map[string]any); ok {
					if name, ok := rawFunction["name"].(string); ok && name != "" {
						assembled.Name = name
					}
					if arguments, ok := rawFunction["arguments"].(string); ok {
						assembled.Arguments += arguments
					}
				}
			}
		}
	}

	calls := make([]fixtureToolCall, 0, len(order))
	for _, index := range order {
		calls = append(calls, *byIndex[index])
	}
	return calls
}

func (s *fixtureStream) finishReasons(t *testing.T) []string {
	t.Helper()
	var out []string
	for _, object := range s.Objects {
		choices, ok := object["choices"].([]any)
		if !ok {
			continue
		}
		for _, rawChoice := range choices {
			choice := fixtureMap(t, rawChoice, "choice")
			if reason, ok := choice["finish_reason"].(string); ok && reason != "" {
				out = append(out, reason)
			}
		}
	}
	return out
}

// usage returns the last non-null usage object, or nil.
func (s *fixtureStream) usage(t *testing.T) map[string]any {
	t.Helper()
	var out map[string]any
	for _, object := range s.Objects {
		if raw, ok := object["usage"].(map[string]any); ok {
			out = raw
		}
	}
	return out
}

func (s *fixtureStream) errors(t *testing.T) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, object := range s.Objects {
		if raw, ok := object["error"].(map[string]any); ok {
			out = append(out, raw)
		}
	}
	return out
}

// --- tests -----------------------------------------------------------------

func TestFixtureTreeIsComplete(t *testing.T) {
	root := repoRoot(t)
	base := filepath.Join(root, "testdata", "openrouter")
	entries, err := os.ReadDir(base)
	if err != nil {
		t.Fatalf("read fixture tree: %v", err)
	}
	var got []string
	for _, entry := range entries {
		if entry.IsDir() {
			got = append(got, entry.Name())
		}
	}
	sort.Strings(got)
	want := append([]string(nil), fixtureScenarioNames...)
	sort.Strings(want)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("fixture scenarios = %v, want %v", got, want)
	}

	for _, name := range fixtureScenarioNames {
		t.Run(name, func(t *testing.T) {
			scenario := mustLoadFixtureScenario(t, name)
			if got, want := scenario.Recording.Version, "1.0"; got != want {
				t.Fatalf("version = %q, want %q", got, want)
			}
			if len(scenario.Recording.Entries) != 1 {
				t.Fatalf("entries = %d, want 1", len(scenario.Recording.Entries))
			}
			if len(scenario.chunks()) == 0 {
				t.Fatal("no response chunks")
			}
		})
	}
}

func TestFixtureBytesMatchUpstream(t *testing.T) {
	root := repoRoot(t)
	for _, checksum := range fixtureChecksums {
		checksum := checksum
		t.Run(checksum.Scenario+"/"+checksum.File, func(t *testing.T) {
			path := filepath.Join(root, "testdata", "openrouter", checksum.Scenario, checksum.File)
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read: %v", err)
			}
			if len(data) != checksum.Size {
				t.Fatalf("size = %d, want %d", len(data), checksum.Size)
			}
			if got := gitBlobSHA(data); got != checksum.GitBlob {
				t.Fatalf("git blob sha1 = %s, want %s", got, checksum.GitBlob)
			}
		})
	}
}

func gitBlobSHA(data []byte) string {
	header := []byte(fmt.Sprintf("blob %d\x00", len(data)))
	sum := sha1.Sum(append(header, data...))
	return hex.EncodeToString(sum[:])
}

// TestFireworksVariantsCarrySameReplayData documents why each scenario with a
// second recording keeps it: the Fireworks-keyed copies exist for controller
// tests that match on URL, while the replay bytes are identical to the
// OpenRouter copies.
func TestFireworksVariantsCarrySameReplayData(t *testing.T) {
	cases := []struct {
		scenario string
		file     string
	}{
		{"suggest_command", "POST_api.fireworks.ai__inference_v1_chat_completions_4f4863.json"},
		{"text_only", "POST_api.fireworks.ai__inference_v1_chat_completions_4f4863.json"},
		{"unavailable", "POST_api.fireworks.ai__inference_v1_chat_completions_synthetic.json"},
		{"web_search_call", "POST_api.fireworks.ai__inference_v1_chat_completions_4f4863.json"},
	}
	root := repoRoot(t)
	for _, tc := range cases {
		tc := tc
		t.Run(tc.scenario, func(t *testing.T) {
			openrouter := mustLoadFixtureScenario(t, tc.scenario)
			fireworks, err := readFixtureFile(root, tc.scenario, tc.file)
			if err != nil {
				t.Fatalf("load Fireworks variant: %v", err)
			}
			openEntry := openrouter.Recording.Entries[0]
			fireworksEntry := fireworks.Recording.Entries[0]
			if openEntry.Request.Host != "openrouter.ai" {
				t.Fatalf("OpenRouter host = %q", openEntry.Request.Host)
			}
			if fireworksEntry.Request.Host != "api.fireworks.ai" {
				t.Fatalf("Fireworks host = %q", fireworksEntry.Request.Host)
			}
			if openEntry.Request.Body != fireworksEntry.Request.Body {
				t.Fatal("request bodies differ between OpenRouter and Fireworks copies")
			}
			if len(openEntry.Response.Chunks) != len(fireworksEntry.Response.Chunks) {
				t.Fatalf("chunk count %d != %d", len(openEntry.Response.Chunks), len(fireworksEntry.Response.Chunks))
			}
			for i := range openEntry.Response.Chunks {
				if *openEntry.Response.Chunks[i].Data != *fireworksEntry.Response.Chunks[i].Data ||
					openEntry.Response.Chunks[i].DelayMS != fireworksEntry.Response.Chunks[i].DelayMS {
					t.Fatalf("chunk %d differs between OpenRouter and Fireworks copies", i)
				}
			}
		})
	}
}

// The recorded request bodies are parity data: they pin the tools array and
// the content-part encoding. They are not a prompt oracle - every real
// capture has exactly one user message, and the unavailable captures are
// synthetic with empty bodies.
func TestFixturesContainNoSystemPromptOracle(t *testing.T) {
	const promptAnchor = "You are Atuin's AI assistant"
	root := repoRoot(t)

	for _, checksum := range fixtureChecksums {
		checksum := checksum
		t.Run(checksum.Scenario+"/"+checksum.File, func(t *testing.T) {
			path := filepath.Join(root, "testdata", "openrouter", checksum.Scenario, checksum.File)
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read: %v", err)
			}
			var recording fixtureRecording
			if err := json.Unmarshal(data, &recording); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			for _, entry := range recording.Entries {
				body := entry.Request.Body
				if body == "" {
					if !strings.Contains(checksum.File, "synthetic") {
						t.Fatalf("real capture has an empty request body")
					}
					continue
				}
				if strings.Contains(body, promptAnchor) {
					t.Fatalf("request body contains the system-prompt anchor %q", promptAnchor)
				}
				var parsed map[string]any
				if err := json.Unmarshal([]byte(body), &parsed); err != nil {
					t.Fatalf("request body is not JSON: %v", err)
				}
				for _, key := range []string{"system", "system_prompt"} {
					if _, ok := parsed[key]; ok {
						t.Fatalf("request body has a top-level %q prompt", key)
					}
				}
				messages := fixtureSlice(t, parsed["messages"], "messages")
				if len(messages) != 1 {
					t.Fatalf("messages = %d, want exactly 1", len(messages))
				}
				message := fixtureMap(t, messages[0], "message")
				if role := fixtureString(t, message, "role"); role == "system" {
					t.Fatalf("single message has role system")
				} else if role != "user" {
					t.Fatalf("single message role = %q, want user", role)
				}
			}
		})
	}
}

func TestFixtureToolsArrays(t *testing.T) {
	root := repoRoot(t)
	cases := []struct {
		scenario  string
		file      string
		toolCount int
	}{
		{"byok_deepseek", "POST_openrouter.ai__api_v1_chat_completions_4f4863.json", 8},
		{"non_byok_anthropic", "POST_openrouter.ai__api_v1_chat_completions_4f4863.json", 8},
		{"parallel_tools", "POST_openrouter.ai__api_v1_chat_completions_4f4863.json", 8},
		{"suggest_command", "POST_openrouter.ai__api_v1_chat_completions_4f4863.json", 8},
		{"text_only", "POST_openrouter.ai__api_v1_chat_completions_4f4863.json", 8},
		{"web_search_call", "POST_openrouter.ai__api_v1_chat_completions_4f4863.json", 10},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.scenario, func(t *testing.T) {
			path := filepath.Join(root, "testdata", "openrouter", tc.scenario, tc.file)
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read: %v", err)
			}
			var recording fixtureRecording
			if err := json.Unmarshal(data, &recording); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			var body map[string]any
			if err := json.Unmarshal([]byte(recording.Entries[0].Request.Body), &body); err != nil {
				t.Fatalf("request body is not JSON: %v", err)
			}
			tools := fixtureSlice(t, body["tools"], "tools")
			if len(tools) != tc.toolCount {
				t.Fatalf("tools = %d, want %d", len(tools), tc.toolCount)
			}
			names := make([]string, 0, len(tools))
			for _, rawTool := range tools {
				tool := fixtureMap(t, rawTool, "tool")
				function := fixtureMap(t, tool["function"], "tool.function")
				names = append(names, fixtureString(t, function, "name"))
			}
			if names[0] != "suggest_command" {
				t.Fatalf("first tool = %q, want suggest_command", names[0])
			}
			if tc.toolCount == 10 {
				want := []string{"suggest_command", "web_search", "web_scrape", "read_file", "edit_file", "write_file", "atuin_history", "atuin_output", "execute_shell_command", "load_skill"}
				if strings.Join(names, ",") != strings.Join(want, ",") {
					t.Fatalf("tool order = %v, want %v", names, want)
				}
			}
		})
	}
}

func TestFixtureReplayIsDeterministic(t *testing.T) {
	for _, name := range fixtureScenarioNames {
		name := name
		t.Run(name, func(t *testing.T) {
			scenario := mustLoadFixtureScenario(t, name)
			first := scanFixtureSSE(scenario.concatenatedChunks())
			second := scanFixtureSSE(scenario.concatenatedChunks())
			if len(first) != len(second) {
				t.Fatalf("frame count changed between replays: %d vs %d", len(first), len(second))
			}
			for i := range first {
				if first[i].payload() != second[i].payload() {
					t.Fatalf("frame %d differs between replays", i)
				}
			}
		})
	}
}

// TestReplayHarnessFeedsEveryChunk proves the replay seam hands each recorded
// chunk to a decoder in transport order, with no network and no dropped or
// duplicated bytes.
func TestReplayHarnessFeedsEveryChunk(t *testing.T) {
	for _, name := range fixtureScenarioNames {
		name := name
		t.Run(name, func(t *testing.T) {
			scenario := mustLoadFixtureScenario(t, name)
			want := scenario.chunks()
			var got [][]byte
			replayFixture(t, name, func(chunk []byte) error {
				got = append(got, append([]byte(nil), chunk...))
				return nil
			})
			if len(got) != len(want) {
				t.Fatalf("replay pushed %d chunks, want %d", len(got), len(want))
			}
			for i := range want {
				if string(got[i]) != string(want[i]) {
					t.Fatalf("chunk %d differs from the recording", i)
				}
			}
		})
	}
}

// TestFixtureSkeletons asserts the event skeleton each scenario must produce
// when replayed through the chat-completions decoder. The assertions are
// deliberately at the wire level; the decoder test consumes the same chunks
// and asserts the engine event types.
func TestFixtureSkeletons(t *testing.T) {
	t.Run("text_only", func(t *testing.T) {
		stream := parseFixtureStream(t, "text_only")
		if got, want := strings.Join(stream.contentDeltas(t), ""), "Hello! How can I help you today?"; got != want {
			t.Fatalf("text = %q, want %q", got, want)
		}
		if len(stream.contentDeltas(t)) != 3 {
			t.Fatalf("text deltas = %d, want 3", len(stream.contentDeltas(t)))
		}
		if !stream.Done {
			t.Fatal("missing [DONE]")
		}
		if stream.Heartbeats != 2 {
			t.Fatalf("heartbeats = %d, want 2", stream.Heartbeats)
		}
		usage := stream.usage(t)
		if usage == nil {
			t.Fatal("missing usage")
		}
		if got := fixtureNumber(t, usage, "prompt_tokens"); got != 3429 {
			t.Fatalf("prompt_tokens = %v, want 3429", got)
		}
		if got := fixtureNumber(t, usage, "completion_tokens"); got != 12 {
			t.Fatalf("completion_tokens = %v, want 12", got)
		}
		if calls := stream.toolCalls(t); len(calls) != 0 {
			t.Fatalf("tool calls = %d, want 0", len(calls))
		}
	})

	t.Run("suggest_command", func(t *testing.T) {
		stream := parseFixtureStream(t, "suggest_command")
		if !stream.Done {
			t.Fatal("missing [DONE]")
		}
		calls := stream.toolCalls(t)
		if len(calls) != 1 {
			t.Fatalf("tool calls = %d, want 1", len(calls))
		}
		call := calls[0]
		if call.Name != "suggest_command" {
			t.Fatalf("tool name = %q, want suggest_command", call.Name)
		}
		if call.ID == "" {
			t.Fatal("tool call has no id")
		}
		var arguments map[string]any
		if err := json.Unmarshal([]byte(call.Arguments), &arguments); err != nil {
			t.Fatalf("tool arguments are not JSON: %v", err)
		}
		if got := fixtureString(t, arguments, "command"); got != "ls -la" {
			t.Fatalf("command = %q, want ls -la", got)
		}
		if got := fixtureString(t, arguments, "confidence"); got != "high" {
			t.Fatalf("confidence = %q, want high", got)
		}
		if got := fixtureString(t, arguments, "danger"); got != "low" {
			t.Fatalf("danger = %q, want low", got)
		}
		if reasons := stream.finishReasons(t); !fixtureContains(reasons, "tool_calls") {
			t.Fatalf("finish reasons = %v, want to contain tool_calls", reasons)
		}
		usage := stream.usage(t)
		if usage == nil {
			t.Fatal("missing usage")
		}
		if got := fixtureNumber(t, usage, "completion_tokens"); got != 185 {
			t.Fatalf("completion_tokens = %v, want 185", got)
		}
	})

	t.Run("parallel_tools", func(t *testing.T) {
		stream := parseFixtureStream(t, "parallel_tools")
		if !stream.Done {
			t.Fatal("missing [DONE]")
		}
		calls := stream.toolCalls(t)
		if len(calls) != 2 {
			t.Fatalf("tool calls = %d, want 2", len(calls))
		}
		if calls[0].Name != "read_file" || calls[1].Name != "read_file" {
			t.Fatalf("tool names = %q, %q, want read_file twice", calls[0].Name, calls[1].Name)
		}
		if calls[0].ID == "" || calls[1].ID == "" || calls[0].ID == calls[1].ID {
			t.Fatalf("tool ids = %q, %q, want distinct non-empty ids", calls[0].ID, calls[1].ID)
		}
		for i, wantPath := range []string{"./alpha.txt", "./beta.txt"} {
			var arguments map[string]any
			if err := json.Unmarshal([]byte(calls[i].Arguments), &arguments); err != nil {
				t.Fatalf("call %d arguments: %v", i, err)
			}
			if got := fixtureString(t, arguments, "file_path"); got != wantPath {
				t.Fatalf("call %d file_path = %q, want %q", i, got, wantPath)
			}
		}
		if got, want := strings.Join(stream.contentDeltas(t), ""), "Sure! Let me read both files in parallel right now."; got != want {
			t.Fatalf("text = %q, want %q", got, want)
		}
		usage := stream.usage(t)
		if usage == nil {
			t.Fatal("missing usage")
		}
		if got := fixtureNumber(t, usage, "prompt_tokens"); got != 3445 {
			t.Fatalf("prompt_tokens = %v, want 3445", got)
		}
		if got := fixtureNumber(t, usage, "completion_tokens"); got != 112 {
			t.Fatalf("completion_tokens = %v, want 112", got)
		}
	})

	t.Run("web_search_call", func(t *testing.T) {
		stream := parseFixtureStream(t, "web_search_call")
		calls := stream.toolCalls(t)
		if len(calls) != 1 {
			t.Fatalf("tool calls = %d, want 1", len(calls))
		}
		if calls[0].Name != "web_search" {
			t.Fatalf("tool name = %q, want web_search", calls[0].Name)
		}
		var arguments map[string]any
		if err := json.Unmarshal([]byte(calls[0].Arguments), &arguments); err != nil {
			t.Fatalf("tool arguments: %v", err)
		}
		if query := fixtureString(t, arguments, "query"); !strings.Contains(query, "gleam") {
			t.Fatalf("query = %q, want it to mention gleam", query)
		}
		if !stream.Done {
			t.Fatal("missing [DONE]")
		}
		usage := stream.usage(t)
		if usage == nil {
			t.Fatal("missing usage")
		}
		if byok, ok := usage["is_byok"].(bool); !ok || !byok {
			t.Fatalf("is_byok = %v, want true", usage["is_byok"])
		}
	})

	t.Run("unavailable", func(t *testing.T) {
		stream := parseFixtureStream(t, "unavailable")
		errors := stream.errors(t)
		if len(errors) != 1 {
			t.Fatalf("errors = %d, want 1", len(errors))
		}
		if got := fixtureNumber(t, errors[0], "code"); got != 503 {
			t.Fatalf("error code = %v, want 503", got)
		}
		if got := fixtureString(t, errors[0], "message"); got != "Provider unavailable" {
			t.Fatalf("error message = %q, want Provider unavailable", got)
		}
	})

	t.Run("byok_deepseek", func(t *testing.T) {
		stream := parseFixtureStream(t, "byok_deepseek")
		if !stream.Done {
			t.Fatal("missing [DONE]")
		}
		if len(stream.reasoningDeltas(t)) == 0 {
			t.Fatal("no reasoning deltas")
		}
		if got, want := strings.Join(stream.contentDeltas(t), ""), "Hello! How can I help you today?"; got != want {
			t.Fatalf("text = %q, want %q", got, want)
		}
		usage := stream.usage(t)
		if usage == nil {
			t.Fatal("missing usage")
		}
		if byok, ok := usage["is_byok"].(bool); !ok || !byok {
			t.Fatalf("is_byok = %v, want true", usage["is_byok"])
		}
		if got := fixtureNumber(t, usage, "cost"); got != 0 {
			t.Fatalf("cost = %v, want 0", got)
		}
		costDetails := fixtureMap(t, usage["cost_details"], "cost_details")
		if got := fixtureNumber(t, costDetails, "upstream_inference_cost"); got != 0.0004179 {
			t.Fatalf("upstream_inference_cost = %v, want 0.0004179", got)
		}
	})

	t.Run("non_byok_anthropic", func(t *testing.T) {
		stream := parseFixtureStream(t, "non_byok_anthropic")
		if !stream.Done {
			t.Fatal("missing [DONE]")
		}
		if got, want := strings.Join(stream.contentDeltas(t), ""), "Hello! How can I help you today?"; got != want {
			t.Fatalf("text = %q, want %q", got, want)
		}
		if stream.Heartbeats != 3 {
			t.Fatalf("heartbeats = %d, want 3", stream.Heartbeats)
		}
		usage := stream.usage(t)
		if usage == nil {
			t.Fatal("missing usage")
		}
		if byok, ok := usage["is_byok"].(bool); !ok || byok {
			t.Fatalf("is_byok = %v, want false", usage["is_byok"])
		}
		if got := fixtureNumber(t, usage, "cost"); got != 0.017565 {
			t.Fatalf("cost = %v, want 0.017565", got)
		}
		costDetails := fixtureMap(t, usage["cost_details"], "cost_details")
		if got := fixtureNumber(t, costDetails, "upstream_inference_cost"); got != 0.017565 {
			t.Fatalf("upstream_inference_cost = %v, want 0.017565", got)
		}
	})
}

// TestFixtureLoaderFailsLoudly covers the malformed-input paths. A harness
// that silently skipped a missing or corrupt fixture would let decoder
// regressions pass, so each case must return an error.
func TestFixtureLoaderFailsLoudly(t *testing.T) {
	validBody := `{"messages":[{"role":"user","content":"hi"}],"tools":[]}`
	validFile := func(body string, chunks string) string {
		return fmt.Sprintf(`{
			"version":"1.0",
			"entries":[{
				"request":{"method":"POST","scheme":"https","host":"openrouter.ai","path":"/api/v1/chat/completions","body":%s},
				"response":{"status":200,"chunks":[%s]}
			}]
		}`, strconvQuote(body), chunks)
	}
	validChunk := `{"data":"data: {\"ok\":true}\n\n","delay_ms":0}`

	t.Run("missing scenario directory", func(t *testing.T) {
		if _, err := readFixtureScenario(t.TempDir(), "text_only"); err == nil {
			t.Fatal("expected an error for a missing scenario directory")
		}
	})

	t.Run("no OpenRouter recording", func(t *testing.T) {
		root := t.TempDir()
		dir := filepath.Join(root, "testdata", "openrouter", "text_only")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "POST_api.fireworks.ai__x.json"), []byte(validFile(validBody, validChunk)), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := readFixtureScenario(root, "text_only"); err == nil {
			t.Fatal("expected an error when only a Fireworks recording exists")
		}
	})

	t.Run("ambiguous recordings", func(t *testing.T) {
		root := t.TempDir()
		writeFixture(t, root, "text_only", "POST_openrouter.ai__a.json", validFile(validBody, validChunk))
		writeFixture(t, root, "text_only", "POST_openrouter.ai__b.json", validFile(validBody, validChunk))
		if _, err := readFixtureScenario(root, "text_only"); err == nil {
			t.Fatal("expected an error for ambiguous recordings")
		}
	})

	t.Run("malformed JSON", func(t *testing.T) {
		root := t.TempDir()
		writeFixture(t, root, "text_only", "POST_openrouter.ai__x.json", `{"version":`)
		if _, err := readFixtureScenario(root, "text_only"); err == nil {
			t.Fatal("expected an error for malformed JSON")
		}
	})

	t.Run("missing version", func(t *testing.T) {
		root := t.TempDir()
		content := fmt.Sprintf(`{"entries":[{"request":{"method":"POST","host":"openrouter.ai","path":"/x","body":%s},"response":{"status":200,"chunks":[%s]}}]}`, strconvQuote(validBody), validChunk)
		writeFixture(t, root, "text_only", "POST_openrouter.ai__x.json", content)
		if _, err := readFixtureScenario(root, "text_only"); err == nil {
			t.Fatal("expected an error for a missing version")
		}
	})

	t.Run("invalid request body", func(t *testing.T) {
		root := t.TempDir()
		writeFixture(t, root, "text_only", "POST_openrouter.ai__x.json", validFile("{", validChunk))
		if _, err := readFixtureScenario(root, "text_only"); err == nil {
			t.Fatal("expected an error for an invalid request body")
		}
	})

	t.Run("no chunks", func(t *testing.T) {
		root := t.TempDir()
		content := fmt.Sprintf(`{"version":"1.0","entries":[{"request":{"method":"POST","host":"openrouter.ai","path":"/x","body":%s},"response":{"status":200,"chunks":[]}}]}`, strconvQuote(validBody))
		writeFixture(t, root, "text_only", "POST_openrouter.ai__x.json", content)
		if _, err := readFixtureScenario(root, "text_only"); err == nil {
			t.Fatal("expected an error for empty response chunks")
		}
	})

	t.Run("chunk without data", func(t *testing.T) {
		root := t.TempDir()
		content := fmt.Sprintf(`{"version":"1.0","entries":[{"request":{"method":"POST","host":"openrouter.ai","path":"/x","body":%s},"response":{"status":200,"chunks":[{"delay_ms":0}]}}]}`, strconvQuote(validBody))
		writeFixture(t, root, "text_only", "POST_openrouter.ai__x.json", content)
		if _, err := readFixtureScenario(root, "text_only"); err == nil {
			t.Fatal("expected an error for a chunk without data")
		}
	})
}

func writeFixture(t *testing.T, root, scenario, name, content string) {
	t.Helper()
	dir := filepath.Join(root, "testdata", "openrouter", scenario)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func strconvQuote(value string) string {
	encoded, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return string(encoded)
}
