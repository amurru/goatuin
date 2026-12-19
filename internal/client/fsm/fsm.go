package fsm

// The agent conversation FSM: Handle takes an event, mutates state, and
// returns effects as data for the driver to execute.
//
// Ports upstream client/src/fsm/mod.rs.

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/amurru/goatuin/internal/client/conversation"
	"github.com/amurru/goatuin/internal/client/permissions"
)

// Handle processes one event and returns the effects to execute.
func (f *AgentFsm) Handle(event Event) []Effect {
	// From all states: the session ID from the response headers is captured
	// before the turn ends, since a cancelled turn never sees StreamDone.
	if e, ok := event.(SessionIDReceived); ok && f.Ctx.SessionID == nil {
		id := e.ID
		f.Ctx.SessionID = &id
	}

	switch e := event.(type) {
	case UserSubmit:
		if f.State.IsIdle() {
			return f.startTurn(e.Message)
		}
	case ExecuteCommand:
		if f.State.IsIdle() {
			return f.executeCommand()
		}
	case InsertCommand:
		if f.State.IsIdle() {
			if command, ok := f.currentCommand(); ok {
				return []Effect{ExitApp{Action: ExitInsert, Command: command}}
			}
			return nil
		}
	case Cancel:
		return f.cancel()
	case ConfirmationTimeout:
		if f.State.IsIdle() && f.State.Confirmation != nil && f.State.Confirmation.TimeoutID == e.TimeoutID {
			f.State = idleState()
		}
		return nil
	case NewSession:
		if f.State.IsIdle() {
			return f.newSession()
		}
	case SlashCommand:
		if f.State.IsIdle() {
			f.handleSlashCommand(e.Command, e.Content)
			return nil
		}
	case OpenModelPicker:
		// Also from Error: a failed turn must not lock the user out of
		// switching models before a retry.
		if f.State.IsIdle() || f.State.IsError() {
			if f.Ctx.ModelsCache != nil {
				f.Ctx.ModelPicker = &ModelPicker{List: f.Ctx.ModelsCache}
				return nil
			}
			f.Ctx.ModelPicker = &ModelPicker{Loading: true}
			return []Effect{FetchModels{}}
		}
	case ModelSelected:
		if f.State.IsIdle() || f.State.IsError() {
			return f.modelSelected(e.Alias)
		}
	case SkillLoaded:
		if f.State.IsIdle() {
			return f.skillLoaded(e)
		}
	case Retry:
		if f.State.IsError() {
			messages := f.buildMessages()
			sessionID := f.Ctx.SessionID
			f.State = turnConnecting()
			return []Effect{StartStream{Messages: messages, SessionID: sessionID}}
		}
	case StreamStarted:
		if f.State.IsTurn() && f.State.Stream == PhaseConnecting {
			f.State = turnStreaming(nil)
		}
	case StreamError:
		if f.State.IsTurn() && f.State.Stream == PhaseConnecting {
			f.State = errorState(e.Message)
			return nil
		}
		if f.State.IsTurn() && f.State.Stream == PhaseStreaming {
			var effects []Effect
			f.resolveUnfinishedToolCalls(ResultStreamFailed, &effects)
			f.State = errorState(e.Message)
			return effects
		}
	case StreamChunk:
		if f.State.IsTurn() && f.State.Stream == PhaseStreaming {
			f.Ctx.CurrentResponse += e.Text
		}
	case StreamStatusChanged:
		if f.State.IsTurn() && f.State.Stream == PhaseStreaming {
			status := StatusFromString(e.Status)
			f.State = turnStreaming(&status)
		}
	case StreamToolCall:
		if f.State.IsTurn() {
			f.commitStreamingText()
			return f.handleStreamToolCall(e.ID, e.Name, e.Input)
		}
	case SuggestCommand:
		if f.State.IsTurn() {
			f.commitStreamingText()
			f.Ctx.Events = append(f.Ctx.Events, conversation.ToolCall{
				ID: e.ID, Name: "suggest_command", Input: e.Input,
			})
			f.State = idleState()
			return []Effect{TurnEnded{}, Persist{}}
		}
	case StreamServerToolResult:
		if f.State.IsTurn() && f.State.Stream == PhaseStreaming {
			f.Ctx.Events = append(f.Ctx.Events, conversation.ToolResult{
				ToolUseID:     e.ToolUseID,
				Content:       e.Content,
				IsError:       e.IsError,
				Remote:        e.Remote,
				ContentLength: e.ContentLength,
			})
		}
	case StreamDone:
		if f.State.IsTurn() {
			f.commitStreamingText()
			if e.SessionID != "" {
				id := e.SessionID
				f.Ctx.SessionID = &id
			}
			f.State = turnDone()
			return f.checkTurnCompletion()
		}
	case PermissionResolved:
		if f.State.IsTurn() {
			return f.handlePermissionResolved(e.ToolID, e.Response)
		}
	case PermissionUserChoice:
		if f.State.IsTurn() {
			return f.handlePermissionChoice(e.ToolID, e.Choice)
		}
	case ToolExecutionDone:
		if f.State.IsTurn() {
			return f.handleToolDone(e.ToolID, e.Outcome, e.Preview)
		}
	case ToolPreviewUpdate:
		if f.State.IsTurn() {
			f.handlePreviewUpdate(e)
			return nil
		}
	case InterruptTools:
		if f.State.IsTurn() {
			return f.interruptTools()
		}
	case ToolExecutionTimeout:
		if f.State.IsTurn() {
			return f.handleToolExecutionTimeout(e.TimeoutID, e.ToolID)
		}
	}

	// Fallthrough: events with a catch-all transition in any state.
	switch e := event.(type) {
	case StreamDone:
		// Can arrive after SuggestCommand already moved to Idle; the session
		// ID is still worth capturing.
		if e.SessionID != "" {
			id := e.SessionID
			f.Ctx.SessionID = &id
		}
		return []Effect{Persist{}}
	case SlashCommand:
		f.handleSlashCommand(e.Command, e.Content)
	case ModelListLoaded:
		f.modelListLoaded(e)
	case RequestSkillLoad:
		return []Effect{LoadSkill{Name: e.Name, Arguments: e.Arguments}}
	case SkillLoaded:
		// Non-idle: queue it so it is visible in context for the next turn.
		f.Ctx.Events = append(f.Ctx.Events, conversation.SkillInvocation{
			Name: e.Name, Arguments: e.Arguments, Content: e.Content,
		})
	}
	return nil
}

