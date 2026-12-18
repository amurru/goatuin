//go:build !unix

package tools

import "os/exec"

// ownProcessGroup is a no-op where process groups are not available.
func ownProcessGroup(command *exec.Cmd) {}

// killProcessGroup kills only the direct child on non-Unix platforms.
func killProcessGroup(command *exec.Cmd) {
	if command.Process != nil {
		_ = command.Process.Kill()
	}
}
