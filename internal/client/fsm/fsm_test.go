package fsm

// Pure FSM transition tests, ported from upstream client/src/fsm/tests.rs.
// No IO, no async: fake tool registry, fake outcomes.

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/amurru/goatuin/internal/client/conversation"
	"github.com/amurru/goatuin/internal/client/permissions"
	"github.com/amurru/goatuin/internal/protocol/wire"
)

// --- Fakes ---

type fakeTool struct {
	name       string
	capability string
	rule       string
	path       string
	hasPath    bool
	shell      *time.Duration
}

func (t fakeTool) Name() string                     { return t.name }
func (t fakeTool) Capability() string               { return t.capability }
func (t fakeTool) RuleName() string                 { return t.rule }
func (t fakeTool) ResolvedFilePath() (string, bool) { return t.path, t.hasPath }
func (t fakeTool) DisplayTarget() string            { return t.path }
func (t fakeTool) ShellTimeout() (time.Duration, bool) {
	if t.shell == nil {
		return 0, false
	}
	return *t.shell, true
}
func (t fakeTool) MatchesRule(rule permissions.Rule) bool     { return true }
func (t fakeTool) AllCoveredBy(rules []permissions.Rule) bool { return len(rules) > 0 }

type fakeRegistry struct{}

func (fakeRegistry) Kind(name string) ToolKind {
	switch name {
	case "read_file", "execute_shell_command":
		return ToolClient
	case "web_search", "web_scrape", "suggest_command":
		return ToolServer
	default:
		return ToolUnknown
	}
}

func (fakeRegistry) Parse(name string, input json.RawMessage) (ToolCall, error) {
	switch name {
	case "read_file":
		var in struct {
			FilePath string `json:"file_path"`
		}
		if err := json.Unmarshal(input, &in); err != nil {
			return nil, err
		}
		return fakeTool{name: name, capability: "client_v1_read_file", rule: "Read", path: in.FilePath, hasPath: true}, nil
	case "execute_shell_command":
		var in struct {
			Timeout uint64 `json:"timeout"`
		}
		if err := json.Unmarshal(input, &in); err != nil {
			return nil, err
		}
		timeout := in.Timeout
		if timeout == 0 {
			timeout = 30
		}
		if timeout > 600 {
			timeout = 600
		}
		duration := time.Duration(timeout) * time.Second
		return fakeTool{name: name, capability: "client_v1_execute_shell_command", rule: "Shell", shell: &duration}, nil
	default:
		return nil, fmt.Errorf("Unknown tool call: %s", name)
	}
}

type fakeOutcome struct {
	content     string
	isError     bool
	interrupted bool
}

func (o fakeOutcome) FormatForLLM(reason *InterruptReason) string {
	if reason != nil {
		if reason.Kind == InterruptTimeout {
			return fmt.Sprintf("[Timed out after %ds]", reason.TimeoutSeconds)
		}
		return "[Interrupted by user]"
	}
	return o.content
}
func (o fakeOutcome) IsError() bool     { return o.isError }
func (o fakeOutcome) Interrupted() bool { return o.interrupted }

// --- Helpers ---

func newFsm() *AgentFsm {
	f := New([]string{"client_v1_read_file"}, "test-inv")
	f.Registry = fakeRegistry{}
	return f
}

func newFsmWithShell() *AgentFsm {
	f := New([]string{"client_v1_read_file", "client_v1_execute_shell_command"}, "test-inv")
	f.Registry = fakeRegistry{}
	return f
}

func raw(value string) json.RawMessage { return json.RawMessage(value) }

func success(content string) ToolOutcome {
	return fakeOutcome{content: content}
}

func hasEffect[T Effect](effects []Effect) bool {
	for _, effect := range effects {
		if _, ok := effect.(T); ok {
			return true
		}
	}
	return false
}

func requireTurn(t *testing.T, f *AgentFsm, phase StreamPhase) {
	t.Helper()
	if !f.State.IsTurn() || f.State.Stream != phase {
		t.Fatalf("state = %+v, want Turn %v", f.State, phase)
	}
}

func requireIdle(t *testing.T, f *AgentFsm) {
	t.Helper()
	if !f.State.IsIdle() || f.State.Confirmation != nil {
		t.Fatalf("state = %+v, want Idle without confirmation", f.State)
	}
}

func findToolResult(events []conversation.Event, id string) (conversation.ToolResult, bool) {
	for _, event := range events {
		if result, ok := event.(conversation.ToolResult); ok && result.ToolUseID == id {
			return result, true
		}
	}
	return conversation.ToolResult{}, false
}

func startReadTool(t *testing.T, f *AgentFsm) {
	t.Helper()
	f.Handle(UserSubmit{Message: "read"})
	f.Handle(StreamStarted{})
	f.Handle(StreamToolCall{ID: "t1", Name: "read_file", Input: raw(`{"file_path":"/tmp/test.txt"}`)})
}

