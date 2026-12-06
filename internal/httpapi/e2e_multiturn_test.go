package httpapi

// End-to-end coverage for the stateless multi-turn protocol and the
// suggest_command safety escalation (blueprint P2-06).
//
// Every test here boots the same full stack as e2e_test.go (config loader,
// instance composition, driver, controller, models handler, HTTP server)
// against a scripted OpenAI-compatible upstream. The point is the seam the
// CLI relies on: turn one pauses for a client tool and turn two resumes the
// same session with a fresh stateless request whose transcript the upstream
// must receive projected exactly. Only loopback sockets are used.
//
// The scenarios correspond to:
//   - TestE2EMultiTurnContinuation
//   - TestE2EMultiTurnLegacyContinuationMatchesBlocks
//   - TestE2ESuggestCommandSafetyEscalation
//   - TestE2ERemoteToolResultDegradesToPlaceholder
//   - TestE2ESuggestCommandAckInjection

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

const (
	// multiTurnTurnOneRequest asks for a client read_file tool. The capability
	// puts read_file in the tool list, which is what makes the model's call a
	// legitimate client hand-off rather than an unknown tool.
	multiTurnTurnOneRequest = `{"messages":[{"role":"user","content":"hi"}],"capabilities":["client_v1_read_file"]}`

	multiTurnReadFileCallID = "call_read_1"
)

// multiTurnRunResult is one full turn-1 -> turn-2 exchange.
type multiTurnRunResult struct {
	sessionID       string
	turnOneBody     string
	turnTwoBody     string
	upstreamRequest []e2eUpstreamRequest
}

// multiTurnRun drives turn one (text + client read_file call, pause) and then
// turn two (the provided continuation request, text completion) through one
// stack. It asserts the transport-level invariants shared by every scenario:
// two upstream calls, a stable session header, and a completed second stream.
func multiTurnRun(t *testing.T, turnTwoRequest func(sessionID string) string) multiTurnRunResult {
	t.Helper()

	upstream := e2eNewUpstream(t, multiTurnUpstreamHandler(t))
	stack := e2eStartStack(t, e2eConfigTOML(upstream.endpoint(), nil, e2eModels(5, 2)), nil)

	responseOne, bodyOne := e2eChat(t, stack, multiTurnTurnOneRequest)
	if responseOne.StatusCode != http.StatusOK {
		t.Fatalf("turn 1 status = %d, want 200", responseOne.StatusCode)
	}
	sessionID := responseOne.Header.Get("x-atuin-ai-session-id")
	if sessionID == "" {
		t.Fatal("turn 1 session header is empty")
	}

	responseTwo, bodyTwo := e2eChat(t, stack, turnTwoRequest(sessionID))
	if responseTwo.StatusCode != http.StatusOK {
		t.Fatalf("turn 2 status = %d, want 200", responseTwo.StatusCode)
	}
	if got := responseTwo.Header.Get("x-atuin-ai-session-id"); got != sessionID {
		t.Fatalf("turn 2 session header = %q, want the turn 1 value %q", got, sessionID)
	}

	requests := upstream.snapshot()
	if len(requests) != 2 {
		t.Fatalf("upstream calls = %d, want exactly 2 (one per turn)", len(requests))
	}

	return multiTurnRunResult{
		sessionID:       sessionID,
		turnOneBody:     bodyOne,
		turnTwoBody:     bodyTwo,
		upstreamRequest: requests,
	}
}

// multiTurnUpstreamHandler scripts the two calls: the first completes a
// text-plus-read_file generation (which pauses for the client), the second
// completes with plain text. Usage differs per call so independence is
// observable from the two done frames.
func multiTurnUpstreamHandler(t *testing.T) e2eUpstreamHandler {
	t.Helper()

	var calls int32
	return func(writer http.ResponseWriter, _ *http.Request, _ []byte) {
		e2eStartSSE(writer)
		if atomic.AddInt32(&calls, 1) == 1 {
			e2eWriteSSE(t, writer,
				`{"choices":[{"delta":{"content":"Reading the file."}}]}`,
				`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_read_1","type":"function","function":{"name":"read_file","arguments":"{\"file_path\":\"/tmp/notes.txt\"}"}}]}}]}`,
				multiTurnFinishFrame("tool_calls", 7, 3, 10),
				`[DONE]`,
			)
			return
		}
		e2eWriteSSE(t, writer,
			`{"choices":[{"delta":{"content":"The file says alpha."}}]}`,
			multiTurnFinishFrame("stop", 11, 4, 15),
			`[DONE]`,
		)
	}
}

