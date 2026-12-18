package permissions

// Writing permission rules and deciding their scope.

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/pelletier/go-toml/v2"

	"github.com/amurru/goatuin/internal/client/settings"
)

// ProjectScope controls the scope of "always allow" for a directory.
type ProjectScope int

const (
	// ScopeWorkspace is the repository scope, including git worktrees and jj
	// workspaces.
	ScopeWorkspace ProjectScope = iota
	// ScopeDirectory is the directory itself.
	ScopeDirectory
	// ScopeHome is when the directory is $HOME, where project scope is
	// unavailable because it would conflict with ~/.atuin as the global scope.
	ScopeHome
)

// DetectProjectScope decides the scope for a working directory. vcsRoot is
// the repository root when there is one; home and cwd may be empty.
func DetectProjectScope(vcsRoot *string, home, cwd string) ProjectScope {
	root := cwd
	if vcsRoot != nil {
		root = *vcsRoot
	}
	if root != "" && home != "" && samePath(root, home) {
		return ScopeHome
	}
	if vcsRoot != nil {
		return ScopeWorkspace
	}
	return ScopeDirectory
}

// ProjectPermissionsPath is the project-level permissions file.
// projectRoot is typically a repository root or the working directory.
func ProjectPermissionsPath(projectRoot string) string {
	return filepath.Join(projectRoot, ".atuin", "permissions.ai.toml")
}

// GlobalPermissionsPath is the global permissions file, beside Atuin's config.
func GlobalPermissionsPath() (string, error) {
	dirs, err := settings.FromEnv()
	if err != nil {
		return "", err
	}
	return dirs.ConfigPath("permissions.ai.toml")
}

// WriteRule appends rule to the allow or deny list of the permissions file at
// path, creating the file (and parent directories) when missing. Existing
// formatting and comments are preserved, and a duplicate is not added.
//
// Upstream uses toml_edit; this port rewrites the text in place, following the
// repository's line-oriented TOML editing pattern.
func WriteRule(path string, rule Rule, disposition Disposition) error {
	content, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	key := "allow"
	if disposition == Deny {
		key = "deny"
	}
	updated, err := appendRule(string(content), key, rule.String())
	if err != nil {
		return err
	}
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	return os.WriteFile(path, []byte(updated), 0o644)
}

// appendRule adds one rule to the named array of the [permissions] table (or
// inline table) in content.
func appendRule(content, key, rule string) (string, error) {
	// Duplicate check through the real TOML shape, which also validates the
	// file before any edit.
	if strings.TrimSpace(content) != "" {
		var raw rawRuleFile
		if err := toml.Unmarshal([]byte(content), &raw); err != nil {
			return "", fmt.Errorf("parse permissions file: %w", err)
		}
		existing := raw.Permissions.Allow
		if key == "deny" {
			existing = raw.Permissions.Deny
		}
		for _, value := range existing {
			if value == rule {
				return content, nil
			}
		}
	}
	quoted := quoteTOML(rule)

	headerStart, sectionEnd, hasSection := findTable(content, "permissions")
	if hasSection {
		if bracket := findArray(content, headerStart, sectionEnd, key); bracket >= 0 {
			return insertIntoArray(content, bracket, quoted), nil
		}
		insertAt := lineEnd(content, headerStart)
		return content[:insertAt] + key + " = [" + quoted + "]\n" + content[insertAt:], nil
	}

	// An inline table on one line: permissions = { allow = ["Read"] }.
	if tableStart, tableEnd, ok := findInlineTable(content, "permissions"); ok {
		if bracket := findArray(content, tableStart, tableEnd, key); bracket >= 0 {
			return insertIntoArray(content, bracket, quoted), nil
		}
		inner := strings.TrimSpace(content[tableStart+1 : tableEnd])
		separator := ""
		if inner != "" {
			separator = ", "
		}
		entry := key + " = [" + quoted + "]"
		return content[:tableStart+1] + " " + entry + separator + content[tableStart+1:], nil
	}

	if content != "" && !strings.HasSuffix(content, "\n") {
		content += "\n"
	}
	if content != "" {
		content += "\n"
	}
	return content + "[permissions]\n" + key + " = [" + quoted + "]\n", nil
}

// findTable returns the byte range of a `[name]` table: header start,
// section end (next table header or EOF).
func findTable(content, name string) (int, int, bool) {
	header := "[" + name + "]"
	start, end := -1, len(content)
	offset := 0
	for _, line := range strings.SplitAfter(content, "\n") {
		trimmed := strings.TrimSpace(line)
		if start < 0 {
			if trimmed == header {
				start = offset
			}
		} else if strings.HasPrefix(trimmed, "[") {
			end = offset
			break
		}
		offset += len(line)
	}
	return start, end, start >= 0
}

