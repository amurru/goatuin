// Package forkexec is a staged P1-14 fixture: syscall.ForkExec must be
// rejected outside internal/config. It is parsed as source, never executed.
package forkexec

import "syscall"

func execute() {
	_, _ = syscall.ForkExec("/bin/true", nil, nil)
}