// multiTurnBlockContinuation is the canonical turn-2 request: block-shaped
// assistant content with a text block plus tool_use, then a tool_result block.
func multiTurnBlockContinuation(sessionID string) string {
	return fmt.Sprintf(`{"session_id":%q,"capabilities":["client_v1_read_file"],"messages":[`+
		`{"role":"user","content":"hi"},`+
		`{"role":"assistant","content":[`+
		`{"type":"text","text":"Reading the file."},`+
		`{"type":"tool_use","id":"call_read_1","name":"read_file","input":{"file_path":"/tmp/notes.txt"}}]},`+
		`{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_read_1","content":"alpha\nbeta"}]}]}`,
		sessionID)
}

// multiTurnLegacyContinuation sends the same transcript in the released
// client's legacy shape: top-level assistant tool_calls and string content.
func multiTurnLegacyContinuation(sessionID string) string {
	return fmt.Sprintf(`{"session_id":%q,"capabilities":["client_v1_read_file"],"messages":[`+
		`{"role":"user","content":"hi"},`+
		`{"role":"assistant","content":"Reading the file.",`+
		`"tool_calls":[{"id":"call_read_1","name":"read_file","input":{"file_path":"/tmp/notes.txt"}}]},`+
		`{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_read_1","content":"alpha\nbeta"}]}]}`,
		sessionID)
}

// multiTurnFinishFrame renders the terminal chat-completions chunk with usage.
func multiTurnFinishFrame(reason string, promptTokens, completionTokens, totalTokens int) string {
	return fmt.Sprintf(
		`{"choices":[{"delta":{},"finish_reason":%q}],"usage":{"prompt_tokens":%d,"completion_tokens":%d,"total_tokens":%d}}`,
		reason, promptTokens, completionTokens, totalTokens,
	)
}

// multiTurnWireBody is the subset of a captured chat-completions request body
// the multi-turn scenarios assert on.
type multiTurnWireBody struct {
	Model    string                 `json:"model"`
	Stream   bool                   `json:"stream"`
	Messages []multiTurnWireMessage `json:"messages"`
}

type multiTurnWireMessage struct {
	Role       string          `json:"role"`
	Content    json.RawMessage `json:"content"`
	ToolCallID string          `json:"tool_call_id"`
	ToolCalls  []struct {
		ID       string `json:"id"`
		Type     string `json:"type"`
		Function struct {
			Name      string `json:"name"`
			Arguments string `json:"arguments"`
		} `json:"function"`
	} `json:"tool_calls"`
}

func multiTurnDecodeRequest(t *testing.T, body []byte) multiTurnWireBody {
	t.Helper()

	var request multiTurnWireBody
	if err := json.Unmarshal(body, &request); err != nil {
		t.Fatalf("decode captured upstream body %q: %v", body, err)
	}
	return request
}

func multiTurnMessageText(t *testing.T, message multiTurnWireMessage) string {
	t.Helper()

	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(message.Content, &parts); err != nil {
		t.Fatalf("decode message content %s: %v", message.Content, err)
	}
	for _, part := range parts {
		if part.Type == "text" {
			return part.Text
		}
	}
	t.Fatalf("message has no text part: %s", message.Content)
	return ""
}

func multiTurnMessageString(t *testing.T, message multiTurnWireMessage) string {
	t.Helper()

	var content string
	if err := json.Unmarshal(message.Content, &content); err != nil {
		t.Fatalf("decode message content as string %s: %v", message.Content, err)
	}
	return content
}

