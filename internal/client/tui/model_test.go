package tui

import (
	"context"
	"regexp"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/amurru/goatuin/internal/client/conversation"
	"github.com/amurru/goatuin/internal/client/driver"
	"github.com/amurru/goatuin/internal/client/fsm"
	"github.com/amurru/goatuin/internal/client/permissions"
	"github.com/amurru/goatuin/internal/protocol/wire"
)

var ansiPattern = regexp.MustCompile(`\x1b\[[0-9;]*[A-Za-z]`)

func stripANSI(text string) string { return ansiPattern.ReplaceAllString(text, "") }

func key(code rune) tea.KeyPressMsg { return tea.KeyPressMsg(tea.Key{Code: code}) }

func ctrl(code rune) tea.KeyPressMsg {
	return tea.KeyPressMsg(tea.Key{Code: code, Mod: tea.ModCtrl})
}

// fakeTool implements fsm.ToolCall.
type fakeTool struct{ name, rule string }

func (f fakeTool) Name() string                         { return f.name }
func (f fakeTool) Capability() string                   { return "" }
func (f fakeTool) RuleName() string                     { return f.rule }
func (f fakeTool) ResolvedFilePath() (string, bool)     { return "", false }
func (f fakeTool) DisplayTarget() string                { return "" }
func (f fakeTool) ShellTimeout() (time.Duration, bool)  { return 0, false }
func (f fakeTool) MatchesRule(permissions.Rule) bool    { return true }
func (f fakeTool) AllCoveredBy([]permissions.Rule) bool { return true }

func TestRenderEvents(t *testing.T) {
	events := []conversation.Event{
		conversation.UserMessage{Content: "list files"},
		conversation.Text{Content: "here you go"},
		conversation.ToolCall{ID: "t1", Name: "suggest_command", Input: []byte(`{"command":"ls -la","description":"list","danger":"high","danger_notes":"careful"}`)},
		conversation.ToolResult{ToolUseID: "t1", Content: "line one\nline two"},
		conversation.ToolResult{ToolUseID: "t2", Content: "boom", IsError: true},
		conversation.SystemContext{Content: "new invocation"},
		conversation.SkillInvocation{Name: "deploy", Content: "steps"},
		conversation.OutOfBandOutput{Name: "System", Content: "system note"},
	}
	rendered := stripANSI(strings.Join(renderEvents(events, renderContext{}), "\n"))
	for _, want := range []string{
		" You ",
		"list files",
		" Atuin AI ",
		"here you go",
		"Suggested command:",
		"ls -la",
		"Danger: ",
		"High",
		"careful",
		"/deploy",
		" System ",
		"system note",
	} {
		if !strings.Contains(rendered, want) {
			t.Errorf("rendered output is missing %q:\n%s", want, rendered)
		}
	}
	// System context is API-only, and a tool result never renders on its own.
	for _, unwanted := range []string{"new invocation", "line one", "boom"} {
		if strings.Contains(rendered, unwanted) {
			t.Errorf("rendered output should not contain %q:\n%s", unwanted, rendered)
		}
	}
}

func TestRenderToolCalls(t *testing.T) {
	cases := map[string]struct {
		name  string
		input string
		want  string
	}{
		"read_file":             {"read_file", `{"file_path":"/tmp/a.go"}`, "/tmp/a.go"},
		"edit_file":             {"edit_file", `{"file_path":"/tmp/a.go"}`, "Edited: /tmp/a.go"},
		"write_file":            {"write_file", `{"file_path":"/tmp/a.go"}`, "Wrote: /tmp/a.go"},
		"execute_shell_command": {"execute_shell_command", `{"command":"make test"}`, "Ran: make test"},
		"atuin_history":         {"atuin_history", `{"query":"git"}`, "git"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			events := []conversation.Event{
				conversation.ToolCall{ID: "t1", Name: tc.name, Input: []byte(tc.input)},
				conversation.ToolResult{ToolUseID: "t1", Content: "ok"},
			}
			rendered := stripANSI(strings.Join(renderEvents(events, renderContext{}), "\n"))
			if !strings.Contains(rendered, tc.want) {
				t.Fatalf("rendered %q, want it to contain %q", rendered, tc.want)
			}
		})
	}

	t.Run("failed tool", func(t *testing.T) {
		events := []conversation.Event{
			conversation.ToolCall{ID: "t1", Name: "execute_shell_command", Input: []byte(`{"command":"rm -rf /"}`)},
			conversation.ToolResult{ToolUseID: "t1", Content: fsm.ResultDeniedByUser, IsError: true},
		}
		rendered := stripANSI(strings.Join(renderEvents(events, renderContext{}), "\n"))
		if !strings.Contains(rendered, "denied") {
			t.Fatalf("rendered %q, want the denial label", rendered)
		}
	})
}

