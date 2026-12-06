// Package loop ports the chat turn loop as a pure state machine.
//
// Step consumes one typed event from the driver and returns the new state plus
// a Dispatch: the fire-and-forget sends to perform, and either the single
// effect that yields the next event (AwaitEvent), a wait for external input
// (AwaitInput), or the turn's terminal outcome (Terminal). The FSM performs no
// I/O: streaming, tool execution, persistence, and the LLM call itself live in
// the driver (internal/engine/driver), which decodes their outcomes back into
// events.
//
// Splitting the sends from the one thing that ends the batch keeps the driver's
// loop total: every transition resolves to exactly one trigger-or-outcome.
//
// Multi-turn agent flow: the loop continues until the LLM completes its turn
// (suggest_command or a plain text response), pauses for client tool
// execution, the iteration cap is reached, the budget check refuses the next
// call, or the client disconnects.
//
// It mirrors src/atuin_ai_core/engine/loop.gleam @ v0.4.0.
//
// # Recorder seam (blueprint 3.11)
//
// The driver records one frame per dispatch command, including commands muted
// by a disconnect (marked delivered=false). Step returns the dispatch already
// muted; a driver that needs the unmuted command list calls Transition and
// then MuteSendsWhenDisconnected itself. Host-facing commands (EmitTrace,
// WarnNoUsageData) survive muting; a wire-facing command is delivered exactly
// when the new state reports ClientConnected.
package loop

import (
	"github.com/amurru/goatuin/internal/domain/usage"
	"github.com/amurru/goatuin/internal/engine/stream"
	"github.com/amurru/goatuin/internal/engine/turn"
)

// MaxToolIterations is the cap on LLM calls in one turn (iteration 0 counts as
// the first call; the loop stops when the next iteration would reach 50).
const MaxToolIterations = 50

// Role is the role of an inherited transcript entry. Only the role is needed
// here: the loop counts user turns, and the driver owns the content.
type Role int

const (
	User Role = iota
	Assistant
	OtherRole
)

// LoopMessage is one entry in the loop's conversation. Client-transcript
// entries stay opaque (the driver re-encodes them from its own typed
// originals); messages appended by the loop are fully typed.
type LoopMessage interface {
	isLoopMessage()
}

// Inherited is a message from the client transcript.
type Inherited struct {
	Role Role
}

func (Inherited) isLoopMessage() {}

// AssistantToolUse is assistant output appended after a tool-bearing response.
type AssistantToolUse struct {
	Text      string
	ToolCalls []turn.ToolCall
}

func (AssistantToolUse) isLoopMessage() {}

// ToolResultMessage feeds an executed tool's output back to the model.
type ToolResultMessage struct {
	ToolCallID string
	Content    string
}

func (ToolResultMessage) isLoopMessage() {}

// Event is an event the driver feeds into the loop.
type Event interface {
	isEvent()
}

// FromStream is a provider stream event. ElapsedMS is driver-stamped time since
// the LLM call started (the loop is pure and has no clock); it becomes the
// call's duration when the event is terminal.
type FromStream struct {
	Event     stream.StreamEvent
	ElapsedMS int
}

func (FromStream) isEvent() {}

// ToolCompleted reports that one server tool finished executing. The iteration
// continues once the stream has resolved and every requested tool has
// completed.
type ToolCompleted struct {
	Result     turn.ToolResult
	DurationMS int
}

func (ToolCompleted) isEvent() {}

// ClientDisconnected reports that a conn-level send failed: the client is
// gone. A dumb transport fact, delivered as soon as the driver notices; what it
// means is decided here, per phase: mid-stream the loop keeps consuming (so
// usage accrues and bills) while muting all client sends, then cancels when the
// stream resolves; at any other point it cancels immediately.
type ClientDisconnected struct{}

func (ClientDisconnected) isEvent() {}

// BudgetExhausted reports that the host's budget check refused the next LLM
// call. Detail names the tripped limit for the operator record; the client
// message stays generic.
type BudgetExhausted struct {
	Detail string
}

func (BudgetExhausted) isEvent() {}

// Command is a fire-and-forget effect: the driver performs it in order and it
// never produces an event. A disconnected client makes wire-facing commands
// no-op; host-facing commands still run.
type Command interface {
	isCommand()
}

// SendTextDelta streams a text delta to the client.
type SendTextDelta struct {
	Text string
}

func (SendTextDelta) isCommand() {}

