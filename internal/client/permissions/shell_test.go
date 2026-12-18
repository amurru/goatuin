package permissions

import (
	"reflect"
	"testing"
)

func names(commands []ShellCommand) []string {
	out := make([]string, len(commands))
	for i, command := range commands {
		out[i] = command.Name
	}
	return out
}

func fulls(commands []ShellCommand) []string {
	out := make([]string, len(commands))
	for i, command := range commands {
		out[i] = command.Full
	}
	return out
}

func TestParseExact(t *testing.T) {
	cases := map[string]struct {
		kind  ShellKind
		code  string
		names []string
		fulls []string // nil means "don't check"
	}{
		"simple":                       {ShellPosix, "ls -la /tmp", []string{"ls"}, []string{"ls -la /tmp"}},
		"pipeline":                     {ShellPosix, "cat file.txt | grep foo | wc -l", []string{"cat", "grep", "wc"}, nil},
		"chaining":                     {ShellPosix, "git add . && git commit -m 'hi'", []string{"git", "git"}, []string{"git add .", "git commit -m 'hi'"}},
		"semicolon":                    {ShellPosix, "echo hello; echo world", []string{"echo", "echo"}, nil},
		"fish simple":                  {ShellFish, "ls -la /tmp", []string{"ls"}, nil},
		"fallback amp pipe":            {ShellOther, "ls && cat foo || echo fail", []string{"ls", "cat", "echo"}, []string{"ls", "cat foo", "echo fail"}},
		"fallback pipe":                {ShellOther, "ls | grep foo", []string{"ls", "grep"}, []string{"ls", "grep foo"}},
		"fallback newline":             {ShellOther, "git status\nrm -rf x", []string{"git", "rm"}, nil},
		"fallback background":          {ShellOther, "git status & rm -rf x", []string{"git", "rm"}, nil},
		"fallback redirects split off": {ShellOther, "make 2>&1 &> log", []string{"make"}, []string{"make"}},
		"fallback line continuation":   {ShellOther, "git \\\ncommit", []string{"git"}, []string{"git commit"}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			result := ParseShellCommand(tc.code, tc.kind)
			if got := names(result.Subcommands); !reflect.DeepEqual(got, tc.names) {
				t.Fatalf("names = %v, want %v", got, tc.names)
			}
			if tc.fulls != nil {
				if got := fulls(result.Subcommands); !reflect.DeepEqual(got, tc.fulls) {
					t.Fatalf("fulls = %v, want %v", got, tc.fulls)
				}
			}
		})
	}
}

func TestParseContainsNames(t *testing.T) {
	cases := map[string]struct {
		kind  ShellKind
		code  string
		names []string
	}{
		"fish conditional": {ShellFish, "git add .; and git commit -m hi", []string{"git"}},
		"fallback or":      {ShellOther, "ls && cat foo || echo fail", []string{"ls", "cat", "echo"}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := names(ParseShellCommand(tc.code, tc.kind).Subcommands)
			for _, want := range tc.names {
				found := false
				for _, candidate := range got {
					if candidate == want {
						found = true
					}
				}
				if !found {
					t.Fatalf("should contain %q: %v", want, got)
				}
			}
		})
	}
}

func TestNestedCommandsAreExtracted(t *testing.T) {
	// A substitution hides a command inside another: it must be extracted,
	// and an unbalanced parse must be opaque.
	nested := ParseShellCommand("echo $(rm -rf /)", ShellPosix)
	if len(nested.Subcommands) < 2 {
		t.Fatalf("subcommands = %v", names(nested.Subcommands))
	}
	broken := ParseShellCommand("echo $(rm -rf /", ShellPosix)
	if !broken.Opaque {
		t.Fatal("unbalanced input was not opaque")
	}
}

func TestWithoutRedirects(t *testing.T) {
	cases := map[string]string{
		"git status > out.log --short": "git status --short",
		"make 2>err.log":               "make",
		"make 2>&1 &> log":             "make",
		"sort < names.txt":             "sort",
		"cat <<< hello":                "cat",
		"head -n 3":                    "head -n 3",
	}
	for input, want := range cases {
		if got := withoutRedirects(input); got != want {
			t.Errorf("withoutRedirects(%q) = %q, want %q", input, got, want)
		}
	}
}

func commandsFromPairs(pairs [][2]string) []ShellCommand {
	commands := make([]ShellCommand, len(pairs))
	for i, pair := range pairs {
		commands[i] = ShellCommand{Name: pair[0], Full: pair[1]}
	}
	return commands
}

func TestAnySubcommandMatches(t *testing.T) {
	gitNpm := [][2]string{{"git", "git commit -m msg"}, {"npm", "npm test"}}
	lsLsof := [][2]string{{"ls", "ls -a"}, {"lsof", "lsof -i :3000"}}
	cases := map[string]struct {
		commands   [][2]string
		prefixBare bool
		scope      string
		want       bool
	}{
		"wildcard star":         {gitNpm, true, "*", true},
		"git commit prefix":     {gitNpm, true, "git commit *", true},
		"git push prefix":       {gitNpm, true, "git push *", false},
		"git push bare":         {gitNpm, true, "git push", false},
		"npm prefix":            {gitNpm, true, "npm *", true},
		"npm test bare":         {gitNpm, true, "npm test", true},
		"git commit bare deny":  {gitNpm, true, "git commit", true},
		"git commit bare allow": {gitNpm, false, "git commit", false},
		"npm test exact allow":  {gitNpm, false, "npm test", true},
		"ls word boundary":      {lsLsof, true, "ls *", true},
		"cat word boundary":     {lsLsof, true, "cat *", false},
		"lsof word boundary":    {lsLsof, true, "lsof *", true},
		"ls glob prefix":        {lsLsof, true, "ls*", true},
		"ls exact":              {[][2]string{{"ls", "ls"}}, true, "ls", true},
		"cat exact":             {[][2]string{{"ls", "ls"}}, true, "cat", false},
		"middle wildcard amend": {[][2]string{{"git", "git commit -m amend"}}, true, "git * amend", true},
		"middle wildcard no":    {[][2]string{{"git", "git push"}}, true, "git * amend", false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if got := AnySubcommandMatches(commandsFromPairs(tc.commands), tc.prefixBare, tc.scope); got != tc.want {
				t.Fatalf("matches = %v, want %v", got, tc.want)
			}
		})
	}
}
