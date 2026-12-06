package provider

import (
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"

	enginestream "github.com/amurru/goatuin/internal/engine/stream"
	"github.com/amurru/goatuin/internal/protocol"
	"github.com/amurru/goatuin/internal/provider/openaiendpoint"
	"github.com/amurru/goatuin/internal/tools"
)

func stringPtr(value string) *string { return &value }

// testProvider builds a chat-completions provider against a literal loopback
// endpoint, so no name resolution or network call is involved.
func testProvider(t *testing.T) *ChatCompletions {
	t.Helper()
	options, err := openaiendpoint.NewOptions("http://127.0.0.1:11434/v1", nil, nil, nil, "test-model")
	if err != nil {
		t.Fatalf("NewOptions() error = %v", err)
	}
	return NewChatCompletions(options)
}

func TestChatCompletionsIdentity(t *testing.T) {
	provider := testProvider(t)
	if got := provider.Name(); got != NameChatCompletions {
		t.Errorf("Name() = %q, want %q", got, NameChatCompletions)
	}
	if got := provider.Name(); got != "chat_completions" {
		t.Errorf("Name() = %q, want chat_completions", got)
	}
	if got := provider.Model(); got != "test-model" {
		t.Errorf("Model() = %q, want test-model", got)
	}
}

// TestPrepareRequestAgainstFakeUpstream exercises the Provider seam the way a
// driver would, without an HTTP call: the prepared request is the request the
// driver would send to the upstream. It asserts the body shape the P0-18
// assembler pins.
func TestPrepareRequestAgainstFakeUpstream(t *testing.T) {
	provider := testProvider(t)
	request, err := provider.PrepareRequest(context.Background(), ChatRequest{
		System:      stringPtr("be helpful"),
		Messages:    []protocol.Message{{Role: protocol.RoleUser, Content: protocol.Text("hello")}},
		TurnContext: stringPtr("<turn_context>pwd</turn_context>"),
		Tools:       []tools.ToolDefinition{tools.SuggestCommand()},
	})
	if err != nil {
		t.Fatalf("PrepareRequest() error = %v", err)
	}
	if request.Method != "POST" {
		t.Errorf("method = %q, want POST", request.Method)
	}
	if got := request.URL.String(); got != "http://127.0.0.1:11434/v1/chat/completions" {
		t.Errorf("URL = %q", got)
	}
	if got := request.Header.Get("Content-Type"); got != "application/json" {
		t.Errorf("content-type = %q", got)
	}

	body, err := io.ReadAll(request.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	var decoded struct {
		Tools    []map[string]any `json:"tools"`
		Stream   bool             `json:"stream"`
		Model    string           `json:"model"`
		Messages []struct {
			Role    string `json:"role"`
			Content any    `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatalf("decode body %q: %v", body, err)
	}
	if !decoded.Stream {
		t.Error("stream = false, want true")
	}
	if decoded.Model != "test-model" {
		t.Errorf("model = %q", decoded.Model)
	}
	if len(decoded.Tools) != 1 || decoded.Tools[0]["type"] != "function" {
		t.Fatalf("tools = %#v", decoded.Tools)
	}
	// The openai-endpoint layout puts the system prompt first and the turn
	// context as the leading user message.
	if len(decoded.Messages) != 3 {
		t.Fatalf("messages = %#v", decoded.Messages)
	}
	if decoded.Messages[0].Role != "system" {
		t.Errorf("messages[0].role = %q, want system", decoded.Messages[0].Role)
	}
	if decoded.Messages[1].Role != "user" || !strings.Contains(mustJSON(t, decoded.Messages[1].Content), "turn_context") {
		t.Errorf("messages[1] = %#v, want leading turn context", decoded.Messages[1])
	}
	if decoded.Messages[2].Role != "user" {
		t.Errorf("messages[2].role = %q, want user", decoded.Messages[2].Role)
	}
}

// TestPrepareRequestForwardsSamplingFields proves the provider seam threads the
// resolved per-model temperature and max_tokens to the adapter, where they are
// written as temperature / max_completion_tokens. It is the recorded-request
// half of the H2 fix at the seam the driver uses.
func TestPrepareRequestForwardsSamplingFields(t *testing.T) {
	temperature := 0.2
	maxTokens := 123
	request, err := testProvider(t).PrepareRequest(context.Background(), ChatRequest{
		Messages:    []protocol.Message{{Role: protocol.RoleUser, Content: protocol.Text("hello")}},
		Temperature: &temperature,
		MaxTokens:   &maxTokens,
	})
	if err != nil {
		t.Fatalf("PrepareRequest() error = %v", err)
	}
	body, err := io.ReadAll(request.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}

	if !strings.Contains(string(body), `"max_completion_tokens":123`) {
		t.Fatalf("body = %s, want max_completion_tokens 123", body)
	}
	if !strings.Contains(string(body), `"temperature":0.2`) {
		t.Fatalf("body = %s, want temperature 0.2", body)
	}
	maxTokensAt := strings.Index(string(body), `"max_completion_tokens"`)
	temperatureAt := strings.Index(string(body), `"temperature"`)
	if maxTokensAt < 0 || temperatureAt < 0 || maxTokensAt > temperatureAt {
		t.Fatalf("body = %s, want max_completion_tokens before temperature", body)
	}
}

func TestNewStreamDecoderIsFresh(t *testing.T) {
	provider := testProvider(t)
	first := provider.NewStreamDecoder()
	second := provider.NewStreamDecoder()

	events, err := first.Push([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n"))
	if err != nil {
		t.Fatalf("first Push() error = %v", err)
	}
	if len(events) != 1 {
		t.Fatalf("first Push() events = %#v, want one TextChunk", events)
	}
	if text, ok := events[0].(enginestream.TextChunk); !ok || string(text) != "hi" {
		t.Fatalf("first Push() event = %#v, want TextChunk(hi)", events[0])
	}

	// A second decoder has no partial state from the first.
	events, err = second.Push([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"bye\"}}]}\n\n"))
	if err != nil {
		t.Fatalf("second Push() error = %v", err)
	}
	if len(events) != 1 {
		t.Fatalf("second Push() events = %#v, want one TextChunk", events)
	}
	if text, ok := events[0].(enginestream.TextChunk); !ok || string(text) != "bye" {
		t.Fatalf("second Push() event = %#v, want TextChunk(bye)", events[0])
	}
}

func TestStreamDecoderDone(t *testing.T) {
	decoder := testProvider(t).NewStreamDecoder()
	events, err := decoder.Push([]byte("data: [DONE]\n\n"))
	if err != nil {
		t.Fatalf("Push([DONE]) error = %v", err)
	}
	if len(events) != 1 {
		t.Fatalf("Push([DONE]) events = %#v, want one StreamDone", events)
	}
	if _, ok := events[0].(enginestream.StreamDone); !ok {
		t.Fatalf("Push([DONE]) event = %#v, want StreamDone", events[0])
	}
}

func mustJSON(t *testing.T, value any) string {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return string(encoded)
}
