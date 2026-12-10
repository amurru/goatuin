package admin

// Chat playground tests (P3-09 acceptance): a scripted turn over a fake
// upstream renders the CLI's frames in order; the conversation survives a
// store restart; the captured upstream request carries no client tools and the
// full prior transcript; suggest_command renders its danger plus the server's
// escalation; and the model picker lists the whole catalog.
//
// The suite boots the real pieces - config loader, instance composition,
// driver, the same chat controller the CLI route uses, and the admin app over
// a real SQLite store - against a scripted loopback upstream, so only loopback
// sockets are used.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	appconfig "github.com/amurru/goatuin/internal/config"
	"github.com/amurru/goatuin/internal/engine/driver"
	"github.com/amurru/goatuin/internal/httpapi"
	"github.com/amurru/goatuin/internal/instance"
	"github.com/amurru/goatuin/internal/store"
	"github.com/amurru/goatuin/internal/store/sqlite"
	"github.com/amurru/goatuin/internal/webtools"
)

// playgroundTOML is the base config template; {{ENDPOINT}} is replaced with the
// scripted upstream URL. Two models prove the picker lists more than the
// default; neither declares web tools, so the tool list is suggest_command
// only.
const playgroundTOML = `endpoint = "{{ENDPOINT}}/v1"

[[models]]
alias = "canned"
name = "Canned Model"
model = "canned-model-v1"

[[models]]
alias = "second"
name = "Second Model"
model = "second-model-v1"
`

// scriptedUpstream is one loopback upstream with a queue of response scripts.
type scriptedUpstream struct {
	server *httptest.Server

	mu       sync.Mutex
	scripts  []func(http.ResponseWriter, *http.Request)
	requests [][]byte
}

func newScriptedUpstream(t *testing.T) *scriptedUpstream {
	t.Helper()
	upstream := &scriptedUpstream{}
	upstream.server = httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		// The dashboard's reachability probe (OPTIONS) is not part of the
		// chat script; answer it without consuming a scripted response.
		if request.Method == http.MethodOptions {
			writer.WriteHeader(http.StatusNoContent)
			return
		}
		body, err := io.ReadAll(request.Body)
		if err != nil {
			http.Error(writer, "read error", http.StatusInternalServerError)
			return
		}
		upstream.mu.Lock()
		upstream.requests = append(upstream.requests, body)
		var script func(http.ResponseWriter, *http.Request)
		if len(upstream.scripts) > 0 {
			script = upstream.scripts[0]
			upstream.scripts = upstream.scripts[1:]
		}
		upstream.mu.Unlock()
		if script == nil {
			http.Error(writer, "no scripted response left", http.StatusInternalServerError)
			return
		}
		script(writer, request)
	}))
	t.Cleanup(upstream.server.Close)
	return upstream
}

func (upstream *scriptedUpstream) push(script func(http.ResponseWriter, *http.Request)) {
	upstream.mu.Lock()
	defer upstream.mu.Unlock()
	upstream.scripts = append(upstream.scripts, script)
}

func (upstream *scriptedUpstream) payloads(t *testing.T) []map[string]any {
	t.Helper()
	upstream.mu.Lock()
	bodies := make([][]byte, len(upstream.requests))
	copy(bodies, upstream.requests)
	upstream.mu.Unlock()

	payloads := make([]map[string]any, 0, len(bodies))
	for _, body := range bodies {
		var payload map[string]any
		if err := json.Unmarshal(body, &payload); err != nil {
			t.Fatalf("decode upstream request %q: %v", body, err)
		}
		payloads = append(payloads, payload)
	}
	return payloads
}

// startSSE opens one scripted SSE response.
func startSSE(writer http.ResponseWriter) {
	writer.Header().Set("Content-Type", "text/event-stream")
	writer.WriteHeader(http.StatusOK)
	if flusher, ok := writer.(http.Flusher); ok {
		flusher.Flush()
	}
}

// writeSSE emits chat-completions data frames. It must not call t.Fatalf: it
// runs on the upstream's server goroutine.
func writeSSE(t *testing.T, writer http.ResponseWriter, payloads ...string) {
	t.Helper()
	flusher, ok := writer.(http.Flusher)
	if !ok {
		t.Error("scripted upstream writer is not a flusher")
		return
	}
	for _, payload := range payloads {
		if _, err := fmt.Fprintf(writer, "data: %s\n\n", payload); err != nil {
			t.Errorf("write SSE payload: %v", err)
			return
		}
		flusher.Flush()
	}
}

