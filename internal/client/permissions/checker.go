package permissions

// Checking a tool call against the rule files.

// Permissible is a tool call that can be checked against rules. The tools
// package implements it.
type Permissible interface {
	// MatchesRule reports whether one rule names this call.
	MatchesRule(rule Rule) bool
	// AllCoveredBy reports whether the rule set covers every part of the
	// call (compound shell commands need each subcommand covered).
	AllCoveredBy(rules []Rule) bool
}

// CheckResponse is the checker's verdict.
type CheckResponse int

const (
	// CheckAllowed: a rule allows the call.
	CheckAllowed CheckResponse = iota
	// CheckDenied: a rule denies the call.
	CheckDenied
	// CheckAsk: no rule matched, or the rules could not be loaded.
	CheckAsk
)

// Checker decides tool calls from an ordered rule file list.
type Checker struct {
	files []RuleFile
	// loadError forces Ask for every call when a file could not be loaded.
	loadError error
}

// NewChecker builds a checker. files must be ordered most specific first.
func NewChecker(files []RuleFile, loadError error) *Checker {
	return &Checker{files: files, loadError: loadError}
}

// Check decides one call.
//
// Files are checked deepest first, and the first file with a matching rule
// decides. Within a file the priority is ask, then deny, then allow: the first
// rule type that matches applies even if a later rule would contradict it.
func (c *Checker) Check(call Permissible) CheckResponse {
	if c.loadError != nil {
		// Fail closed: a malformed permission file must not silently drop its
		// deny rules.
		return CheckAsk
	}
	for _, file := range c.files {
		for _, rule := range file.Content.Ask {
			if call.MatchesRule(rule) {
				return CheckAsk
			}
		}
		for _, rule := range file.Content.Deny {
			if call.MatchesRule(rule) {
				return CheckDenied
			}
		}
		if call.AllCoveredBy(file.Content.Allow) {
			return CheckAllowed
		}
	}
	return CheckAsk
}
