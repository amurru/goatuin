package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/amurru/goatuin/internal/client/diff"
	"github.com/amurru/goatuin/internal/client/driver"
	"github.com/amurru/goatuin/internal/client/filetracker"
	"github.com/amurru/goatuin/internal/client/fsm"
	"github.com/amurru/goatuin/internal/client/snapshots"
	"github.com/amurru/goatuin/internal/client/tools"
)

// undoTestModel builds a sized model whose executor has a snapshot store.
func undoTestModel(t *testing.T) (*Model, *snapshots.Store) {
	t.Helper()
	store, err := snapshots.Open(filepath.Join(t.TempDir(), "session-undo"))
	if err != nil {
		t.Fatal(err)
	}
	m := newSized(&driver.App{
		Fsm:    fsm.New(nil, "inv"),
		Config: driver.Config{Executor: &tools.Executor{Snapshot: store}},
	})
	return m, store
}

// snapshotFile writes content to a fresh file and backs it up.
func snapshotFile(t *testing.T, store *snapshots.Store, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "file.txt")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := store.EnsureSnapshot(path, []byte(content)); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestUndoOpensWithEntries(t *testing.T) {
	m, store := undoTestModel(t)
	snapshotFile(t, store, "a")
	snapshotFile(t, store, "b")

	m.runSlash("/undo")
	if m.undo == nil {
		t.Fatal("undo panel did not open")
	}
	if len(m.undo.entries) != 2 {
		t.Fatalf("entries = %v", m.undo.entries)
	}
	if m.undo.notice != "" {
		t.Fatalf("notice = %q", m.undo.notice)
	}
}

func TestUndoReportsWhenThereIsNothing(t *testing.T) {
	t.Run("no snapshots", func(t *testing.T) {
		m, _ := undoTestModel(t)
		m.runSlash("/undo")
		if m.undo == nil || !strings.Contains(m.undo.notice, "Nothing to undo") {
			t.Fatalf("undo = %+v", m.undo)
		}
	})

	t.Run("no store", func(t *testing.T) {
		m := newSized(&driver.App{Fsm: fsm.New(nil, "inv")})
		m.runSlash("/undo")
		if m.undo == nil || !strings.Contains(m.undo.notice, "unavailable") {
			t.Fatalf("undo = %+v", m.undo)
		}
	})

	t.Run("running turn", func(t *testing.T) {
		m, store := undoTestModel(t)
		snapshotFile(t, store, "a")
		m.app.Fsm.State = fsm.AgentState{Kind: fsm.StateTurn}
		m.runSlash("/undo")
		if m.undo == nil || !strings.Contains(m.undo.notice, "running") {
			t.Fatalf("undo = %+v", m.undo)
		}
	})

	t.Run("a notice dismisses on the next key", func(t *testing.T) {
		m, _ := undoTestModel(t)
		m.runSlash("/undo")
		m.handleUndoKey("x")
		if m.undo != nil {
			t.Fatal("notice panel did not dismiss")
		}
	})
}

func TestUndoCursorWraps(t *testing.T) {
	m, store := undoTestModel(t)
	snapshotFile(t, store, "a")
	snapshotFile(t, store, "b")
	m.runSlash("/undo")

	// Rows: two entries then "Restore all".
	want := []int{2, 1, 0, 2}
	for _, expected := range want {
		m.handleUndoKey("up")
		if m.undo.cursor != expected {
			t.Fatalf("cursor = %d, want %d", m.undo.cursor, expected)
		}
	}
	m.handleUndoKey("down")
	if m.undo.cursor != 0 {
		t.Fatalf("cursor = %d, want 0", m.undo.cursor)
	}
}

func TestUndoRestoresFile(t *testing.T) {
	m, store := undoTestModel(t)
	path := snapshotFile(t, store, "original")
	if err := os.WriteFile(path, []byte("agent changed it"), 0o644); err != nil {
		t.Fatal(err)
	}

	m.runSlash("/undo")
	m.handleUndoKey("enter")
	if m.undo.confirm == nil {
		t.Fatal("confirmation did not open")
	}
	if m.undo.confirm.warning != "" {
		t.Fatalf("warning = %q", m.undo.confirm.warning)
	}
	m.handleUndoKey("enter")

	if data, _ := os.ReadFile(path); string(data) != "original" {
		t.Fatalf("content = %q", data)
	}
	if !m.undo.restored[path] {
		t.Fatal("entry not marked restored")
	}
	if !strings.Contains(m.undo.notice, "Restored") {
		t.Fatalf("notice = %q", m.undo.notice)
	}
	if m.undo.confirm != nil {
		t.Fatal("confirmation stayed open")
	}
}

