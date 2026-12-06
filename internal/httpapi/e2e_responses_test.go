package httpapi

// Full-stack Responses protocol coverage (review M2; blueprint P2-01/P2-02/P2-06).
//
// These tests boot the same stack as e2e_test.go but configure a
// protocol = "responses" model. Turn one streams a text delta plus a read_file
// function call; the client pauses, then turn two resubmits the stateless
// transcript with the assistant text and a function_call_output. The captured
// /v1/responses bodies and the client-visible SSE frames are asserted, so the
// per-model protocol branch, the Responses request projection, and the
// Responses stream decoder are all exercised over real loopback HTTP.
//
// A hostile stream is scripted too: a symbolic rate_limit_exceeded error event
// mid-stream must surface llm_rate_limit with no provider detail. That case
// pins the expected post-H1 classification (symbolic Responses error codes, not
// just the synthetic numeric shape).
//
// Only loopback sockets are used, so the suite runs without network access.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

const (
	// e2eResponsesTurnOneRequest asks for a client read_file tool. The
	// capability puts read_file in the flat Responses tool list.
	e2eResponsesTurnOneRequest = `{"messages":[{"role":"user","content":"hi"}],"capabilities":["client_v1_read_file"]}`

	e2eResponsesReadFileCallID = "call_read_1"
)

// e2eResponsesConfig renders a single Responses-protocol model as the catalog
// default. The shared config loader accepts the per-model protocol key; the
// endpoint base is the fake upstream's /v1 and the adapter appends /responses.
func e2eResponsesConfig(endpoint string, timeoutSeconds, retries int) string {
	return fmt.Sprintf(`endpoint = %q

[[models]]
alias = "resp"
name = "Responses Model"
description = "The fake Responses upstream"
model = "resp-model-v1"
protocol = "responses"
timeout_seconds = %d
retries = %d
`, endpoint, timeoutSeconds, retries)
}

// e2eResponsesUpstream scripts the two /v1/responses calls. Turn one emits a
// text delta and a read_file function call (which pauses for the client);
// turn two completes with plain text. Usage differs per call so independence is
// observable from the two done frames.
func e2eResponsesUpstream(t *testing.T) e2eUpstreamHandler {
	t.Helper()

	var calls int32
	return func(writer http.ResponseWriter, _ *http.Request, _ []byte) {
		e2eStartSSE(writer)
		if atomic.AddInt32(&calls, 1) == 1 {
			e2eWriteSSE(t, writer,
				`{"type":"response.output_text.delta","item_id":"msg_1","output_index":0,"content_index":0,"delta":"Reading the file."}`,
				`{"type":"response.output_item.added","output_index":1,"item":{"type":"function_call","id":"fc_1","call_id":"call_read_1","name":"read_file","arguments":""}}`,
				`{"type":"response.function_call_arguments.delta","item_id":"fc_1","output_index":1,"delta":"{\"file_path\":"}`,
				`{"type":"response.function_call_arguments.delta","item_id":"fc_1","output_index":1,"delta":"\"/tmp/notes.txt\"}"}`,
				`{"type":"response.function_call_arguments.done","item_id":"fc_1","output_index":1,"arguments":"{\"file_path\":\"/tmp/notes.txt\"}"}`,
				`{"type":"response.completed","response":{"id":"resp_turn_one","status":"completed","usage":{"input_tokens":7,"output_tokens":3,"total_tokens":10}}}`,
			)
			return
		}
		e2eWriteSSE(t, writer,
			`{"type":"response.output_text.delta","item_id":"msg_2","output_index":0,"content_index":0,"delta":"The file says alpha."}`,
			`{"type":"response.completed","response":{"id":"resp_turn_two","status":"completed","usage":{"input_tokens":11,"output_tokens":4,"total_tokens":15}}}`,
		)
	}
}

// e2eResponsesContinuation is the canonical turn-2 request: the block-shaped
// assistant transcript (text plus tool_use) and the user's tool_result.
func e2eResponsesContinuation(sessionID string) string {
	return fmt.Sprintf(`{"session_id":%q,"capabilities":["client_v1_read_file"],"messages":[`+
		`{"role":"user","content":"hi"},`+
		`{"role":"assistant","content":[`+
		`{"type":"text","text":"Reading the file."},`+
		`{"type":"tool_use","id":"call_read_1","name":"read_file","input":{"file_path":"/tmp/notes.txt"}}]},`+
		`{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_read_1","content":"alpha\nbeta"}]}]}`,
		sessionID)
}

