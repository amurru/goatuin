package tui

import (
	"context"
	"regexp"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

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
	rendered := stripANSI(strings.Join(renderEvents(events), "\n"))
	for _, want := range []string{
		"> list files",
		"here you go",
		"⏺ suggest_command",
		"ls -la",
		"list",
		"⚠ danger: high - careful",
		"⎿ line one",
		"[new invocation]",
		"/deploy",
		"system note",
	} {
		if !strings.Contains(rendered, want) {
			t.Errorf("rendered output is missing %q:\n%s", want, rendered)
		}
	}
}

func TestDescribeToolCall(t *testing.T) {
	cases := map[string]struct {
		input string
		want  string
	}{
		"read_file":             {`{"file_path":"/tmp/a.go"}`, "/tmp/a.go"},
		"edit_file":             {`{"file_path":"/tmp/a.go"}`, "/tmp/a.go"},
		"write_file":            {`{"file_path":"/tmp/a.go"}`, "/tmp/a.go"},
		"execute_shell_command": {`{"command":"make test"}`, "$ make test"},
		"atuin_history":         {`{"query":"git"}`, "(git)"},
		"load_skill":            {`{"name":"deploy"}`, "(deploy)"},
		"web_search":            {`{"query":"atuin"}`, "(atuin)"},
		"web_scrape":            {`{"url":"https://atuin.sh"}`, "(https://atuin.sh)"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			rendered := stripANSI(strings.Join(describeToolCall(name, []byte(tc.input)), "\n"))
			if !strings.Contains(rendered, tc.want) {
				t.Fatalf("rendered %q, want it to contain %q", rendered, tc.want)
			}
		})
	}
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

func TestRecall(t *testing.T) {
	m := New(Options{})
	m.recall = []string{"first", "second"}
	m.recallIndex = len(m.recall)

	m.recallPrevious()
	if got := m.input.Value(); got != "second" {
		t.Fatalf("after one up: %q", got)
	}
	m.recallPrevious()
	if got := m.input.Value(); got != "first" {
		t.Fatalf("after two ups: %q", got)
	}
	m.recallNext()
	if got := m.input.Value(); got != "second" {
		t.Fatalf("after down: %q", got)
	}
	m.recallNext()
	if got := m.input.Value(); got != "" {
		t.Fatalf("after two downs: %q", got)
	}
}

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
	if m.input.Value() != "/model " {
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

func TestSlashSuggestionArrows(t *testing.T) {
	m := modelWithInput("/")
	if got := m.slashSuggestions(); len(got) != 3 {
		t.Fatalf("suggestions = %v", got)
	}

	m.handleKey(key(tea.KeyDown))
	m.handleKey(key(tea.KeyDown))
	m.handleKey(key(tea.KeyTab))
	if got := m.input.Value(); got != "/new " {
		t.Fatalf("after two downs + tab: %q", got)
	}

	m = modelWithInput("/")
	m.handleKey(key(tea.KeyUp))
	m.handleKey(key(tea.KeyTab))
	if got := m.input.Value(); got != "/new " {
		t.Fatalf("after up-wrap + tab: %q", got)
	}

	// Typing a narrower query resets an out-of-range selection.
	m = modelWithInput("/")
	m.handleKey(key(tea.KeyDown))
	m.handleKey(key(tea.KeyDown))
	m.input.SetValue("/mo")
	m.handleKey(tea.KeyPressMsg(tea.Key{Code: 'd', Text: "d"}))
	if _, ok := m.selectedSuggestion(); !ok || m.slashCursor != 0 {
		t.Fatalf("cursor = %d", m.slashCursor)
	}
}