// --- Idle transitions ---

func (f *AgentFsm) executeCommand() []Effect {
	if f.State.Confirmation != nil {
		confirmation := *f.State.Confirmation
		f.State = idleState()
		return []Effect{ExitApp{Action: ExitExecute, Command: confirmation.Command}}
	}

	command, ok := f.currentCommand()
	if !ok {
		return []Effect{ExitApp{Action: ExitCancel}}
	}
	if f.isCurrentCommandDangerous() {
		timeoutID := f.Ctx.nextTimeoutID()
		f.State = AgentState{Kind: StateIdle, Confirmation: &PendingConfirmation{
			Command: command, TimeoutID: timeoutID,
		}}
		return []Effect{ScheduleTimeout{
			TimeoutID: timeoutID,
			Duration:  5 * time.Second,
			Kind:      TimeoutConfirmation,
		}}
	}
	return []Effect{ExitApp{Action: ExitExecute, Command: command}}
}

// cancel ports the (state, Cancel) arms in their match order.
func (f *AgentFsm) cancel() []Effect {
	switch {
	case f.State.IsIdle() && f.State.Confirmation != nil:
		f.State = idleState()
		return nil
	case f.State.IsIdle():
		if f.Ctx.ModelPicker != nil {
			f.Ctx.ModelPicker = nil
			return nil
		}
		return []Effect{ExitApp{Action: ExitCancel}}
	case f.State.IsTurn():
		return f.cancelTurn()
	case f.State.IsError():
		if f.Ctx.ModelPicker != nil {
			f.Ctx.ModelPicker = nil
			return nil
		}
		return []Effect{ExitApp{Action: ExitCancel}}
	}
	return nil
}

