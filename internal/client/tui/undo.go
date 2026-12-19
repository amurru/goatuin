package tui

// /undo: restore files the agent changed this session.
//
// The list and the confirmation are local to the TUI, unlike /model's picker:
// the snapshot store belongs to the tool executor, and a restore is a local
// filesystem action, not a conversation event. Entries are read from the
// executor's store every time the panel opens, so it follows /new and resume.

import (
	"fmt"
	"os"
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/amurru/goatuin/internal/client/diff"
	"github.com/amurru/goatuin/internal/client/filetracker"
	"github.com/amurru/goatuin/internal/client/snapshots"
)

// undoPreviewLines caps the diff shown in the confirmation.
const undoPreviewLines = 15

// undoState is the open /undo panel: the snapshot list, or the confirmation
// for one entry (or all of them), plus the result of the last restore.
type undoState struct {
	entries []snapshots.Entry
	cursor  int
	confirm *undoConfirm
	notice  string
	// restored marks entries restored in this panel, for the list markers.
	restored map[string]bool
}

// undoConfirm asks before restoring; a nil target means every snapshot.
type undoConfirm struct {
	target  *snapshots.Entry
	preview []string
	warning string
	cursor  int // 0 restore, 1 cancel
}

// snapshotStore is the session's backup store, through the tool executor.
func (m *Model) snapshotStore() *snapshots.Store {
	if m.app == nil || m.app.Config.Executor == nil {
		return nil
	}
	return m.app.Config.Executor.Snapshot
}

// openUndo opens the panel, or reports why it cannot.
func (m *Model) openUndo() {
	if m.inTurn() {
		m.undo = &undoState{notice: "Cannot undo while the agent is running."}
		return
	}
	store := m.snapshotStore()
	if store == nil {
		m.undo = &undoState{notice: "Snapshots are unavailable for this session."}
		return
	}
	entries := store.Entries()
	if len(entries) == 0 {
		m.undo = &undoState{notice: "Nothing to undo in this session."}
		return
	}
	m.undo = &undoState{entries: entries, restored: map[string]bool{}}
}

// handleUndoKey handles keys while the panel is open.
func (m *Model) handleUndoKey(key string) tea.Cmd {
	state := m.undo
	if state.confirm != nil {
		return m.handleUndoConfirmKey(key)
	}
	if key == "ctrl+c" {
		return tea.Quit
	}
	// A notice-only panel dismisses on the next key, so it never traps the
	// input.
	if len(state.entries) == 0 {
		m.undo = nil
		return nil
	}
	// "Restore all" is one extra row when there is more than one entry.
	rows := len(state.entries)
	if rows > 1 {
		rows++
	}
	switch key {
	case "up":
		state.cursor = (state.cursor + rows - 1) % rows
	case "down":
		state.cursor = (state.cursor + 1) % rows
	case "enter":
		if state.cursor >= len(state.entries) {
			m.startUndoConfirm(nil)
		} else {
			entry := state.entries[state.cursor]
			m.startUndoConfirm(&entry)
		}
	case "esc":
		m.undo = nil
	}
	return nil
}

// handleUndoConfirmKey handles keys in the restore confirmation.
func (m *Model) handleUndoConfirmKey(key string) tea.Cmd {
	confirm := m.undo.confirm
	switch key {
	case "ctrl+c":
		return tea.Quit
	case "up", "down":
		confirm.cursor = (confirm.cursor + 1) % 2
	case "esc":
		m.undo.confirm = nil
	case "enter":
		if confirm.cursor == 1 {
			m.undo.confirm = nil
			return nil
		}
		m.restoreUndo(confirm.target)
	}
	return nil
}

// startUndoConfirm builds the confirmation and its diff preview.
func (m *Model) startUndoConfirm(target *snapshots.Entry) {
	confirm := &undoConfirm{target: target}
	if target == nil {
		m.fillUndoConfirmAll(confirm)
	} else {
		m.fillUndoConfirmOne(confirm, *target)
	}
	// A warning means restoring can lose someone's work: default to Cancel.
	if confirm.warning != "" {
		confirm.cursor = 1
	}
	m.undo.confirm = confirm
}

