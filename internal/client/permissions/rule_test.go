package permissions

import "testing"

func TestParseRule(t *testing.T) {
	cases := map[string]struct {
		input string
		tool  string
		scope *string
	}{
		"bare tool":        {"Read", "Read", nil},
		"wildcard scope":   {"Read(*)", "Read", scopePtr("*")},
		"glob scope":       {"Write(*.md)", "Write", scopePtr("*.md")},
		"shell with space": {"Shell(git commit *)", "Shell", scopePtr("git commit *")},
		"nested parens":    {"Shell(echo ())", "Shell", scopePtr("echo ()")},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			rule, err := ParseRule(tc.input)
			if err != nil {
				t.Fatal(err)
			}
			if rule.Tool != tc.tool || !sameScope(rule.Scope, tc.scope) {
				t.Fatalf("rule = %+v, want tool %q scope %v", rule, tc.tool, tc.scope)
			}
			if round := rule.String(); round != tc.input {
				t.Fatalf("String() = %q, want %q", round, tc.input)
			}
		})
	}
}

func TestParseRuleRejectsInvalid(t *testing.T) {
	for _, input := range []string{"Shell(git commit *", "Shell(git commit *)!"} {
		if _, err := ParseRule(input); err == nil {
			t.Errorf("ParseRule(%q) succeeded", input)
		}
	}
}

func sameScope(a, b *string) bool {
	if (a == nil) != (b == nil) {
		return false
	}
	return a == nil || *a == *b
}

func scopePtr(value string) *string { return &value }