func startShellTool(t *testing.T, f *AgentFsm) []Effect {
	t.Helper()
	f.Handle(UserSubmit{Message: "run"})
	f.Handle(StreamStarted{})
	f.Handle(StreamToolCall{ID: "t1", Name: "execute_shell_command", Input: raw(`{"command":"sleep 999","shell":"bash","timeout":60,"description":"test"}`)})
	return f.Handle(PermissionResolved{ToolID: "t1", Response: ResponseAllowed})
}

// --- Idle to Turn ---

func TestUserSubmitStartsTurn(t *testing.T) {
	f := newFsm()
	effects := f.Handle(UserSubmit{Message: "hello"})

	requireTurn(t, f, PhaseConnecting)
	if len(effects) != 1 || !hasEffect[StartStream](effects) {
		t.Fatalf("effects = %#v", effects)
	}
	if len(f.Ctx.Events) == 0 || f.Ctx.Events[0].(conversation.UserMessage).Content != "hello" {
		t.Fatalf("events = %#v", f.Ctx.Events)
	}
}

func TestStreamStartedTransitionsToStreaming(t *testing.T) {
	f := newFsm()
	f.Handle(UserSubmit{Message: "hello"})
	effects := f.Handle(StreamStarted{})

	requireTurn(t, f, PhaseStreaming)
	if f.State.Status != nil {
		t.Fatalf("status = %v", *f.State.Status)
	}
	if len(effects) != 0 {
		t.Fatalf("effects = %#v", effects)
	}
}

func TestStreamChunkAccumulatesText(t *testing.T) {
	f := newFsm()
	f.Handle(UserSubmit{Message: "hello"})
	f.Handle(StreamStarted{})
	f.Handle(StreamChunk{Text: "Hello "})
	f.Handle(StreamChunk{Text: "world!"})

	if f.Ctx.CurrentResponse != "Hello world!" {
		t.Fatalf("response = %q", f.Ctx.CurrentResponse)
	}
}

func TestStreamDoneWithoutToolsGoesIdle(t *testing.T) {
	f := newFsm()
	f.Handle(UserSubmit{Message: "hello"})
	f.Handle(StreamStarted{})
	f.Handle(StreamChunk{Text: "Hi there!"})
	effects := f.Handle(StreamDone{SessionID: "s1"})

	requireIdle(t, f)
	if f.Ctx.SessionID == nil || *f.Ctx.SessionID != "s1" {
		t.Fatalf("session = %v", f.Ctx.SessionID)
	}
	if !hasEffect[Persist](effects) {
		t.Fatalf("effects = %#v", effects)
	}
	found := false
	for _, event := range f.Ctx.Events {
		if text, ok := event.(conversation.Text); ok && text.Content == "Hi there!" {
			found = true
		}
	}
	if !found {
		t.Fatalf("text not committed: %#v", f.Ctx.Events)
	}
}

func TestStreamDoneWithoutToolsEmitsTurnEnded(t *testing.T) {
	f := newFsm()
	f.Handle(UserSubmit{Message: "hello"})
	f.Handle(StreamStarted{})
	if effects := f.Handle(StreamDone{SessionID: "s1"}); !hasEffect[TurnEnded](effects) {
		t.Fatalf("effects = %#v", effects)
	}
}

func TestSuggestCommandEmitsTurnEnded(t *testing.T) {
	f := newFsm()
	f.Handle(UserSubmit{Message: "list files"})
	f.Handle(StreamStarted{})
	effects := f.Handle(SuggestCommand{ID: "t1", Input: raw(`{"command":"ls"}`)})

	requireIdle(t, f)
	if !hasEffect[TurnEnded](effects) {
		t.Fatalf("effects = %#v", effects)
	}
}

func TestTurnEndedWaitsForTheContinuationStream(t *testing.T) {
	f := newFsm()
	startReadTool(t, f)
	f.Handle(StreamDone{})
	f.Handle(PermissionResolved{ToolID: "t1", Response: ResponseAllowed})

	effects := f.Handle(ToolExecutionDone{ToolID: "t1", Outcome: success("contents")})
	if hasEffect[TurnEnded](effects) {
		t.Fatalf("turn ended before the continuation: %#v", effects)
	}

	f.Handle(StreamStarted{})
	effects = f.Handle(StreamDone{})
	if !hasEffect[TurnEnded](effects) {
		t.Fatalf("effects = %#v", effects)
	}
}

// --- Tool lifecycle ---

func TestStreamToolCallTracksToolAndEmitsCheckPermission(t *testing.T) {
	f := newFsm()
	startReadTool(t, f)

	if _, ok := f.Ctx.Tools.Get("t1"); !ok {
		t.Fatal("tool not tracked")
	}
}

func TestStreamToolCallEmitsCheckPermission(t *testing.T) {
	f := newFsm()
	f.Handle(UserSubmit{Message: "read a file"})
	f.Handle(StreamStarted{})
	effects := f.Handle(StreamToolCall{ID: "t1", Name: "read_file", Input: raw(`{"file_path":"/tmp/test.txt"}`)})
	if len(effects) != 1 || !hasEffect[CheckPermission](effects) {
		t.Fatalf("effects = %#v", effects)
	}
}