func (f *AgentFsm) newSession() []Effect {
	// Archive visible events so they stay on screen but are not sent to the
	// API. Tools persist for rendering.
	start := f.Ctx.ViewStartIndex
	if start > len(f.Ctx.Events) {
		start = len(f.Ctx.Events)
	}
	f.Ctx.ArchivedEvents = append(f.Ctx.ArchivedEvents, f.Ctx.Events[start:]...)

	f.Ctx.Events = nil
	f.Ctx.SessionID = nil
	f.Ctx.currentTurnToolIDs = nil
	f.Ctx.ViewStartIndex = 0
	f.Ctx.IsResumed = false
	f.Ctx.ModelPicker = nil

	f.Ctx.Events = append(f.Ctx.Events, conversation.OutOfBandOutput{
		Name: "System", Command: strPtr("/new"), Content: "Started a new session.",
	})
	f.State = idleState()
	return []Effect{ArchiveSession{}, Persist{}}
}

func (f *AgentFsm) modelSelected(alias string) []Effect {
	f.Ctx.ModelPicker = nil
	f.Ctx.Model = &alias
	display := alias
	if f.Ctx.ModelsCache != nil {
		for _, model := range f.Ctx.ModelsCache.Models {
			if model.Alias == alias {
				display = model.Name
				break
			}
		}
	}
	f.handleSlashCommand("/model", fmt.Sprintf("Model set to %s for this and future sessions.", display))
	return []Effect{SaveModelSelection{Alias: alias}}
}

func (f *AgentFsm) skillLoaded(event SkillLoaded) []Effect {
	f.Ctx.Events = append(f.Ctx.Events, conversation.SkillInvocation{
		Name: event.Name, Arguments: event.Arguments, Content: event.Content,
	})
	f.Ctx.CurrentResponse = ""
	f.Ctx.currentTurnToolIDs = nil

	messages := f.buildMessages()
	sessionID := f.Ctx.SessionID
	f.State = turnConnecting()
	return []Effect{StartStream{Messages: messages, SessionID: sessionID}}
}

func (f *AgentFsm) modelListLoaded(event ModelListLoaded) {
	if event.Err == "" && event.List != nil {
		f.Ctx.ModelsCache = event.List
		if f.Ctx.ModelPicker != nil && f.Ctx.ModelPicker.Loading {
			f.Ctx.ModelPicker = &ModelPicker{List: event.List}
		}
		return
	}
	if f.Ctx.ModelPicker != nil && f.Ctx.ModelPicker.Loading {
		f.Ctx.ModelPicker = nil
		f.handleSlashCommand("/model", fmt.Sprintf("Could not load the model list: %s", event.Err))
	}
}

// --- Turn transitions ---

func (f *AgentFsm) startTurn(message string) []Effect {
	// A message submitted while the picker was loading dismisses it.
	f.Ctx.ModelPicker = nil
	f.Ctx.Events = append(f.Ctx.Events, conversation.UserMessage{Content: message})
	// Tools are not cleared: completed tools persist for rendering history;
	// they are only cleared on a session reset.
	f.Ctx.CurrentResponse = ""
	f.Ctx.currentTurnToolIDs = nil

	messages := f.buildMessages()
	sessionID := f.Ctx.SessionID
	f.State = turnConnecting()
	return []Effect{StartStream{Messages: messages, SessionID: sessionID}}
}