// fillUndoConfirmOne previews restoring one entry.
func (m *Model) fillUndoConfirmOne(confirm *undoConfirm, entry snapshots.Entry) {
	current, err := os.ReadFile(entry.OriginalPath)
	missing := os.IsNotExist(err)
	var oldContent string
	switch {
	case missing:
		confirm.warning = "The file is missing; restoring recreates it."
	case err != nil:
		confirm.warning = "Cannot read the file: " + err.Error()
	default:
		oldContent = string(current)
	}

	var newContent string
	if entry.Created {
		// Restoring deletes a file the agent created; the preview shows the
		// content that goes away.
		confirm.preview = capUndoPreview(renderHunks(diff.ComputeEditPreview(oldContent, "")))
		if missing {
			confirm.warning = "The agent created this file and it is already missing; restoring does nothing."
		} else {
			confirm.warning = "The agent created this file; restoring deletes it."
		}
		return
	}

	store := m.snapshotStore()
	if store == nil {
		confirm.warning = "Snapshots are unavailable for this session."
		return
	}
	snapshot, err := store.ReadSnapshot(entry.OriginalPath)
	if err != nil {
		confirm.warning = err.Error()
		return
	}
	newContent = string(snapshot)
	confirm.preview = capUndoPreview(renderHunks(diff.ComputeEditPreview(oldContent, newContent)))
	if warning := m.undoFreshnessWarning(entry.OriginalPath); warning != "" && confirm.warning == "" {
		confirm.warning = warning
	}
}

// fillUndoConfirmAll summarizes restoring every entry.
func (m *Model) fillUndoConfirmAll(confirm *undoConfirm) {
	entries := m.undo.entries
	created := 0
	var stale []string
	for _, entry := range entries {
		if entry.Created {
			created++
		}
		if m.undoFreshnessWarning(entry.OriginalPath) != "" {
			stale = append(stale, displayPath(entry.OriginalPath))
		}
	}
	summary := fmt.Sprintf(" %d files will be restored", len(entries)-created)
	if created > 0 {
		summary += fmt.Sprintf(", %d created by the agent will be deleted", created)
	}
	confirm.preview = []string{dimStyle.Render(summary)}
	for i, entry := range entries {
		if i == 8 {
			confirm.preview = append(confirm.preview, dimStyle.Render(fmt.Sprintf("  ... %d more files", len(entries)-i)))
			break
		}
		action := "restore"
		if entry.Created {
			action = "delete"
		}
		confirm.preview = append(confirm.preview, "  "+dimStyle.Render(fmt.Sprintf("%s (%s)", displayPath(entry.OriginalPath), action)))
	}
	if len(stale) > 0 {
		confirm.warning = fmt.Sprintf("%d files changed on disk since the agent last saw them: %s", len(stale), strings.Join(stale, ", "))
	}
}

// undoFreshnessWarning reports a file that changed on disk since the agent's
// last read or edit. NotRead (no tracker state, e.g. an old resumed session)
// is not a warning.
func (m *Model) undoFreshnessWarning(path string) string {
	if m.app == nil || m.app.Config.Executor == nil || m.app.Config.Executor.FileTracker == nil {
		return ""
	}
	freshness, err := m.app.Config.Executor.FileTracker.CheckFreshness(path)
	if err != nil || freshness != filetracker.Stale {
		return ""
	}
	return "This file changed on disk since the agent last saw it."
}

// restoreUndo performs the confirmed restore and returns to the list.
func (m *Model) restoreUndo(target *snapshots.Entry) {
	state := m.undo
	state.confirm = nil
	if state.restored == nil {
		state.restored = map[string]bool{}
	}
	store := m.snapshotStore()
	if store == nil {
		state.notice = "Snapshots are unavailable for this session."
		return
	}
	if target == nil {
		restored, failures := store.RestoreAll()
		for _, path := range restored {
			state.restored[path] = true
		}
		state.notice = fmt.Sprintf("Restored %d files.", len(restored))
		if len(failures) > 0 {
			state.notice = fmt.Sprintf("Restored %d files, %d failed: %s", len(restored), len(failures), failures[0])
		}
	} else {
		path := target.OriginalPath
		if err := store.Restore(path); err != nil {
			state.notice = "Restore failed: " + err.Error()
		} else if target.Created {
			state.restored[path] = true
			state.notice = "Deleted " + displayPath(path) + "."
		} else {
			state.restored[path] = true
			state.notice = "Restored " + displayPath(path) + "."
		}
	}
	// The manifest keeps every entry, so the same file can be restored again;
	// re-read it in case another invocation changed it.
	state.entries = store.Entries()
	if state.cursor >= len(state.entries) && len(state.entries) > 1 {
		state.cursor = len(state.entries) // keep "Restore all" selected
	} else if state.cursor >= len(state.entries) {
		state.cursor = 0
	}
}