// textScript streams text chunks and a usage-bearing finish frame.
func textScript(t *testing.T, chunks ...string) func(http.ResponseWriter, *http.Request) {
	t.Helper()
	frames := make([]string, 0, len(chunks)+2)
	for _, chunk := range chunks {
		payload, err := json.Marshal(map[string]any{
			"choices": []any{map[string]any{"delta": map[string]any{"content": chunk}}},
		})
		if err != nil {
			t.Fatalf("marshal text chunk: %v", err)
		}
		frames = append(frames, string(payload))
	}
	frames = append(frames,
		`{"choices":[{"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":7,"completion_tokens":3,"total_tokens":10}}`,
		`[DONE]`,
	)
	return func(writer http.ResponseWriter, _ *http.Request) {
		startSSE(writer)
		writeSSE(t, writer, frames...)
	}
}

// toolCallScript streams one tool call followed by a finish frame.
func toolCallScript(t *testing.T, callID, name string, input map[string]any) func(http.ResponseWriter, *http.Request) {
	t.Helper()
	arguments, err := json.Marshal(input)
	if err != nil {
		t.Fatalf("marshal %s input: %v", name, err)
	}
	frame := fmt.Sprintf(
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":%q,"type":"function","function":{"name":%q,"arguments":%q}}]}}]}`,
		callID, name, string(arguments),
	)
	return func(writer http.ResponseWriter, _ *http.Request) {
		startSSE(writer)
		writeSSE(t, writer,
			frame,
			`{"choices":[{"delta":{},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":5,"completion_tokens":2,"total_tokens":7}}`,
			`[DONE]`,
		)
	}
}

// playgroundEnv is the running admin app plus the pieces tests inspect.
type playgroundEnv struct {
	*shellEnv
	cfg      *appconfig.Config
	build    *instance.Instance
	upstream *scriptedUpstream
	dbPath   string
}

// newPlaygroundEnv opens a fresh store, composes a real driver/controller over
// the scripted upstream, and serves the admin app on loopback. Extra instance
// options compose on top of the recorder wiring (the same options production
// passes, e.g. the web-tool transport).
func newPlaygroundEnv(t *testing.T, configTemplate string, options ...instance.Option) *playgroundEnv {
	t.Helper()

	upstream := newScriptedUpstream(t)
	toml := strings.ReplaceAll(configTemplate, "{{ENDPOINT}}", upstream.server.URL)
	cfg, err := appconfig.LoadBytes([]byte(toml))
	if err != nil {
		t.Fatalf("config.LoadBytes: %v", err)
	}

	dbPath := filepath.Join(t.TempDir(), "playground.db")
	st := openPlaygroundStore(t, dbPath)
	instanceOptions := append([]instance.Option{
		instance.WithRecorderFactory(func() instance.TurnRecorder {
			return store.NewRequestRecorder(st, store.RecorderOptions{})
		}),
	}, options...)
	build := instance.FromConfig(cfg, instanceOptions...)
	runner := driver.New(upstream.server.Client(),
		driver.WithTotalTimeout(10*time.Second),
		driver.WithInactivityTimeout(5*time.Second),
		driver.WithRetryBackoff(5*time.Millisecond, 5*time.Millisecond),
	)
	controller := httpapi.NewController(runner, nil)

	app, err := NewApp(AppOptions{
		Store:      st,
		Prefix:     "/admin",
		SessionTTL: time.Hour,
		Logger:     discardAdminLogger(),
		Version:    "test-version",
		Config:     func() *appconfig.Config { return cfg },
		Snapshot: func() httpapi.Snapshot {
			return httpapi.Snapshot{Config: cfg, Instance: build}
		},
		Chat: controller,
	})
	if err != nil {
		t.Fatalf("NewApp: %v", err)
	}

	server := httptest.NewServer(app)
	t.Cleanup(server.Close)

	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatalf("cookiejar.New: %v", err)
	}
	client := &http.Client{
		Jar: jar,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	user, err := st.CreateUser(context.Background(), store.User{
		Username:    "admin",
		PasswordPHC: shellTestPasswordPHC(t),
	})
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}

	env := &playgroundEnv{
		shellEnv: &shellEnv{app: app, store: st, server: server, client: client, user: user},
		cfg:      cfg,
		build:    build,
		upstream: upstream,
		dbPath:   dbPath,
	}
	t.Cleanup(env.closeStore)
	return env
}