func TestPermissionResolution(t *testing.T) {
	cases := map[string]struct {
		response PermissionResponse
		state    ToolState
		executes bool
	}{
		"allowed": {ResponseAllowed, ToolExecuting, true},
		"ask":     {ResponseAsk, ToolAwaitingPermission, false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			f := newFsm()
			startReadTool(t, f)
			effects := f.Handle(PermissionResolved{ToolID: "t1", Response: tc.response})

			tracked, _ := f.Ctx.Tools.Get("t1")
			if tracked.State != tc.state {
				t.Fatalf("state = %v, want %v", tracked.State, tc.state)
			}
			if tc.executes && !hasEffect[ExecuteTool](effects) {
				t.Fatalf("effects = %#v", effects)
			}
			if !tc.executes && len(effects) != 0 {
				t.Fatalf("effects = %#v", effects)
			}
		})
	}
}

func TestToolDoneAfterStreamDoneContinuesConversation(t *testing.T) {
	f := newFsm()
	startReadTool(t, f)
	f.Handle(StreamDone{})
	f.Handle(PermissionResolved{ToolID: "t1", Response: ResponseAllowed})
	effects := f.Handle(ToolExecutionDone{ToolID: "t1", Outcome: success("file contents")})

	requireTurn(t, f, PhaseConnecting)
	if !hasEffect[StartStream](effects) {
		t.Fatalf("effects = %#v", effects)
	}
}

func TestContinuationTurnWithoutNewToolsGoesIdle(t *testing.T) {
	f := newFsm()
	startReadTool(t, f)
	f.Handle(StreamDone{})
	f.Handle(PermissionResolved{ToolID: "t1", Response: ResponseAllowed})
	f.Handle(ToolExecutionDone{ToolID: "t1", Outcome: success("contents")})
	requireTurn(t, f, PhaseConnecting)

	f.Handle(StreamStarted{})
	f.Handle(StreamChunk{Text: "Here's the file."})
	effects := f.Handle(StreamDone{})

	requireIdle(t, f)
	if !hasEffect[Persist](effects) || hasEffect[StartStream](effects) {
		t.Fatalf("effects = %#v", effects)
	}
}

func TestToolDoneBeforeStreamDoneStaysInTurn(t *testing.T) {
	f := newFsm()
	startReadTool(t, f)
	f.Handle(PermissionResolved{ToolID: "t1", Response: ResponseAllowed})
	effects := f.Handle(ToolExecutionDone{ToolID: "t1", Outcome: success("contents")})

	requireTurn(t, f, PhaseStreaming)
	if len(effects) != 0 {
		t.Fatalf("effects = %#v", effects)
	}
}

// --- Cancel ---

func TestCancelDuringStreamingGoesIdle(t *testing.T) {
	f := newFsm()
	f.Handle(UserSubmit{Message: "hello"})
	f.Handle(StreamStarted{})
	f.Handle(StreamChunk{Text: "partial text"})
	effects := f.Handle(Cancel{})

	requireIdle(t, f)
	if !hasEffect[AbortStream](effects) || !hasEffect[Persist](effects) {
		t.Fatalf("effects = %#v", effects)
	}
	if hasEffect[TurnEnded](effects) {
		t.Fatal("cancel must not be a clean turn end")
	}
	found := false
	for _, event := range f.Ctx.Events {
		if text, ok := event.(conversation.Text); ok && strings.Contains(text.Content, "[User cancelled") {
			found = true
		}
	}
	if !found {
		t.Fatalf("no cancelled text in %#v", f.Ctx.Events)
	}
}

func TestStalePermissionResolvedAfterCancelIsIgnored(t *testing.T) {
	f := newFsm()
	startReadTool(t, f)
	f.Handle(StreamDone{})
	f.Handle(Cancel{})
	requireIdle(t, f)

	effects := f.Handle(PermissionResolved{ToolID: "t1", Response: ResponseAllowed})
	if len(effects) != 0 {
		t.Fatalf("effects = %#v", effects)
	}
}

func TestCancelDuringTurnWithPendingTools(t *testing.T) {
	f := newFsm()
	startReadTool(t, f)
	f.Handle(StreamDone{})
	f.Handle(PermissionResolved{ToolID: "t1", Response: ResponseAllowed})
	effects := f.Handle(Cancel{})

	requireIdle(t, f)
	if !hasEffect[AbortTool](effects) {
		t.Fatalf("effects = %#v", effects)
	}
	result, ok := findToolResult(f.Ctx.Events, "t1")
	if !ok || !result.IsError {
		t.Fatalf("tool result = %+v, %v", result, ok)
	}
	found := false
	for _, event := range f.Ctx.Events {
		if ctx, ok := event.(conversation.SystemContext); ok && strings.Contains(ctx.Content, "cancelled") {
			found = true
		}
	}
	if !found {
		t.Fatal("no cancellation context")
	}
}

