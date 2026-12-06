// Package aliasedexec is a staged P1-14 fixture: an aliased os/exec import must
// be rejected, including Command and CommandContext selectors. Parsed only.
package aliasedexec

import e "os/exec"

func execute() {
	_ = e.Command("true")
	_ = e.CommandContext(nil, "true")
}
