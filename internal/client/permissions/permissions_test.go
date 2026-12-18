package permissions

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// --- Walker ---

func TestGlobalFileIsNotAlsoAProjectFile(t *testing.T) {
	for name, isGlobal := range map[string]bool{"global": true, "project": false} {
		t.Run(name, func(t *testing.T) {
			home := t.TempDir()
			dotfile := filepath.Join(home, ".atuin", "permissions.ai.toml")
			elsewhere := filepath.Join(home, "elsewhere", "permissions.ai.toml")
			for _, file := range []string{dotfile, elsewhere} {
				if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(file, []byte("[permissions]\nallow = []\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			global := elsewhere
			want := 2
			if isGlobal {
				global = dotfile
				want = 1
			}
			walker := NewWalker(home, global)
			walker.Walk()
			if got := len(walker.Rules()); got != want {
				t.Fatalf("rules = %d, want %d", got, want)
			}
		})
	}
}

func TestWalkerOrdersDeepestFirstAndReportsLoadErrors(t *testing.T) {
	root := t.TempDir()
	deep := filepath.Join(root, "a", "b")
	if err := os.MkdirAll(deep, 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(dir, body string) {
		t.Helper()
		path := ProjectPermissionsPath(dir)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(root, "[permissions]\nallow = [\"Root\"]\n")
	write(filepath.Join(root, "a"), "[permissions]\nallow = [\"Middle\"]\n")
	write(deep, "[permissions]\nallow = [\"Deep\"]\n")

	walker := NewWalker(deep, "")
	walker.Walk()
	rules := walker.Rules()
	if len(rules) != 3 {
		t.Fatalf("rules = %d", len(rules))
	}
	want := []string{"Deep", "Middle", "Root"}
	for i, rule := range want {
		if len(rules[i].Content.Allow) != 1 || rules[i].Content.Allow[0].Tool != rule {
			t.Fatalf("rules[%d] = %+v, want %s", i, rules[i].Content.Allow, rule)
		}
	}

	write(deep, "not toml [")
	walker = NewWalker(deep, "")
	walker.Walk()
	if walker.LoadError() == nil {
		t.Fatal("malformed file did not report a load error")
	}
}

// --- Checker ---

type fakeCall struct {
	tool  string
	scope string
}

func (c fakeCall) MatchesRule(rule Rule) bool {
	if rule.Tool != c.tool {
		return false
	}
	return rule.Scope == nil || *rule.Scope == c.scope
}

func (c fakeCall) AllCoveredBy(rules []Rule) bool {
	for _, rule := range rules {
		if c.MatchesRule(rule) {
			return true
		}
	}
	return false
}

func rule(tool string, scope *string) Rule { return Rule{Tool: tool, Scope: scope} }

func TestCheckerPriority(t *testing.T) {
	read := rule("Read", nil)
	write := rule("Write", nil)
	cases := map[string]struct {
		files []RuleFile
		err   error
		want  CheckResponse
	}{
		"no rules": {
			nil, nil, CheckAsk,
		},
		"allowed": {
			[]RuleFile{{Content: RuleSet{Allow: []Rule{read}}}}, nil, CheckAllowed,
		},
		"denied": {
			[]RuleFile{{Content: RuleSet{Deny: []Rule{read}}}}, nil, CheckDenied,
		},
		"ask beats allow in one file": {
			[]RuleFile{{Content: RuleSet{Ask: []Rule{read}, Allow: []Rule{read}}}}, nil, CheckAsk,
		},
		"deny beats allow in one file": {
			[]RuleFile{{Content: RuleSet{Deny: []Rule{read}, Allow: []Rule{read}}}}, nil, CheckDenied,
		},
		"deeper deny wins over shallower allow": {
			[]RuleFile{
				{Content: RuleSet{Deny: []Rule{read}}},
				{Content: RuleSet{Allow: []Rule{read}}},
			}, nil, CheckDenied,
		},
		"deeper allow wins over shallower deny": {
			[]RuleFile{
				{Content: RuleSet{Allow: []Rule{read}}},
				{Content: RuleSet{Deny: []Rule{read}}},
			}, nil, CheckAllowed,
		},
		"load error fails closed": {
			[]RuleFile{{Content: RuleSet{Allow: []Rule{read}}}}, os.ErrPermission, CheckAsk,
		},
		"different tool does not match": {
			[]RuleFile{{Content: RuleSet{Allow: []Rule{write}}}}, nil, CheckAsk,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			checker := NewChecker(tc.files, tc.err)
			if got := checker.Check(fakeCall{tool: "Read"}); got != tc.want {
				t.Fatalf("check = %v, want %v", got, tc.want)
			}
		})
	}
}

// --- Project scope ---

func TestProjectScopeIsNeverTheHomeDirectory(t *testing.T) {
	strPtr := func(value string) *string { return &value }
	cases := map[string]struct {
		vcsRoot *string
		cwd     string
		want    ProjectScope
	}{
		"repository":      {strPtr("/home/me/src/atuin"), "/home/me/src/atuin/crates", ScopeWorkspace},
		"plain directory": {nil, "/home/me/notes", ScopeDirectory},
		"outside home":    {nil, "/tmp", ScopeDirectory},
		"home":            {nil, "/home/me", ScopeHome},
		"home as repo":    {strPtr("/home/me"), "/home/me/.config", ScopeHome},
		"subdirectory":    {nil, "/home/me/.config", ScopeDirectory},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if got := DetectProjectScope(tc.vcsRoot, "/home/me", tc.cwd); got != tc.want {
				t.Fatalf("scope = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestProjectScopeWithoutKnownHomeOrCwd(t *testing.T) {
	if got := DetectProjectScope(nil, "", "/home/me"); got != ScopeDirectory {
		t.Fatalf("scope = %v", got)
	}
	if got := DetectProjectScope(nil, "/home/me", ""); got != ScopeDirectory {
		t.Fatalf("scope = %v", got)
	}
}

func TestProjectScopeSeesThroughSymlinks(t *testing.T) {
	dir := t.TempDir()
	home := filepath.Join(dir, "home")
	link := filepath.Join(dir, "link")
	if err := os.Mkdir(home, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(home, link); err != nil {
		t.Fatal(err)
	}
	if got := DetectProjectScope(nil, home, link); got != ScopeHome {
		t.Fatalf("scope = %v", got)
	}
}

// --- Writer ---

func TestWriteRule(t *testing.T) {
	cases := map[string]struct {
		initial     string
		tool        string
		disposition Disposition
		want        []string
	}{
		"create allow": {`[permissions]
allow = ["Read"]
`, "AtuinHistory", Allow, []string{`[permissions]`, `"AtuinHistory"`}},
		"deny": {`[permissions]
allow = ["Read"]
`, "Shell", Deny, []string{`deny`, `"Shell"`}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "permissions.ai.toml")
			if err := os.WriteFile(path, []byte(tc.initial), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := WriteRule(path, rule(tc.tool, nil), tc.disposition); err != nil {
				t.Fatal(err)
			}
			content, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			for _, want := range tc.want {
				if !strings.Contains(string(content), want) {
					t.Errorf("missing %s in:\n%s", want, content)
				}
			}
			if !strings.Contains(string(content), `"Read"`) {
				t.Errorf("existing rule lost:\n%s", content)
			}
		})
	}
}

func TestWriteRuleCreatesFileWithCommentPreserved(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "permissions.ai.toml")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	initial := "# My permissions\n[permissions]\nallow = [\"Read\"]\n"
	if err := os.WriteFile(path, []byte(initial), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := WriteRule(path, rule("AtuinHistory", nil), Allow); err != nil {
		t.Fatal(err)
	}
	content, _ := os.ReadFile(path)
	for _, want := range []string{"# My permissions", `"Read"`, `"AtuinHistory"`} {
		if !strings.Contains(string(content), want) {
			t.Errorf("missing %s in:\n%s", want, content)
		}
	}
}

func TestWriteRuleInlineTable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "permissions.ai.toml")
	if err := os.WriteFile(path, []byte(`permissions = { allow = ["Read"] }`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := WriteRule(path, rule("AtuinHistory", nil), Allow); err != nil {
		t.Fatal(err)
	}
	content, _ := os.ReadFile(path)
	if !strings.Contains(string(content), `"Read"`) || !strings.Contains(string(content), `"AtuinHistory"`) {
		t.Fatalf("content = %s", content)
	}
}

func TestWriteRuleMultilineArray(t *testing.T) {
	path := filepath.Join(t.TempDir(), "permissions.ai.toml")
	initial := `[permissions]
allow = [
    "Read",
]
`
	if err := os.WriteFile(path, []byte(initial), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := WriteRule(path, rule("AtuinHistory", nil), Allow); err != nil {
		t.Fatal(err)
	}
	content, _ := os.ReadFile(path)
	if !strings.Contains(string(content), `"AtuinHistory"`) {
		t.Fatalf("content = %s", content)
	}
	// The result must still parse and hold both rules.
	set, err := ParseRuleFile(content)
	if err != nil {
		t.Fatalf("reparse: %v\n%s", err, content)
	}
	if len(set.Allow) != 2 {
		t.Fatalf("allow = %v", set.Allow)
	}
}

func TestWriteRuleDoesNotDuplicate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "permissions.ai.toml")
	existing := "[permissions]\nallow = [\"AtuinHistory\"]\n"
	if err := os.WriteFile(path, []byte(existing), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := WriteRule(path, rule("AtuinHistory", nil), Allow); err != nil {
		t.Fatal(err)
	}
	content, _ := os.ReadFile(path)
	if strings.Count(string(content), "AtuinHistory") != 1 {
		t.Fatalf("content = %s", content)
	}
}

func TestParseRuleFileRejectsInvalidRule(t *testing.T) {
	if _, err := ParseRuleFile([]byte("[permissions]\nallow = [\"Shell(\"]\n")); err == nil {
		t.Fatal("invalid rule accepted")
	}
}