func TestStaleToolResultAfterCancelIsIgnored(t *testing.T) {
	f := newFsm()
	startReadTool(t, f)
	f.Handle(StreamDone{})
	f.Handle(PermissionResolved{ToolID: "t1", Response: ResponseAllowed})
	f.Handle(Cancel{})
	effects := f.Handle(ToolExecutionDone{ToolID: "t1", Outcome: success("contents")})

	requireIdle(t, f)
	if len(effects) != 0 {
		t.Fatalf("effects = %#v", effects)
	}
}

// --- Confirmation ---

func pushDangerousCommand(f *AgentFsm) {
	f.Ctx.Events = append(f.Ctx.Events, conversation.ToolCall{
		ID: "sc1", Name: "suggest_command",
		Input: raw(`{"command":"rm -rf /","description":"bad","confidence":"high","danger":"high"}`),
	})
}

func TestDangerousCommandEntersConfirmation(t *testing.T) {
	f := newFsm()
	pushDangerousCommand(f)
	effects := f.Handle(ExecuteCommand{})

	if !f.State.IsIdle() || f.State.Confirmation == nil {
		t.Fatalf("state = %+v", f.State)
	}
	if !hasEffect[ScheduleTimeout](effects) {
		t.Fatalf("effects = %#v", effects)
	}
}

func TestSecondExecuteConfirmsAndExits(t *testing.T) {
	f := newFsm()
	pushDangerousCommand(f)
	f.Handle(ExecuteCommand{})
	effects := f.Handle(ExecuteCommand{})

	if len(effects) != 1 {
		t.Fatalf("effects = %#v", effects)
	}
	exit, ok := effects[0].(ExitApp)
	if !ok || exit.Action != ExitExecute || exit.Command != "rm -rf /" {
		t.Fatalf("effect = %#v", effects[0])
	}
}

func TestConfirmationTimeoutClearsConfirmation(t *testing.T) {
	f := newFsm()
	pushDangerousCommand(f)
	f.Handle(ExecuteCommand{})
	timeoutID := f.State.Confirmation.TimeoutID
	f.Handle(ConfirmationTimeout{TimeoutID: timeoutID})

	requireIdle(t, f)
}

// --- Error / Retry ---

func TestStreamErrorGoesToErrorState(t *testing.T) {
	f := newFsm()
	f.Handle(UserSubmit{Message: "hello"})
	f.Handle(StreamStarted{})
	f.Handle(StreamError{Message: "network error"})

	if !f.State.IsError() || f.State.Err != "network error" {
		t.Fatalf("state = %+v", f.State)
	}
}

func TestStreamErrorResolvesInFlightTools(t *testing.T) {
	for name, tc := range map[string]struct {
		permission PermissionResponse
		aborts     bool
	}{
		"executing":           {ResponseAllowed, true},
		"awaiting permission": {ResponseAsk, false},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFsm()
			startReadTool(t, f)
			f.Handle(PermissionResolved{ToolID: "t1", Response: tc.permission})
			effects := f.Handle(StreamError{Message: "connection reset"})

			if !f.State.IsError() {
				t.Fatalf("state = %+v", f.State)
			}
			if hasEffect[AbortTool](effects) != tc.aborts {
				t.Fatalf("abort = %v, want %v: %#v", hasEffect[AbortTool](effects), tc.aborts, effects)
			}
			if len(f.Ctx.Tools.PendingIDs()) != 0 {
				t.Fatalf("pending = %v", f.Ctx.Tools.PendingIDs())
			}
			if result, ok := findToolResult(f.Ctx.Events, "t1"); !ok || !result.IsError {
				t.Fatalf("tool result = %+v, %v", result, ok)
			}

			effects = f.Handle(Retry{})
			start, ok := effects[0].(StartStream)
			if !ok {
				t.Fatalf("effects = %#v", effects)
			}
			encoded, _ := json.Marshal(start.Messages)
			if !strings.Contains(string(encoded), `"tool_use_id":"t1"`) {
				t.Fatalf("no tool_result for t1 in %s", encoded)
			}
		})
	}
}

func TestRetryAfterStreamErrorEndsTurnWithTheAnswer(t *testing.T) {
	f := newFsm()
	startReadTool(t, f)
	f.Handle(PermissionResolved{ToolID: "t1", Response: ResponseAllowed})
	f.Handle(StreamError{Message: "connection reset"})
	f.Handle(Retry{})
	f.Handle(StreamStarted{})
	f.Handle(StreamChunk{Text: "answer"})
	effects := f.Handle(StreamDone{})

	if !f.State.IsIdle() {
		t.Fatalf("state = %+v", f.State)
	}
	if hasEffect[StartStream](effects) {
		t.Fatalf("effects = %#v", effects)
	}
}