// e2eResponsesContentPart is one message content element in the input array.
type e2eResponsesContentPart struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// e2eResponsesItem is one Responses input item. Only the fields the scenarios
// assert on are decoded; the raw body is still checked for forbidden keys. The
// content stays raw because a user message carries an input_text part list while
// the implemented assistant replay shape is a plain JSON string.
type e2eResponsesItem struct {
	Type      string          `json:"type"`
	Role      string          `json:"role"`
	CallID    string          `json:"call_id"`
	Name      string          `json:"name"`
	Arguments string          `json:"arguments"`
	Output    string          `json:"output"`
	Content   json.RawMessage `json:"content"`
}

// e2eResponsesTool is one flat Responses function tool.
type e2eResponsesTool struct {
	Type        string          `json:"type"`
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
	Function    json.RawMessage `json:"function"`
}

// e2eResponsesBody is the subset of a captured /v1/responses request the
// scenarios assert on. Pointers distinguish an absent field from its zero value.
type e2eResponsesBody struct {
	Tools              []e2eResponsesTool `json:"tools"`
	Stream             bool               `json:"stream"`
	Model              string             `json:"model"`
	Instructions       *string            `json:"instructions"`
	Input              []e2eResponsesItem `json:"input"`
	Store              *bool              `json:"store"`
	ParallelToolCalls  *bool              `json:"parallel_tool_calls"`
	PreviousResponseID *string            `json:"previous_response_id"`
}

func e2eResponsesDecode(t *testing.T, body []byte) e2eResponsesBody {
	t.Helper()

	var payload e2eResponsesBody
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("decode captured Responses body %q: %v", body, err)
	}
	return payload
}

// e2eResponsesContentParts decodes a user message's input_text part list.
func e2eResponsesContentParts(t *testing.T, item e2eResponsesItem) []e2eResponsesContentPart {
	t.Helper()

	var parts []e2eResponsesContentPart
	if err := json.Unmarshal(item.Content, &parts); err != nil {
		t.Fatalf("decode message content %s: %v", item.Content, err)
	}
	return parts
}

// e2eResponsesUserText returns the first input_text part of a user item.
func e2eResponsesUserText(t *testing.T, item e2eResponsesItem) string {
	t.Helper()

	for _, part := range e2eResponsesContentParts(t, item) {
		if part.Type == "input_text" {
			return part.Text
		}
	}
	return ""
}

// e2eResponsesAssistantText decodes the implemented assistant replay shape: a
// plain role/content item whose content is a JSON string. output_text parts are
// deliberately not accepted: they belong to an explicit output-message item.
func e2eResponsesAssistantText(t *testing.T, item e2eResponsesItem) string {
	t.Helper()

	var text string
	if err := json.Unmarshal(item.Content, &text); err != nil {
		t.Fatalf("assistant content is not the implemented string shape: %s", item.Content)
	}
	return text
}

// e2eAssertResponsesEnvelope pins the stateless, flat-tool request envelope
// shared by both turns.
func e2eAssertResponsesEnvelope(t *testing.T, payload e2eResponsesBody) {
	t.Helper()

	if payload.Model != "resp-model-v1" {
		t.Fatalf("upstream model = %q, want resp-model-v1", payload.Model)
	}
	if !payload.Stream {
		t.Fatal("upstream stream = false, want true")
	}
	if payload.Store == nil || *payload.Store {
		t.Fatalf("upstream store = %v, want an explicit false", payload.Store)
	}
	if payload.Instructions == nil || strings.TrimSpace(*payload.Instructions) == "" {
		t.Fatal("upstream instructions is absent or empty, want the assembled system prompt")
	}
	if payload.ParallelToolCalls == nil || !*payload.ParallelToolCalls {
		t.Fatalf("upstream parallel_tool_calls = %v, want an explicit true", payload.ParallelToolCalls)
	}
	if payload.PreviousResponseID != nil {
		t.Fatalf("upstream previous_response_id = %q, want absent (stateless)", *payload.PreviousResponseID)
	}
	if len(payload.Tools) == 0 {
		t.Fatal("upstream tools is absent, want the flat Responses function list")
	}

	sawReadFile := false
	for _, tool := range payload.Tools {
		if tool.Type != "function" {
			t.Fatalf("tool type = %q, want function", tool.Type)
		}
		if len(tool.Function) != 0 {
			t.Fatalf("tool %q carries a chat-completions function nest: %s", tool.Name, tool.Function)
		}
		if tool.Name == "" || tool.Description == "" || len(tool.Parameters) == 0 {
			t.Fatalf("tool %+v is missing name/description/parameters", tool)
		}
		if tool.Name == "read_file" {
			sawReadFile = true
		}
	}
	if !sawReadFile {
		t.Fatalf("tool list has no read_file: %+v", payload.Tools)
	}
}

