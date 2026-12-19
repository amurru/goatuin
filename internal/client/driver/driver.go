// Package driver executes the effects the conversation FSM returns: it runs
// streams, persists sessions, schedules timers and relays tool lifecycles.
//
// It ports the driver half of upstream client/src/tui/app.rs (update loop) and
// tui/bridge.rs (stream to FSM events), with the UI-specific rendering left to
// an injected UI. The FSM stays pure; this package owns the I/O.
package driver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"time"

	"github.com/amurru/goatuin/internal/client/aiclient"
	clientcontext "github.com/amurru/goatuin/internal/client/context"
	"github.com/amurru/goatuin/internal/client/editpermissions"
	"github.com/amurru/goatuin/internal/client/filetracker"
	"github.com/amurru/goatuin/internal/client/fsm"
	"github.com/amurru/goatuin/internal/client/permissions"
	"github.com/amurru/goatuin/internal/client/session"
	"github.com/amurru/goatuin/internal/client/tools"
	"github.com/amurru/goatuin/internal/protocol/uuid"
)

// UI is the presentation seam. Plain mode implements it with stdin/stdout; the
// TUI implements it later.
type UI interface {
	// Text renders a streamed text chunk.
	Text(chunk string)
	// Status renders a server status change.
	Status(status string)
	// ToolCall renders a tool call frame.
	ToolCall(name string, input json.RawMessage)
	// AskPermission starts a permission prompt. respond must be called
	// exactly once, either now (plain mode) or later (the TUI's dialog).
	AskPermission(tool fsm.ToolCall, respond func(fsm.PermissionChoice))
	// TurnEnded marks a cleanly finished turn.
	TurnEnded()
}

// Config is the per-invocation wiring the driver cannot get from the FSM.
type Config struct {
	Endpoint        *url.URL
	Token           string
	SendCwd         bool
	LastCommand     *string
	ClientContext   clientcontext.Client
	Skills          []aiclient.SkillSummary
	SkillsOverflow  string
	AITomlPath      string
	Yolo            bool
	HistoryToolHint bool

	// Resolver checks permission rule files. Nil asks for everything.
	Resolver *permissions.Resolver
	// EditPermissions caches session-scoped file grants. Nil disables them.
	EditPermissions *editpermissions.Cache
	// ProjectRoot anchors the project permissions file (VCS root or cwd).
	ProjectRoot string
	// SkillRunsCommands reports whether a skill embeds shell commands.
	// Text-only skills load without asking; ones that run commands go
	// through the permission resolver. Nil treats every skill as text-only.
	SkillRunsCommands func(name string) bool
	// GlobalPermissionsFile is ~/.atuin/permissions.ai.toml.
	GlobalPermissionsFile string
	// Executor runs the client tools. Nil answers every tool call with an
	// error result.
	Executor *tools.Executor
}

// App drives one FSM over one API/session pair.
type App struct {
	Fsm      *fsm.AgentFsm
	API      *aiclient.Client
	Sessions *session.Manager
	Config   Config
	UI       UI
	// Log receives driver failures; nil means stderr.
	Log io.Writer

	ctx          context.Context
	cancel       context.CancelFunc
	events       chan fsm.Event
	idle         chan struct{}
	streamCancel context.CancelFunc
	exitAction   fsm.ExitAction
	exitCommand  string
	exited       bool
	// toolInterrupts are the abort channels of running tools, keyed by tool
	// ID and touched only from the event loop.
	toolInterrupts map[string]chan struct{}
}

// New builds an App. The caller calls Start before Send/Pump.
func New(machine *fsm.AgentFsm, api *aiclient.Client, sessions *session.Manager, config Config, ui UI) *App {
	return &App{Fsm: machine, API: api, Sessions: sessions, Config: config, UI: ui}
}

// Start initializes the event loop resources.
func (a *App) Start(ctx context.Context) {
	a.ctx, a.cancel = context.WithCancel(ctx)
	a.events = make(chan fsm.Event, 128)
	a.idle = make(chan struct{}, 1)
	a.toolInterrupts = map[string]chan struct{}{}
}

// Close releases the loop resources.
func (a *App) Close() {
	if a.cancel != nil {
		a.cancel()
	}
}

