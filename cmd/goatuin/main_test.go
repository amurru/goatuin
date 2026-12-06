package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestRunWithoutConfigPrintsUsageAndExitsTwo(t *testing.T) {
	var stdout, stderr bytes.Buffer

	code := run(nil, &stdout, &stderr)

	if code != 2 {
		t.Errorf("exit code = %d, want 2", code)
	}
	if stdout.Len() != 0 {
		t.Errorf("stdout = %q, want empty", stdout.String())
	}
	if !strings.Contains(stderr.String(), "usage: goatuin") {
		t.Errorf("stderr = %q, want usage line", stderr.String())
	}
	if !strings.Contains(stderr.String(), "-config") {
		t.Errorf("stderr = %q, want -config flag documented", stderr.String())
	}
	if !strings.Contains(stderr.String(), "-dump-prompt") {
		t.Errorf("stderr = %q, want -dump-prompt flag documented", stderr.String())
	}
	if strings.Contains(stderr.String(), "panic") || strings.Contains(stderr.String(), "goroutine") {
		t.Errorf("stderr = %q, want no panic or stack trace", stderr.String())
	}
}

func TestRunWithMissingConfigExitsOne(t *testing.T) {
	var stdout, stderr bytes.Buffer
	missing := filepath.Join(t.TempDir(), "missing.toml")

	code := run([]string{"-config", missing}, &stdout, &stderr)

	if code != 1 {
		t.Errorf("exit code = %d, want 1", code)
	}
	if stdout.Len() != 0 {
		t.Errorf("stdout = %q, want empty", stdout.String())
	}
	if !strings.Contains(stderr.String(), "missing.toml") {
		t.Errorf("stderr = %q, want config path echoed", stderr.String())
	}
	if strings.Contains(stderr.String(), "not implemented") {
		t.Errorf("stderr = %q, want a real boot error, not the old scaffold message", stderr.String())
	}
}

func TestRunWithInvalidConfigExitsOne(t *testing.T) {
	path := filepath.Join(t.TempDir(), "broken.toml")
	// A non-integer port fails config.Load before any listener is opened.
	if err := os.WriteFile(path, []byte("port = \"not-a-number\"\n"), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	var stdout, stderr bytes.Buffer
	code := run([]string{"-config", path}, &stdout, &stderr)

	if code != 1 {
		t.Errorf("exit code = %d, want 1", code)
	}
	if stdout.Len() != 0 {
		t.Errorf("stdout = %q, want empty", stdout.String())
	}
	if !strings.Contains(stderr.String(), "goatuin:") {
		t.Errorf("stderr = %q, want a goatuin-prefixed boot error", stderr.String())
	}
}

func TestRunHelpExitsZero(t *testing.T) {
	var stdout, stderr bytes.Buffer

	code := run([]string{"-h"}, &stdout, &stderr)

	if code != 0 {
		t.Errorf("exit code = %d, want 0", code)
	}
	if !strings.Contains(stderr.String(), "usage: goatuin") {
		t.Errorf("stderr = %q, want usage line", stderr.String())
	}
}

// runDumpPrompt writes requestJSON to a temp file, runs -dump-prompt with a
// fixed clock, and returns the streams and exit code.
func runDumpPrompt(t *testing.T, requestJSON string, now time.Time) (string, string, int) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "request.json")
	if err := os.WriteFile(path, []byte(requestJSON), 0o600); err != nil {
		t.Fatalf("write request: %v", err)
	}

	var stdout, stderr bytes.Buffer
	code := runWithClock([]string{"-dump-prompt", path}, &stdout, &stderr, func() time.Time {
		return now
	})
	return stdout.String(), stderr.String(), code
}

// The P0 demoable: -dump-prompt prints the exact system prompt (byte-identical
// to a prompt golden cell) followed by the turn-context block. The clock is
// pinned so the date cannot make the assertion flaky.
func TestDumpPromptMatchesGoldenCell(t *testing.T) {
	fixedNow := time.Date(2026, time.July, 10, 12, 0, 0, 0, time.UTC)
	const turnContext = "<turn_context>\n" +
		"  <current_date_utc>July 10, 2026</current_date_utc>\n" +
		"</turn_context>"

	cases := []struct {
		name    string
		request string
		golden  string
	}{
		{
			name:    "default_empty",
			request: `{}`,
			golden:  "default_empty",
		},
		{
			name:    "default_suggest",
			request: `{"config":{"capabilities":["client_v1_execute_shell_command"],"run_preference":"suggest"}}`,
			golden:  "default_suggest",
		},
		{
			name:    "concise_empty",
			request: `{"config":{"prompt_fn":"concise"}}`,
			golden:  "concise_empty",
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			goldenBytes, err := os.ReadFile(filepath.Join("..", "..", "testdata", "golden", "prompt", testCase.golden+".txt"))
			if err != nil {
				t.Fatalf("read golden %s: %v", testCase.golden, err)
			}

			got, stderr, code := runDumpPrompt(t, testCase.request, fixedNow)
			if code != 0 {
				t.Fatalf("exit code = %d, want 0 (stderr: %s)", code, stderr)
			}

			want := string(goldenBytes) + turnContext + "\n"
			if got != want {
				t.Fatalf("dump-prompt output does not match golden %s + turn context\nfirst diff: %s",
					testCase.golden, firstByteDiff(got, want))
			}
		})
	}
}