// findInlineTable returns the byte range inside the braces of a
// `name = { ... }` assignment.
func findInlineTable(content, name string) (int, int, bool) {
	keyAt := findKey(content, 0, len(content), name)
	if keyAt < 0 {
		return 0, 0, false
	}
	brace := strings.IndexByte(content[keyAt:], '{')
	if brace < 0 {
		return 0, 0, false
	}
	brace += keyAt
	closeAt := matchingBracket(content, brace)
	if closeAt < 0 {
		return 0, 0, false
	}
	return brace, closeAt, true
}

// findKey returns the offset of `name` when it appears as a TOML key
// (name followed by optional spaces and '='), or -1.
func findKey(content string, from, to int, name string) int {
	if from < 0 {
		from = 0
	}
	if to > len(content) {
		to = len(content)
	}
	search := content[from:to]
	for offset := 0; ; {
		index := strings.Index(search[offset:], name)
		if index < 0 {
			return -1
		}
		index += offset
		after := strings.TrimLeft(search[index+len(name):], " \t")
		before := byte(' ')
		if index > 0 {
			before = search[index-1]
		}
		if (before == ' ' || before == '\t' || before == '\n' || before == '{' || before == ',') &&
			strings.HasPrefix(after, "=") {
			return from + index
		}
		offset = index + len(name)
	}
}

// findArray returns the offset of the `[` of the array assigned to key within
// [from,to), or -1.
func findArray(content string, from, to int, key string) int {
	keyAt := findKey(content, from, to, key)
	if keyAt < 0 {
		return -1
	}
	equals := strings.IndexByte(content[keyAt:to], '=')
	if equals < 0 {
		return -1
	}
	rest := keyAt + equals + 1
	for rest < to && (content[rest] == ' ' || content[rest] == '\t' || content[rest] == '\n' || content[rest] == '\r') {
		rest++
	}
	if rest < to && content[rest] == '[' {
		return rest
	}
	return -1
}

// insertIntoArray adds quoted before the closing bracket of the array starting
// at bracket, as a new line for a multi-line array and inline otherwise.
func insertIntoArray(content string, bracket int, quoted string) string {
	closeAt := matchingBracket(content, bracket)
	if closeAt < 0 {
		return content
	}
	span := content[bracket:closeAt]
	if strings.Contains(span, "\n") {
		lineStart := strings.LastIndexByte(content[:closeAt], '\n') + 1
		indent := content[lineStart:closeAt]
		if strings.TrimSpace(indent) != "" {
			// The closing bracket shares a line with an entry: fall back to
			// inline insertion before it.
			return content[:closeAt] + quoted + ", " + content[closeAt:]
		}
		return content[:lineStart] + indent + "    " + quoted + ",\n" + content[lineStart:]
	}
	inner := strings.TrimSpace(content[bracket+1 : closeAt])
	separator := ""
	if inner != "" {
		separator = ", "
	}
	return content[:closeAt] + separator + quoted + content[closeAt:]
}

// matchingBracket returns the offset of the bracket closing the one at open,
// skipping brackets inside TOML strings.
func matchingBracket(content string, open int) int {
	depth := 0
	var quote byte
	for i := open; i < len(content); i++ {
		c := content[i]
		if quote != 0 {
			if c == '\\' {
				i++
				continue
			}
			if c == quote {
				quote = 0
			}
			continue
		}
		switch c {
		case '"', '\'':
			quote = c
		case '[', '{':
			depth++
		case ']', '}':
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

// lineEnd returns the offset just past the newline of the line containing
// offset.
func lineEnd(content string, offset int) int {
	index := strings.IndexByte(content[offset:], '\n')
	if index < 0 {
		return len(content)
	}
	return offset + index + 1
}

// quoteTOML writes a TOML basic string.
func quoteTOML(value string) string {
	var builder strings.Builder
	builder.WriteByte('"')
	for _, r := range value {
		switch r {
		case '\\':
			builder.WriteString(`\\`)
		case '"':
			builder.WriteString(`\"`)
		case '\n':
			builder.WriteString(`\n`)
		case '\r':
			builder.WriteString(`\r`)
		case '\t':
			builder.WriteString(`\t`)
		default:
			if r < 0x20 || r == 0x7f {
				fmt.Fprintf(&builder, `\u%04X`, r)
			} else {
				builder.WriteRune(r)
			}
		}
	}
	builder.WriteByte('"')
	return builder.String()
}