// SendReasoningDelta forwards a reasoning delta (no wire event exists; the
// driver drops it).
type SendReasoningDelta struct {
	Text string
}

func (SendReasoningDelta) isCommand() {}

// SendToolCallStarted announces a tool call whose arguments are still
// streaming (no wire event exists; the driver drops it).
type SendToolCallStarted struct {
	ID   string
	Name string
}

func (SendToolCallStarted) isCommand() {}

// SendToolCalls sends completed tool calls to the client for execution.
type SendToolCalls struct {
	Calls []turn.ToolCall
}

func (SendToolCalls) isCommand() {}

// SendToolResults sends executed server-tool results to the client.
type SendToolResults struct {
	Results []turn.ToolResult
}

func (SendToolResults) isCommand() {}

// SendStatus sends a status event to the client.
type SendStatus struct {
	Status Status
}

func (SendStatus) isCommand() {}

// SendDone sends the terminal done event with the turn's accumulated usage.
type SendDone struct {
	Usage usage.Usage
}

func (SendDone) isCommand() {}

// SendError sends the terminal error event.
type SendError struct {
	Message string
	Code    string
}

func (SendError) isCommand() {}

// WarnNoUsageData records that the provider reported no usage data (recorded
// as free).
type WarnNoUsageData struct{}

func (WarnNoUsageData) isCommand() {}

// EmitTrace records a trace event for the turn log.
type EmitTrace struct {
	Event TraceEvent
}

func (EmitTrace) isCommand() {}

// Trigger is the single effect that produces the loop's next event. Executing
// it is what advances the turn; the driver decodes its outcome back into an
// Event.
type Trigger interface {
	isTrigger()
}

// CallLlm emits the llm_request trace for this iteration, sends status
// thinking, then calls the LLM. It yields FromStream events as the stream runs.
type CallLlm struct {
	Conversation []LoopMessage
	Iteration    int
}

func (CallLlm) isTrigger() {}

// ExecuteServerTools executes these server-side tools in parallel. It yields
// one ToolCompleted per call.
type ExecuteServerTools struct {
	Calls []turn.ToolCall
}

func (ExecuteServerTools) isTrigger() {}

// Dispatch is what Step hands back: the sends to perform, then either start an
// effect, wait for the next externally-fed stream event, or terminate the turn.
type Dispatch interface {
	isDispatch()
}

// AwaitEvent carries the sends and the single effect to start.
type AwaitEvent struct {
	Sends   []Command
	Trigger Trigger
}

func (AwaitEvent) isDispatch() {}

// AwaitInput carries the sends and waits for the driver's next event.
type AwaitInput struct {
	Sends []Command
}

func (AwaitInput) isDispatch() {}

// Terminal carries the final sends and the turn's outcome.
type Terminal struct {
	Sends   []Command
	Outcome Outcome
}

func (Terminal) isDispatch() {}

// Status is a client-visible processing state.
type Status int

const (
	Thinking Status = iota
	Searching
	WaitingForTools
)

// String returns the wire name of the status.
func (s Status) String() string {
	switch s {
	case Thinking:
		return "thinking"
	case Searching:
		return "searching"
	case WaitingForTools:
		return "waiting_for_tools"
	default:
		return "unknown"
	}
}

// TraceEvent carries what the loop knows; the driver fills in request-stable
// context (model, prompts, tool list) when persisting. EventOrder follows the
// iteration*3+{1,2,3} convention the admin trace UI sorts by.
type TraceEvent interface {
	isTraceEvent()
}

// LlmRequested marks the start of an LLM call. The driver renders the
// conversation and adds the request-stable payload (model, prompts, tool list).
type LlmRequested struct {
	Iteration    int
	EventOrder   int
	Conversation []LoopMessage
}

func (LlmRequested) isTraceEvent() {}

// LlmResponded records a completed LLM call.
type LlmResponded struct {
	Iteration  int
	EventOrder int
	Text       string
	ToolCalls  []turn.ToolCall
	Usage      usage.Usage
	DurationMS int
}

func (LlmResponded) isTraceEvent() {}

// ToolExecuted records one executed server tool.
type ToolExecuted struct {
	Iteration  int
	EventOrder int
	Result     turn.ToolResult
	Input      any
	DurationMS int
}

func (ToolExecuted) isTraceEvent() {}

// Outcome is the terminal result of a turn.
type Outcome interface {
	isOutcome()
}