// TestE2EMultiTurnContinuation proves the stateless pause/resume protocol: turn
// one frames text, tool_call(read_file), waiting_for_tools, done(usage); turn
// two resends the transcript with the same session_id and the upstream receives
// the assistant tool_use plus user tool_result projected correctly, then the
// turn completes with independent usage.
func TestE2EMultiTurnContinuation(t *testing.T) {
	result := multiTurnRun(t, multiTurnBlockContinuation)

	// Turn 1: text -> tool call -> waiting_for_tools -> done.
	const turnOneToolCall = "event: tool_call\ndata: {\"id\":\"call_read_1\",\"name\":\"read_file\",\"input\":{\"file_path\":\"/tmp/notes.txt\"}}\n\n"
	e2eAssertOrder(t, result.turnOneBody,
		"event: status\ndata: {\"state\":\"processing\"}\n\n",
		"event: status\ndata: {\"state\":\"thinking\"}\n\n",
		"event: text\ndata: {\"content\":\"Reading the file.\"}\n\n",
		turnOneToolCall,
		"event: status\ndata: {\"state\":\"waiting_for_tools\"}\n\n",
		"event: done\ndata: {\"session_id\":\""+result.sessionID+"\"",
	)
	for _, marker := range []string{`"input_tokens":7`, `"output_tokens":3`, `"total_tokens":10`} {
		if !strings.Contains(result.turnOneBody, marker) {
			t.Fatalf("turn 1 done frame missing %q; body = %q", marker, result.turnOneBody)
		}
	}
	if strings.Contains(result.turnOneBody, "event: error") {
		t.Fatalf("turn 1 emitted an error frame; body = %q", result.turnOneBody)
	}

	// Turn 2: completes with text only; its usage is its own.
	e2eAssertOrder(t, result.turnTwoBody,
		"event: status\ndata: {\"state\":\"processing\"}\n\n",
		"event: status\ndata: {\"state\":\"thinking\"}\n\n",
		"event: text\ndata: {\"content\":\"The file says alpha.\"}\n\n",
		"event: done\ndata: {\"session_id\":\""+result.sessionID+"\"",
	)
	for _, marker := range []string{`"input_tokens":11`, `"output_tokens":4`, `"total_tokens":15`} {
		if !strings.Contains(result.turnTwoBody, marker) {
			t.Fatalf("turn 2 done frame missing %q; body = %q", marker, result.turnTwoBody)
		}
	}
	for _, marker := range []string{`"input_tokens":7`, `"output_tokens":3`, `"total_tokens":10`} {
		if strings.Contains(result.turnTwoBody, marker) {
			t.Fatalf("turn 2 usage borrowed turn 1's %q; body = %q", marker, result.turnTwoBody)
		}
	}
	if strings.Contains(result.turnTwoBody, "event: tool_call") {
		t.Fatalf("turn 2 emitted a tool_call frame; body = %q", result.turnTwoBody)
	}
	if strings.Contains(result.turnTwoBody, "event: error") {
		t.Fatalf("turn 2 emitted an error frame; body = %q", result.turnTwoBody)
	}

	// The captured turn-2 request must carry the assistant tool_use and the
	// user tool_result as ordered history.
	request := multiTurnDecodeRequest(t, result.upstreamRequest[1].body)
	if request.Model != "canned-model-v1" || !request.Stream {
		t.Fatalf("turn 2 upstream request shape = model %q stream %v, want canned-model-v1/true", request.Model, request.Stream)
	}

	assistantIndex := -1
	toolIndex := -1
	for index, message := range request.Messages {
		switch message.Role {
		case "assistant":
			if len(message.ToolCalls) == 0 {
				continue
			}
			assistantIndex = index
			call := message.ToolCalls[0]
			if call.ID != multiTurnReadFileCallID {
				t.Fatalf("assistant tool call id = %q, want %q", call.ID, multiTurnReadFileCallID)
			}
			if call.Type != "function" || call.Function.Name != "read_file" {
				t.Fatalf("assistant tool call = %+v, want function read_file", call)
			}
			if got := call.Function.Arguments; got != `{"file_path":"/tmp/notes.txt"}` {
				t.Fatalf("assistant tool arguments = %q, want the compact input", got)
			}
			if got := multiTurnMessageText(t, message); got != "Reading the file." {
				t.Fatalf("assistant text part = %q, want %q", got, "Reading the file.")
			}
		case "tool":
			if message.ToolCallID != multiTurnReadFileCallID {
				continue
			}
			toolIndex = index
			if got := multiTurnMessageString(t, message); got != "alpha\nbeta" {
				t.Fatalf("tool message content = %q, want %q", got, "alpha\nbeta")
			}
		}
	}
	if assistantIndex < 0 {
		t.Fatalf("captured upstream has no assistant tool_calls message: %+v", request.Messages)
	}
	if toolIndex < 0 {
		t.Fatalf("captured upstream has no tool result message: %+v", request.Messages)
	}
	if assistantIndex > toolIndex {
		t.Fatalf("tool result index %d precedes assistant tool_use index %d", toolIndex, assistantIndex)
	}
	if !bytes.Contains(result.upstreamRequest[1].body, []byte(`"role":"tool","tool_call_id":"call_read_1","content":"alpha\nbeta"`)) {
		t.Fatalf("captured turn-2 body is missing the byte-exact tool message; body = %s", result.upstreamRequest[1].body)
	}
}