func (f *AgentFsm) cancelTurn() []Effect {
	var effects []Effect
	if f.State.Stream != PhaseDone {
		effects = append(effects, AbortStream{})
	}
	hadUnfinished := f.resolveUnfinishedToolCalls(ResultUserCancelled, &effects)
	f.commitStreamingTextAsCancelled()
	if hadUnfinished {
		f.Ctx.Events = append(f.Ctx.Events, conversation.SystemContext{
			Content: "The user cancelled the previous generation. Tool calls that were in progress have been aborted.",
		})
	}
	f.State = idleState()
	return append(effects, Persist{})
}

// --- Stream tool calls ---

func (f *AgentFsm) handleStreamToolCall(id, name string, input []byte) []Effect {
	// Server-side tools are executed by the server, which streams their
	// results and continues the turn itself. Record the call for history and
	// rendering, but do not answer or track it: that would add a spurious
	// error result and trigger a continuation that makes the model answer
	// twice.
	if f.Registry != nil && f.Registry.Kind(name) == ToolServer {
		f.Ctx.Events = append(f.Ctx.Events, conversation.ToolCall{ID: id, Name: name, Input: input})
		return nil
	}

	var tool ToolCall
	var parseErr error
	if f.Registry != nil {
		tool, parseErr = f.Registry.Parse(name, input)
	} else {
		parseErr = errors.New("no tool registry configured")
	}
	if parseErr != nil {
		// Answer with an error result rather than leaving the tool_use
		// dangling: some providers reject a history where a tool call has no
		// result, and the error text lets the model correct itself.
		f.Ctx.Events = append(f.Ctx.Events, conversation.ToolCall{ID: id, Name: name, Input: input})
		f.Ctx.Events = append(f.Ctx.Events, conversation.ToolResult{
			ToolUseID: id, Content: "Error: " + parseErr.Error(), IsError: true,
		})
		// Counts toward the turn like a resolved tool, so the continuation
		// fires and the model can retry immediately.
		f.Ctx.currentTurnToolIDs = append(f.Ctx.currentTurnToolIDs, id)
		return nil
	}

	if capability := tool.Capability(); capability != "" && !slices.Contains(f.Ctx.Capabilities, capability) {
		f.Ctx.Events = append(f.Ctx.Events, conversation.ToolCall{ID: id, Name: name, Input: input})
		f.Ctx.Events = append(f.Ctx.Events, conversation.ToolResult{
			ToolUseID: id,
			Content: fmt.Sprintf(
				"Tool not enabled: capability '%s' was not advertised by this client", capability),
			IsError: true,
		})
		f.Ctx.currentTurnToolIDs = append(f.Ctx.currentTurnToolIDs, id)
		return nil
	}

	f.Ctx.Tools.Insert(id, tool)
	f.Ctx.currentTurnToolIDs = append(f.Ctx.currentTurnToolIDs, id)
	f.Ctx.Events = append(f.Ctx.Events, conversation.ToolCall{ID: id, Name: name, Input: input})

	// A tool call ends the streaming status.
	if f.State.IsTurn() && f.State.Stream == PhaseStreaming {
		f.State = turnStreaming(nil)
	}
	return []Effect{CheckPermission{ToolID: id, Tool: tool}}
}

// --- Permission handling ---

func (f *AgentFsm) handlePermissionResolved(toolID string, response PermissionResponse) []Effect {
	tracked, ok := f.Ctx.Tools.Get(toolID)
	if !ok || tracked.IsResolved() {
		return nil
	}

	switch response {
	case ResponseAllowed, ResponseSessionGranted:
		tracked.State = ToolExecuting
		return f.emitExecuteTool(toolID, tracked.Tool)
	case ResponseAsk:
		tracked.State = ToolAwaitingPermission
		return nil
	case ResponseDenied:
		tracked.State = ToolDenied
		f.Ctx.Events = append(f.Ctx.Events, conversation.ToolResult{
			ToolUseID: toolID, Content: ResultDeniedByRules, IsError: true,
		})
		return f.checkTurnCompletion()
	}
	return nil
}