// Success means the turn completed. The summary is always present: text-only
// turns carry a turn-count-only summary, matching historical behavior.
type Success struct {
	Usage   usage.Usage
	Summary turn.SessionSummary
}

func (Success) isOutcome() {}

// PausedForClientTools means the turn paused for client tool execution; the
// client will continue the session with a new request.
type PausedForClientTools struct {
	Usage usage.Usage
}

func (PausedForClientTools) isOutcome() {}

// Failed means the turn ended in a provider or transport failure.
type Failed struct {
	ErrorType   string
	ErrorDetail *string
	Usage       usage.Usage
}

func (Failed) isOutcome() {}

// Cancelled means the client disconnected; the turn stopped after the
// in-flight generation. Billed for the usage that accrued, like Success.
type Cancelled struct {
	Usage   usage.Usage
	Summary turn.SessionSummary
}

func (Cancelled) isOutcome() {}

// CreditExhausted means the budget check refused the next LLM call. Not a
// Failed: completed generations are real, chargeable work, and failures record
// as success:false, which the limit sums exclude. Billed like Success; Detail
// names the tripped limit for the operator record.
type CreditExhausted struct {
	Usage  usage.Usage
	Detail string
}

func (CreditExhausted) isOutcome() {}

// IterationsExhausted means the iteration cap stopped the turn. Billed like
// Success, for the same reason as CreditExhausted: recording the cap as a
// failure would make every capped turn free.
type IterationsExhausted struct {
	Usage usage.Usage
}

func (IterationsExhausted) isOutcome() {}

// Responses is the accumulated model output across loop iterations, for
// analytics.
type Responses struct {
	Text      []string
	ToolCalls []turn.SummarizedToolCall
}

// StreamPhase is the current iteration's generation lifecycle. A disconnect
// during Streaming drains rather than cancels (usage must bill); during
// Connecting nothing has been spent yet, so the turn can stop cold.
type StreamPhase int

const (
	// Connecting means an LLM call has been requested; no stream events have
	// arrived yet.
	Connecting StreamPhase = iota
	// Streaming means stream events are arriving.
	Streaming
	// StreamResolved means the stream finished cleanly.
	StreamResolved
	// StreamErrored means the stream failed.
	StreamErrored
)

// ToolExec is one requested server tool's lifecycle within the current
// iteration.
type ToolExec struct {
	Call     turn.ToolCall
	Progress ToolProgress
}

// ToolProgress is where one server tool stands.
type ToolProgress interface {
	isToolProgress()
}

// Executing means the tool is still running.
type Executing struct{}

func (Executing) isToolProgress() {}

// Resolved means the tool finished with this result.
type Resolved struct {
	Result turn.ToolResult
}

func (Resolved) isToolProgress() {}

// TurnStatus is whether the turn is still running or has finished.
type TurnStatus interface {
	isTurnStatus()
}

// Active means the turn is still running.
type Active struct{}

func (Active) isTurnStatus() {}

// Finished means the turn has terminated with an outcome.
type Finished struct {
	Outcome Outcome
}

func (Finished) isTurnStatus() {}

// State is the loop's complete state.
type State struct {
	// Stream is the in-flight generation, independent of tool execution.
	Stream StreamPhase
	// Tools are this iteration's server tools, in call order. The iteration
	// completes when the stream has resolved AND every entry is resolved - a
	// predicate over the lifecycles, not a linear phase.
	Tools []ToolExec
	// PendingClientTools are client tools from the current generation, handed
	// off when the iteration completes.
	PendingClientTools []turn.ToolCall
	// AssistantText is the current generation's answer text, recorded with the
	// tool exchange when the iteration continues.
	AssistantText string
	Conversation  []LoopMessage
	// AccumulatedUsage is the turn's usage so far.
	AccumulatedUsage usage.Usage
	Iteration        int
	SessionID        string
	Responses        Responses
	// ClientConnected is transport liveness. Once false, client-facing sends
	// are muted (the socket is gone) while the loop keeps accruing usage and
	// traces.
	ClientConnected bool
	Status          TurnStatus
	// IsServerTool reports which tool calls this server executes itself, from
	// the instance's registrations.
	IsServerTool func(string) bool
}