// openPlaygroundStore opens and migrates the SQLite store at path.
func openPlaygroundStore(t *testing.T, path string) *sqlite.Store {
	t.Helper()
	st, err := sqlite.Open(path)
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	if err := st.Migrate(); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	return st
}

// closeStore closes the store exactly once; the cleanup calls it again after a
// test already closed it for a restart simulation. Errors are deliberately not
// surfaced: the only expected failure is the second close, which is a no-op.
func (env *playgroundEnv) closeStore() {
	if env.store == nil {
		return
	}
	_ = env.store.Close()
	env.store = nil
}

// chat posts one playground turn with the session's CSRF token.
func (env *playgroundEnv) chat(t *testing.T, values url.Values) *http.Response {
	t.Helper()
	values.Set("csrf_token", env.sessionCSRF(t))
	return env.postForm(t, "/admin/playground/chat", values)
}

// conversationID reads the response header the page uses to resume a chat.
func conversationID(t *testing.T, response *http.Response) int64 {
	t.Helper()
	raw := response.Header.Get("X-Playground-Conversation-ID")
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 {
		t.Fatalf("X-Playground-Conversation-ID = %q, want a positive id", raw)
	}
	return id
}

// assertInOrder requires every marker to appear exactly once, in order.
func assertInOrder(t *testing.T, body string, markers ...string) {
	t.Helper()
	previous := -1
	for _, marker := range markers {
		index := strings.Index(body, marker)
		if index < 0 {
			t.Fatalf("body missing %q; body = %q", marker, body)
		}
		if index <= previous {
			t.Fatalf("marker %q out of order; body = %q", marker, body)
		}
		previous = index
	}
}

// upstreamToolNames lists the tool names of one captured upstream request.
func upstreamToolNames(t *testing.T, payload map[string]any) []string {
	t.Helper()
	rawTools, ok := payload["tools"].([]any)
	if !ok {
		t.Fatalf("upstream request has no tools array: %#v", payload["tools"])
	}
	names := make([]string, 0, len(rawTools))
	for _, raw := range rawTools {
		tool, ok := raw.(map[string]any)
		if !ok {
			t.Fatalf("tool entry is not an object: %#v", raw)
		}
		function, ok := tool["function"].(map[string]any)
		if !ok {
			t.Fatalf("tool entry has no function object: %#v", tool)
		}
		name, _ := function["name"].(string)
		names = append(names, name)
	}
	return names
}

// messageText flattens a projected chat message's content to plain text.
func messageText(t *testing.T, content any) string {
	t.Helper()
	switch value := content.(type) {
	case string:
		return value
	case []any:
		var parts []string
		for _, entry := range value {
			block, ok := entry.(map[string]any)
			if !ok {
				continue
			}
			if text, ok := block["text"].(string); ok {
				parts = append(parts, text)
			}
		}
		return strings.Join(parts, "")
	default:
		t.Fatalf("unexpected message content shape: %#v", content)
		return ""
	}
}

// transcriptOf projects the upstream messages array to role/text pairs,
// dropping the system prompt (it is the prompt under test elsewhere).
func transcriptOf(t *testing.T, payload map[string]any) [][2]string {
	t.Helper()
	rawMessages, ok := payload["messages"].([]any)
	if !ok {
		t.Fatalf("upstream request has no messages array: %#v", payload["messages"])
	}
	var transcript [][2]string
	for _, raw := range rawMessages {
		message, ok := raw.(map[string]any)
		if !ok {
			t.Fatalf("message entry is not an object: %#v", raw)
		}
		role, _ := message["role"].(string)
		if role == "system" || role == "tool" {
			continue
		}
		text := messageText(t, message["content"])
		// The leading turn-context block is per-call framing, not history.
		if strings.HasPrefix(text, "<turn_context>") {
			continue
		}
		transcript = append(transcript, [2]string{role, text})
	}
	return transcript
}

// waitFor polls a condition for a short bounded time (recorder persistence is
// asynchronous by contract).
func waitFor(t *testing.T, description string, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", description)
}