// TestE2EResponsesTurnContinuation proves the P2 Responses demo over the real
// controller/HTTP stack: turn one streams a text delta and a function call and
// pauses; turn two resubmits the assistant text plus function_call_output and
// completes. The captured /v1/responses bodies carry the flat tools,
// instructions, store:false, and the Responses-shaped input projection.
func TestE2EResponsesTurnContinuation(t *testing.T) {
	upstream := e2eNewUpstream(t, e2eResponsesUpstream(t))
	stack := e2eStartStack(t, e2eResponsesConfig(upstream.endpoint(), 5, 2), nil)

	responseOne, bodyOne := e2eChat(t, stack, e2eResponsesTurnOneRequest)
	if responseOne.StatusCode != http.StatusOK {
		t.Fatalf("turn 1 status = %d, want 200", responseOne.StatusCode)
	}
	sessionID := responseOne.Header.Get("x-atuin-ai-session-id")
	if sessionID == "" {
		t.Fatal("turn 1 session header is empty")
	}

	// Turn 1: text -> tool call -> waiting_for_tools -> done(7/3/10).
	const turnOneToolCall = "event: tool_call\ndata: {\"id\":\"call_read_1\",\"name\":\"read_file\",\"input\":{\"file_path\":\"/tmp/notes.txt\"}}\n\n"
	e2eAssertOrder(t, bodyOne,
		"event: status\ndata: {\"state\":\"processing\"}\n\n",
		"event: status\ndata: {\"state\":\"thinking\"}\n\n",
		"event: text\ndata: {\"content\":\"Reading the file.\"}\n\n",
		turnOneToolCall,
		"event: status\ndata: {\"state\":\"waiting_for_tools\"}\n\n",
		"event: done\ndata: {\"session_id\":\""+sessionID+"\"",
	)
	for _, marker := range []string{`"input_tokens":7`, `"output_tokens":3`, `"total_tokens":10`} {
		if !strings.Contains(bodyOne, marker) {
			t.Fatalf("turn 1 done frame missing %q; body = %q", marker, bodyOne)
		}
	}
	if strings.Contains(bodyOne, "event: error") {
		t.Fatalf("turn 1 emitted an error frame; body = %q", bodyOne)
	}

	responseTwo, bodyTwo := e2eChat(t, stack, e2eResponsesContinuation(sessionID))
	if responseTwo.StatusCode != http.StatusOK {
		t.Fatalf("turn 2 status = %d, want 200", responseTwo.StatusCode)
	}
	if got := responseTwo.Header.Get("x-atuin-ai-session-id"); got != sessionID {
		t.Fatalf("turn 2 session header = %q, want the turn 1 value %q", got, sessionID)
	}

	// Turn 2: completes with text only; its usage is its own.
	e2eAssertOrder(t, bodyTwo,
		"event: status\ndata: {\"state\":\"processing\"}\n\n",
		"event: status\ndata: {\"state\":\"thinking\"}\n\n",
		"event: text\ndata: {\"content\":\"The file says alpha.\"}\n\n",
		"event: done\ndata: {\"session_id\":\""+sessionID+"\"",
	)
	for _, marker := range []string{`"input_tokens":11`, `"output_tokens":4`, `"total_tokens":15`} {
		if !strings.Contains(bodyTwo, marker) {
			t.Fatalf("turn 2 done frame missing %q; body = %q", marker, bodyTwo)
		}
	}
	for _, marker := range []string{`"input_tokens":7`, `"output_tokens":3`, `"total_tokens":10`} {
		if strings.Contains(bodyTwo, marker) {
			t.Fatalf("turn 2 usage borrowed turn 1's %q; body = %q", marker, bodyTwo)
		}
	}
	if strings.Contains(bodyTwo, "event: tool_call") {
		t.Fatalf("turn 2 emitted a tool_call frame; body = %q", bodyTwo)
	}
	if strings.Contains(bodyTwo, "event: error") {
		t.Fatalf("turn 2 emitted an error frame; body = %q", bodyTwo)
	}

	requests := upstream.snapshot()
	if len(requests) != 2 {
		t.Fatalf("upstream calls = %d, want exactly 2 (one per turn)", len(requests))
	}
	for index, request := range requests {
		if request.method != http.MethodPost {
			t.Fatalf("turn %d upstream method = %q, want POST", index+1, request.method)
		}
		if request.path != "/v1/responses" {
			t.Fatalf("turn %d upstream path = %q, want /v1/responses", index+1, request.path)
		}
	}

	turnOne := e2eResponsesDecode(t, requests[0].body)
	e2eAssertResponsesEnvelope(t, turnOne)
	if len(turnOne.Input) < 2 {
		t.Fatalf("turn 1 input items = %d, want the turn context plus history", len(turnOne.Input))
	}
	leading := turnOne.Input[0]
	leadingParts := e2eResponsesContentParts(t, leading)
	if leading.Role != "user" || len(leadingParts) == 0 || leadingParts[0].Type != "input_text" {
		t.Fatalf("turn 1 first input item = %+v, want the leading turn-context user item", leading)
	}

	turnTwo := e2eResponsesDecode(t, requests[1].body)
	e2eAssertResponsesEnvelope(t, turnTwo)

	userIndex := -1
	assistantIndex := -1
	callIndex := -1
	outputIndex := -1
	for index, item := range turnTwo.Input {
		switch {
		case item.Role == "user" && e2eResponsesUserText(t, item) == "hi":
			userIndex = index
		case item.Role == "assistant":
			if item.Type != "" {
				t.Fatalf("assistant text item carried a top-level type %q; the implemented shape is role/content", item.Type)
			}
			if got := e2eResponsesAssistantText(t, item); got != "Reading the file." {
				t.Fatalf("assistant text content = %q, want %q as a plain string", got, "Reading the file.")
			}
			assistantIndex = index
		case item.Type == "function_call" && item.CallID == e2eResponsesReadFileCallID:
			if item.Name != "read_file" || item.Arguments != `{"file_path":"/tmp/notes.txt"}` {
				t.Fatalf("function_call item = %+v, want read_file with the compact input", item)
			}
			callIndex = index
		case item.Type == "function_call_output" && item.CallID == e2eResponsesReadFileCallID:
			if item.Output != "alpha\nbeta" {
				t.Fatalf("function_call_output = %q, want %q", item.Output, "alpha\nbeta")
			}
			outputIndex = index
		}
	}
	if userIndex < 0 || assistantIndex < 0 || callIndex < 0 || outputIndex < 0 {
		t.Fatalf("turn 2 input missing an item: user=%d assistant=%d call=%d output=%d (%+v)",
			userIndex, assistantIndex, callIndex, outputIndex, turnTwo.Input)
	}
	if !(userIndex < assistantIndex && assistantIndex < callIndex && callIndex < outputIndex) {
		t.Fatalf("turn 2 input order user=%d assistant=%d call=%d output=%d is not transcript order",
			userIndex, assistantIndex, callIndex, outputIndex)
	}
}

