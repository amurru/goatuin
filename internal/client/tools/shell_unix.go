//go:build unix

package tools

import (
	"os/exec"
	"syscall"
)

// ownProcessGroup puts the command in its own process group, so stopping it
// stops everything it started, background jobs included.
func ownProcessGroup(command *exec.Cmd) {
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

// killProcessGroup kills the command and every process it started.
func killProcessGroup(command *exec.Cmd) {
	if command.Process == nil {
		return
	}
	_ = syscall.Kill(-command.Process.Pid, syscall.SIGKILL)
	_ = command.Process.Kill()
}
