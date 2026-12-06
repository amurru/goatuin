// Package dotimportsyscall is a staged P1-14 fixture: a dot import of syscall
// plus a bare confined identifier must be rejected. Parsed as source only.
package dotimportsyscall

import . "syscall"

func execute() {
	_, _ = ForkExec("/bin/true", nil, nil)
	_, _ = StartProcess("/bin/true", nil, nil)
}
