package aiclient

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// SaveModelSelection persists alias as the top-level `model` key in the
// ai.toml at path, creating the file and its directory when needed. Every
// other line - comments, tables, formatting - is kept exactly as written.
//
// Upstream uses toml_edit for this; this port uses the repository's
// line-oriented TOML rewriting pattern (docs/BLUEPRINT.md, config editor),
// since pelletier/go-toml/v2 has no comment-preserving AST.
func SaveModelSelection(path, alias string) error {
	content, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("failed to read %s: %w", path, err)
	}

	lines := splitLines(string(content))
	entry := "model = " + quoteTOML(alias)
	replaced := false
	inTable := false
	insertAt := -1
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "[") {
			inTable = true
		}
		if inTable {
			continue
		}
		if key, _, ok := strings.Cut(trimmed, "="); ok && strings.TrimSpace(key) == "model" {
			lines[i] = entry
			replaced = true
			break
		}
		if trimmed != "" {
			insertAt = i + 1
		}
	}
	if !replaced {
		// toml_edit renders root keys before any table; insert at the end of
		// the root key-value block, or at the top when there is none.
		if insertAt < 0 {
			insertAt = 0
			for i, line := range lines {
				if strings.HasPrefix(strings.TrimSpace(line), "[") {
					insertAt = i
					break
				}
			}
		}
		lines = append(lines[:insertAt], append([]string{entry}, lines[insertAt:]...)...)
	}

	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")), 0o644); err != nil {
		return fmt.Errorf("failed to write %s: %w", path, err)
	}
	return nil
}

// splitLines keeps the text structure so a join round-trips it: a trailing
// newline becomes a final empty element.
func splitLines(content string) []string {
	if content == "" {
		return nil
	}
	return strings.Split(content, "\n")
}

// quoteTOML writes a TOML basic string.
func quoteTOML(value string) string {
	var out strings.Builder
	out.WriteByte('"')
	for _, r := range value {
		switch r {
		case '\\':
			out.WriteString(`\\`)
		case '"':
			out.WriteString(`\"`)
		case '\n':
			out.WriteString(`\n`)
		case '\r':
			out.WriteString(`\r`)
		case '\t':
			out.WriteString(`\t`)
		default:
			if r < 0x20 || r == 0x7f {
				fmt.Fprintf(&out, `\u%04X`, r)
			} else {
				out.WriteRune(r)
			}
		}
	}
	out.WriteByte('"')
	return out.String()
}
