// Package dotimportexec is a staged P1-14 fixture: a dot import of os/exec plus
// a bare Command identifier must be rejected. Parsed as source only.
package dotimportexec

import . "os/exec"

func execute() {
	_ = Command("true")
	_ = CommandContext(nil, "true")
}