func TestStreamErrorAnswersUnfinishedServerToolCall(t *testing.T) {
	f := newFsm()
	f.Handle(UserSubmit{Message: "hello"})
	f.Handle(StreamStarted{})
	f.Handle(StreamToolCall{ID: "s1", Name: "web_search", Input: raw(`{"query":"atuin"}`)})
	f.Handle(StreamError{Message: "connection reset"})

	effects := f.Handle(Retry{})
	start, ok := effects[0].(StartStream)
	if !ok {
		t.Fatalf("effects = %#v", effects)
	}
	encoded, _ := json.Marshal(start.Messages)
	if !strings.Contains(string(encoded), `"tool_use_id":"s1"`) {
		t.Fatalf("no tool_result for s1 in %s", encoded)
	}
}

func TestRetryFromErrorStartsNewStream(t *testing.T) {
	f := newFsm()
	f.Handle(UserSubmit{Message: "hello"})
	f.Handle(StreamStarted{})
	f.Handle(StreamError{Message: "fail"})
	effects := f.Handle(Retry{})

	requireTurn(t, f, PhaseConnecting)
	if !hasEffect[StartStream](effects) {
		t.Fatalf("effects = %#v", effects)
	}
}

// --- Permission choices ---

func TestPermissionDenyCompletesTurnAndContinues(t *testing.T) {
	f := newFsm()
	startReadTool(t, f)
	f.Handle(StreamDone{})
	f.Handle(PermissionResolved{ToolID: "t1", Response: ResponseAsk})
	effects := f.Handle(PermissionUserChoice{ToolID: "t1", Choice: ChoiceDeny})

	requireTurn(t, f, PhaseConnecting)
	if !hasEffect[StartStream](effects) {
		t.Fatalf("effects = %#v", effects)
	}
	if result, ok := findToolResult(f.Ctx.Events, "t1"); !ok || !result.IsError {
		t.Fatalf("tool result = %+v, %v", result, ok)
	}
}

// --- Unknown and server tools ---

func TestUnknownToolCallGetsErrorResult(t *testing.T) {
	f := newFsm()
	f.Handle(UserSubmit{Message: "hello"})
	f.Handle(StreamStarted{})
	f.Handle(StreamToolCall{ID: "t1", Name: "execute_socket_command", Input: raw(`{"command":"ls"}`)})
	effects := f.Handle(StreamDone{})

	callFound, resultFound := false, false
	for _, event := range f.Ctx.Events {
		switch typed := event.(type) {
		case conversation.ToolCall:
			if typed.ID == "t1" && typed.Name == "execute_socket_command" {
				callFound = true
			}
		case conversation.ToolResult:
			if typed.ToolUseID == "t1" && typed.IsError {
				resultFound = true
			}
		}
	}
	if !callFound || !resultFound {
		t.Fatalf("call=%v result=%v events=%#v", callFound, resultFound, f.Ctx.Events)
	}
	if _, ok := f.Ctx.Tools.Get("t1"); ok {
		t.Fatal("unknown tool entered the lifecycle")
	}
	requireTurn(t, f, PhaseConnecting)
	if !hasEffect[StartStream](effects) {
		t.Fatalf("effects = %#v", effects)
	}
}

func TestUnknownToolAlongsideRealToolWaitsForBoth(t *testing.T) {
	f := newFsm()
	f.Handle(UserSubmit{Message: "hello"})
	f.Handle(StreamStarted{})
	f.Handle(StreamToolCall{ID: "t1", Name: "read_file", Input: raw(`{"file_path":"/tmp/test.txt"}`)})
	f.Handle(StreamToolCall{ID: "t2", Name: "execute_socket_command", Input: raw(`{"command":"ls"}`)})
	f.Handle(PermissionResolved{ToolID: "t1", Response: ResponseAllowed})
	f.Handle(StreamDone{})

	requireTurn(t, f, PhaseDone)
	effects := f.Handle(ToolExecutionDone{ToolID: "t1", Outcome: success("contents")})
	if !hasEffect[StartStream](effects) {
		t.Fatalf("effects = %#v", effects)
	}
}

func TestServerToolCallDoesNotContinueTurn(t *testing.T) {
	f := newFsm()
	f.Handle(UserSubmit{Message: "hello"})
	f.Handle(StreamStarted{})
	f.Handle(StreamToolCall{ID: "t1", Name: "web_search", Input: raw(`{"query":"atuin"}`)})
	f.Handle(StreamServerToolResult{ToolUseID: "t1", Content: "results"})
	f.Handle(StreamChunk{Text: "answer"})
	effects := f.Handle(StreamDone{})

	var results []conversation.ToolResult
	for _, event := range f.Ctx.Events {
		if result, ok := event.(conversation.ToolResult); ok {
			results = append(results, result)
		}
	}
	if len(results) != 1 || results[0].IsError {
		t.Fatalf("results = %#v", results)
	}
	if !f.State.IsIdle() {
		t.Fatalf("state = %+v", f.State)
	}
	if !hasEffect[TurnEnded](effects) || hasEffect[StartStream](effects) {
		t.Fatalf("effects = %#v", effects)
	}
}