func (f *AgentFsm) handlePermissionChoice(toolID string, choice PermissionChoice) []Effect {
	tracked, ok := f.Ctx.Tools.Get(toolID)
	if !ok || tracked.IsResolved() {
		return nil
	}

	switch choice {
	case ChoiceAllow:
		tracked.State = ToolExecuting
		return f.emitExecuteTool(toolID, tracked.Tool)
	case ChoiceAllowForSession:
		tracked.State = ToolExecuting
		effects := f.emitExecuteTool(toolID, tracked.Tool)
		if path, ok := tracked.Tool.ResolvedFilePath(); ok {
			effects = append(effects, CacheSessionGrant{Path: path})
		}
		return effects
	case ChoiceAlwaysAllowInProject:
		tracked.State = ToolExecuting
		rule := permissions.Rule{Tool: tracked.Tool.RuleName()}
		effects := f.emitExecuteTool(toolID, tracked.Tool)
		effects = append(effects, WritePermissionRule{
			Target: PermissionProject, Rule: rule, Disposition: permissions.Allow,
		})
		return effects
	case ChoiceAlwaysAllow:
		tracked.State = ToolExecuting
		var scope *string
		if path, ok := tracked.Tool.ResolvedFilePath(); ok {
			scope = &path
		}
		rule := permissions.Rule{Tool: tracked.Tool.RuleName(), Scope: scope}
		effects := f.emitExecuteTool(toolID, tracked.Tool)
		effects = append(effects, WritePermissionRule{
			Target: PermissionGlobal, Rule: rule, Disposition: permissions.Allow,
		})
		return effects
	case ChoiceDeny:
		tracked.State = ToolDenied
		f.Ctx.Events = append(f.Ctx.Events, conversation.ToolResult{
			ToolUseID: toolID, Content: ResultDeniedByUser, IsError: true,
		})
		return f.checkTurnCompletion()
	}
	return nil
}

// --- Tool execution ---

func (f *AgentFsm) handleToolDone(toolID string, outcome ToolOutcome, preview *Preview) []Effect {
	tracked, ok := f.Ctx.Tools.Get(toolID)
	if !ok || tracked.IsResolved() {
		return nil
	}
	tracked.State = ToolCompleted

	// Prefer the FSM's interrupt tag (user or timeout); otherwise derive it
	// from the outcome.
	reason := tracked.InterruptReason
	tracked.InterruptReason = nil
	if reason == nil && outcome.Interrupted() {
		reason = &InterruptReason{Kind: InterruptUser}
	}

	// Merge shell previews: the final event carries exit code and interrupt
	// state but empty lines (the live lines came through preview updates).
	switch {
	case tracked.Preview != nil && tracked.Preview.Shell != nil && preview != nil && preview.Shell != nil:
		tracked.Preview.Shell.ExitCode = preview.Shell.ExitCode
		tracked.Preview.Shell.Interrupted = reason
	case preview != nil:
		merged := *preview
		if merged.Shell != nil {
			merged.Shell.Interrupted = reason
		}
		tracked.Preview = &merged
	}

	// Clean up any pending execution timeout.
	for timeoutID, id := range f.Ctx.ToolTimeoutIDs {
		if id == toolID {
			delete(f.Ctx.ToolTimeoutIDs, timeoutID)
		}
	}

	f.Ctx.Events = append(f.Ctx.Events, conversation.ToolResult{
		ToolUseID: toolID,
		Content:   outcome.FormatForLLM(reason),
		IsError:   outcome.IsError(),
	})
	return f.checkTurnCompletion()
}

func (f *AgentFsm) handlePreviewUpdate(event ToolPreviewUpdate) {
	tracked, ok := f.Ctx.Tools.Get(event.ToolID)
	if !ok {
		return
	}
	if tracked.IsResolved() {
		// A late update raced with the done event: keep the finished exit
		// code and interrupt state, but take the final screen lines.
		if tracked.Preview != nil && tracked.Preview.Shell != nil {
			tracked.Preview.Shell.Lines = event.Lines
		}
		return
	}
	tracked.Preview = &Preview{Shell: &ShellPreview{Lines: event.Lines, ExitCode: event.ExitCode}}
}

