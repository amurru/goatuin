package tools

// Execution tests for the file tools and the shell capture, ported from the
// upstream tools suite.

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/amurru/goatuin/internal/client/filetracker"
	"github.com/amurru/goatuin/internal/client/snapshots"
)

// trackedFile writes content to a temp file and records it as read.
func trackedFile(t *testing.T, content string) (string, *Executor) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "test_file.toml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	tracker := &filetracker.Tracker{}
	recordRead(t, tracker, path)
	return path, &Executor{FileTracker: tracker}
}

func TestEditSuccess(t *testing.T) {
	cases := map[string]struct {
		content, old, new string
		replaceAll        bool
		expected          string
		successSubstring  string
	}{
		"single": {
			content:  "[section]\nkey = old_value\n",
			old:      "old_value",
			new:      "new_value",
			expected: "[section]\nkey = new_value\n",
		},
		"replace_all": {
			content: "aaa bbb aaa ccc aaa", old: "aaa", new: "xxx", replaceAll: true,
			expected: "xxx bbb xxx ccc xxx", successSubstring: "3 occurrences",
		},
		"multiline": {
			content:  "[section]\nkey1 = val1\nkey2 = val2\n[other]\n",
			old:      "key1 = val1\nkey2 = val2",
			new:      "key1 = new1\nkey2 = new2",
			expected: "[section]\nkey1 = new1\nkey2 = new2\n[other]\n",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			path, executor := trackedFile(t, tc.content)
			outcome, newContent := executor.ExecuteEdit(EditCall{
				Path: path, OldString: tc.old, NewString: tc.new, ReplaceAll: tc.replaceAll,
			})
			if outcome.Kind != OutcomeSuccess || newContent == nil {
				t.Fatalf("outcome = %+v", outcome)
			}
			if tc.successSubstring != "" && !strings.Contains(outcome.Text, tc.successSubstring) {
				t.Fatalf("outcome = %q, want it to contain %q", outcome.Text, tc.successSubstring)
			}
			onDisk, _ := os.ReadFile(path)
			if string(onDisk) != tc.expected {
				t.Fatalf("disk = %q, want %q", onDisk, tc.expected)
			}
		})
	}
}

func TestEditErrors(t *testing.T) {
	cases := map[string]struct {
		content          string
		old, new         string
		replaceAll       bool
		expectSubstrings []string
		checkUnchanged   bool
	}{
		"no match": {
			content: "hello world", old: "nonexistent", new: "replacement",
			expectSubstrings: []string{"not found"}, checkUnchanged: true,
		},
		"multiple without replace_all": {
			content: "foo bar foo baz foo", old: "foo", new: "qux",
			expectSubstrings: []string{"3 matches", "replace_all"}, checkUnchanged: true,
		},
		"empty old string": {
			content: "content", old: "", new: "something", checkUnchanged: true,
		},
		"preserves on no match": {
			content: "[config]\nport = 8080\nhost = localhost\n", old: "port = 9090", new: "port = 3000",
			checkUnchanged: true,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			path, executor := trackedFile(t, tc.content)
			outcome, newContent := executor.ExecuteEdit(EditCall{
				Path: path, OldString: tc.old, NewString: tc.new, ReplaceAll: tc.replaceAll,
			})
			if newContent != nil {
				t.Fatal("new content returned on error")
			}
			if outcome.Kind != OutcomeError {
				t.Fatalf("outcome = %+v", outcome)
			}
			for _, substring := range tc.expectSubstrings {
				if !strings.Contains(outcome.Text, substring) {
					t.Errorf("outcome %q missing %q", outcome.Text, substring)
				}
			}
			if tc.checkUnchanged {
				onDisk, _ := os.ReadFile(path)
				if string(onDisk) != tc.content {
					t.Fatalf("file changed: %q", onDisk)
				}
			}
		})
	}
}

func TestEditErrorModifiedSinceRead(t *testing.T) {
	path, executor := trackedFile(t, "original")
	time.Sleep(10 * time.Millisecond)
	if err := os.WriteFile(path, []byte("modified externally"), 0o600); err != nil {
		t.Fatal(err)
	}

	outcome, newContent := executor.ExecuteEdit(EditCall{Path: path, OldString: "original", NewString: "replaced"})
	if newContent != nil || outcome.Kind != OutcomeError || !strings.Contains(outcome.Text, "modified since read") {
		t.Fatalf("outcome = %+v", outcome)
	}
}

func TestEditErrorFileDoesNotExist(t *testing.T) {
	executor := &Executor{FileTracker: &filetracker.Tracker{}}
	path := filepath.Join(t.TempDir(), "nonexistent.txt")
	outcome, newContent := executor.ExecuteEdit(EditCall{Path: path, OldString: "x", NewString: "y"})
	if newContent != nil || outcome.Kind != OutcomeError || !strings.Contains(outcome.Text, "does not exist") {
		t.Fatalf("outcome = %+v", outcome)
	}
}