func modelWithInput(value string) *Model {
	m := New(Options{})
	m.input.SetValue(value)
	return m
}

func TestSlashSuggestions(t *testing.T) {
	m := modelWithInput("/")
	if got := m.slashSuggestions(); len(got) != 3 {
		t.Fatalf("suggestions = %v", got)
	}
	m = modelWithInput("/mo")
	got := m.slashSuggestions()
	if len(got) != 1 || got[0].Name != "model" {
		t.Fatalf("suggestions = %v", got)
	}
	m = modelWithInput("/model x")
	if got := m.slashSuggestions(); len(got) != 0 {
		t.Fatalf("suggestions = %v", got)
	}
}

// TestRecall covers readline-style recall: it includes user messages, slash
// invocations and skills, and restores the in-progress draft.
func TestRecall(t *testing.T) {
	helpCommand := "/help"
	machine := fsm.New(nil, "inv")
	machine.Ctx.Events = []conversation.Event{
		conversation.UserMessage{Content: "first"},
		conversation.UserMessage{Content: "second"},
		conversation.OutOfBandOutput{Command: &helpCommand, Content: "help"},
		conversation.SkillInvocation{Name: "deploy", Arguments: ptr("prod")},
	}
	m := New(Options{})
	m.app = &driver.App{Fsm: machine}
	m.input.SetValue("draft")

	m.recallBack()
	if got := m.input.Value(); got != "/deploy prod" {
		t.Fatalf("after one up: %q", got)
	}
	m.recallBack()
	if got := m.input.Value(); got != "/help" {
		t.Fatalf("after two ups: %q", got)
	}
	m.recallForward()
	if got := m.input.Value(); got != "/deploy prod" {
		t.Fatalf("after down: %q", got)
	}
	for range 3 {
		m.recallForward()
	}
	if got := m.input.Value(); got != "draft" {
		t.Fatalf("draft not restored: %q", got)
	}
	m.recallForward()
	if got := m.input.Value(); got != "draft" {
		t.Fatalf("forward past the draft changed it: %q", got)
	}
}

func ptr[T any](value T) *T { return &value }

func TestPermissionDialogKeys(t *testing.T) {
	var answer fsm.PermissionChoice = -1
	m := New(Options{})
	m.permission = &permissionPrompt{
		tool:    fakeTool{name: "execute_shell_command", rule: "Shell"},
		respond: func(choice fsm.PermissionChoice) { answer = choice },
	}

	m.handleKey(key(tea.KeyDown))
	m.handleKey(key(tea.KeyEnter))
	if answer != fsm.ChoiceAlwaysAllowInProject {
		t.Fatalf("answer = %v", answer)
	}
	if m.permission != nil {
		t.Fatal("dialog stayed open")
	}

	answer = -1
	m.permission = &permissionPrompt{tool: fakeTool{name: "read_file", rule: "Read"}, respond: func(choice fsm.PermissionChoice) { answer = choice }}
	m.handleKey(key(tea.KeyEscape))
	if answer != fsm.ChoiceDeny {
		t.Fatalf("esc answer = %v", answer)
	}
}

func TestPickerKeys(t *testing.T) {
	machine := fsm.New(nil, "inv")
	machine.Ctx.ModelPicker = &fsm.ModelPicker{List: &wire.ModelList{
		Models: []wire.ModelInfo{{Alias: "fast"}, {Alias: "deep"}},
	}}
	app := &driver.App{Fsm: machine}
	app.Start(context.Background())
	defer app.Close()

	m := New(Options{})
	m.app = app

	m.handleKey(key(tea.KeyDown))
	m.handleKey(key(tea.KeyEnter))

	select {
	case event := <-app.Events():
		selected, ok := event.(fsm.ModelSelected)
		if !ok || selected.Alias != "deep" {
			t.Fatalf("event = %#v", event)
		}
	default:
		t.Fatal("no event sent")
	}
}

func TestViewSmoke(t *testing.T) {
	machine := fsm.New(nil, "inv")
	app := &driver.App{Fsm: machine}
	m := New(Options{})
	m.app = app
	m.width, m.height = 80, 24
	m.layout()

	view := m.View()
	if view.Content == "" {
		t.Fatal("empty view")
	}
}