// Start starts a turn: it asks the driver to make the first LLM call.
func Start(
	sessionID string,
	conversation []LoopMessage,
	isServerTool func(string) bool,
) (State, Dispatch) {
	state := State{
		Stream:             Connecting,
		Tools:              []ToolExec{},
		PendingClientTools: []turn.ToolCall{},
		AssistantText:      "",
		Conversation:       conversation,
		AccumulatedUsage:   usage.Zero(),
		Iteration:          0,
		SessionID:          sessionID,
		Responses:          Responses{Text: []string{}, ToolCalls: []turn.SummarizedToolCall{}},
		ClientConnected:    true,
		Status:             Active{},
		IsServerTool:       isServerTool,
	}
	return state, callLlmDispatch(state)
}

// callLlmDispatch announces every LLM call the same way: the llm_request trace
// and the thinking status precede the trigger.
func callLlmDispatch(state State) Dispatch {
	return AwaitEvent{
		Sends: []Command{
			EmitTrace{Event: LlmRequested{
				Iteration:    state.Iteration,
				EventOrder:   state.Iteration*3 + 1,
				Conversation: state.Conversation,
			}},
			SendStatus{Status: Thinking},
		},
		Trigger: CallLlm{Conversation: state.Conversation, Iteration: state.Iteration},
	}
}

// Step consumes one event and returns the new state plus the dispatch to
// perform, with wire-facing sends muted once the client is gone.
func Step(state State, event Event) (State, Dispatch) {
	state, dispatch := Transition(state, event)
	return state, MuteSendsWhenDisconnected(state, dispatch)
}

// Transition is Step without the disconnect mute: it returns every command the
// loop issued, including the ones that MuteSendsWhenDisconnected will drop. A
// driver that records per-command frames (blueprint 3.11) calls Transition,
// records each command, then applies MuteSendsWhenDisconnected before
// executing the sends.
func Transition(state State, event Event) (State, Dispatch) {
	if finished, ok := state.Status.(Finished); ok {
		// Late events after termination change nothing; restate the outcome.
		return state, Terminal{Sends: []Command{}, Outcome: finished.Outcome}
	}
	return handleActive(state, event)
}

func handleActive(state State, event Event) (State, Dispatch) {
	switch e := event.(type) {
	case ClientDisconnected:
		// Mid-stream disconnect: keep consuming the stream (usage accrues and
		// bills) with sends muted; the cancel happens when the stream
		// resolves. Anywhere else - before the call has produced anything, or
		// while tools run after it - cancel immediately so no new work starts
		// for a client that is gone.
		if state.Stream == Streaming {
			state.ClientConnected = false
			return state, AwaitInput{Sends: []Command{}}
		}
		state.ClientConnected = false
		return terminateCancelled(state)

	case FromStream:
		if state.Stream == Connecting || state.Stream == Streaming {
			state.Stream = Streaming
			return handleStreamEvent(state, e.Event, e.ElapsedMS)
		}
		// A lifecycle/event mismatch cannot occur with the current driver; each
		// effect only ever yields the event it produces. Finish cleanly rather
		// than loop, as a defensive backstop.
		return completeTurn(state, nil)

	case ToolCompleted:
		return handleToolCompleted(state, e.Result, e.DurationMS)

	case BudgetExhausted:
		// The driver checks the budget instead of starting a follow-up LLM
		// call, so this arrives with nothing in flight.
		return finish(
			state,
			[]Command{SendError{Message: "Usage limit exceeded", Code: "usage_limit_exceeded"}},
			CreditExhausted{Usage: state.AccumulatedUsage, Detail: e.Detail},
		)

	default:
		return completeTurn(state, nil)
	}
}

// handleStreamEvent forwards deltas to the client and otherwise waits: the
// provider FSM owns accumulation, so the loop only acts when the stream
// resolves.
func handleStreamEvent(state State, event stream.StreamEvent, elapsedMS int) (State, Dispatch) {
	switch e := event.(type) {
	case stream.TextDelta:
		return continueStreaming(state, []Command{SendTextDelta{Text: string(e)}})

	case stream.ReasoningDelta:
		return continueStreaming(state, []Command{SendReasoningDelta{Text: string(e)}})

	case stream.ToolCallStarted:
		return continueStreaming(state, []Command{SendToolCallStarted{ID: e.ID, Name: e.Name}})

	case stream.ToolCallInputDelta:
		return continueStreaming(state, nil)

	case stream.ToolCallFinished:
		return continueStreaming(state, nil)

	case stream.UsageReported:
		// Interim usage: the loop waits for the terminal stream event before
		// billing or recording.
		return continueStreaming(state, nil)

	case stream.StreamFinished:
		return handleLlmResponse(state, e.Response, e.Usage, e.NoUsageData, elapsedMS)

	case stream.StreamFailedEvent:
		return fail(state, e.Error, e.PartialUsage)

	default:
		return continueStreaming(state, nil)
	}
}

