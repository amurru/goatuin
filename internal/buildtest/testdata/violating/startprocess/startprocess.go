// Package startprocess is a staged P1-14 fixture: syscall.StartProcess must be
// rejected outside internal/config. It is parsed as source, never executed.
package startprocess

import "syscall"

func execute() {
	_, _ = syscall.StartProcess("/bin/true", nil, nil)
}
