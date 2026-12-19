package driver

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/amurru/goatuin/internal/client/fsm"
	"github.com/amurru/goatuin/internal/client/permissions"
	"github.com/amurru/goatuin/internal/client/session"
	"github.com/amurru/goatuin/internal/client/snapshots"
	"github.com/amurru/goatuin/internal/client/tools"
)

// fakeTool is a minimal fsm.ToolCall for permission tests.
type fakeTool struct {
	name   string
	target string
}

func (f fakeTool) Name() string                         { return f.name }
func (f fakeTool) Capability() string                   { return "" }
func (f fakeTool) RuleName() string                     { return "Shell" }
func (f fakeTool) ResolvedFilePath() (string, bool)     { return "", false }
func (f fakeTool) DisplayTarget() string                { return f.target }
func (f fakeTool) ShellTimeout() (time.Duration, bool)  { return 0, false }
func (f fakeTool) MatchesRule(permissions.Rule) bool    { return true }
func (f fakeTool) AllCoveredBy([]permissions.Rule) bool { return true }

// recordingUI notes whether the permission dialog opened.
type recordingUI struct {
	asked   bool
	respond func(fsm.PermissionChoice)
}

func (u *recordingUI) Text(string)                      {}
func (u *recordingUI) Status(string)                    {}
func (u *recordingUI) ToolCall(string, json.RawMessage) {}
func (u *recordingUI) TurnEnded()                       {}
func (u *recordingUI) AskPermission(_ fsm.ToolCall, respond func(fsm.PermissionChoice)) {
	u.asked = true
	u.respond = respond
}

// nextResolved reads the permission event checkPermission queued.
func nextResolved(t *testing.T, app *App) fsm.PermissionResolved {
	t.Helper()
	select {
	case event := <-app.events:
		resolved, ok := event.(fsm.PermissionResolved)
		if !ok {
			t.Fatalf("event = %#v, want PermissionResolved", event)
		}
		return resolved
	default:
		t.Fatal("no permission event queued")
	}
	return fsm.PermissionResolved{}
}

// newTestApp starts an App around a fresh FSM.
func newTestApp(t *testing.T, config Config) (*App, *recordingUI) {
	t.Helper()
	ui := &recordingUI{}
	app := New(fsm.New(nil, "inv"), nil, nil, config, ui)
	app.Start(context.Background())
	t.Cleanup(app.Close)
	return app, ui
}

// TestCheckPermissionSkillFastPath ports upstream's rule that a skill is
// only text unless it embeds commands: text-only skills load without asking,
// command-running ones go through the resolver.
func TestCheckPermissionSkillFastPath(t *testing.T) {
	app, ui := newTestApp(t, Config{
		SkillRunsCommands: func(name string) bool { return name == "danger" },
	})

	app.checkPermission(fsm.CheckPermission{ToolID: "t1", Tool: fakeTool{name: "load_skill", target: "safe"}})
	if resolved := nextResolved(t, app); resolved.Response != fsm.ResponseAllowed {
		t.Fatalf("text-only skill resolved %v, want allowed", resolved.Response)
	}
	if ui.asked {
		t.Fatal("text-only skill opened the permission dialog")
	}

	app.checkPermission(fsm.CheckPermission{ToolID: "t2", Tool: fakeTool{name: "load_skill", target: "danger"}})
	if resolved := nextResolved(t, app); resolved.Response != fsm.ResponseAsk {
		t.Fatalf("command skill resolved %v, want ask", resolved.Response)
	}
	if !ui.asked {
		t.Fatal("command-running skill did not open the permission dialog")
	}
}

// TestCheckPermissionYoloOverridesRules pins upstream's resolution order:
// yolo and session grants are checked before the rule files.
func TestCheckPermissionYoloOverridesRules(t *testing.T) {
	dir := t.TempDir()
	rules := []byte("[permissions]\ndeny = [\"Shell\"]\n")
	if err := os.MkdirAll(filepath.Join(dir, ".atuin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".atuin", "permissions.ai.toml"), rules, 0o644); err != nil {
		t.Fatal(err)
	}
	resolver := permissions.NewResolver(dir, "")
	shell := fakeTool{name: "execute_shell_command", target: "ls"}

	t.Run("deny wins without yolo", func(t *testing.T) {
		app, ui := newTestApp(t, Config{Resolver: resolver})
		app.checkPermission(fsm.CheckPermission{ToolID: "t1", Tool: shell})
		if resolved := nextResolved(t, app); resolved.Response != fsm.ResponseDenied {
			t.Fatalf("resolved %v, want denied", resolved.Response)
		}
		if ui.asked {
			t.Fatal("denied tool opened the dialog")
		}
	})

	t.Run("yolo overrides the deny", func(t *testing.T) {
		app, ui := newTestApp(t, Config{Resolver: resolver, Yolo: true})
		app.checkPermission(fsm.CheckPermission{ToolID: "t1", Tool: shell})
		if resolved := nextResolved(t, app); resolved.Response != fsm.ResponseAllowed {
			t.Fatalf("resolved %v, want allowed", resolved.Response)
		}
		if ui.asked {
			t.Fatal("yolo tool opened the dialog")
		}
	})
}

// /new archives the session; the snapshot store must move to the new one,
// or later edits would back up into the archived session's directory.
func TestArchiveSessionMovesTheSnapshotStore(t *testing.T) {
	ctx := context.Background()
	sessionStore, err := session.OpenMemory(ctx, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sessionStore.Close() })
	manager := session.NewManager(session.NewLocalService(sessionStore), nil, nil)

	root := t.TempDir()
	store, err := snapshots.Open(filepath.Join(root, manager.SessionID()))
	if err != nil {
		t.Fatal(err)
	}
	app, _ := newTestApp(t, Config{Executor: &tools.Executor{Snapshot: store}})
	app.Sessions = manager

	before := manager.SessionID()
	app.execute(fsm.ArchiveSession{})

	if manager.SessionID() == before {
		t.Fatal("session did not change")
	}
	want := filepath.Join(root, manager.SessionID())
	if got := app.Config.Executor.Snapshot.SessionDir(); got != want {
		t.Fatalf("snapshot dir = %q, want %q", got, want)
	}
}
