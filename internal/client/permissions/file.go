package permissions

// Rule files: the permissions.ai.toml shape and loading.

import (
	"fmt"
	"os"

	"github.com/pelletier/go-toml/v2"
)

// RuleSet is one permissions file's contents.
type RuleSet struct {
	Allow []Rule
	Deny  []Rule
	Ask   []Rule
}

// RuleFile is a loaded permissions file.
type RuleFile struct {
	// Path is the file it was read from.
	Path    string
	Content RuleSet
}

// rawRuleFile is the TOML shape:
//
//	[permissions]
//	allow = ["Read", "Shell(git *)"]
//	deny  = [...]
//	ask   = [...]
type rawRuleFile struct {
	Permissions struct {
		Allow []string `toml:"allow"`
		Deny  []string `toml:"deny"`
		Ask   []string `toml:"ask"`
	} `toml:"permissions"`
}

// ParseRuleFile parses permissions TOML.
func ParseRuleFile(data []byte) (RuleSet, error) {
	var raw rawRuleFile
	if err := toml.Unmarshal(data, &raw); err != nil {
		return RuleSet{}, err
	}
	convert := func(values []string) ([]Rule, error) {
		rules := make([]Rule, 0, len(values))
		for _, value := range values {
			rule, err := ParseRule(value)
			if err != nil {
				return nil, err
			}
			rules = append(rules, rule)
		}
		return rules, nil
	}
	allow, err := convert(raw.Permissions.Allow)
	if err != nil {
		return RuleSet{}, err
	}
	deny, err := convert(raw.Permissions.Deny)
	if err != nil {
		return RuleSet{}, err
	}
	ask, err := convert(raw.Permissions.Ask)
	if err != nil {
		return RuleSet{}, err
	}
	return RuleSet{Allow: allow, Deny: deny, Ask: ask}, nil
}

// LoadRuleFile reads one permissions file. A missing file returns ok=false
// with no error.
func LoadRuleFile(path string) (RuleFile, bool, error) {
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return RuleFile{}, false, nil
	}
	if err != nil {
		return RuleFile{}, false, err
	}
	content, err := ParseRuleFile(data)
	if err != nil {
		return RuleFile{}, false, fmt.Errorf("parse %s: %w", path, err)
	}
	return RuleFile{Path: path, Content: content}, true, nil
}