func TestCancelAnswersUnfinishedServerToolCall(t *testing.T) {
	f := newFsm()
	f.Handle(UserSubmit{Message: "hello"})
	f.Handle(StreamStarted{})
	f.Handle(StreamToolCall{ID: "done", Name: "web_search", Input: raw(`{"query":"atuin"}`)})
	f.Handle(StreamServerToolResult{ToolUseID: "done", Content: "results"})
	f.Handle(StreamToolCall{ID: "inflight", Name: "web_scrape", Input: raw(`{"url":"https://atuin.sh"}`)})
	f.Handle(Cancel{})

	results := map[string][]string{}
	for _, event := range f.Ctx.Events {
		if result, ok := event.(conversation.ToolResult); ok {
			results[result.ToolUseID] = append(results[result.ToolUseID], result.Content)
		}
	}
	if len(results["done"]) != 1 || results["done"][0] != "results" {
		t.Fatalf("done = %v", results["done"])
	}
	if len(results["inflight"]) != 1 || results["inflight"][0] != ResultUserCancelled {
		t.Fatalf("inflight = %v", results["inflight"])
	}
	if !f.State.IsIdle() {
		t.Fatalf("state = %+v", f.State)
	}
}

// --- Shell execution timeouts ---

func TestShellToolSchedulesExecutionTimeout(t *testing.T) {
	f := newFsmWithShell()
	effects := startShellTool(t, f)

	if !hasEffect[ExecuteTool](effects) || !hasEffect[ScheduleTimeout](effects) {
		t.Fatalf("effects = %#v", effects)
	}
	if len(f.Ctx.ToolTimeoutIDs) == 0 {
		t.Fatal("no timeout mapping")
	}
}

func TestReadToolDoesNotScheduleTimeout(t *testing.T) {
	f := newFsm()
	startReadTool(t, f)
	effects := f.Handle(PermissionResolved{ToolID: "t1", Response: ResponseAllowed})

	if !hasEffect[ExecuteTool](effects) || hasEffect[ScheduleTimeout](effects) {
		t.Fatalf("effects = %#v", effects)
	}
	if len(f.Ctx.ToolTimeoutIDs) != 0 {
		t.Fatalf("timeout map = %v", f.Ctx.ToolTimeoutIDs)
	}
}

func TestToolCompletionClearsTimeoutMapping(t *testing.T) {
	f := newFsmWithShell()
	startShellTool(t, f)
	f.Handle(StreamDone{SessionID: "s1"})
	if len(f.Ctx.ToolTimeoutIDs) == 0 {
		t.Fatal("no timeout mapping before completion")
	}
	f.Handle(ToolExecutionDone{ToolID: "t1", Outcome: success("done")})

	if len(f.Ctx.ToolTimeoutIDs) != 0 {
		t.Fatalf("timeout map = %v", f.Ctx.ToolTimeoutIDs)
	}
}

func TestStaleTimeoutAfterNaturalCompletionIsIgnored(t *testing.T) {
	f := newFsmWithShell()
	startShellTool(t, f)
	f.Handle(StreamDone{SessionID: "s1"})
	f.Handle(ToolExecutionDone{ToolID: "t1", Outcome: success("done")})
	effects := f.Handle(ToolExecutionTimeout{TimeoutID: 0, ToolID: "t1"})

	if len(effects) != 0 {
		t.Fatalf("effects = %#v", effects)
	}
}

func TestTimeoutFiresBeforeCompletionEmitsAbort(t *testing.T) {
	f := newFsmWithShell()
	startShellTool(t, f)
	f.Handle(StreamDone{SessionID: "s1"})
	effects := f.Handle(ToolExecutionTimeout{TimeoutID: 0, ToolID: "t1"})

	if len(effects) != 1 || !hasEffect[AbortTool](effects) {
		t.Fatalf("effects = %#v", effects)
	}
	if len(f.Ctx.ToolTimeoutIDs) != 0 {
		t.Fatalf("timeout map = %v", f.Ctx.ToolTimeoutIDs)
	}
}

func TestTimeoutRespectsLLMSpecifiedDuration(t *testing.T) {
	f := newFsmWithShell()
	f.Handle(UserSubmit{Message: "run"})
	f.Handle(StreamStarted{})
	f.Handle(StreamToolCall{ID: "t1", Name: "execute_shell_command", Input: raw(`{"command":"cargo build","shell":"bash","timeout":120,"description":"build"}`)})
	effects := f.Handle(PermissionResolved{ToolID: "t1", Response: ResponseAllowed})

	var scheduled *ScheduleTimeout
	for _, effect := range effects {
		if timeout, ok := effect.(ScheduleTimeout); ok {
			scheduled = &timeout
		}
	}
	if scheduled == nil || scheduled.Duration != 120*time.Second {
		t.Fatalf("scheduled = %+v", scheduled)
	}
}

func TestCancelClearsTimeoutMappings(t *testing.T) {
	f := newFsmWithShell()
	startShellTool(t, f)
	if len(f.Ctx.ToolTimeoutIDs) == 0 {
		t.Fatal("no timeout mapping")
	}
	f.Handle(Cancel{})
	if len(f.Ctx.ToolTimeoutIDs) != 0 {
		t.Fatalf("timeout map = %v", f.Ctx.ToolTimeoutIDs)
	}
}

