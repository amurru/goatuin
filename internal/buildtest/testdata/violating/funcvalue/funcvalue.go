// Package funcvalue is a staged P1-14 fixture: confined symbols taken as
// function values must be reported at the assignment line. Parsed only.
package funcvalue

import (
	"os"
	"syscall"
)

var fork = syscall.ForkExec

func execute() {
	start := os.StartProcess
	_ = start
	_ = fork
}