func TestUndoWarnsAboutDiskChanges(t *testing.T) {
	m, store := undoTestModel(t)
	path := snapshotFile(t, store, "original")

	tracker := &filetracker.Tracker{}
	tracker.RecordRead(path, []byte("original"), time.Now())
	m.app.Config.Executor.FileTracker = tracker
	if err := os.WriteFile(path, []byte("changed by the user"), 0o644); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}

	m.runSlash("/undo")
	m.handleUndoKey("enter")
	if m.undo.confirm.warning == "" {
		t.Fatal("no warning for a changed file")
	}
	if m.undo.confirm.cursor != 1 {
		t.Fatalf("cursor = %d, want Cancel by default", m.undo.confirm.cursor)
	}
	view := stripANSI(m.View().Content)
	if !strings.Contains(view, "Restore anyway") {
		t.Fatalf("view lacks the explicit action:\n%s", view)
	}
}

func TestUndoRestoreAll(t *testing.T) {
	m, store := undoTestModel(t)
	first := snapshotFile(t, store, "one")
	second := snapshotFile(t, store, "two")
	for _, path := range []string{first, second} {
		if err := os.WriteFile(path, []byte("changed"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	m.runSlash("/undo")
	m.undo.cursor = len(m.undo.entries)
	m.handleUndoKey("enter")
	if m.undo.confirm == nil || m.undo.confirm.target != nil {
		t.Fatalf("confirm = %+v", m.undo.confirm)
	}
	m.handleUndoKey("enter")

	for _, path := range []string{first, second} {
		data, _ := os.ReadFile(path)
		if string(data) != "one" && string(data) != "two" {
			t.Fatalf("%s content = %q", path, data)
		}
	}
	if m.undo.notice != "Restored 2 files." {
		t.Fatalf("notice = %q", m.undo.notice)
	}
}

func TestUndoDeletesCreatedFile(t *testing.T) {
	m, store := undoTestModel(t)
	path := filepath.Join(t.TempDir(), "new.txt")
	if _, err := store.EnsureTombstone(path); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("created by the agent"), 0o644); err != nil {
		t.Fatal(err)
	}

	m.runSlash("/undo")
	m.handleUndoKey("enter")
	if !strings.Contains(m.undo.confirm.warning, "created") {
		t.Fatalf("warning = %q", m.undo.confirm.warning)
	}
	m.undo.confirm.cursor = 0
	m.handleUndoKey("enter")

	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("file still exists: %v", err)
	}
	if !strings.Contains(m.undo.notice, "Deleted") {
		t.Fatalf("notice = %q", m.undo.notice)
	}
}

func TestUndoEsc(t *testing.T) {
	m, store := undoTestModel(t)
	snapshotFile(t, store, "a")
	m.runSlash("/undo")

	m.handleUndoKey("enter")
	if m.undo.confirm == nil {
		t.Fatal("confirmation did not open")
	}
	m.handleUndoKey("esc")
	if m.undo.confirm != nil {
		t.Fatal("confirmation did not close")
	}
	m.handleUndoKey("esc")
	if m.undo != nil {
		t.Fatal("panel did not close")
	}
}

func TestUndoGoldenViews(t *testing.T) {
	previous := time.Local
	time.Local = time.UTC
	t.Cleanup(func() { time.Local = previous })

	at := time.Date(2026, 12, 19, 10, 30, 0, 0, time.UTC)
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	entries := []snapshots.Entry{
		{OriginalPath: filepath.Join(cwd, "model.go"), SnapshotAt: at, SizeBytes: 2048},
		{OriginalPath: filepath.Join(cwd, "undo.go"), SnapshotAt: at.Add(-2 * time.Minute), SizeBytes: 512, Created: true},
	}

	t.Run("list", func(t *testing.T) {
		m := newSized(&driver.App{Fsm: fsm.New(nil, "inv")})
		m.undo = &undoState{
			entries:  entries,
			cursor:   0,
			restored: map[string]bool{entries[1].OriginalPath: true},
		}
		golden(t, "undo_list", stripANSI(m.View().Content))
	})

	t.Run("confirm", func(t *testing.T) {
		target := entries[0]
		old := "func one() {\n\treturn 1\n}\n"
		changed := "func one() {\n\treturn 2\n}\n"
		m := newSized(&driver.App{Fsm: fsm.New(nil, "inv")})
		m.undo = &undoState{
			entries: entries,
			confirm: &undoConfirm{
				target:  &target,
				preview: capUndoPreview(renderHunks(diff.ComputeEditPreview(old, changed))),
				warning: "This file changed on disk since the agent last saw it.",
				cursor:  1,
			},
			restored: map[string]bool{},
		}
		golden(t, "undo_confirm", stripANSI(m.View().Content))
	})
}