// TestFullReadSnapshotEditCycle exercises the cross-component flow: tracker,
// snapshot store, edit, tracker update.
func TestFullReadSnapshotEditCycle(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	if err := os.WriteFile(path, []byte("[db]\nhost = localhost\nport = 5432\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	snapshotDir := filepath.Join(dir, "snapshots", "session-1")
	store, err := snapshots.Open(snapshotDir)
	if err != nil {
		t.Fatal(err)
	}
	tracker := &filetracker.Tracker{}
	recordRead(t, tracker, path)
	executor := &Executor{FileTracker: tracker, Snapshot: store}

	outcome, newContent := executor.ExecuteEdit(EditCall{
		Path: path, OldString: "host = localhost", NewString: "host = 10.0.0.1",
	})
	if outcome.Kind != OutcomeSuccess {
		t.Fatalf("outcome = %+v", outcome)
	}
	executor.recordEdit(ResolveToolPath(path), newContent)

	onDisk, _ := os.ReadFile(path)
	if string(onDisk) != "[db]\nhost = 10.0.0.1\nport = 5432\n" {
		t.Fatalf("disk = %q", onDisk)
	}
	if !store.HasSnapshot(ResolveToolPath(path)) {
		t.Fatal("no snapshot")
	}
	snapshotContent, err := os.ReadFile(filepath.Join(snapshotDir, snapshots.SanitizePath(ResolveToolPath(path))))
	if err != nil {
		t.Fatal(err)
	}
	if string(snapshotContent) != "[db]\nhost = localhost\nport = 5432\n" {
		t.Fatalf("snapshot = %q", snapshotContent)
	}
}

func TestSecondEditWithoutReread(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte("key1 = aaa\nkey2 = bbb\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	tracker := &filetracker.Tracker{}
	recordRead(t, tracker, path)
	executor := &Executor{FileTracker: tracker}

	outcome, newContent := executor.ExecuteEdit(EditCall{Path: path, OldString: "key1 = aaa", NewString: "key1 = xxx"})
	if outcome.Kind != OutcomeSuccess {
		t.Fatalf("first outcome = %+v", outcome)
	}
	executor.recordEdit(ResolveToolPath(path), newContent)

	outcome, newContent = executor.ExecuteEdit(EditCall{Path: path, OldString: "key2 = bbb", NewString: "key2 = yyy"})
	if outcome.Kind != OutcomeSuccess || newContent == nil {
		t.Fatalf("second outcome = %+v", outcome)
	}
	onDisk, _ := os.ReadFile(path)
	if string(onDisk) != "key1 = xxx\nkey2 = yyy\n" {
		t.Fatalf("disk = %q", onDisk)
	}
}

func TestExternalModificationBetweenEdits(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte("value = original\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	tracker := &filetracker.Tracker{}
	recordRead(t, tracker, path)
	executor := &Executor{FileTracker: tracker}

	outcome, newContent := executor.ExecuteEdit(EditCall{Path: path, OldString: "value = original", NewString: "value = edited"})
	if outcome.Kind != OutcomeSuccess {
		t.Fatalf("first outcome = %+v", outcome)
	}
	executor.recordEdit(ResolveToolPath(path), newContent)

	time.Sleep(10 * time.Millisecond)
	if err := os.WriteFile(path, []byte("value = user_changed\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	outcome, newContent = executor.ExecuteEdit(EditCall{Path: path, OldString: "value = edited", NewString: "value = second_edit"})
	if newContent != nil || outcome.Kind != OutcomeError || !strings.Contains(outcome.Text, "modified since read") {
		t.Fatalf("second outcome = %+v", outcome)
	}
	onDisk, _ := os.ReadFile(path)
	if string(onDisk) != "value = user_changed\n" {
		t.Fatalf("user edit lost: %q", onDisk)
	}
}

func TestWriteExecution(t *testing.T) {
	t.Run("creates new file", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "new_file.txt")
		executor := &Executor{}
		outcome, newContent := executor.ExecuteWrite(WriteCall{Path: path, Content: "hello\nworld\n"})
		if outcome.Kind != OutcomeSuccess || !strings.Contains(outcome.Text, "Created") || newContent == nil {
			t.Fatalf("outcome = %+v", outcome)
		}
		onDisk, _ := os.ReadFile(path)
		if string(onDisk) != "hello\nworld\n" {
			t.Fatalf("disk = %q", onDisk)
		}
	})

	t.Run("rejects without overwrite", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "existing.txt")
		if err := os.WriteFile(path, []byte("original"), 0o600); err != nil {
			t.Fatal(err)
		}
		executor := &Executor{}
		outcome, newContent := executor.ExecuteWrite(WriteCall{Path: path, Content: "new content"})
		if newContent != nil || outcome.Kind != OutcomeError ||
			!strings.Contains(outcome.Text, "already exists") || !strings.Contains(outcome.Text, "overwrite") {
			t.Fatalf("outcome = %+v", outcome)
		}
		onDisk, _ := os.ReadFile(path)
		if string(onDisk) != "original" {
			t.Fatalf("disk = %q", onDisk)
		}
	})

	t.Run("overwrites with flag after a fresh read", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "existing.txt")
		if err := os.WriteFile(path, []byte("original"), 0o600); err != nil {
			t.Fatal(err)
		}
		tracker := &filetracker.Tracker{}
		recordRead(t, tracker, path)
		executor := &Executor{FileTracker: tracker}
		outcome, newContent := executor.ExecuteWrite(WriteCall{Path: path, Content: "replaced content\n", Overwrite: true})
		if outcome.Kind != OutcomeSuccess || newContent == nil {
			t.Fatalf("outcome = %+v", outcome)
		}
		onDisk, _ := os.ReadFile(path)
		if string(onDisk) != "replaced content\n" {
			t.Fatalf("disk = %q", onDisk)
		}
	})

	t.Run("creates parent directories", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "sub", "dir", "file.txt")
		executor := &Executor{}
		if outcome, _ := executor.ExecuteWrite(WriteCall{Path: path, Content: "nested\n"}); outcome.Kind != OutcomeSuccess {
			t.Fatalf("outcome = %+v", outcome)
		}
		onDisk, _ := os.ReadFile(path)
		if string(onDisk) != "nested\n" {
			t.Fatalf("disk = %q", onDisk)
		}
	})

	t.Run("overwriting needs a fresh read", func(t *testing.T) {
		for name, read := range map[string]bool{"never read": false, "changed since read": true} {
			t.Run(name, func(t *testing.T) {
				path := filepath.Join(t.TempDir(), "existing.txt")
				if err := os.WriteFile(path, []byte("the user's latest"), 0o600); err != nil {
					t.Fatal(err)
				}
				tracker := &filetracker.Tracker{}
				if read {
					tracker.RecordRead(path, []byte("what the model saw"), time.Unix(0, 0))
				}
				executor := &Executor{FileTracker: tracker}
				outcome, newContent := executor.ExecuteWrite(WriteCall{Path: path, Content: "the model's version", Overwrite: true})
				if newContent != nil || outcome.Kind != OutcomeError {
					t.Fatalf("outcome = %+v", outcome)
				}
				want := "not been read yet"
				if read {
					want = "modified since read"
				}
				if !strings.Contains(outcome.Text, want) {
					t.Fatalf("outcome = %q, want %q", outcome.Text, want)
				}
				onDisk, _ := os.ReadFile(path)
				if string(onDisk) != "the user's latest" {
					t.Fatalf("disk = %q", onDisk)
				}
			})
		}
	})

	t.Run("path is a directory", func(t *testing.T) {
		dir := t.TempDir()
		executor := &Executor{}
		outcome, newContent := executor.ExecuteWrite(WriteCall{Path: dir, Content: "content"})
		if newContent != nil || outcome.Kind != OutcomeError || !strings.Contains(outcome.Text, "directory") {
			t.Fatalf("outcome = %+v", outcome)
		}
	})
}