func TestInterruptPropagatesReasonToPreviewAndLLM(t *testing.T) {
	cases := map[string]struct {
		trigger       Event
		wantReason    InterruptReason
		wantMessage   string
		absentMessage string
	}{
		"timeout": {
			trigger:       ToolExecutionTimeout{TimeoutID: 0, ToolID: "t1"},
			wantReason:    InterruptReason{Kind: InterruptTimeout, TimeoutSeconds: 60},
			wantMessage:   "[Timed out after 60s]",
			absentMessage: "[Interrupted by user]",
		},
		"user interrupt": {
			trigger:     InterruptTools{},
			wantReason:  InterruptReason{Kind: InterruptUser},
			wantMessage: "[Interrupted by user]",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			f := newFsmWithShell()
			startShellTool(t, f)
			f.Handle(StreamDone{SessionID: "s1"})
			f.Handle(tc.trigger)

			f.Handle(ToolExecutionDone{
				ToolID:  "t1",
				Outcome: fakeOutcome{content: "partial output", interrupted: true},
				Preview: &Preview{Shell: &ShellPreview{Lines: []string{"partial output"}}},
			})

			tracked, _ := f.Ctx.Tools.Get("t1")
			if tracked.Preview == nil || tracked.Preview.Shell == nil || tracked.Preview.Shell.Interrupted == nil {
				t.Fatalf("preview = %+v", tracked.Preview)
			}
			if *tracked.Preview.Shell.Interrupted != tc.wantReason {
				t.Fatalf("reason = %+v, want %+v", *tracked.Preview.Shell.Interrupted, tc.wantReason)
			}
			result, ok := findToolResult(f.Ctx.Events, "t1")
			if !ok || !strings.Contains(result.Content, tc.wantMessage) {
				t.Fatalf("result = %q, want it to contain %q", result.Content, tc.wantMessage)
			}
			if tc.absentMessage != "" && strings.Contains(result.Content, tc.absentMessage) {
				t.Fatalf("result = %q must not contain %q", result.Content, tc.absentMessage)
			}
		})
	}
}

func TestUserInterruptClearsTimeoutMappingsForAbortedTools(t *testing.T) {
	f := newFsmWithShell()
	startShellTool(t, f)
	if len(f.Ctx.ToolTimeoutIDs) == 0 {
		t.Fatal("no timeout mapping")
	}
	f.Handle(InterruptTools{})
	if len(f.Ctx.ToolTimeoutIDs) != 0 {
		t.Fatalf("timeout map = %v", f.Ctx.ToolTimeoutIDs)
	}
}

// --- Model picker ---

func equalModels(a, b *wire.ModelList) bool { return reflect.DeepEqual(a, b) }

func modelList() *wire.ModelList {
	return &wire.ModelList{
		Default: "fast",
		Models: []wire.ModelInfo{
			{Alias: "fast", Name: "Comet", Description: "Fastest model"},
			{Alias: "deep", Name: "Constellation", Description: "Deeper reasoning"},
		},
	}
}

func TestOpenModelPickerFetchesWhenUncached(t *testing.T) {
	f := newFsm()
	effects := f.Handle(OpenModelPicker{})

	if f.Ctx.ModelPicker == nil || !f.Ctx.ModelPicker.Loading {
		t.Fatalf("picker = %+v", f.Ctx.ModelPicker)
	}
	if len(effects) != 1 || !hasEffect[FetchModels](effects) {
		t.Fatalf("effects = %#v", effects)
	}
}

func TestOpenModelPickerReusesCacheWithoutFetching(t *testing.T) {
	f := newFsm()
	f.Ctx.ModelsCache = modelList()
	effects := f.Handle(OpenModelPicker{})

	if f.Ctx.ModelPicker == nil || f.Ctx.ModelPicker.Loading || !equalModels(f.Ctx.ModelPicker.List, modelList()) {
		t.Fatalf("picker = %+v", f.Ctx.ModelPicker)
	}
	if len(effects) != 0 {
		t.Fatalf("effects = %#v", effects)
	}
}

func TestModelListLoadedPopulatesPickerAndCache(t *testing.T) {
	f := newFsm()
	f.Handle(OpenModelPicker{})
	effects := f.Handle(ModelListLoaded{List: modelList()})

	if !equalModels(f.Ctx.ModelsCache, modelList()) || f.Ctx.ModelPicker == nil || f.Ctx.ModelPicker.Loading {
		t.Fatalf("cache = %+v picker = %+v", f.Ctx.ModelsCache, f.Ctx.ModelPicker)
	}
	if len(effects) != 0 {
		t.Fatalf("effects = %#v", effects)
	}
}