// TestPermissionOptionsMatrix ports the upstream view tests: the project
// option is labelled by scope and absent at home; edit/write tools offer the
// file-session grant instead, in every scope.
func TestPermissionOptionsMatrix(t *testing.T) {
	shell := fakeTool{name: "execute_shell_command", rule: "Shell"}
	cases := map[string]struct {
		scope     permissions.ProjectScope
		wantLabel string
	}{
		"workspace": {permissions.ScopeWorkspace, "Always allow in this workspace"},
		"directory": {permissions.ScopeDirectory, "Always allow in this directory"},
		"home":      {permissions.ScopeHome, ""},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			options := permissionOptionsFor(shell, tc.scope)
			var projectLabels []string
			var all []string
			for _, option := range options {
				all = append(all, option.label)
				if option.choice == fsm.ChoiceAlwaysAllowInProject {
					projectLabels = append(projectLabels, option.label)
				}
			}
			if len(projectLabels) != boolToCount(tc.wantLabel != "") {
				t.Fatalf("project options = %v, want %q", projectLabels, tc.wantLabel)
			}
			if tc.wantLabel != "" && projectLabels[0] != tc.wantLabel {
				t.Fatalf("project label = %q, want %q", projectLabels[0], tc.wantLabel)
			}
			for _, label := range []string{"Allow", "Always allow", "Deny"} {
				if !contains(all, label) {
					t.Errorf("missing %q in %v", label, all)
				}
			}
		})
	}

	for _, scope := range []permissions.ProjectScope{permissions.ScopeWorkspace, permissions.ScopeDirectory, permissions.ScopeHome} {
		write := fakeFileTool{name: "write_file", rule: "Write", path: "/tmp/file"}
		var labels []string
		for _, option := range permissionOptionsFor(write, scope) {
			labels = append(labels, option.label)
		}
		want := []string{"Allow", "Allow this file for this session", "Always allow", "Deny"}
		if len(labels) != len(want) {
			t.Fatalf("scope %v labels = %v", scope, labels)
		}
		for i := range want {
			if labels[i] != want[i] {
				t.Fatalf("scope %v labels = %v, want %v", scope, labels, want)
			}
		}
	}
}

func boolToCount(value bool) int {
	if value {
		return 1
	}
	return 0
}

func contains(values []string, value string) bool {
	for _, candidate := range values {
		if candidate == value {
			return true
		}
	}
	return false
}

type fakeFileTool struct {
	name, rule, path string
}

func (f fakeFileTool) Name() string                         { return f.name }
func (f fakeFileTool) Capability() string                   { return "" }
func (f fakeFileTool) RuleName() string                     { return f.rule }
func (f fakeFileTool) ResolvedFilePath() (string, bool)     { return f.path, true }
func (f fakeFileTool) DisplayTarget() string                { return f.path }
func (f fakeFileTool) ShellTimeout() (time.Duration, bool)  { return 0, false }
func (f fakeFileTool) MatchesRule(permissions.Rule) bool    { return true }
func (f fakeFileTool) AllCoveredBy([]permissions.Rule) bool { return true }

func TestTypingRendersInEditor(t *testing.T) {
	m := New(Options{})
	m.input.Focus()
	m.handleKey(tea.KeyPressMsg(tea.Key{Code: 'a', Text: "a"}))
	if m.input.Value() != "a" {
		t.Fatalf("input = %q", m.input.Value())
	}
}

func TestCtrlJInsertsNewline(t *testing.T) {
	m := New(Options{})
	m.input.SetValue("one")
	m.handleKey(ctrl('j'))
	if m.input.Value() != "one\n" {
		t.Fatalf("input = %q", m.input.Value())
	}
}

func TestSlashSuggestionsAndTabAccept(t *testing.T) {
	m := modelWithInput("/mo")
	m.handleKey(key(tea.KeyTab))
	if m.input.Value() != "/model" {
		t.Fatalf("input = %q", m.input.Value())
	}
}

func TestTypingDoesNotReachEditorWhilePicking(t *testing.T) {
	machine := fsm.New(nil, "inv")
	machine.Ctx.ModelPicker = &fsm.ModelPicker{List: &wire.ModelList{}}
	m := New(Options{})
	m.app = &driver.App{Fsm: machine}
	m.handleKey(tea.KeyPressMsg(tea.Key{Code: 'a', Text: "a"}))
	if m.input.Value() != "" {
		t.Fatalf("input = %q", m.input.Value())
	}
}

