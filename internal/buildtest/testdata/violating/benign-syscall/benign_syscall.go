// Package benignsyscall is a staged P1-14 fixture: a dot import of syscall that
// only uses Getpid is not a violation. Parsed only, never executed.
package benignsyscall

import . "syscall"

func pid() int {
	return Getpid()
}