// capUndoPreview limits a rendered diff to the panel's preview size.
func capUndoPreview(lines []string) []string {
	if len(lines) <= undoPreviewLines {
		return lines
	}
	capped := append([]string(nil), lines[:undoPreviewLines]...)
	return append(capped, dimStyle.Render(fmt.Sprintf("  ... %d more lines", len(lines)-undoPreviewLines)))
}

// renderUndo renders the /undo panel below the conversation.
func (m *Model) renderUndo() string {
	state := m.undo
	var builder strings.Builder
	builder.WriteString("\n")
	if state.confirm != nil {
		m.renderUndoConfirm(&builder, state.confirm)
		return builder.String()
	}

	builder.WriteString("  " + boldStyle.Render("Undo a file change:") + "\n")
	if state.notice != "" {
		builder.WriteString("  " + dimStyle.Render(state.notice) + "\n")
	}
	for i, entry := range state.entries {
		label := m.undoEntryLabel(entry, state.restored[entry.OriginalPath])
		if i == state.cursor {
			builder.WriteString("    " + reversedLineStyle.Render(label))
		} else {
			builder.WriteString("    " + label)
		}
		builder.WriteString("\n")
	}
	if len(state.entries) > 1 {
		label := fmt.Sprintf("Restore all (%d files)", len(state.entries))
		if state.cursor == len(state.entries) {
			builder.WriteString("    " + reversedLineStyle.Render(label))
		} else {
			builder.WriteString("    " + label)
		}
		builder.WriteString("\n")
	}
	builder.WriteString("  " + dimStyle.Render("[Esc] Close") + "\n")
	return builder.String()
}

// undoEntryLabel is one list row: path, snapshot time, size or created note.
func (m *Model) undoEntryLabel(entry snapshots.Entry, restored bool) string {
	path := displayPath(entry.OriginalPath)
	at := entry.SnapshotAt.Local().Format("2006-01-02 15:04")
	action := fmt.Sprintf("%s, %s", at, formatBytes(entry.SizeBytes))
	if entry.Created {
		action = fmt.Sprintf("%s, created", at)
	}
	if restored {
		action += " - restored"
	}
	return fmt.Sprintf("%s  (%s)", path, action)
}

// renderUndoConfirm renders the restore confirmation.
func (m *Model) renderUndoConfirm(builder *strings.Builder, confirm *undoConfirm) {
	title := "Restore all files?"
	if confirm.target != nil {
		title = "Restore " + displayPath(confirm.target.OriginalPath) + "?"
	}
	builder.WriteString("  " + boldStyle.Render(title) + "\n")
	if confirm.warning != "" {
		builder.WriteString("  " + errorStyle.Render(confirm.warning) + "\n")
	}
	for _, line := range confirm.preview {
		builder.WriteString(line + "\n")
	}
	options := []string{"Restore", "Cancel"}
	if confirm.warning != "" {
		options[0] = "Restore anyway"
	}
	for i, option := range options {
		if i == confirm.cursor {
			builder.WriteString("    " + reversedLineStyle.Render(option))
		} else {
			builder.WriteString("    " + option)
		}
		builder.WriteString("\n")
	}
	builder.WriteString("  " + dimStyle.Render("[Esc] Back") + "\n")
}

// formatBytes humanizes a size for the undo list.
func formatBytes(size uint64) string {
	switch {
	case size < 1024:
		return fmt.Sprintf("%d B", size)
	case size < 1024*1024:
		return fmt.Sprintf("%.1f KiB", float64(size)/1024)
	default:
		return fmt.Sprintf("%.1f MiB", float64(size)/(1024*1024))
	}
}
