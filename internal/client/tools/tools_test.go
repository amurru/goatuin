package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/amurru/goatuin/internal/client/filetracker"
	"github.com/amurru/goatuin/internal/client/fsm"
	"github.com/amurru/goatuin/internal/client/snapshots"
)

var testRegistry = Registry{}

func parse(t *testing.T, name, input string) toolCall {
	t.Helper()
	call, err := testRegistry.Parse(name, json.RawMessage(input))
	if err != nil {
		t.Fatalf("Parse(%s, %s): %v", name, input, err)
	}
	return call.(toolCall)
}

func TestParseRead(t *testing.T) {
	call := parse(t, "read_file", `{"file_path":"/tmp/a.go"}`).(ReadCall)
	if call.Path != "/tmp/a.go" || call.Offset != 0 || call.Limit != DefaultFileReadLines {
		t.Fatalf("call = %+v", call)
	}
	call = parse(t, "read_file", `{"file_path":"/tmp/a.go","offset":5,"limit":5000}`).(ReadCall)
	if call.Offset != 5 || call.Limit != MaxFileReadLines {
		t.Fatalf("call = %+v", call)
	}
	if _, err := testRegistry.Parse("read_file", json.RawMessage(`{}`)); err == nil {
		t.Fatal("missing file_path accepted")
	}
}

func TestParseEdit(t *testing.T) {
	call := parse(t, "edit_file", `{"file_path":"/tmp/a.go","old_string":"a","new_string":"b","replace_all":true}`).(EditCall)
	if call.OldString != "a" || call.NewString != "b" || !call.ReplaceAll {
		t.Fatalf("call = %+v", call)
	}
	for _, input := range []string{
		`{"old_string":"a","new_string":"b"}`,
		`{"file_path":"x","new_string":"b"}`,
		`{"file_path":"x","old_string":"a"}`,
	} {
		if _, err := testRegistry.Parse("edit_file", json.RawMessage(input)); err == nil {
			t.Fatalf("accepted %s", input)
		}
	}
}

func TestParseShell(t *testing.T) {
	call := parse(t, "execute_shell_command", `{"command":"ls","shell":"zsh","timeout":120}`).(ShellCall)
	if call.Shell != "zsh" || call.TimeoutSecs != 120 {
		t.Fatalf("call = %+v", call)
	}
	call = parse(t, "execute_shell_command", `{"command":"ls"}`).(ShellCall)
	if call.Shell != "bash" || call.TimeoutSecs != 30 {
		t.Fatalf("defaults = %+v", call)
	}
	call = parse(t, "execute_shell_command", `{"command":"ls","timeout":9999}`).(ShellCall)
	if call.TimeoutSecs != 600 {
		t.Fatalf("clamp = %+v", call)
	}
}

func TestParseHistory(t *testing.T) {
	call := parse(t, "atuin_history", `{"query":"git","filter_modes":["host"],"limit":1}`).(HistoryCall)
	if call.Query != "git" || call.Limit != 1 || len(call.FilterModes) != 1 {
		t.Fatalf("call = %+v", call)
	}
	call = parse(t, "atuin_history", `{"query":"git"}`).(HistoryCall)
	if call.Limit != DefaultHistoryResults {
		t.Fatalf("default limit = %d", call.Limit)
	}
	call = parse(t, "atuin_history", `{"query":"git","limit":500}`).(HistoryCall)
	if call.Limit != MaxHistoryResults {
		t.Fatalf("clamped limit = %d", call.Limit)
	}
	for _, input := range []string{
		`{"query":"x","extra":1}`,
		`{"query":"x","filter_modes":["nope"]}`,
		`{"filter_modes":["global"]}`,
	} {
		if _, err := testRegistry.Parse("atuin_history", json.RawMessage(input)); err == nil {
			t.Fatalf("accepted %s", input)
		}
	}
}

func TestParseUnknownTool(t *testing.T) {
	if _, err := testRegistry.Parse("execute_socket_command", json.RawMessage(`{}`)); err == nil ||
		!strings.Contains(err.Error(), "Unknown tool call") {
		t.Fatalf("err = %v", err)
	}
}

func TestRegistryKind(t *testing.T) {
	cases := map[string]fsm.ToolKind{
		"read_file":             fsm.ToolClient,
		"execute_shell_command": fsm.ToolClient,
		"web_search":            fsm.ToolServer,
		"suggest_command":       fsm.ToolUnknown,
		"nonsense":              fsm.ToolUnknown,
	}
	for name, want := range cases {
		if got := testRegistry.Kind(name); got != want {
			t.Errorf("Kind(%q) = %v, want %v", name, got, want)
		}
	}
}