// The request's context object feeds the turn-context block, XML-escaped and
// truncated exactly as the pure prompt package does.
func TestDumpPromptDecodesRequestContext(t *testing.T) {
	fixedNow := time.Date(2026, time.July, 10, 12, 0, 0, 0, time.UTC)
	request := `{"context":{` +
		`"os":"linux","distro":"Fedora 41","shell":"zsh",` +
		`"preferred_language":"French","pwd":"/home/user/project",` +
		`"last_command":"make test<&>"}}`

	got, stderr, code := runDumpPrompt(t, request, fixedNow)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0 (stderr: %s)", code, stderr)
	}

	wantAnchors := []string{
		"<operating_system>linux</operating_system>",
		"<linux_distribution>Fedora 41</linux_distribution>",
		"<shell>zsh</shell>",
		"<preferred_language>French</preferred_language>",
		"<turn_context>",
		"<current_directory>/home/user/project</current_directory>",
		"<last_command>make test&lt;&amp;&gt;</last_command>",
	}
	for _, anchor := range wantAnchors {
		if !strings.Contains(got, anchor) {
			t.Errorf("dump-prompt output missing %q", anchor)
		}
	}
}

// The P0 demo output must be deterministic: the same request and clock produce
// byte-identical output on every run, and only the date follows the clock.
func TestDumpPromptIsDeterministic(t *testing.T) {
	request := `{"context":{"os":"linux","pwd":"/home/user/project","last_command":"make test"},` +
		`"config":{"capabilities":["client_v1_execute_shell_command","client_v1_read_file"],` +
		`"run_preference":"auto","prompt_fn":"concise"}}`
	fixedNow := time.Date(2026, time.July, 10, 12, 0, 0, 0, time.UTC)

	first, stderr, code := runDumpPrompt(t, request, fixedNow)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0 (stderr: %s)", code, stderr)
	}
	for run := 0; run < 3; run++ {
		again, againStderr, againCode := runDumpPrompt(t, request, fixedNow)
		if againCode != 0 {
			t.Fatalf("run %d exit code = %d, want 0 (stderr: %s)", run, againCode, againStderr)
		}
		if again != first {
			t.Fatalf("run %d output differs from the first run", run)
		}
	}
	if !strings.Contains(first, "<current_date_utc>July 10, 2026</current_date_utc>") {
		t.Errorf("output does not carry the pinned clock date")
	}

	nextDay := fixedNow.Add(24 * time.Hour)
	moved, _, movedCode := runDumpPrompt(t, request, nextDay)
	if movedCode != 0 {
		t.Fatalf("next-day exit code = %d, want 0", movedCode)
	}
	if moved == first {
		t.Fatal("output did not follow the clock; the date must come from the supplied time")
	}
	if !strings.Contains(moved, "<current_date_utc>July 11, 2026</current_date_utc>") {
		t.Errorf("next-day output does not carry the shifted date")
	}
}

// TestDumpPromptErrorsAreReported covers the error paths.
func TestDumpPromptErrorsAreReported(t *testing.T) {
	var stdout, stderr bytes.Buffer
	missing := filepath.Join(t.TempDir(), "missing.json")

	code := run([]string{"-dump-prompt", missing}, &stdout, &stderr)
	if code != 1 {
		t.Errorf("missing file exit code = %d, want 1", code)
	}
	if stdout.Len() != 0 {
		t.Errorf("stdout = %q, want empty", stdout.String())
	}
	if !strings.Contains(stderr.String(), "-dump-prompt") {
		t.Errorf("stderr = %q, want -dump-prompt context", stderr.String())
	}

	path := filepath.Join(t.TempDir(), "broken.json")
	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatalf("write broken request: %v", err)
	}
	stdout.Reset()
	stderr.Reset()
	code = run([]string{"-dump-prompt", path}, &stdout, &stderr)
	if code != 1 {
		t.Errorf("invalid JSON exit code = %d, want 1", code)
	}
	if !strings.Contains(stderr.String(), "decode") {
		t.Errorf("stderr = %q, want decode error", stderr.String())
	}
}

// firstByteDiff reports the first differing byte with a short window around it.
func firstByteDiff(got, want string) string {
	limit := len(got)
	if len(want) < limit {
		limit = len(want)
	}
	index := 0
	for index < limit && got[index] == want[index] {
		index++
	}
	if index == limit && len(got) == len(want) {
		return "none"
	}
	start := index - 20
	if start < 0 {
		start = 0
	}
	window := func(value string) string {
		end := index + 40
		if end > len(value) {
			end = len(value)
		}
		return value[start:end]
	}
	return "at byte " + strconv.Itoa(index) + "\n got: " + window(got) + "\nwant: " + window(want)
}