func (f *AgentFsm) interruptTools() []Effect {
	ids := f.Ctx.Tools.ExecutingIDs()
	for _, id := range ids {
		if tracked, ok := f.Ctx.Tools.Get(id); ok {
			tracked.InterruptReason = &InterruptReason{Kind: InterruptUser}
		}
		for timeoutID, toolID := range f.Ctx.ToolTimeoutIDs {
			if toolID == id {
				delete(f.Ctx.ToolTimeoutIDs, timeoutID)
			}
		}
	}
	effects := make([]Effect, 0, len(ids))
	for _, id := range ids {
		effects = append(effects, AbortTool{ToolID: id})
	}
	return effects
}

func (f *AgentFsm) handleToolExecutionTimeout(timeoutID uint64, toolID string) []Effect {
	if _, ok := f.Ctx.ToolTimeoutIDs[timeoutID]; !ok {
		return nil
	}
	delete(f.Ctx.ToolTimeoutIDs, timeoutID)

	tracked, ok := f.Ctx.Tools.Get(toolID)
	if !ok || tracked.IsResolved() {
		return nil
	}

	timeoutSeconds := uint64(0)
	if seconds, ok := tracked.Tool.ShellTimeout(); ok {
		timeoutSeconds = uint64(seconds.Seconds())
	}
	tracked.InterruptReason = &InterruptReason{Kind: InterruptTimeout, TimeoutSeconds: timeoutSeconds}
	return []Effect{AbortTool{ToolID: toolID}}
}

func (f *AgentFsm) emitExecuteTool(toolID string, tool ToolCall) []Effect {
	effects := []Effect{ExecuteTool{ToolID: toolID, Tool: tool}}
	if timeout, ok := tool.ShellTimeout(); ok {
		timeoutID := f.Ctx.nextTimeoutID()
		f.Ctx.ToolTimeoutIDs[timeoutID] = toolID
		effects = append(effects, ScheduleTimeout{
			TimeoutID: timeoutID,
			Duration:  timeout,
			Kind:      TimeoutToolExecution,
			ToolID:    toolID,
		})
	}
	return effects
}

// checkTurnCompletion continues the conversation when the stream and every
// current-turn tool are done.
func (f *AgentFsm) checkTurnCompletion() []Effect {
	if !f.State.IsTurn() || f.State.Stream != PhaseDone {
		return nil
	}
	if !f.Ctx.Tools.AllResolved(f.Ctx.currentTurnToolIDs) {
		return nil
	}

	if len(f.Ctx.currentTurnToolIDs) == 0 {
		f.State = idleState()
		return []Effect{TurnEnded{}, Persist{}}
	}

	// Continue with the tool results; tools stay for rendering history but the
	// turn IDs are cleared so the continuation does not loop.
	f.Ctx.currentTurnToolIDs = nil
	messages := f.buildMessages()
	sessionID := f.Ctx.SessionID
	f.Ctx.CurrentResponse = ""
	f.State = turnConnecting()
	return []Effect{StartStream{Messages: messages, SessionID: sessionID}}
}

// --- Helpers ---

func (f *AgentFsm) buildMessages() []any {
	return conversation.DefaultContextWindow().Build(f.Ctx.Events)
}

func (f *AgentFsm) commitStreamingText() {
	text := f.Ctx.CurrentResponse
	f.Ctx.CurrentResponse = ""
	trimmed := strings.TrimLeftFunc(text, unicode.IsSpace)
	if trimmed != "" {
		f.Ctx.Events = append(f.Ctx.Events, conversation.Text{Content: trimmed})
	}
}

