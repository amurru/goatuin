package tools

// Running the shell commands a skill embeds. This stays in the tools package
// because it is the only client package allowed to execute processes
// (ADR 0020); skills receives it as a function.

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"github.com/amurru/goatuin/internal/client/skills"
)

// SkillCommandTimeout is the maximum time for one embedded command.
const SkillCommandTimeout = 5 * time.Second

// skillMaxOutputBytes caps captured stdout.
const skillMaxOutputBytes = 64 * 1024

// SkillRunner returns the interpolation runner backed by this executor's
// process handling.
func (e *Executor) SkillRunner() skills.Runner {
	return func(ctx context.Context, shell, command string) string {
		return RunSkillCommand(ctx, shell, command, SkillCommandTimeout)
	}
}

// RunSkillCommand runs one embedded skill command and returns its replacement
// text: trimmed stdout on success, or an error marker.
func RunSkillCommand(ctx context.Context, shell, command string, timeout time.Duration) string {
	cmd := exec.Command(shell, "-c", command)
	cmd.Stdin = nil
	ownProcessGroup(cmd)

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Start(); err != nil {
		return fmt.Sprintf("[error: %v]", err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	timedOut := false
	select {
	case err := <-done:
		if err == nil {
			return capSkillOutput(stdout.String())
		}
		code := -1
		if cmd.ProcessState != nil {
			code = cmd.ProcessState.ExitCode()
		}
		return fmt.Sprintf("[error: exit code %d: %s]", code, strings.TrimSpace(stderr.String()))
	case <-time.After(timeout):
		timedOut = true
		killProcessGroup(cmd)
		<-done
	case <-ctx.Done():
		killProcessGroup(cmd)
		<-done
		return "[error: cancelled]"
	}
	if timedOut {
		return fmt.Sprintf("[error: command timed out after %s]", timeout)
	}
	return ""
}

// capSkillOutput trims the output and truncates it at the byte cap.
func capSkillOutput(output string) string {
	if len(output) > skillMaxOutputBytes {
		truncated := output[:runeBoundary(output, skillMaxOutputBytes)]
		return strings.TrimSpace(truncated) + fmt.Sprintf("\n[output truncated at %dKB]", skillMaxOutputBytes/1024)
	}
	return strings.TrimSpace(output)
}

func runeBoundary(s string, at int) int {
	if at > len(s) {
		at = len(s)
	}
	for at > 0 && at < len(s) && s[at]&0xC0 == 0x80 {
		at--
	}
	return at
}