// Send queues an FSM event.
func (a *App) Send(event fsm.Event) {
	if a.ctx == nil {
		return
	}
	select {
	case a.events <- event:
	case <-a.ctx.Done():
	}
}

// Pump processes events until the FSM finishes a turn (TurnEnded), or the app
// exits. It reports whether the app exited.
func (a *App) Pump() bool {
	for {
		select {
		case <-a.ctx.Done():
			return true
		case <-a.idle:
			return false
		case event := <-a.events:
			a.HandleEvent(event)
			if a.exited {
				return true
			}
		}
	}
}

// HandleEvent feeds one event to the FSM and executes its effects. The
// bubbletea TUI calls it from Update; Pump calls it in a loop.
func (a *App) HandleEvent(event fsm.Event) {
	for _, effect := range a.Fsm.Handle(event) {
		a.execute(effect)
	}
}

// Events is the channel FSM events are queued on.
func (a *App) Events() <-chan fsm.Event { return a.events }

// Exited reports that an ExitApp effect ran.
func (a *App) Exited() bool { return a.exited }

// ExitAction and ExitCommand are valid after Pump reports an exit.
func (a *App) ExitAction() fsm.ExitAction { return a.exitAction }
func (a *App) ExitCommand() string        { return a.exitCommand }

// execute runs one effect.
func (a *App) execute(effect fsm.Effect) {
	switch typed := effect.(type) {
	case fsm.ExitApp:
		a.exitAction, a.exitCommand = typed.Action, typed.Command
		a.exited = true
		a.cancel()
	case fsm.StartStream:
		a.startStream(typed)
	case fsm.AbortStream:
		if a.streamCancel != nil {
			a.streamCancel()
			a.streamCancel = nil
		}
	case fsm.Persist:
		if err := a.Sessions.PersistEvents(a.ctx, a.Fsm.Ctx.Events); err != nil {
			a.logf("persist failed: %v", err)
		}
		if a.Fsm.Ctx.SessionID != nil {
			if err := a.Sessions.PersistServerSessionID(a.ctx, *a.Fsm.Ctx.SessionID); err != nil {
				a.logf("persist server session id failed: %v", err)
			}
		}
		// Per-branch session state rides the event log's head, so another
		// terminal on a different branch does not inherit it.
		if a.Config.Executor != nil && a.Config.Executor.FileTracker != nil {
			if data, err := a.Config.Executor.FileTracker.ToJSON(); err == nil {
				_ = a.Sessions.SetBranchMetadata(a.ctx, filetracker.MetadataKey, data)
			}
		}
		if a.Config.EditPermissions != nil {
			if data, err := a.Config.EditPermissions.ToJSON(); err == nil {
				_ = a.Sessions.SetBranchMetadata(a.ctx, editpermissions.MetadataKey, data)
			}
		}
	case fsm.TurnEnded:
		a.UI.TurnEnded()
		select {
		case a.idle <- struct{}{}:
		default:
		}
	case fsm.ArchiveSession:
		if err := a.Sessions.ArchiveAndReset(a.ctx, uuid.Generate()); err != nil {
			a.logf("archive session failed: %v", err)
		} else if a.Config.Executor != nil && a.Config.Executor.Snapshot != nil {
			// Backups belong to the session that made them: continue in
			// the new session's directory after /new.
			next, err := a.Config.Executor.Snapshot.ForSession(a.Sessions.SessionID())
			if err != nil {
				a.logf("reopen snapshots failed: %v", err)
			} else {
				a.Config.Executor.Snapshot = next
			}
		}
	case fsm.ScheduleTimeout:
		a.scheduleTimeout(typed)
	case fsm.CheckPermission:
		a.checkPermission(typed)
	case fsm.ExecuteTool:
		a.executeTool(typed)
	case fsm.AbortTool:
		if interrupt, ok := a.toolInterrupts[typed.ToolID]; ok {
			close(interrupt)
			delete(a.toolInterrupts, typed.ToolID)
		}
	case fsm.CacheSessionGrant:
		if a.Config.EditPermissions != nil {
			a.Config.EditPermissions.Grant(typed.Path)
		}
	case fsm.WritePermissionRule:
		path := a.Config.GlobalPermissionsFile
		if typed.Target == fsm.PermissionProject {
			path = permissions.ProjectPermissionsPath(a.Config.ProjectRoot)
		}
		if path != "" {
			if err := permissions.WriteRule(path, typed.Rule, typed.Disposition); err != nil {
				a.logf("write permission rule failed: %v", err)
			}
		}
	case fsm.LoadSkill:
		if a.Config.Executor == nil || a.Config.Executor.Skills == nil {
			a.Send(fsm.SkillLoaded{
				Name: typed.Name, Arguments: typed.Arguments,
				Content: "Error: skills are not available in this client build",
			})
			return
		}
		loader := a.Config.Executor.Skills
		go func() {
			content, err := loader(typed.Name, typed.Arguments)
			if err != nil {
				content = "Error: " + err.Error()
			}
			a.Send(fsm.SkillLoaded{Name: typed.Name, Arguments: typed.Arguments, Content: content})
		}()
	case fsm.FetchModels:
		a.fetchModels()
	case fsm.SaveModelSelection:
		if err := aiclient.SaveModelSelection(a.Config.AITomlPath, typed.Alias); err != nil {
			a.logf("save model selection failed: %v", err)
		}
	}
}