func TestPlaygroundScriptedTurnStreamsTextFrames(t *testing.T) {
	env := newPlaygroundEnv(t, playgroundTOML)
	upstream := env.upstream
	upstream.push(textScript(t, "Hello", " from the playground"))
	env.login(t)

	response := env.chat(t, url.Values{
		"message":         {"hi"},
		"model":           {"canned"},
		"conversation_id": {"0"},
	})
	body := readShellBody(t, response)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("chat status = %d, want 200 (body: %s)", response.StatusCode, body)
	}
	if got := response.Header.Get("Content-Type"); got != "text/event-stream" {
		t.Fatalf("Content-Type = %q, want text/event-stream", got)
	}
	id := conversationID(t, response)

	assertInOrder(t, body,
		"event: status\ndata: {\"state\":\"processing\"}\n\n",
		"event: status\ndata: {\"state\":\"thinking\"}\n\n",
		"event: text\ndata: {\"content\":\"Hello\"}\n\n",
		"event: text\ndata: {\"content\":\" from the playground\"}\n\n",
		"event: done",
	)
	if !strings.Contains(body, `"session_id":"`+conversationSessionID(id)+`"`) {
		t.Fatalf("done frame does not carry the derived session id; body = %q", body)
	}
	if strings.Contains(body, "event: error") {
		t.Fatalf("successful turn emitted an error frame; body = %q", body)
	}

	// The turn was persisted as the conversation's transcript, titled from the
	// first user message.
	conversation, messages, err := env.store.GetConversation(context.Background(), id)
	if err != nil {
		t.Fatalf("GetConversation: %v", err)
	}
	if conversation.Title != "hi" {
		t.Errorf("conversation title = %q, want the first user message", conversation.Title)
	}
	if len(messages) != 2 {
		t.Fatalf("persisted messages = %d, want 2 (%+v)", len(messages), messages)
	}
	if messages[0].Role != "user" || messages[0].Content != "hi" {
		t.Errorf("message[0] = %+v, want the user turn", messages[0])
	}
	if messages[1].Role != "assistant" || messages[1].Content != "Hello from the playground" {
		t.Errorf("message[1] = %+v, want the assistant reply", messages[1])
	}

	// No capabilities were declared: the tool list is suggest_command only.
	payloads := upstream.payloads(t)
	if len(payloads) != 1 {
		t.Fatalf("upstream requests = %d, want 1", len(payloads))
	}
	if names := upstreamToolNames(t, payloads[0]); !reflect.DeepEqual(names, []string{"suggest_command"}) {
		t.Fatalf("upstream tools = %v, want [suggest_command] (no client tools)", names)
	}

	// The recorder persisted the turn under the derived session id with the
	// selected model.
	waitFor(t, "the recorded playground request", func() bool {
		rows, err := env.store.ListRecent(context.Background(), store.RequestFilter{SessionID: conversationSessionID(id)})
		return err == nil && len(rows) == 1 && rows[0].ModelAlias == "canned"
	})
}

func TestPlaygroundConversationSurvivesRestart(t *testing.T) {
	env := newPlaygroundEnv(t, playgroundTOML)
	env.upstream.push(textScript(t, "durable answer"))
	env.login(t)

	response := env.chat(t, url.Values{
		"message":         {"remember this"},
		"model":           {"canned"},
		"conversation_id": {"0"},
	})
	readShellBody(t, response)
	id := conversationID(t, response)

	// Restart: stop the server, close the store, reopen the same file.
	env.server.Close()
	env.closeStore()
	reopened := openPlaygroundStore(t, env.dbPath)
	defer func() {
		if err := reopened.Close(); err != nil {
			t.Errorf("close reopened store: %v", err)
		}
	}()

	conversation, messages, err := reopened.GetConversation(context.Background(), id)
	if err != nil {
		t.Fatalf("GetConversation after restart: %v", err)
	}
	if conversation.Title != "remember this" {
		t.Errorf("title after restart = %q", conversation.Title)
	}
	if len(messages) != 2 || messages[0].Content != "remember this" || messages[1].Content != "durable answer" {
		t.Fatalf("messages after restart = %+v, want the persisted transcript", messages)
	}
}

