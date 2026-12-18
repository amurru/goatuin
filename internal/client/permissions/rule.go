// Package permissions is the tool-permission model: rule syntax, rule files,
// the checker, shell-command matching and the rule writer.
//
// It ports upstream client/src/permissions/.
package permissions

import (
	"fmt"
	"regexp"
)

// rulePattern is upstream's `^(\w+)(?:\((.*)\))?$`. Go's \w is ASCII, as tool
// names are.
var rulePattern = regexp.MustCompile(`^(\w+)(?:\((.*)\))?$`)

// Rule is one permission entry, e.g. `Read`, `Write(*.md)` or
// `Shell(git commit *)`.
type Rule struct {
	// Tool is the rule's tool name in the permission vocabulary (Read,
	// Write, Edit, Shell, AtuinHistory, LoadSkill).
	Tool string
	// Scope narrows the rule; nil means the whole tool.
	Scope *string
}

// ParseRule parses the textual form used in permissions.ai.toml.
func ParseRule(value string) (Rule, error) {
	matches := rulePattern.FindStringSubmatch(value)
	if matches == nil {
		return Rule{}, fmt.Errorf("invalid rule format: %s", value)
	}
	rule := Rule{Tool: matches[1]}
	if matches[2] != "" {
		scope := matches[2]
		rule.Scope = &scope
	}
	return rule, nil
}

// String renders the rule back to its textual form.
func (r Rule) String() string {
	if r.Scope == nil {
		return r.Tool
	}
	return r.Tool + "(" + *r.Scope + ")"
}

// Disposition is whether a written rule goes to the allow or deny list.
type Disposition int

const (
	// Allow adds the rule to the allow list.
	Allow Disposition = iota
	// Deny adds the rule to the deny list.
	Deny
)
