package tools

import (
	"strings"
	"testing"
	"time"
)

func TestExecuteShell(t *testing.T) {
	executor := &Executor{}
	var previews [][]string
	outcome := executor.ExecuteShell(
		ShellCall{Command: "echo hello; echo oops >&2; exit 3", Shell: "bash", TimeoutSecs: 30},
		func(lines []string) { previews = append(previews, lines) },
		nil,
	)

	if outcome.Kind != OutcomeStructured {
		t.Fatalf("outcome = %+v", outcome)
	}
	if outcome.ExitCode == nil || *outcome.ExitCode != 3 {
		t.Fatalf("exit code = %v", outcome.ExitCode)
	}
	if !strings.Contains(outcome.Stdout, "hello") || !strings.Contains(outcome.Stderr, "oops") {
		t.Fatalf("stdout = %q stderr = %q", outcome.Stdout, outcome.Stderr)
	}
	if !outcome.IsError() {
		t.Fatal("non-zero exit not an error")
	}
	if !strings.Contains(outcome.FormatForLLM(nil), "Exit code: 3") {
		t.Fatalf("formatted = %q", outcome.FormatForLLM(nil))
	}
	if len(previews) == 0 {
		t.Fatal("no preview updates")
	}
}

func TestExecuteShellSuccess(t *testing.T) {
	executor := &Executor{}
	outcome := executor.ExecuteShell(ShellCall{Command: "echo hi", Shell: "bash", TimeoutSecs: 30}, nil, nil)
	if outcome.ExitCode == nil || *outcome.ExitCode != 0 || outcome.IsError() {
		t.Fatalf("outcome = %+v", outcome)
	}
	if !strings.Contains(outcome.Stdout, "hi") {
		t.Fatalf("stdout = %q", outcome.Stdout)
	}
}

func TestExecuteShellInterruptKillsProcessGroup(t *testing.T) {
	executor := &Executor{}
	interrupt := make(chan struct{})
	go func() {
		time.Sleep(100 * time.Millisecond)
		close(interrupt)
	}()

	start := time.Now()
	// The child spawns a sleep: killing only the shell would leave it holding
	// the pipe open.
	outcome := executor.ExecuteShell(
		ShellCall{Command: "sleep 5 & sleep 5; wait", Shell: "bash", TimeoutSecs: 30},
		nil,
		interrupt,
	)
	elapsed := time.Since(start)

	if elapsed > 3*time.Second {
		t.Fatalf("interrupt took %v", elapsed)
	}
	if !outcome.WasInterrupted {
		t.Fatalf("outcome = %+v", outcome)
	}
	if !strings.Contains(outcome.FormatForLLM(nil), "[Interrupted by user]") {
		t.Fatalf("formatted = %q", outcome.FormatForLLM(nil))
	}
}

func TestExecuteShellWorkingDirectory(t *testing.T) {
	dir := t.TempDir()
	executor := &Executor{}
	outcome := executor.ExecuteShell(ShellCall{Command: "pwd", Shell: "bash", TimeoutSecs: 30, Dir: &dir}, nil, nil)
	if !strings.Contains(outcome.Stdout, dir) {
		t.Fatalf("stdout = %q, want %q", outcome.Stdout, dir)
	}
}

func TestExecuteShellSpawnFailure(t *testing.T) {
	executor := &Executor{}
	outcome := executor.ExecuteShell(ShellCall{Command: "x", Shell: "definitely-not-a-shell", TimeoutSecs: 30}, nil, nil)
	if outcome.Kind != OutcomeError || !strings.Contains(outcome.Text, "Failed to spawn") {
		t.Fatalf("outcome = %+v", outcome)
	}
}
