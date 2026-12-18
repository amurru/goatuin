package aiclient

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	clientctx "github.com/amurru/goatuin/internal/client/context"
)

func strPtr(value string) *string { return &value }

func mustURL(t *testing.T, raw string) *url.URL {
	t.Helper()
	parsed, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return parsed
}

func TestAPIURLAppendsToTheEndpoint(t *testing.T) {
	cases := map[string]string{
		"http://localhost:8080":    "http://localhost:8080/api/cli/chat",
		"https://host.example/ai":  "https://host.example/ai/api/cli/chat",
		"https://host.example/ai/": "https://host.example/ai/api/cli/chat",
		"http://h/?k=v":            "http://h/api/cli/chat?k=v",
	}
	for endpoint, want := range cases {
		got, err := APIURL(mustURL(t, endpoint), "api/cli/chat")
		if err != nil {
			t.Fatal(err)
		}
		if got.String() != want {
			t.Errorf("APIURL(%q) = %q, want %q", endpoint, got.String(), want)
		}
	}

	if _, err := APIURL(nil, "api/cli/chat"); err == nil {
		t.Fatal("APIURL(nil) did not fail")
	}
}

// userMessage is a struct so the test pins key order: json.Marshal sorts map
// keys, while the client builds ordered message structs.
type userMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

func TestChatRequestShape(t *testing.T) {
	var rawBody []byte
	var received *http.Request
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received = r
		rawBody, _ = io.ReadAll(r.Body)
		w.Header().Set("content-type", "text/event-stream")
		io.WriteString(w, "event: done\ndata: {\"session_id\":\"s\"}\n\n")
	}))
	defer server.Close()

	client := &Client{
		Endpoint: mustURL(t, server.URL+"/ai"),
		Token:    "secret",
	}
	events := drain(t, client.Chat(context.Background(), ChatRequest{
		Messages:     []any{userMessage{Role: "user", Content: "hi <there>"}},
		Capabilities: []string{"client_invocations"},
		InvocationID: "inv",
		Model:        "m",
		Context:      clientctx.Client{OS: "linux", Shell: strPtr("zsh")},
	}))

	if received.Method != http.MethodPost || received.URL.Path != "/ai/api/cli/chat" {
		t.Fatalf("request = %s %s", received.Method, received.URL.Path)
	}
	if got := received.Header.Get("Accept"); got != "text/event-stream" {
		t.Errorf("Accept = %q", got)
	}
	if got := received.Header.Get("User-Agent"); !strings.HasPrefix(got, "atuin/18.24.8 atuin-ai/") {
		t.Errorf("User-Agent = %q", got)
	}
	if got := received.Header.Get("Authorization"); got != "Bearer secret" {
		t.Errorf("Authorization = %q", got)
	}
	if got := received.Header.Get("Content-Type"); got != "application/json" {
		t.Errorf("Content-Type = %q", got)
	}

	want := `{"messages":[{"role":"user","content":"hi <there>"}],"context":{"os":"linux","shell":"zsh","pwd":null},"config":{"capabilities":["client_invocations"],"model":"m"},"invocation_id":"inv"}`
	if string(rawBody) != want {
		t.Fatalf("body = %s\nwant   %s", rawBody, want)
	}

	if len(events) != 1 {
		t.Fatalf("events = %#v", events)
	}
	if done, ok := events[0].Frame.(Done); !ok || done.SessionID != "s" {
		t.Fatalf("event = %#v", events[0])
	}
}

func TestChatConfigKeyOrderWithSkills(t *testing.T) {
	var rawBody []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rawBody, _ = io.ReadAll(r.Body)
	}))
	defer server.Close()

	client := &Client{Endpoint: mustURL(t, server.URL)}
	drain(t, client.Chat(context.Background(), ChatRequest{
		Messages:       []any{userMessage{Role: "user", Content: "x"}},
		InvocationID:   "inv",
		Skills:         []SkillSummary{{Name: "deploy", Description: "ship it"}},
		SkillsOverflow: "more",
		Context:        clientctx.Client{OS: "linux", Shell: strPtr("bash")},
	}))

	want := `"config":{"capabilities":[],"skills":[{"name":"deploy","description":"ship it"}],"skills_overflow":"more"}`
	if !strings.Contains(string(rawBody), want) {
		t.Fatalf("body = %s\nwant it to contain %s", rawBody, want)
	}
}