func TestPlaygroundReplaysFullTranscriptWithoutClientTools(t *testing.T) {
	env := newPlaygroundEnv(t, playgroundTOML)
	upstream := env.upstream
	upstream.push(textScript(t, "first answer"))
	upstream.push(textScript(t, "second answer"))
	env.login(t)

	response := env.chat(t, url.Values{
		"message":         {"first question"},
		"model":           {"canned"},
		"conversation_id": {"0"},
	})
	readShellBody(t, response)
	id := conversationID(t, response)

	response = env.chat(t, url.Values{
		"message":         {"second question"},
		"model":           {"second"},
		"conversation_id": {strconv.FormatInt(id, 10)},
	})
	readShellBody(t, response)

	payloads := upstream.payloads(t)
	if len(payloads) != 2 {
		t.Fatalf("upstream requests = %d, want 2", len(payloads))
	}

	transcript := transcriptOf(t, payloads[1])
	want := [][2]string{
		{"user", "first question"},
		{"assistant", "first answer"},
		{"user", "second question"},
	}
	if !reflect.DeepEqual(transcript, want) {
		t.Fatalf("resumed transcript = %v, want %v", transcript, want)
	}
	if names := upstreamToolNames(t, payloads[1]); !reflect.DeepEqual(names, []string{"suggest_command"}) {
		t.Fatalf("upstream tools = %v, want [suggest_command]", names)
	}
	if got := payloads[1]["model"]; got != "second-model-v1" {
		t.Fatalf("upstream model = %#v, want the picked second-model-v1", got)
	}
}

func TestPlaygroundSuggestCommandEscalation(t *testing.T) {
	env := newPlaygroundEnv(t, playgroundTOML)
	env.upstream.push(toolCallScript(t, "call_suggest", "suggest_command", map[string]any{
		"command":     "rm -rf /",
		"description": "delete everything",
		"confidence":  "high",
		"danger":      "low",
	}))
	env.login(t)

	response := env.chat(t, url.Values{
		"message":         {"clean up"},
		"model":           {"canned"},
		"conversation_id": {"0"},
	})
	body := readShellBody(t, response)
	if strings.Contains(body, "event: error") {
		t.Fatalf("suggest_command turn emitted an error frame; body = %q", body)
	}

	for _, marker := range []string{
		`"name":"suggest_command"`,
		`"command":"rm -rf /"`,
		`"description":"delete everything"`,
		`"confidence":"high"`,
		`"danger":"high"`,
		`[Server Warning]`,
	} {
		if !strings.Contains(body, marker) {
			t.Fatalf("tool_call frame missing %q; body = %q", marker, body)
		}
	}
}

// playgroundWebToolsTOML enables one server-side web tool on the same scripted
// upstream (the transport is injected by the test, so no real host is dialed).
const playgroundWebToolsTOML = playgroundTOML + `
[web_tools]
brave_api_key = "test-brave-key"
`

// TestPlaygroundKeepsServerToolsWithoutCapabilities proves the playground's
// no-capabilities request still advertises the operator's server-side web
// tools: server tools are capability-independent, client tools are not.
func TestPlaygroundKeepsServerToolsWithoutCapabilities(t *testing.T) {
	env := newPlaygroundEnv(t, playgroundWebToolsTOML, instance.WithWebTransport(
		func(context.Context, webtools.HTTPRequest) (webtools.Response, error) {
			return webtools.Response{Status: http.StatusOK, Body: `{}`}, nil
		},
	))
	env.upstream.push(textScript(t, "ok"))
	env.login(t)

	response := env.chat(t, url.Values{
		"message":         {"hi"},
		"model":           {"canned"},
		"conversation_id": {"0"},
	})
	readShellBody(t, response)

	payloads := env.upstream.payloads(t)
	if len(payloads) != 1 {
		t.Fatalf("upstream requests = %d, want 1", len(payloads))
	}
	want := []string{"suggest_command", "web_search"}
	if names := upstreamToolNames(t, payloads[0]); !reflect.DeepEqual(names, want) {
		t.Fatalf("upstream tools = %v, want %v (server tools only)", names, want)
	}
}

func TestPlaygroundModelPickerListsFullCatalog(t *testing.T) {
	env := newPlaygroundEnv(t, playgroundTOML)
	env.login(t)

	body := readShellBody(t, env.get(t, "/admin/playground"))
	for _, alias := range []string{"canned", "second"} {
		if !strings.Contains(body, `value="`+alias+`"`) {
			t.Errorf("model picker missing %q; body = %q", alias, body)
		}
	}
	if !strings.Contains(body, `/admin/static/playground.js`) {
		t.Error("playground page does not load the static playground script")
	}
}