func TestExpandPath(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("no home directory")
	}
	if got := ExpandPath("~/x"); got != filepath.Join(home, "x") {
		t.Fatalf("got %q", got)
	}
	if got := ExpandPath("/absolute"); got != "/absolute" {
		t.Fatalf("got %q", got)
	}
}

func TestResolveToolPathFollowsSymlinks(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	if err := os.Mkdir(target, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}

	resolved := ResolveToolPath(filepath.Join(link, "file.txt"))
	expected := filepath.Join(target, "file.txt")
	if resolved != expected {
		t.Fatalf("resolved = %q, want %q", resolved, expected)
	}
}

func TestFileMatchesScope(t *testing.T) {
	dir := t.TempDir()
	filename := filepath.Join(dir, "notes.md")
	if err := os.WriteFile(filename, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)

	cases := map[string]bool{
		"*.md":                     true,
		"notes.md":                 true,
		"*.go":                     false,
		"**/*.md":                  true,
		filename:                   true,
		filepath.Join(dir, "*.md"): true,
	}
	for scope, want := range cases {
		if got := FileMatchesScope(filename, scope); got != want {
			t.Errorf("FileMatchesScope(%q, %q) = %v, want %v", filename, scope, got, want)
		}
	}
}

func TestGlobMatch(t *testing.T) {
	cases := []struct {
		pattern, name string
		want          bool
	}{
		{"*.md", "a.md", true},
		{"*.md", "a/b.md", false},
		{"**/*.md", "a/b/c.md", true},
		{"a?c", "abc", true},
		{"a?c", "a/c", false},
		{"[abc].go", "b.go", true},
		{"[!abc].go", "d.go", true},
	}
	for _, tc := range cases {
		if got := globMatch(tc.pattern, tc.name); got != tc.want {
			t.Errorf("globMatch(%q, %q) = %v, want %v", tc.pattern, tc.name, got, tc.want)
		}
	}
}

func newExecutor(t *testing.T) (*Executor, *filetracker.Tracker) {
	t.Helper()
	tracker := &filetracker.Tracker{}
	return &Executor{FileTracker: tracker}, tracker
}

func recordRead(t *testing.T, tracker *filetracker.Tracker, path string) {
	t.Helper()
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	tracker.RecordRead(path, content, info.ModTime())
}