func continueStreaming(state State, sends []Command) (State, Dispatch) {
	if sends == nil {
		sends = []Command{}
	}
	return state, AwaitInput{Sends: sends}
}

func fail(state State, err stream.ProviderError, partialUsage *usage.Usage) (State, Dispatch) {
	message, code, errorType := describeError(err)
	total := state.AccumulatedUsage
	if partialUsage != nil {
		total = usage.Aggregate(total, *partialUsage)
	}

	state.Stream = StreamErrored
	var detail *string
	if recorded, ok := stream.Detail(err); ok {
		detail = &recorded
	}
	return finish(
		state,
		[]Command{SendError{Message: message, Code: code}},
		Failed{ErrorType: errorType, ErrorDetail: detail, Usage: total},
	)
}

// finish terminates the turn: the outcome is recorded in state (the driver's
// completion predicate) and returned as the Terminal dispatch.
func finish(state State, sends []Command, outcome Outcome) (State, Dispatch) {
	state.Status = Finished{Outcome: outcome}
	if sends == nil {
		sends = []Command{}
	}
	return state, Terminal{Sends: sends, Outcome: outcome}
}

func handleLlmResponse(
	state State,
	response turn.LlmResponse,
	callUsage usage.Usage,
	noUsageData bool,
	durationMS int,
) (State, Dispatch) {
	state.Stream = StreamResolved
	state.AccumulatedUsage = usage.Aggregate(state.AccumulatedUsage, callUsage)
	state.Responses = accumulateResponses(state.Responses, response)

	warn := []Command{}
	if noUsageData {
		warn = []Command{WarnNoUsageData{}}
	}

	trace := EmitTrace{Event: LlmResponded{
		Iteration:  state.Iteration,
		EventOrder: state.Iteration*3 + 2,
		Text:       response.Text,
		ToolCalls:  response.ToolCalls,
		Usage:      callUsage,
		DurationMS: durationMS,
	}}

	if !state.ClientConnected {
		// The client disconnected mid-stream: the generation was drained for
		// billing; now that it has resolved, cancel instead of continuing.
		state, dispatch := terminateCancelled(state)
		return state, prependSends(append(warn, trace), dispatch)
	}

	var dispatch Dispatch
	switch classified := turn.Classify(response, state.IsServerTool).(type) {
	case turn.EmptyResponse:
		state, dispatch = advanceIteration(state)

	case turn.TextOnly:
		state, dispatch = completeTurn(state, nil)

	case turn.FinalSuggest:
		state, dispatch = completeTurn(state, response.ToolCalls)
		dispatch = prependSends(
			[]Command{SendToolCalls{Calls: response.ToolCalls}},
			dispatch,
		)

	case turn.NeedsClientTools:
		if len(classified.Server) == 0 {
			state, dispatch = pauseForClient(state, classified.Client)
		} else {
			state, dispatch = startServerTools(
				state, classified.Server, classified.Client, response.Text,
			)
		}

	case turn.ServerToolsOnly:
		state, dispatch = startServerTools(state, classified.Server, nil, response.Text)

	default:
		state, dispatch = completeTurn(state, nil)
	}

	return state, prependSends(append(warn, trace), dispatch)
}

func startServerTools(
	state State,
	server []turn.ToolCall,
	client []turn.ToolCall,
	assistantText string,
) (State, Dispatch) {
	tools := make([]ToolExec, len(server))
	for i, call := range server {
		tools[i] = ToolExec{Call: call, Progress: Executing{}}
	}

	state.Tools = tools
	state.PendingClientTools = client
	state.AssistantText = assistantText

	return state, AwaitEvent{
		Sends: []Command{
			SendToolCalls{Calls: server},
			SendStatus{Status: Searching},
		},
		Trigger: ExecuteServerTools{Calls: server},
	}
}