// TestE2EResponsesSymbolicRateLimitIsRateLimited sends a text delta followed by
// a documented symbolic Responses error event (rate_limit_exceeded). The
// mid-stream failure is terminal (never retried) and must classify
// llm_rate_limit, not generation_failed; the provider message and symbolic code
// stay out of the stream.
func TestE2EResponsesSymbolicRateLimitIsRateLimited(t *testing.T) {
	upstream := e2eNewUpstream(t, func(writer http.ResponseWriter, _ *http.Request, _ []byte) {
		e2eStartSSE(writer)
		e2eWriteSSE(t, writer,
			`{"type":"response.output_text.delta","item_id":"msg_1","output_index":0,"content_index":0,"delta":"partial"}`,
			`{"type":"error","code":"rate_limit_exceeded","message":"slow down secret","param":null,"sequence_number":1}`,
		)
	})
	stack := e2eStartStack(t, e2eResponsesConfig(upstream.endpoint(), 5, 2), nil)

	response, body := e2eChat(t, stack, `{"messages":[{"role":"user","content":"hi"}]}`)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200 (the SSE stream starts before the error event)", response.StatusCode)
	}
	if !strings.Contains(body, `"content":"partial"`) {
		t.Fatalf("body missing the text streamed before the error; body = %q", body)
	}
	want := "event: error\ndata: {\"message\":\"LLM rate limit exceeded, please retry\",\"code\":\"llm_rate_limit\"}\n\n"
	if !strings.Contains(body, want) {
		t.Fatalf("body missing the symbolic rate-limit classification; body = %q", body)
	}
	if strings.Contains(body, "event: done") {
		t.Fatalf("rate-limited turn produced a done frame; body = %q", body)
	}
	for _, leak := range []string{"slow down secret", "rate_limit_exceeded", "sequence_number", "429"} {
		if strings.Contains(body, leak) {
			t.Fatalf("provider detail %q leaked into the SSE stream: %q", leak, body)
		}
	}
	if got := upstream.count(); got != 1 {
		t.Fatalf("upstream hits = %d, want 1 (mid-stream failures are never retried)", got)
	}
}