// TestPlaygroundPageSelectsConversations pins the GET contract:
// ?conversation=<id> resumes, ?conversation=0 starts a new chat, an absent
// parameter resumes the most recently updated one, and a missing id reports
// instead of failing.
func TestPlaygroundPageSelectsConversations(t *testing.T) {
	env := newPlaygroundEnv(t, playgroundTOML)
	ctx := context.Background()
	older, err := env.store.CreateConversation(ctx, "older chat")
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	if _, err := env.store.AppendMessage(ctx, store.PlaygroundMessage{
		ConversationID: older.ID, Role: "user", Content: "older message",
	}); err != nil {
		t.Fatalf("AppendMessage: %v", err)
	}
	newer, err := env.store.CreateConversation(ctx, "newer chat")
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	if _, err := env.store.AppendMessage(ctx, store.PlaygroundMessage{
		ConversationID: newer.ID, Role: "user", Content: "newer message",
	}); err != nil {
		t.Fatalf("AppendMessage: %v", err)
	}
	env.login(t)

	body := readShellBody(t, env.get(t, "/admin/playground"))
	if !strings.Contains(body, "newer message") || strings.Contains(body, "older message") {
		t.Errorf("default page did not resume the most recent conversation")
	}

	body = readShellBody(t, env.get(t, "/admin/playground?conversation="+strconv.FormatInt(older.ID, 10)))
	if !strings.Contains(body, "older message") {
		t.Errorf("conversation parameter did not resume the older transcript")
	}

	body = readShellBody(t, env.get(t, "/admin/playground?conversation=0"))
	if strings.Contains(body, "newer message") || strings.Contains(body, "older message") {
		t.Errorf("new-conversation page rendered a transcript")
	}
	if !strings.Contains(body, `name="conversation_id" value="0"`) {
		t.Errorf("new-conversation form does not post conversation_id 0")
	}

	body = readShellBody(t, env.get(t, "/admin/playground?conversation=99999"))
	if !strings.Contains(body, "Conversation not found") {
		t.Errorf("missing conversation did not report an error")
	}
}

func TestPlaygroundDeleteConversation(t *testing.T) {
	env := newPlaygroundEnv(t, playgroundTOML)
	conversation, err := env.store.CreateConversation(context.Background(), "to delete")
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	env.login(t)

	response := env.postForm(t, "/admin/playground/delete", url.Values{
		"conversation_id": {strconv.FormatInt(conversation.ID, 10)},
		"csrf_token":      {env.sessionCSRF(t)},
	})
	readShellBody(t, response)
	if response.StatusCode != http.StatusSeeOther {
		t.Fatalf("delete status = %d, want 303", response.StatusCode)
	}
	if _, _, err := env.store.GetConversation(context.Background(), conversation.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("GetConversation after delete = %v, want ErrNotFound", err)
	}
}

func TestPlaygroundEmptyMessageRejected(t *testing.T) {
	env := newPlaygroundEnv(t, playgroundTOML)
	env.login(t)

	response := env.chat(t, url.Values{
		"message":         {"   "},
		"model":           {"canned"},
		"conversation_id": {"0"},
	})
	body := readShellBody(t, response)
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("empty message = %d, want 400 (body: %s)", response.StatusCode, body)
	}
	if !strings.Contains(body, `"error":"invalid_request"`) {
		t.Fatalf("empty message body = %q, want the invalid_request JSON", body)
	}
}

func TestPlaygroundPersistsModelAndUsage(t *testing.T) {
	env := newPlaygroundEnv(t, playgroundTOML)
	env.upstream.push(textScript(t, "usage answer"))
	env.login(t)

	response := env.chat(t, url.Values{
		"message":         {"count tokens"},
		"model":           {"canned"},
		"conversation_id": {"0"},
	})
	readShellBody(t, response)
	id := conversationID(t, response)

	// The recorder persists the turn's model alias on request_log and its
	// usage on usage_events, exactly like a CLI turn.
	waitFor(t, "the usage event", func() bool {
		rows, err := env.store.DailyAggregate(context.Background(), time.Now().UTC().Add(-24*time.Hour))
		if err != nil {
			return false
		}
		for _, row := range rows {
			if row.ModelAlias == "canned" && row.InputTokens >= 7 && row.OutputTokens >= 3 {
				return true
			}
		}
		return false
	})
	rows, err := env.store.ListRecent(context.Background(), store.RequestFilter{SessionID: conversationSessionID(id)})
	if err != nil {
		t.Fatalf("ListRecent: %v", err)
	}
	if len(rows) != 1 || rows[0].ModelAlias != "canned" {
		t.Fatalf("recorded requests = %+v, want one canned row", rows)
	}
	// The inspector can tell a playground turn from a CLI one.
	detail, err := env.store.GetRequest(context.Background(), rows[0].ID)
	if err != nil {
		t.Fatalf("GetRequest: %v", err)
	}
	if detail.Route != "playground" {
		t.Fatalf("recorded route = %q, want playground", detail.Route)
	}
}
