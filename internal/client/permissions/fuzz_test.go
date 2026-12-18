package permissions

import "testing"

// FuzzParseShellCommand: parsing arbitrary command lines must never panic.
// Run with: go test ./internal/client/permissions -fuzz FuzzParseShellCommand
func FuzzParseShellCommand(f *testing.F) {
	for _, seed := range []string{
		"ls -la",
		"git add . && git commit -m 'x'",
		"echo $(rm -rf /)",
		"cat <<EOF | grep x\nbody\nEOF",
		"make 2>&1 &> log",
		"a | b || c && d; e\nf & g",
		"echo `rm -rf /`",
		"'unterminated",
	} {
		f.Add(seed, uint8(0))
	}
	f.Fuzz(func(t *testing.T, code string, kind uint8) {
		parsed := ParseShellCommand(code, ShellKind(kind%3))
		for _, command := range parsed.Subcommands {
			if command.Name == "" {
				t.Fatalf("empty command name for %q", code)
			}
		}
		// An opaque parse must never be fully covered by a narrow allow rule:
		// the safety property is that uncertainty asks.
		if parsed.Opaque && len(parsed.Subcommands) > 0 {
			covered := true
			for _, command := range parsed.Subcommands {
				if !AnySubcommandMatches([]ShellCommand{command}, false, "definitely-not-a-real-command *") {
					covered = false
				}
			}
			if covered {
				t.Fatalf("opaque command covered by a narrow rule: %q", code)
			}
		}
	})
}

// FuzzAnySubcommandMatches: scope matching must never panic or match a
// different command's words.
func FuzzAnySubcommandMatches(f *testing.F) {
	f.Add("git commit -m msg", "git commit *", true)
	f.Add("rm -rf /", "rm", true)
	f.Add("ls -a", "ls *", false)
	f.Fuzz(func(t *testing.T, full, scope string, prefixBare bool) {
		commands := []ShellCommand{{Name: "x", Full: full, Redirected: full}}
		_ = AnySubcommandMatches(commands, prefixBare, scope)
		_ = withoutRedirects(full)
	})
}