func TestExecuteRead(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "file.txt")
	if err := os.WriteFile(path, []byte("line1\nline2\nline3\nline4\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	executor, _ := newExecutor(t)

	outcome := executor.ExecuteRead(ReadCall{Path: path, Offset: 1, Limit: 2})
	if outcome.Kind != OutcomeSuccess {
		t.Fatalf("outcome = %+v", outcome)
	}
	if outcome.Text != "2\tline2\n3\tline3" {
		t.Fatalf("text = %q", outcome.Text)
	}

	missing := executor.ExecuteRead(ReadCall{Path: filepath.Join(dir, "missing"), Limit: 1})
	if missing.Kind != OutcomeError || !strings.Contains(missing.Text, "file does not exist") {
		t.Fatalf("missing = %+v", missing)
	}

	directory := executor.ExecuteRead(ReadCall{Path: dir, Limit: 1})
	if directory.Kind != OutcomeSuccess || !strings.Contains(directory.Text, "file.txt") {
		t.Fatalf("directory = %+v", directory)
	}
}

func TestExecuteEdit(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "file.txt")
	if err := os.WriteFile(path, []byte("alpha beta alpha\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	executor, tracker := newExecutor(t)

	// Unread file: refuse.
	outcome, _ := executor.ExecuteEdit(EditCall{Path: path, OldString: "alpha", NewString: "gamma"})
	if outcome.Kind != OutcomeError || !strings.Contains(outcome.Text, "has not been read") {
		t.Fatalf("unread outcome = %+v", outcome)
	}

	recordRead(t, tracker, path)

	// Multiple matches without replace_all: refuse.
	outcome, _ = executor.ExecuteEdit(EditCall{Path: path, OldString: "alpha", NewString: "gamma"})
	if outcome.Kind != OutcomeError || !strings.Contains(outcome.Text, "replace_all") {
		t.Fatalf("multi outcome = %+v", outcome)
	}

	// Missing old_string: refuse.
	outcome, _ = executor.ExecuteEdit(EditCall{Path: path, OldString: "nope", NewString: "x"})
	if outcome.Kind != OutcomeError || !strings.Contains(outcome.Text, "not found") {
		t.Fatalf("not-found outcome = %+v", outcome)
	}

	// Empty old_string: refuse.
	outcome, _ = executor.ExecuteEdit(EditCall{Path: path, OldString: "", NewString: "x"})
	if outcome.Kind != OutcomeError || !strings.Contains(outcome.Text, "must not be empty") {
		t.Fatalf("empty outcome = %+v", outcome)
	}

	// replace_all succeeds and returns the new content.
	outcome, newContent := executor.ExecuteEdit(EditCall{Path: path, OldString: "alpha", NewString: "gamma", ReplaceAll: true})
	if outcome.Kind != OutcomeSuccess || strings.Count(string(newContent), "gamma") != 2 {
		t.Fatalf("replace outcome = %+v, content = %q", outcome, newContent)
	}
	onDisk, _ := os.ReadFile(path)
	if string(onDisk) != string(newContent) {
		t.Fatalf("disk = %q, returned = %q", onDisk, newContent)
	}
}

func TestExecuteWrite(t *testing.T) {
	dir := t.TempDir()
	executor, tracker := newExecutor(t)
	path := filepath.Join(dir, "new.txt")

	outcome, content := executor.ExecuteWrite(WriteCall{Path: path, Content: "a\nb"})
	if outcome.Kind != OutcomeSuccess || string(content) != "a\nb" || !strings.Contains(outcome.Text, "Created") {
		t.Fatalf("create outcome = %+v", outcome)
	}

	// Existing file without overwrite: refuse.
	outcome, _ = executor.ExecuteWrite(WriteCall{Path: path, Content: "c"})
	if outcome.Kind != OutcomeError || !strings.Contains(outcome.Text, "already exists") {
		t.Fatalf("no-overwrite outcome = %+v", outcome)
	}

	// Overwrite needs a fresh read.
	outcome, _ = executor.ExecuteWrite(WriteCall{Path: path, Content: "c", Overwrite: true})
	if outcome.Kind != OutcomeError || !strings.Contains(outcome.Text, "has not been read") {
		t.Fatalf("stale outcome = %+v", outcome)
	}
	recordRead(t, tracker, path)
	outcome, _ = executor.ExecuteWrite(WriteCall{Path: path, Content: "c", Overwrite: true})
	if outcome.Kind != OutcomeSuccess || !strings.Contains(outcome.Text, "Overwrote") {
		t.Fatalf("overwrite outcome = %+v", outcome)
	}
}

func TestEditSnapshotsBeforeFirstChange(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "file.txt")
	if err := os.WriteFile(path, []byte("one\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	snapshotStore, err := snapshots.Open(filepath.Join(dir, "snapshots", "s1"))
	if err != nil {
		t.Fatal(err)
	}
	tracker := &filetracker.Tracker{}
	recordRead(t, tracker, path)
	executor := &Executor{FileTracker: tracker, Snapshot: snapshotStore}

	if outcome, _ := executor.ExecuteEdit(EditCall{Path: path, OldString: "one", NewString: "two"}); outcome.Kind != OutcomeSuccess {
		t.Fatalf("outcome = %+v", outcome)
	}
	if !snapshotStore.HasSnapshot(ResolveToolPath(path)) {
		t.Fatal("no snapshot taken")
	}
	entries, err := os.ReadDir(filepath.Join(dir, "snapshots", "s1"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 { // snapshot + manifest
		t.Fatalf("snapshot dir has %d entries", len(entries))
	}
}

func TestExecuteHistoryUnavailable(t *testing.T) {
	executor := &Executor{}
	outcome := executor.ExecuteHistory(context.Background(), HistoryCall{Query: "x"})
	if outcome.Kind != OutcomeError || !strings.Contains(outcome.Text, "unavailable") {
		t.Fatalf("outcome = %+v", outcome)
	}
}

func TestExecuteLoadSkillUnavailable(t *testing.T) {
	executor := &Executor{}
	if outcome := executor.ExecuteLoadSkill(LoadSkillCall{SkillName: "x"}); outcome.Kind != OutcomeError {
		t.Fatalf("outcome = %+v", outcome)
	}
	executor.Skills = func(name string, _ *string) (string, error) { return "content of " + name, nil }
	if outcome := executor.ExecuteLoadSkill(LoadSkillCall{SkillName: "x"}); outcome.Kind != OutcomeSuccess || outcome.Text != "content of x" {
		t.Fatalf("outcome = %+v", outcome)
	}
}
