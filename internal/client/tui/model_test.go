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
		tool:    fakeTool{name: "read_file", rule: "Read"},
		respond: func(choice fsm.PermissionChoice) { answer = choice },
	}

	m.handleKey(key(tea.KeyDown))
	m.handleKey(key(tea.KeyEnter))
	if answer != fsm.ChoiceAllowForSession {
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
