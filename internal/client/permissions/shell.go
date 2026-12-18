package permissions

// Shell command extraction and scope matching for permission rules.
//
// Ports upstream client/src/permissions/shell.rs. Upstream parses POSIX shells
// and fish with tree-sitter; this port uses mvdan.cc/sh for POSIX (pure Go, no
// cgo) and a conservative fish splitter. Anything a parser cannot see through
// is marked opaque, and an opaque command can never be allowed by a rule - the
// user is asked instead.

import (
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// ShellCommand is one extracted command.
type ShellCommand struct {
	// Name is the first word, e.g. "git".
	Name string
	// Full is the invocation including arguments, without redirects: the
	// command a deny or ask rule names.
	Full string
	// Redirected is the invocation with its redirects: what an allow rule
	// must cover, since a redirect writes a file the command alone does not.
	Redirected string
}

// AsRedirected matches this command with its redirects.
func (c ShellCommand) AsRedirected() ShellCommand {
	c.Full = c.Redirected
	return c
}

// ParsedShellCommand is a parsed command line.
type ParsedShellCommand struct {
	Subcommands []ShellCommand
	// Opaque reports that the parser may have missed a command nested inside
	// another (a substitution, expansion, heredoc), so no allow rule can cover
	// it.
	Opaque bool
}

// ShellKind is the shell family to parse for.
type ShellKind int

const (
	// ShellPosix covers sh, bash, zsh, dash and ksh.
	ShellPosix ShellKind = iota
	// ShellFish is fish.
	ShellFish
	// ShellOther is nushell or anything unknown: word-level extraction.
	ShellOther
)

// ShellKindFromName maps a shell name to its family.
func ShellKindFromName(name string) ShellKind {
	switch name {
	case "bash", "sh", "zsh", "dash", "ksh":
		return ShellPosix
	case "fish":
		return ShellFish
	default:
		return ShellOther
	}
}

// ParseShellCommand extracts every command in code.
func ParseShellCommand(code string, kind ShellKind) ParsedShellCommand {
	switch kind {
	case ShellPosix:
		return parsePOSIX(code)
	case ShellFish:
		return parseFish(code)
	default:
		return parseFallback(code)
	}
}

// parsePOSIX walks the mvdan syntax tree for every command call, however
// deeply nested (substitutions, expansions, heredoc bodies).
func parsePOSIX(code string) ParsedShellCommand {
	parser := syntax.NewParser(syntax.Variant(syntax.LangBash))
	file, err := parser.Parse(strings.NewReader(code), "")
	parsed := ParsedShellCommand{Opaque: err != nil}
	if file == nil {
		return parsed
	}

	syntax.Walk(file, func(node syntax.Node) bool {
		statement, ok := node.(*syntax.Stmt)
		if !ok {
			return true
		}
		call, ok := statement.Cmd.(*syntax.CallExpr)
		if !ok || len(call.Args) == 0 {
			return true
		}

		start := int(call.Args[0].Pos().Offset())
		nameEnd := int(call.Args[0].End().Offset())
		argEnd := int(call.Args[len(call.Args)-1].End().Offset())
		redirectEnd := argEnd
		for _, redirect := range statement.Redirs {
			if end := int(redirect.End().Offset()); end > redirectEnd {
				redirectEnd = end
			}
		}

		parsed.Subcommands = append(parsed.Subcommands, ShellCommand{
			Name:       code[start:sat(nameEnd, start, len(code))],
			Full:       code[start:sat(argEnd, start, len(code))],
			Redirected: code[start:sat(redirectEnd, start, len(code))],
		})
		return true
	})
	return parsed
}

// sat clamps an offset into [start, limit], for a partial parse of invalid
// input.
func sat(value, start, limit int) int {
	if value < start {
		return start
	}
	if value > limit {
		return limit
	}
	return value
}

// parseFish splits fish command lines conservatively.
//
// Divergence from upstream's tree-sitter-fish parser: this is a tokenizer, not
// a grammar. It understands the separators (`;`, newline, `|`, `||`, `&&`,
// `&`, and the `; and` / `; or` keywords) and quotes, and marks anything that
// can nest (command substitution, braces, backticks) opaque.
func parseFish(code string) ParsedShellCommand {
	terminated := code + "\n"
	opaque := strings.ContainsAny(code, "`({") || unbalancedQuotes(code)

	var commands []ShellCommand
	var segment strings.Builder
	flush := func() {
		text := strings.TrimSpace(segment.String())
		segment.Reset()
		// Drop fish's `and`/`or` connector words.
		for _, connector := range []string{"and ", "or "} {
			if rest, ok := strings.CutPrefix(text, connector); ok {
				text = rest
			}
		}
		if text == "" {
			return
		}
		name := strings.Fields(text)[0]
		commands = append(commands, ShellCommand{
			Name:       name,
			Full:       withoutRedirects(text),
			Redirected: text,
		})
	}

	var quote rune
	runes := []rune(terminated)
	for i := 0; i < len(runes); i++ {
		c := runes[i]
		if quote != 0 {
			segment.WriteRune(c)
			if c == quote {
				quote = 0
			}
			continue
		}
		switch c {
		case '\'', '"':
			quote = c
			segment.WriteRune(c)
		case '\\':
			segment.WriteRune(c)
			if i+1 < len(runes) {
				i++
				segment.WriteRune(runes[i])
			}
		case ';', '\n':
			flush()
		case '|':
			if i+1 < len(runes) && runes[i+1] == '|' {
				i++
			}
			flush()
		case '&':
			if i+1 < len(runes) && runes[i+1] == '&' {
				i++
				flush()
			} else if i+1 < len(runes) && runes[i+1] != '>' && !endsWithRedirect(segment.String()) {
				flush()
			} else {
				segment.WriteRune(c)
			}
		default:
			segment.WriteRune(c)
		}
	}
	flush()

	return ParsedShellCommand{Subcommands: commands, Opaque: opaque}
}

func unbalancedQuotes(code string) bool {
	var quote rune
	escaped := false
	for _, c := range code {
		if escaped {
			escaped = false
			continue
		}
		if c == '\\' && quote != '\'' {
			escaped = true
			continue
		}
		if quote != 0 {
			if c == quote {
				quote = 0
			}
			continue
		}
		if c == '\'' || c == '"' {
			quote = c
		}
	}
	return quote != 0
}

func endsWithRedirect(segment string) bool {
	trimmed := strings.TrimSpace(segment)
	return strings.HasSuffix(trimmed, ">") || strings.HasSuffix(trimmed, "<")
}

// parseFallback is word-level extraction for nushell and unknown shells: split
// on `;`, newlines, `|`, `||`, `&&` and `&`, and take the first word of each
// segment. Anything that can nest one command in another makes the result
// opaque.
func parseFallback(code string) ParsedShellCommand {
	opaque := strings.ContainsAny(code, "`({")
	var commands []ShellCommand
	var segment strings.Builder

	runes := []rune(code)
	for i := 0; i < len(runes); i++ {
		c := runes[i]
		switch c {
		case '\\':
			if i+1 < len(runes) && runes[i+1] == '\n' {
				i++
				continue
			}
			segment.WriteRune(c)
		case ';', '\n':
			pushSegment(&segment, &commands)
		case '|':
			if i+1 < len(runes) && runes[i+1] == '|' {
				i++
			}
			pushSegment(&segment, &commands)
		case '&':
			if i+1 < len(runes) && runes[i+1] == '&' {
				i++
				pushSegment(&segment, &commands)
			} else if i+1 >= len(runes) || runes[i+1] != '>' {
				trimmed := strings.TrimSpace(segment.String())
				if !strings.HasSuffix(trimmed, ">") && !strings.HasSuffix(trimmed, "<") {
					pushSegment(&segment, &commands)
					continue
				}
				segment.WriteRune(c)
			} else {
				segment.WriteRune(c)
			}
		default:
			segment.WriteRune(c)
		}
	}
	pushSegment(&segment, &commands)

	return ParsedShellCommand{Subcommands: commands, Opaque: opaque}
}

func pushSegment(segment *strings.Builder, commands *[]ShellCommand) {
	trimmed := strings.TrimSpace(segment.String())
	defer segment.Reset()
	if trimmed == "" {
		return
	}
	fields := strings.Fields(trimmed)
	if len(fields) == 0 {
		return
	}
	*commands = append(*commands, ShellCommand{
		Name:       fields[0],
		Full:       withoutRedirects(trimmed),
		Redirected: trimmed,
	})
}

// redirectOperatorLen is the length of the redirect operator word starts with,
// after an optional descriptor number.
func redirectOperatorLen(word string) (int, bool) {
	operators := []string{"&>>", "<<<", "&>", ">>", "<<", ">&", "<&", ">|", ">", "<"}
	digits := 0
	for digits < len(word) && word[digits] >= '0' && word[digits] <= '9' {
		digits++
	}
	rest := word[digits:]
	for _, operator := range operators {
		if strings.HasPrefix(rest, operator) {
			return digits + len(operator), true
		}
	}
	return 0, false
}

// withoutRedirects drops redirects (`> file`, `2>&1`, `<<< word`) word by word.
// Quoting is not understood, so a quoted `>` also drops the next word; that
// only matters to a pattern anchored past it.
func withoutRedirects(text string) string {
	words := strings.Fields(text)
	var kept []string
	for i := 0; i < len(words); i++ {
		word := words[i]
		length, ok := redirectOperatorLen(word)
		if !ok {
			kept = append(kept, word)
			continue
		}
		if length == len(word) {
			// The operator alone: its target is the next word.
			i++
		}
	}
	return strings.Join(kept, " ")
}

// AnySubcommandMatches reports whether any extracted subcommand matches the
// scope pattern.
//
// Matching depends on where the `*` appears:
//   - `*` alone matches everything;
//   - `ls *` (space before `*`) matches `ls` and `ls -a` but not `lsof`;
//   - `git commit *` matches `git commit -m "msg"` (word boundary);
//   - `ls*` matches `lsof`, `ls`, `ls -a` (prefix);
//   - `rm` matches exactly `rm`, or every command starting with `rm` when
//     prefixBare is true;
//   - `git * amend` matches `git commit amend` (each `*` is zero or more
//     words).
//
// Allow rules pass prefixBare=false (strict); deny/ask rules pass true (broad),
// so denying `rm` also blocks `rm -rf /`.
func AnySubcommandMatches(subcommands []ShellCommand, prefixBare bool, scope string) bool {
	scope = strings.TrimSpace(scope)
	if scope == "" || scope == "*" {
		return true
	}

	if prefix, ok := strings.CutSuffix(scope, " *"); ok {
		for _, command := range subcommands {
			if prefix == "" {
				return true
			}
			commandWords := strings.Fields(command.Full)
			prefixWords := strings.Fields(prefix)
			if len(commandWords) >= len(prefixWords) && equalWords(commandWords[:len(prefixWords)], prefixWords) {
				return true
			}
		}
		return false
	}

	if prefix, ok := strings.CutSuffix(scope, "*"); ok {
		for _, command := range subcommands {
			if strings.HasPrefix(command.Full, prefix) {
				return true
			}
		}
		return false
	}

	if strings.Contains(scope, "*") {
		for _, command := range subcommands {
			if scopeMatchesWords(scope, strings.Fields(command.Full)) {
				return true
			}
		}
		return false
	}

	scopeWords := strings.Fields(scope)
	for _, command := range subcommands {
		commandWords := strings.Fields(command.Full)
		if prefixBare {
			if len(commandWords) >= len(scopeWords) && equalWords(commandWords[:len(scopeWords)], scopeWords) {
				return true
			}
		} else if equalWords(commandWords, scopeWords) {
			return true
		}
	}
	return false
}

func equalWords(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// scopeMatchesWords matches a scope containing `*` against words. Each `*`
// matches zero or more words; consecutive `*` collapse.
func scopeMatchesWords(scope string, words []string) bool {
	parts := strings.Split(scope, "*")
	if len(parts) == 1 {
		scopeWords := strings.Fields(scope)
		return len(words) >= len(scopeWords) && equalWords(words[:len(scopeWords)], scopeWords)
	}

	wordIndex := 0
	for i, part := range parts {
		segment := strings.Fields(part)
		if len(segment) == 0 {
			continue
		}
		switch {
		case i == 0:
			if len(words) < len(segment) || !equalWords(words[:len(segment)], segment) {
				return false
			}
			wordIndex = len(segment)
		case i == len(parts)-1:
			if len(words)-wordIndex < len(segment) {
				return false
			}
			start := len(words) - len(segment)
			return equalWords(words[start:], segment)
		default:
			found := findSubslice(words[wordIndex:], segment)
			if found < 0 {
				return false
			}
			wordIndex += found + len(segment)
		}
	}
	return true
}

// findSubslice returns the first index of needle in haystack, or -1.
func findSubslice(haystack, needle []string) int {
	if len(needle) == 0 {
		return 0
	}
	if len(haystack) < len(needle) {
		return -1
	}
	for i := 0; i+len(needle) <= len(haystack); i++ {
		if equalWords(haystack[i:i+len(needle)], needle) {
			return i
		}
	}
	return -1
}