// handleToolCompleted resolves one tool, emits its trace and result send, and -
// once the completion predicate holds (stream resolved, every tool resolved) -
// records the exchange and either continues the loop or hands off to the
// client's tools.
func handleToolCompleted(
	state State,
	result turn.ToolResult,
	durationMS int,
) (State, Dispatch) {
	tools, call, ok := resolveTool(state.Tools, result)
	if !ok {
		// Unknown or already-resolved id: nothing to act on. A duplicate
		// delivery under a concurrent driver must not wedge or double-record
		// the turn.
		return state, AwaitInput{Sends: []Command{}}
	}
	state.Tools = tools

	sends := []Command{
		EmitTrace{Event: ToolExecuted{
			Iteration:  state.Iteration,
			EventOrder: state.Iteration*3 + 3,
			Result:     result,
			Input:      call.Input,
			DurationMS: durationMS,
		}},
		SendToolResults{Results: []turn.ToolResult{result}},
	}

	state, dispatch := checkIterationComplete(state)
	return state, prependSends(sends, dispatch)
}

func resolveTool(
	tools []ToolExec,
	result turn.ToolResult,
) ([]ToolExec, turn.ToolCall, bool) {
	var matched turn.ToolCall
	found := false
	for _, exec := range tools {
		if exec.Call.ID != result.ID {
			continue
		}
		if _, executing := exec.Progress.(Executing); !executing {
			continue
		}
		matched = exec.Call
		found = true
		break
	}
	if !found {
		return tools, turn.ToolCall{}, false
	}

	updated := make([]ToolExec, len(tools))
	for i, exec := range tools {
		if exec.Call.ID == result.ID {
			updated[i] = ToolExec{Call: exec.Call, Progress: Resolved{Result: result}}
		} else {
			updated[i] = exec
		}
	}
	return updated, matched, true
}

// checkIterationComplete reports whether the generation has resolved AND every
// requested server tool has resolved. On completion the tool exchange is
// recorded in the conversation, and the turn either loops (another LLM call) or
// pauses for the client's tools.
func checkIterationComplete(state State) (State, Dispatch) {
	allResolved := true
	for _, exec := range state.Tools {
		if _, executing := exec.Progress.(Executing); executing {
			allResolved = false
			break
		}
	}

	if state.Stream != StreamResolved || !allResolved {
		return state, AwaitInput{Sends: []Command{}}
	}

	calls := make([]turn.ToolCall, len(state.Tools))
	for i, exec := range state.Tools {
		calls[i] = exec.Call
	}

	results := make([]turn.ToolResult, 0, len(state.Tools))
	for _, exec := range state.Tools {
		if resolved, ok := exec.Progress.(Resolved); ok {
			results = append(results, resolved.Result)
		}
	}

	state.Conversation = appendToolExchange(
		state,
		state.AssistantText,
		calls,
		results,
	)

	if len(state.PendingClientTools) == 0 {
		return advanceIteration(state)
	}
	return pauseForClient(state, state.PendingClientTools)
}

func completeTurn(state State, finalCalls []turn.ToolCall) (State, Dispatch) {
	summary := turn.BuildSessionSummary(
		finalCalls,
		countUserMessages(state.Conversation),
	)
	return finish(
		state,
		[]Command{SendDone{Usage: state.AccumulatedUsage}},
		Success{Usage: state.AccumulatedUsage, Summary: summary},
	)
}

// terminateCancelled bills the accumulated usage and stops. No sends - the
// socket is gone, so SendDone would only no-op anyway.
func terminateCancelled(state State) (State, Dispatch) {
	summary := turn.BuildSessionSummary(nil, countUserMessages(state.Conversation))
	return finish(
		state,
		[]Command{},
		Cancelled{Usage: state.AccumulatedUsage, Summary: summary},
	)
}

func pauseForClient(state State, client []turn.ToolCall) (State, Dispatch) {
	return finish(
		state,
		[]Command{
			SendToolCalls{Calls: client},
			SendStatus{Status: WaitingForTools},
			SendDone{Usage: state.AccumulatedUsage},
		},
		PausedForClientTools{Usage: state.AccumulatedUsage},
	)
}

func advanceIteration(state State) (State, Dispatch) {
	next := state.Iteration + 1
	if next >= MaxToolIterations {
		return finish(
			state,
			[]Command{SendError{
				Message: "Max tool execution limit reached",
				Code:    "generation_failed",
			}},
			IterationsExhausted{Usage: state.AccumulatedUsage},
		)
	}

	state.Iteration = next
	state.Stream = Connecting
	state.Tools = []ToolExec{}
	state.PendingClientTools = []turn.ToolCall{}
	state.AssistantText = ""
	return state, callLlmDispatch(state)
}