func TestChatSessionIDIncludedOnlyWhenSet(t *testing.T) {
	var rawBody []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rawBody, _ = io.ReadAll(r.Body)
	}))
	defer server.Close()

	client := &Client{Endpoint: mustURL(t, server.URL)}
	drain(t, client.Chat(context.Background(), ChatRequest{
		Messages:     []any{userMessage{Role: "user", Content: "x"}},
		InvocationID: "inv",
		SessionID:    "sess-1",
		Context:      clientctx.Client{OS: "linux", Shell: strPtr("bash")},
	}))
	if !strings.HasSuffix(string(rawBody), `"session_id":"sess-1"}`) {
		t.Fatalf("body = %s", rawBody)
	}
}

func TestChatUnauthorized(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer server.Close()

	cases := map[string]struct {
		token string
		want  string
	}{
		"no token": {"", "The endpoint requires authentication. Set api_token in ai.toml."},
		"token":    {"bad", "The endpoint rejected the API token. Check api_token in ai.toml."},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			client := &Client{Endpoint: mustURL(t, server.URL), Token: tc.token}
			events := drain(t, client.Chat(context.Background(), ChatRequest{InvocationID: "inv"}))
			if len(events) != 1 || events[0].Err == nil || events[0].Err.Error() != tc.want {
				t.Fatalf("events = %#v", events)
			}
		})
	}
}

func TestChatServerError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		io.WriteString(w, "upstream exploded")
	}))
	defer server.Close()

	client := &Client{Endpoint: mustURL(t, server.URL)}
	events := drain(t, client.Chat(context.Background(), ChatRequest{InvocationID: "inv"}))
	if len(events) != 1 || events[0].Err == nil {
		t.Fatalf("events = %#v", events)
	}
	want := "SSE request failed (500 Internal Server Error): upstream exploded"
	if events[0].Err.Error() != want {
		t.Fatalf("err = %q, want %q", events[0].Err, want)
	}
}

func TestChatStreamsIdentityAndFramesThenStops(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("x-atuin-ai-session-id", "sid")
		io.WriteString(w, "event: text\ndata: {\"content\":\"a\"}\n\n")
		io.WriteString(w, "event: done\ndata: {\"session_id\":\"sid\"}\n\n")
		io.WriteString(w, "event: text\ndata: {\"content\":\"after done\"}\n\n")
	}))
	defer server.Close()

	client := &Client{Endpoint: mustURL(t, server.URL)}
	events := drain(t, client.Chat(context.Background(), ChatRequest{InvocationID: "inv"}))
	if len(events) != 3 {
		t.Fatalf("events = %#v", events)
	}
	if identity, ok := events[0].Frame.(SessionIdentity); !ok || string(identity) != "sid" {
		t.Fatalf("first event = %#v", events[0])
	}
	if text, ok := events[1].Frame.(TextChunk); !ok || string(text) != "a" {
		t.Fatalf("second event = %#v", events[1])
	}
	if _, ok := events[2].Frame.(Done); !ok {
		t.Fatalf("third event = %#v", events[2])
	}
}

func TestChatCancelClosesChannel(t *testing.T) {
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("content-type", "text/event-stream")
		io.WriteString(w, "event: text\ndata: {\"content\":\"a\"}\n\n")
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		<-release
	}))
	defer server.Close()
	defer close(release)

	client := &Client{Endpoint: mustURL(t, server.URL)}
	ctx, cancel := context.WithCancel(context.Background())
	events := client.Chat(ctx, ChatRequest{InvocationID: "inv"})
	first := <-events
	if _, ok := first.Frame.(TextChunk); !ok {
		t.Fatalf("first = %#v", first)
	}
	cancel()
	select {
	case _, open := <-events:
		if open {
			// A buffered frame may still be in flight; drain to the close.
			for range events {
			}
		}
	case <-time.After(5 * time.Second):
		t.Fatal("channel did not close after cancel")
	}
}

func drain(t *testing.T, events <-chan StreamEvent) []StreamEvent {
	t.Helper()
	var collected []StreamEvent
	timeout := time.After(5 * time.Second)
	for {
		select {
		case event, ok := <-events:
			if !ok {
				return collected
			}
			collected = append(collected, event)
		case <-timeout:
			t.Fatal("timed out waiting for the stream to close")
		}
	}
}