func (f *AgentFsm) commitStreamingTextAsCancelled() {
	text := f.Ctx.CurrentResponse
	f.Ctx.CurrentResponse = ""
	trimmed := strings.TrimLeftFunc(text, unicode.IsSpace)
	if trimmed != "" {
		f.Ctx.Events = append(f.Ctx.Events, conversation.Text{
			Content: trimmed + "\n\n[User cancelled this generation]",
		})
	}
}

// currentCommand is the most recent suggested command of this invocation.
func (f *AgentFsm) currentCommand() (string, bool) {
	for i := len(f.Ctx.Events) - 1; i >= f.viewStart(); i-- {
		if call, ok := f.Ctx.Events[i].(conversation.ToolCall); ok {
			if command, ok := call.AsCommand(); ok {
				return command, true
			}
		}
	}
	return "", false
}

// isCurrentCommandDangerous reads the danger level of the most recent
// suggest_command.
func (f *AgentFsm) isCurrentCommandDangerous() bool {
	for i := len(f.Ctx.Events) - 1; i >= f.viewStart(); i-- {
		call, ok := f.Ctx.Events[i].(conversation.ToolCall)
		if !ok || call.Name != "suggest_command" {
			continue
		}
		var input struct {
			Danger string `json:"danger"`
		}
		danger := "low"
		if err := json.Unmarshal(call.Input, &input); err == nil && input.Danger != "" {
			danger = input.Danger
		}
		return danger == "high" || danger == "medium" || danger == "med"
	}
	return false
}

func (f *AgentFsm) viewStart() int {
	if f.Ctx.ViewStartIndex > len(f.Ctx.Events) {
		return len(f.Ctx.Events)
	}
	return f.Ctx.ViewStartIndex
}

// resolveUnfinishedToolCalls ends every tool call the turn left unfinished.
// Executing tools are aborted, and each call without a result gets result as
// an error, because the next request is rebuilt from the event log and must
// pair every tool_use with a tool_result. It also clears the turn's IDs so a
// retry's stream ends the turn instead of resending these results. It reports
// whether any call was unfinished.
func (f *AgentFsm) resolveUnfinishedToolCalls(result string, effects *[]Effect) bool {
	unfinished := f.Ctx.Tools.PendingIDs()
	for _, id := range unfinished {
		if tracked, ok := f.Ctx.Tools.Get(id); ok {
			if tracked.State == ToolExecuting {
				*effects = append(*effects, AbortTool{ToolID: id})
			}
			tracked.State = ToolCompleted
		}
	}
	// Server-side calls are not tracked, so find them in the event log.
	unfinished = append(unfinished, f.unansweredServerToolCalls()...)

	for _, id := range unfinished {
		f.Ctx.Events = append(f.Ctx.Events, conversation.ToolResult{
			ToolUseID: id, Content: result, IsError: true,
		})
	}
	f.Ctx.currentTurnToolIDs = nil
	f.Ctx.ToolTimeoutIDs = map[uint64]string{}
	return len(unfinished) > 0
}

// unansweredServerToolCalls returns server-side tool call IDs of this
// invocation with no result yet.
func (f *AgentFsm) unansweredServerToolCalls() []string {
	answered := map[string]bool{}
	for i := f.viewStart(); i < len(f.Ctx.Events); i++ {
		if result, ok := f.Ctx.Events[i].(conversation.ToolResult); ok {
			answered[result.ToolUseID] = true
		}
	}
	var ids []string
	for i := f.viewStart(); i < len(f.Ctx.Events); i++ {
		call, ok := f.Ctx.Events[i].(conversation.ToolCall)
		if !ok || answered[call.ID] {
			continue
		}
		if f.Registry != nil && f.Registry.Kind(call.Name) == ToolServer {
			ids = append(ids, call.ID)
		}
	}
	return ids
}

func (f *AgentFsm) handleSlashCommand(command, content string) {
	f.Ctx.Events = append(f.Ctx.Events, conversation.OutOfBandOutput{
		Name: "System", Command: &command, Content: content,
	})
}

func strPtr(value string) *string { return &value }