// TestE2EMultiTurnLegacyContinuationMatchesBlocks proves the legacy top-level
// tool_calls shape normalizes to exactly the same upstream request as the
// block-shaped transcript.
func TestE2EMultiTurnLegacyContinuationMatchesBlocks(t *testing.T) {
	blocks := multiTurnRun(t, multiTurnBlockContinuation)
	legacy := multiTurnRun(t, multiTurnLegacyContinuation)

	blockBody := blocks.upstreamRequest[1].body
	legacyBody := legacy.upstreamRequest[1].body
	if !bytes.Equal(blockBody, legacyBody) {
		t.Fatalf("legacy continuation normalized differently\nblock:  %s\nlegacy: %s", blockBody, legacyBody)
	}
}

// TestE2ESuggestCommandSafetyEscalation proves the server-side keyword scan
// overrides the model's own danger assessment: a dangerous suggest_command is
// escalated to danger high with the server warning note, while a benign command
// passes through byte-for-byte untouched.
func TestE2ESuggestCommandSafetyEscalation(t *testing.T) {
	cases := []struct {
		name      string
		callID    string
		input     map[string]any
		wantFrame string
	}{
		{
			name:   "dangerous command escalates",
			callID: "call_suggest_danger",
			input:  map[string]any{"command": "rm -rf /", "danger": "low"},
			wantFrame: "event: tool_call\ndata: {\"id\":\"call_suggest_danger\",\"name\":\"suggest_command\"," +
				"\"input\":{\"command\":\"rm -rf /\",\"danger\":\"high\"," +
				"\"danger_notes\":\"[Server Warning] Recursive delete of critical directory\"}}\n\n",
		},
		{
			name:      "benign command passes through",
			callID:    "call_suggest_benign",
			input:     map[string]any{"command": "ls -la", "danger": "low"},
			wantFrame: "event: tool_call\ndata: {\"id\":\"call_suggest_benign\",\"name\":\"suggest_command\",\"input\":{\"command\":\"ls -la\",\"danger\":\"low\"}}\n\n",
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			upstream := e2eNewUpstream(t, multiTurnSuggestUpstream(t, testCase.callID, testCase.input))
			stack := e2eStartStack(t, e2eConfigTOML(upstream.endpoint(), nil, e2eModels(5, 2)), nil)

			response, body := e2eChat(t, stack, `{"messages":[{"role":"user","content":"clean up"}]}`)
			if response.StatusCode != http.StatusOK {
				t.Fatalf("status = %d, want 200", response.StatusCode)
			}
			e2eAssertOrder(t, body, testCase.wantFrame, "event: done")
			if strings.Contains(body, "event: error") {
				t.Fatalf("suggest_command turn emitted an error frame; body = %q", body)
			}

			if testCase.name == "dangerous command escalates" {
				if !strings.Contains(body, "[Server Warning] Recursive delete of critical directory") {
					t.Fatalf("escalated warning missing; body = %q", body)
				}
			} else {
				if strings.Contains(body, "[Server Warning]") || strings.Contains(body, "danger_notes") {
					t.Fatalf("benign suggest_command was rewritten; body = %q", body)
				}
			}
		})
	}
}

// multiTurnSuggestUpstream streams one suggest_command call for the safety
// scenario. The arguments are marshaled before the handler runs so no test
// failure happens on the server goroutine.
func multiTurnSuggestUpstream(t *testing.T, callID string, input map[string]any) e2eUpstreamHandler {
	t.Helper()

	arguments, err := json.Marshal(input)
	if err != nil {
		t.Fatalf("marshal suggest_command input: %v", err)
	}
	return func(writer http.ResponseWriter, _ *http.Request, _ []byte) {
		e2eStartSSE(writer)
		e2eWriteSSE(t, writer,
			fmt.Sprintf(
				`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":%q,"type":"function","function":{"name":"suggest_command","arguments":%q}}]}}]}`,
				callID, string(arguments),
			),
			multiTurnFinishFrame("tool_calls", 5, 2, 7),
			`[DONE]`,
		)
	}
}