// startStream ports bridge.rs: emit StreamStarted, then map every stream frame
// to an FSM event, treating done and error as terminal and a premature close
// as an error.
func (a *App) startStream(effect fsm.StartStream) {
	if a.streamCancel != nil {
		a.streamCancel()
	}
	streamCtx, cancel := context.WithCancel(a.ctx)
	a.streamCancel = cancel

	model := ""
	if a.Fsm.Ctx.Model != nil {
		model = *a.Fsm.Ctx.Model
	}
	request := aiclient.ChatRequest{
		Messages:       effect.Messages,
		Capabilities:   a.Fsm.Ctx.Capabilities,
		InvocationID:   a.Fsm.Ctx.InvocationID,
		Model:          model,
		Context:        a.Config.ClientContext,
		SendCwd:        a.Config.SendCwd,
		LastCommand:    a.Config.LastCommand,
		Skills:         a.Config.Skills,
		SkillsOverflow: a.Config.SkillsOverflow,
	}
	if effect.SessionID != nil {
		request.SessionID = *effect.SessionID
	}

	api := a.API
	a.Send(fsm.StreamStarted{})
	go func() {
		for result := range api.Chat(streamCtx, request) {
			if result.Err != nil {
				a.Send(fsm.StreamError{Message: result.Err.Error()})
				return
			}
			var event fsm.Event
			var terminal bool
			switch frame := result.Frame.(type) {
			case aiclient.SessionIdentity:
				event = fsm.SessionIDReceived{ID: string(frame)}
			case aiclient.TextChunk:
				a.UI.Text(string(frame))
				event = fsm.StreamChunk{Text: string(frame)}
			case aiclient.ToolCall:
				a.UI.ToolCall(frame.Name, frame.Input)
				if frame.Name == "suggest_command" {
					event = fsm.SuggestCommand{ID: frame.ID, Input: frame.Input}
				} else {
					event = fsm.StreamToolCall{ID: frame.ID, Name: frame.Name, Input: frame.Input}
				}
			case aiclient.ToolResult:
				event = fsm.StreamServerToolResult{
					ToolUseID: frame.ToolUseID, Content: frame.Content, IsError: frame.IsError,
					Remote: frame.Remote, ContentLength: frame.ContentLength,
				}
			case aiclient.StatusChanged:
				a.UI.Status(string(frame))
				event = fsm.StreamStatusChanged{Status: string(frame)}
			case aiclient.Done:
				event = fsm.StreamDone{SessionID: frame.SessionID}
				terminal = true
			case aiclient.StreamError:
				event = fsm.StreamError{Message: frame.Message}
				terminal = true
			}
			if event != nil {
				a.Send(event)
			}
			if terminal {
				return
			}
		}
		// Cut off before done or error: without an error the turn would wait
		// forever with input off.
		a.Send(fsm.StreamError{Message: "The server closed the response before finishing it"})
	}()
}

