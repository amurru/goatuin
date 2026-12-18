// Package shellinit ports the zsh, bash and fish widgets that open the agent
// on `?` at an empty prompt (upstream client/src/shell.rs).
//
// The agent answers on stderr with one line the widget acts on:
// `__atuin_ai_execute__:<cmd>` runs a command, `__atuin_ai_insert__:<cmd>`
// puts it on the prompt for editing, `__atuin_ai_print__:<text>` prints text,
// and `__atuin_ai_cancel__` does nothing.
//
// The scripts are embedded from upstream as data, not Go source. Keeping the
// executable text identical is what makes the widget behavior the same, so
// they live in scripts/ and are pinned by tests.
package shellinit

import (
	_ "embed"
	"strings"
)

//go:embed scripts/zsh.sh
var zshScript string

//go:embed scripts/bash.sh
var bashScript string

//go:embed scripts/fish.sh
var fishScript string

// Script returns the integration for shell (zsh, bash or fish), including its
// trailing newline so callers can write it unchanged. The second result is
// false for an unsupported shell.
func Script(shell string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(shell)) {
	case "zsh":
		return zshScript, true
	case "bash":
		return bashScript, true
	case "fish":
		return fishScript, true
	default:
		return "", false
	}
}

// Shells lists the supported shell names in the upstream order.
func Shells() []string {
	return []string{"zsh", "bash", "fish"}
}