// suggestionModel builds a Model over an FSM holding a suggested command.
func suggestionModel(t *testing.T) (*Model, *driver.App) {
	t.Helper()
	machine := fsm.New(nil, "inv")
	machine.Ctx.Events = append(machine.Ctx.Events, conversation.ToolCall{
		ID: "s", Name: "suggest_command", Input: []byte(`{"command":"ls -la"}`),
	})
	app := &driver.App{Fsm: machine}
	app.Start(context.Background())
	t.Cleanup(app.Close)

	m := New(Options{})
	m.app = app
	m.input.Focus()
	return m, app
}

// drain handles the queued event as the running Bubble Tea loop would.
func drain(t *testing.T, app *driver.App) {
	t.Helper()
	select {
	case event := <-app.Events():
		app.HandleEvent(event)
	default:
		t.Fatal("no queued event")
	}
}

func TestSuggestedCommandKey(t *testing.T) {
	cases := map[string]struct {
		code        rune
		wantAction  fsm.ExitAction
		wantCommand string
	}{
		"blank enter executes": {tea.KeyEnter, fsm.ExitExecute, "ls -la"},
		"tab inserts":          {tea.KeyTab, fsm.ExitInsert, "ls -la"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			m, app := suggestionModel(t)
			m.handleKey(key(tc.code))
			drain(t, app)
			if !app.Exited() || app.ExitAction() != tc.wantAction || app.ExitCommand() != tc.wantCommand {
				t.Fatalf("exited=%v action=%v command=%q", app.Exited(), app.ExitAction(), app.ExitCommand())
			}
		})
	}
}

func TestTypingDisarmsCommandExecution(t *testing.T) {
	m, app := suggestionModel(t)
	m.input.SetValue("new question")
	m.handleKey(key(tea.KeyEnter))

	// Enter with text submits a message instead of executing the suggestion.
	select {
	case event := <-app.Events():
		if _, ok := event.(fsm.UserSubmit); !ok {
			t.Fatalf("event = %#v", event)
		}
	default:
		t.Fatal("no queued event")
	}
	if app.Exited() {
		t.Fatal("typed Enter executed the suggestion")
	}
}

func TestErrorStateOffersRetryAndShowsMessage(t *testing.T) {
	machine := fsm.New(nil, "inv")
	machine.State = fsm.AgentState{Kind: fsm.StateError, Err: "the model is broken"}
	app := &driver.App{Fsm: machine}
	app.Start(context.Background())
	defer app.Close()

	m := New(Options{})
	m.app = app
	m.width, m.height = 80, 24
	m.layout()
	m.input.Focus()

	if view := stripANSI(m.View().Content); !strings.Contains(view, "the model is broken") {
		t.Fatalf("view does not show the error:\n%s", view)
	}

	m.handleKey(key(tea.KeyEnter))
	select {
	case event := <-app.Events():
		if _, ok := event.(fsm.Retry); !ok {
			t.Fatalf("event = %#v, want Retry", event)
		}
	default:
		t.Fatal("no retry event queued")
	}
}

// TestWrapStyled checks the ANSI-aware wrapper used by the permission header
// and suggested command: every line fits the width, styles survive.
func TestWrapStyled(t *testing.T) {
	long := strings.Repeat("word ", 20)
	styled := lipgloss.NewStyle().Foreground(lipgloss.Color("1")).Render(long)
	lines := wrapStyled(styled, 20)
	if len(lines) < 2 {
		t.Fatalf("wrapped into %d lines, want several", len(lines))
	}
	for _, line := range lines {
		if width := lipgloss.Width(line); width > 20 {
			t.Fatalf("line is %d columns, want <= 20: %q", width, line)
		}
	}
	if short := wrapStyled("fits", 20); len(short) != 1 || short[0] != "fits" {
		t.Fatalf("short line wrapped: %v", short)
	}
}

// TestSlashTabAcceptsFirstSuggestion pins upstream's behavior: there is no
// suggestion cursor, Tab takes the top match.
func TestSlashTabAcceptsFirstSuggestion(t *testing.T) {
	m := modelWithInput("/")
	if got := m.slashSuggestions(); len(got) != 3 {
		t.Fatalf("suggestions = %v", got)
	}
	m.handleKey(key(tea.KeyTab))
	if got := m.input.Value(); got != "/help" {
		t.Fatalf("after tab: %q", got)
	}
}