func (a *App) scheduleTimeout(effect fsm.ScheduleTimeout) {
	time.AfterFunc(effect.Duration, func() {
		var event fsm.Event
		if effect.Kind == fsm.TimeoutConfirmation {
			event = fsm.ConfirmationTimeout{TimeoutID: effect.TimeoutID}
		} else {
			event = fsm.ToolExecutionTimeout{TimeoutID: effect.TimeoutID, ToolID: effect.ToolID}
		}
		a.Send(event)
	})
}

// checkPermission resolves a tool call through the session grants, the
// skill fast path, the rule files, and finally the user. The order matches
// upstream: yolo and session grants bypass the rules.
func (a *App) checkPermission(effect fsm.CheckPermission) {
	if a.Config.Yolo {
		a.Send(fsm.PermissionResolved{ToolID: effect.ToolID, Response: fsm.ResponseAllowed})
		return
	}
	if a.Config.EditPermissions != nil {
		if path, ok := effect.Tool.ResolvedFilePath(); ok && a.Config.EditPermissions.HasValidGrant(path) {
			a.Send(fsm.PermissionResolved{ToolID: effect.ToolID, Response: fsm.ResponseSessionGranted})
			return
		}
	}
	// A skill is only text unless it embeds commands, which run as it loads:
	// only those need permission.
	if effect.Tool.Name() == "load_skill" && !a.skillRunsCommands(effect.Tool.DisplayTarget()) {
		a.Send(fsm.PermissionResolved{ToolID: effect.ToolID, Response: fsm.ResponseAllowed})
		return
	}

	verdict := permissions.CheckAsk
	if a.Config.Resolver != nil {
		verdict = a.Config.Resolver.Check(effect.Tool)
	}
	switch verdict {
	case permissions.CheckAllowed:
		a.Send(fsm.PermissionResolved{ToolID: effect.ToolID, Response: fsm.ResponseAllowed})
		return
	case permissions.CheckDenied:
		a.Send(fsm.PermissionResolved{ToolID: effect.ToolID, Response: fsm.ResponseDenied})
		return
	}

	a.Send(fsm.PermissionResolved{ToolID: effect.ToolID, Response: fsm.ResponseAsk})
	toolID := effect.ToolID
	a.UI.AskPermission(effect.Tool, func(choice fsm.PermissionChoice) {
		a.Send(fsm.PermissionUserChoice{ToolID: toolID, Choice: choice})
	})
}

// skillRunsCommands consults the optional skill capability hook.
func (a *App) skillRunsCommands(name string) bool {
	return a.Config.SkillRunsCommands != nil && a.Config.SkillRunsCommands(name)
}

// unavailableOutcome answers a tool call whose executor is not in this build.
type unavailableOutcome struct{}

func (unavailableOutcome) FormatForLLM(*fsm.InterruptReason) string {
	return "Error: tool execution is not available in this client build"
}
func (unavailableOutcome) IsError() bool     { return true }
func (unavailableOutcome) Interrupted() bool { return false }

func (a *App) executeTool(effect fsm.ExecuteTool) {
	if a.Config.Executor == nil {
		a.Send(fsm.ToolExecutionDone{ToolID: effect.ToolID, Outcome: unavailableOutcome{}})
		return
	}
	interrupt := make(chan struct{})
	a.toolInterrupts[effect.ToolID] = interrupt
	executor := a.Config.Executor
	toolID := effect.ToolID
	tool := effect.Tool
	go func() {
		outcome, preview := executor.Execute(a.ctx, tool,
			func(lines []string) {
				a.Send(fsm.ToolPreviewUpdate{ToolID: toolID, Lines: lines})
			},
			interrupt,
		)
		a.Send(fsm.ToolExecutionDone{ToolID: toolID, Outcome: outcome, Preview: preview})
	}()
}

func (a *App) fetchModels() {
	go func() {
		list, err := a.API.FetchModels(a.ctx)
		if err != nil {
			if errors.Is(err, context.Canceled) || a.ctx.Err() != nil {
				return
			}
			a.Send(fsm.ModelListLoaded{Err: err.Error()})
			return
		}
		a.Send(fsm.ModelListLoaded{List: &list})
	}()
}

// logf reports a driver failure without a logging dependency.
func (a *App) logf(format string, args ...any) {
	writer := a.Log
	if writer == nil {
		writer = os.Stderr
	}
	fmt.Fprintf(writer, "atuin-ai: "+format+"\n", args...)
}
