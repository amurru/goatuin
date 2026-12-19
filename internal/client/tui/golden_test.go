package tui

// Golden views at fixed terminal sizes. The renderer is a port, not a
// frame-identical reproduction of ratatui, so these goldens pin this port's
// layout: a change is visible in review instead of slipping in.
//
// Update with: go test ./internal/client/tui -run TestGoldenViews -update

import (
	"flag"
	"os"
	"path/filepath"
	"testing"

	"github.com/amurru/goatuin/internal/client/conversation"
	"github.com/amurru/goatuin/internal/client/driver"
	"github.com/amurru/goatuin/internal/client/fsm"
	"github.com/amurru/goatuin/internal/protocol/wire"
)

var update = flag.Bool("update", false, "update golden files")

func golden(t *testing.T, name, content string) {
	t.Helper()
	path := filepath.Join("testdata", name+".golden")
	if *update {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read golden (run with -update to create): %v", err)
	}
	if content != string(want) {
		t.Fatalf("view differs from %s:\n--- got ---\n%s\n--- want ---\n%s", path, content, want)
	}
}

func newSized(app *driver.App) *Model {
	m := New(Options{})
	m.app = app
	m.width, m.height = 80, 24
	m.layout()
	return m
}

func TestGoldenViews(t *testing.T) {
	t.Run("idle", func(t *testing.T) {
		m := newSized(&driver.App{Fsm: fsm.New(nil, "inv")})
		golden(t, "idle", stripANSI(m.View().Content))
	})

	t.Run("streaming", func(t *testing.T) {
		machine := fsm.New(nil, "inv")
		machine.State = fsm.AgentState{Kind: fsm.StateTurn, Stream: fsm.PhaseStreaming}
		machine.Ctx.Events = []conversation.Event{
			conversation.UserMessage{Content: "write a haiku"},
			conversation.Text{Content: "Here is one:"},
		}
		machine.Ctx.CurrentResponse = "Roses are red"
		m := newSized(&driver.App{Fsm: machine})
		golden(t, "streaming", stripANSI(m.View().Content))
	})

	t.Run("markdown", func(t *testing.T) {
		machine := fsm.New(nil, "inv")
		machine.State = fsm.AgentState{Kind: fsm.StateTurn, Stream: fsm.PhaseStreaming}
		machine.Ctx.Events = []conversation.Event{
			conversation.UserMessage{Content: "show me markdown"},
			conversation.Text{Content: "# Heading\n\nSome **bold** text and `inline code`.\n\n- first\n- second"},
		}
		machine.Ctx.CurrentResponse = "```go\nfmt.Println(\"hi\")\n```"
		m := newSized(&driver.App{Fsm: machine})
		golden(t, "markdown", stripANSI(m.View().Content))
	})

	t.Run("permission", func(t *testing.T) {
		machine := fsm.New(nil, "inv")
		machine.Ctx.Events = []conversation.Event{
			conversation.UserMessage{Content: "clean up the build dir"},
			conversation.Text{Content: "I'll remove the stale output."},
			conversation.ToolCall{ID: "t1", Name: "execute_shell_command", Input: []byte(`{"command":"rm -rf build"}`)},
		}
		m := newSized(&driver.App{Fsm: machine})
		m.permission = &permissionPrompt{
			tool:    fakeFileTool{name: "write_file", rule: "Write", path: "/tmp/notes.md"},
			respond: func(fsm.PermissionChoice) {},
		}
		golden(t, "permission", stripANSI(m.View().Content))
	})

	t.Run("picker", func(t *testing.T) {
		machine := fsm.New(nil, "inv")
		machine.Ctx.ModelPicker = &fsm.ModelPicker{List: &wire.ModelList{
			Default: "fast",
			Models: []wire.ModelInfo{
				{Alias: "fast", Name: "Comet", Description: "Fastest model"},
				{Alias: "deep", Name: "Constellation", Description: "Deeper reasoning"},
			},
		}}
		m := newSized(&driver.App{Fsm: machine})
		m.pickerCursor = 1
		golden(t, "picker", stripANSI(m.View().Content))
	})

	t.Run("slash", func(t *testing.T) {
		m := newSized(&driver.App{Fsm: fsm.New(nil, "inv")})
		m.input.SetValue("/mo")
		golden(t, "slash", stripANSI(m.View().Content))
	})

	t.Run("tool preview", func(t *testing.T) {
		machine := fsm.New(nil, "inv")
		machine.Ctx.Events = []conversation.Event{
			conversation.ToolCall{ID: "t1", Name: "execute_shell_command", Input: []byte(`{"command":"make test"}`)},
		}
		manager := machine.Ctx.Tools
		manager.Insert("t1", fakeTool{name: "execute_shell_command", rule: "Shell"})
		tracked, _ := manager.Get("t1")
		tracked.State = fsm.ToolExecuting
		exitCode := 0
		tracked.Preview = &fsm.Preview{Shell: &fsm.ShellPreview{Lines: []string{"building...", "ok"}, ExitCode: &exitCode}}
		m := newSized(&driver.App{Fsm: machine})
		golden(t, "tool_preview", stripANSI(m.View().Content))
	})
}