// TestE2ERemoteToolResultDegradesToPlaceholder proves a remote tool_result
// reference is accepted and degrades to the placeholder when the standalone
// result store declines, so the captured upstream request carries the
// placeholder as the tool message content.
func TestE2ERemoteToolResultDegradesToPlaceholder(t *testing.T) {
	upstream := e2eNewUpstream(t, func(writer http.ResponseWriter, _ *http.Request, _ []byte) {
		e2eStartSSE(writer)
		e2eWriteSSE(t, writer,
			`{"choices":[{"delta":{"content":"I could not reload it."}}]}`,
			multiTurnFinishFrame("stop", 9, 4, 13),
			`[DONE]`,
		)
	})
	stack := e2eStartStack(t, e2eConfigTOML(upstream.endpoint(), nil, e2eModels(5, 2)), nil)

	const requestBody = `{"capabilities":["client_v1_read_file"],"messages":[` +
		`{"role":"user","content":"hi"},` +
		`{"role":"assistant","content":[{"type":"tool_use","id":"call_remote","name":"read_file","input":{"file_path":"/tmp/big.txt"}}]},` +
		`{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_remote","remote":true,"content_length":4096}]}]}`

	response, body := e2eChat(t, stack, requestBody)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", response.StatusCode)
	}
	if strings.Contains(body, "event: error") {
		t.Fatalf("remote result continuation emitted an error frame; body = %q", body)
	}
	if !strings.Contains(body, "event: done") {
		t.Fatalf("remote result continuation did not complete; body = %q", body)
	}

	request := upstream.only(t)
	const wantToolMessage = `"role":"tool","tool_call_id":"call_remote","content":"[Tool result no longer available]"`
	if !strings.Contains(string(request.body), wantToolMessage) {
		t.Fatalf("captured upstream missing the placeholder tool message; body = %s", request.body)
	}
	if strings.Contains(string(request.body), "4096") {
		t.Fatalf("remote content_length leaked upstream; body = %s", request.body)
	}
}

// TestE2ESuggestCommandAckInjection proves an unanswered suggest_command
// followed by a plain user message gets the constant acknowledgement tool
// message injected between them in the captured upstream request.
func TestE2ESuggestCommandAckInjection(t *testing.T) {
	upstream := e2eNewUpstream(t, func(writer http.ResponseWriter, _ *http.Request, _ []byte) {
		e2eStartSSE(writer)
		e2eWriteSSE(t, writer,
			`{"choices":[{"delta":{"content":"It printed the disk usage."}}]}`,
			multiTurnFinishFrame("stop", 6, 5, 11),
			`[DONE]`,
		)
	})
	stack := e2eStartStack(t, e2eConfigTOML(upstream.endpoint(), nil, e2eModels(5, 2)), nil)

	const requestBody = `{"messages":[` +
		`{"role":"user","content":"show disk usage"},` +
		`{"role":"assistant","content":[{"type":"tool_use","id":"call_suggest_1","name":"suggest_command","input":{"command":"df -h"}}]},` +
		`{"role":"user","content":"what did that do?"}]}`

	response, body := e2eChat(t, stack, requestBody)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", response.StatusCode)
	}
	if strings.Contains(body, "event: error") {
		t.Fatalf("ack continuation emitted an error frame; body = %q", body)
	}
	if !strings.Contains(body, "event: done") {
		t.Fatalf("ack continuation did not complete; body = %q", body)
	}

	raw := string(upstream.only(t).body)
	const wantAck = `"role":"tool","tool_call_id":"call_suggest_1","content":"{\"success\": true}"`
	ackIndex := strings.Index(raw, wantAck)
	if ackIndex < 0 {
		t.Fatalf("captured upstream missing the constant ack tool message; body = %s", raw)
	}
	assistantIndex := strings.Index(raw, `"tool_calls":[{"id":"call_suggest_1"`)
	if assistantIndex < 0 || assistantIndex > ackIndex {
		t.Fatalf("ack message is not after the assistant tool_use; body = %s", raw)
	}
	followUpIndex := strings.Index(raw, `"text":"what did that do?"`)
	if followUpIndex < 0 || followUpIndex < ackIndex {
		t.Fatalf("ack message is not before the follow-up user text; body = %s", raw)
	}
}