func TestTailBufferKeepsTheEnd(t *testing.T) {
	limit := maxStructuredOutputSize
	buffer := &tailBuffer{limit: 2 * limit}
	chunk := bytes.Repeat([]byte("a"), limit/4)
	for i := 0; i < 12; i++ {
		buffer.Write(chunk)
		if len(buffer.data) > 2*(2*limit) {
			t.Fatalf("buffer grew to %d", len(buffer.data))
		}
	}
	buffer.Write([]byte("the end"))
	data := buffer.Bytes()
	if len(data) < limit {
		t.Fatalf("buffer shrank to %d", len(data))
	}
	if !bytes.HasSuffix(data, []byte("the end")) {
		t.Fatal("the end was dropped")
	}
}

func TestInterruptStopsTheWholeCommand(t *testing.T) {
	for name, command := range map[string]string{
		"background job holds the output": "sleep 30 & sleep 30; wait",
		"output closed early":             "exec >/dev/null 2>&1; sleep 30",
	} {
		t.Run(name, func(t *testing.T) {
			executor := &Executor{}
			interrupt := make(chan struct{})
			go func() {
				time.Sleep(100 * time.Millisecond)
				close(interrupt)
			}()

			start := time.Now()
			done := make(chan Outcome, 1)
			go func() {
				done <- executor.ExecuteShell(ShellCall{Command: command, Shell: "bash", TimeoutSecs: 30}, nil, interrupt)
			}()

			select {
			case outcome := <-done:
				if !outcome.WasInterrupted {
					t.Fatalf("outcome = %+v", outcome)
				}
				if elapsed := time.Since(start); elapsed > 3*time.Second {
					t.Fatalf("interrupt took %v", elapsed)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("the interrupt did not stop the command")
			}
		})
	}
}