func TestModelListLoadedAfterDismissalCachesButKeepsPickerClosed(t *testing.T) {
	f := newFsm()
	f.Handle(OpenModelPicker{})
	f.Handle(Cancel{})
	f.Handle(ModelListLoaded{List: modelList()})

	if !equalModels(f.Ctx.ModelsCache, modelList()) || f.Ctx.ModelPicker != nil {
		t.Fatalf("cache = %+v picker = %+v", f.Ctx.ModelsCache, f.Ctx.ModelPicker)
	}
}

func TestModelListLoadFailureClosesPickerWithMessage(t *testing.T) {
	f := newFsm()
	f.Handle(OpenModelPicker{})
	f.Handle(ModelListLoaded{Err: "boom"})

	if f.Ctx.ModelPicker != nil || f.Ctx.ModelsCache != nil {
		t.Fatalf("picker = %+v cache = %+v", f.Ctx.ModelPicker, f.Ctx.ModelsCache)
	}
	found := false
	for _, event := range f.Ctx.Events {
		if out, ok := event.(conversation.OutOfBandOutput); ok && strings.Contains(out.Content, "boom") {
			found = true
		}
	}
	if !found {
		t.Fatalf("events = %#v", f.Ctx.Events)
	}
}

func TestModelSelectedSetsModelAndPersists(t *testing.T) {
	f := newFsm()
	f.Handle(OpenModelPicker{})
	f.Handle(ModelListLoaded{List: modelList()})
	effects := f.Handle(ModelSelected{Alias: "deep"})

	if f.Ctx.Model == nil || *f.Ctx.Model != "deep" || f.Ctx.ModelPicker != nil {
		t.Fatalf("model = %v picker = %+v", f.Ctx.Model, f.Ctx.ModelPicker)
	}
	if len(effects) != 1 || !hasEffect[SaveModelSelection](effects) {
		t.Fatalf("effects = %#v", effects)
	}
	found := false
	for _, event := range f.Ctx.Events {
		if out, ok := event.(conversation.OutOfBandOutput); ok && strings.Contains(out.Content, "Constellation") {
			found = true
		}
	}
	if !found {
		t.Fatalf("events = %#v", f.Ctx.Events)
	}
}

func TestCancelClosesPickerInsteadOfExiting(t *testing.T) {
	f := newFsm()
	f.Handle(OpenModelPicker{})
	effects := f.Handle(Cancel{})

	if f.Ctx.ModelPicker != nil || len(effects) != 0 {
		t.Fatalf("picker = %+v effects = %#v", f.Ctx.ModelPicker, effects)
	}

	effects = f.Handle(Cancel{})
	if len(effects) != 1 {
		t.Fatalf("effects = %#v", effects)
	}
	if exit, ok := effects[0].(ExitApp); !ok || exit.Action != ExitCancel {
		t.Fatalf("effect = %#v", effects[0])
	}
}

func TestUserSubmitDismissesLoadingPicker(t *testing.T) {
	f := newFsm()
	f.Handle(OpenModelPicker{})
	f.Handle(UserSubmit{Message: "hello"})

	if f.Ctx.ModelPicker != nil {
		t.Fatalf("picker = %+v", f.Ctx.ModelPicker)
	}
}

func TestSelectedModelSurvivesNewSession(t *testing.T) {
	f := newFsm()
	f.Ctx.ModelsCache = modelList()
	f.Handle(OpenModelPicker{})
	f.Handle(ModelSelected{Alias: "deep"})
	f.Handle(NewSession{})

	if f.Ctx.Model == nil || *f.Ctx.Model != "deep" || !equalModels(f.Ctx.ModelsCache, modelList()) {
		t.Fatalf("model = %v cache = %+v", f.Ctx.Model, f.Ctx.ModelsCache)
	}
}

// TestModelPickerWorksAfterAStreamError: a failed turn must not lock the user
// out of switching models - /model opens and selects from the Error state, and
// a retry then uses the new model.
func TestModelPickerWorksAfterAStreamError(t *testing.T) {
	f := newFsm()
	f.Handle(UserSubmit{Message: "hello"})
	f.Handle(StreamStarted{})
	f.Handle(StreamError{Message: "the model is broken"})
	if !f.State.IsError() {
		t.Fatalf("state = %+v, want Error", f.State)
	}

	effects := f.Handle(OpenModelPicker{})
	if f.Ctx.ModelPicker == nil || !f.Ctx.ModelPicker.Loading {
		t.Fatalf("picker = %+v", f.Ctx.ModelPicker)
	}
	if !hasEffect[FetchModels](effects) {
		t.Fatalf("effects = %#v", effects)
	}

	f.Handle(ModelListLoaded{List: modelList()})
	f.Handle(ModelSelected{Alias: "deep"})

	if f.Ctx.Model == nil || *f.Ctx.Model != "deep" {
		t.Fatalf("model = %v", f.Ctx.Model)
	}
	if f.Ctx.ModelPicker != nil {
		t.Fatalf("picker stayed open: %+v", f.Ctx.ModelPicker)
	}
	// The error state survives so the user can retry with the new model.
	if !f.State.IsError() {
		t.Fatalf("state = %+v", f.State)
	}
}
