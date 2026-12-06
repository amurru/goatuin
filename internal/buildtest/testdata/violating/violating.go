// Package violating is a staged fixture for the 3.14/D29 execution-confinement
// check. It lives under testdata, so the Go toolchain never builds or runs it;
// the check's negative test scans it directly to prove that each forbidden form
// is rejected.
package violating

import (
	"os"
	"os/exec"
	"syscall"
)

func execute() {
	_ = exec.Command("true")
	_ = syscall.Exec("/bin/true", nil, nil)
	_, _ = os.StartProcess("/bin/true", nil, nil)
}