// MuteSendsWhenDisconnected drops conn-facing commands at the source once the
// client is gone - the socket is dead - while host-facing ones (traces,
// warnings) still run, so a cancelled turn is fully recorded.
func MuteSendsWhenDisconnected(state State, dispatch Dispatch) Dispatch {
	if state.ClientConnected {
		return dispatch
	}
	switch d := dispatch.(type) {
	case AwaitEvent:
		return AwaitEvent{Sends: hostCommands(d.Sends), Trigger: d.Trigger}
	case AwaitInput:
		return AwaitInput{Sends: hostCommands(d.Sends)}
	case Terminal:
		return Terminal{Sends: hostCommands(d.Sends), Outcome: d.Outcome}
	default:
		return dispatch
	}
}

func hostCommands(sends []Command) []Command {
	kept := make([]Command, 0, len(sends))
	for _, command := range sends {
		switch command.(type) {
		case EmitTrace, WarnNoUsageData:
			kept = append(kept, command)
		}
	}
	return kept
}

// prependSends prepends fire-and-forget sends ahead of whatever the dispatch
// already carries, preserving its trigger/outcome.
func prependSends(extra []Command, dispatch Dispatch) Dispatch {
	switch d := dispatch.(type) {
	case AwaitEvent:
		d.Sends = append(append([]Command{}, extra...), d.Sends...)
		return d
	case AwaitInput:
		d.Sends = append(append([]Command{}, extra...), d.Sends...)
		return d
	case Terminal:
		d.Sends = append(append([]Command{}, extra...), d.Sends...)
		return d
	default:
		return dispatch
	}
}

// appendToolExchange records the assistant message carrying the tool calls,
// followed by one tool result message per executed tool.
func appendToolExchange(
	state State,
	assistantText string,
	calls []turn.ToolCall,
	results []turn.ToolResult,
) []LoopMessage {
	messages := make([]LoopMessage, 0, len(state.Conversation)+1+len(results))
	messages = append(messages, state.Conversation...)
	messages = append(messages, AssistantToolUse{Text: assistantText, ToolCalls: calls})
	for _, result := range results {
		messages = append(messages, ToolResultMessage{
			ToolCallID: result.ID,
			Content:    result.Result,
		})
	}
	return messages
}

func accumulateResponses(responses Responses, response turn.LlmResponse) Responses {
	text := append([]string{}, responses.Text...)
	if response.Text != "" {
		text = append(text, response.Text)
	}

	toolCalls := append([]turn.SummarizedToolCall{}, responses.ToolCalls...)
	for _, call := range response.ToolCalls {
		toolCalls = append(toolCalls, turn.Summarize(call))
	}

	return Responses{Text: text, ToolCalls: toolCalls}
}

func countUserMessages(conversation []LoopMessage) int {
	count := 0
	for _, message := range conversation {
		if inherited, ok := message.(Inherited); ok && inherited.Role == User {
			count++
		}
	}
	return count
}

// describeError returns the client message, the wire code, and the recorded
// error type for a provider failure. Client messages stay generic; operator
// detail rides the ProviderError into the Failed outcome separately.
func describeError(err stream.ProviderError) (message, code, errorType string) {
	code, errorType = stream.Classify(err)
	return clientMessage(err, code), code, errorType
}

func clientMessage(err stream.ProviderError, code string) string {
	switch err.(type) {
	case stream.RateLimited:
		return "LLM rate limit exceeded, please retry"
	case stream.Unavailable:
		return "LLM service temporarily unavailable"
	case stream.GenerationFailed:
		return "Failed to generate response"
	case stream.StreamProcessingFailed, stream.InvalidToolInput:
		return "Failed to process LLM response"
	case stream.StreamCrashed:
		return "Streaming error occurred"
	case stream.TransportFailed:
		// Transport detail can include a provider response body snippet, so it
		// stays out of the client message like every other detail; a classified
		// 429/5xx reads the same as its mid-stream equivalent.
		switch code {
		case "llm_rate_limit":
			return "LLM rate limit exceeded, please retry"
		case "llm_unavailable":
			return "LLM service temporarily unavailable"
		default:
			return "LLM request failed, please retry"
		}
	default:
		return "LLM request failed, please retry"
	}
}
