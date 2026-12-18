package shellinit

import (
	"strings"
	"testing"
)

func TestScriptsCarryTheHookProtocol(t *testing.T) {
	cases := map[string][]string{
		"zsh":  {"ATUIN_SHELL=zsh atuin-ai inline --hook", "self-atuin-ai-question-mark", "bindkey", "zle self-insert"},
		"bash": {"ATUIN_SHELL=bash atuin-ai inline --hook", "_atuin_ai_question_mark", "atuin-bind", "READLINE_LINE", "__atuin_accept_line"},
		"fish": {"ATUIN_SHELL=fish atuin-ai inline --hook", "_atuin_ai_question_mark", "bind", "commandline"},
	}
	for shell, extras := range cases {
		t.Run(shell, func(t *testing.T) {
			script, ok := Script(shell)
			if !ok {
				t.Fatalf("Script(%q) not supported", shell)
			}
			for _, marker := range []string{
				"__atuin_ai_print__", "__atuin_ai_cancel__", "__atuin_ai_execute__", "__atuin_ai_insert__",
			} {
				if !strings.Contains(script, marker) {
					t.Errorf("missing common token %s", marker)
				}
			}
			for _, marker := range extras {
				if !strings.Contains(script, marker) {
					t.Errorf("missing shell token %s", marker)
				}
			}
			if !strings.HasSuffix(script, "\n") {
				t.Error("script does not end with a newline")
			}
		})
	}
}

func TestScriptRejectsUnknownShell(t *testing.T) {
	if _, ok := Script("tcsh"); ok {
		t.Fatal("Script(tcsh) reported supported")
	}
}

func TestShells(t *testing.T) {
	got := strings.Join(Shells(), ",")
	if got != "zsh,bash,fish" {
		t.Fatalf("Shells() = %q", got)
	}
}
