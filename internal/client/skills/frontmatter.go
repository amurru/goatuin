// Package skills discovers and loads the user's SKILL.md instruction files.
// It ports upstream client/src/skills/.
//
// Skills are markdown files with YAML frontmatter. Only their metadata (name,
// description) is sent to the server; the body is loaded on demand through
// load_skill, with $ARGUMENTS substitution and !`command` interpolation.
package skills

import (
	"strings"

	"gopkg.in/yaml.v3"
)

// Frontmatter is the parsed YAML header of a SKILL.md file.
type Frontmatter struct {
	Name                   *string
	Description            *string
	DisableModelInvocation bool
}

// ParsedSkillFile is a SKILL.md split into frontmatter and body.
type ParsedSkillFile struct {
	Frontmatter Frontmatter
	// Body is everything after the closing --- delimiter.
	Body string
}

// Parse splits and parses a SKILL.md file. Without frontmatter delimiters the
// whole content is the body.
func Parse(content string) ParsedSkillFile {
	yamlText, body, ok := splitFrontmatter(content)
	if !ok {
		return ParsedSkillFile{Body: content}
	}

	var document map[string]any
	if err := yaml.Unmarshal([]byte(yamlText), &document); err != nil {
		// A malformed header must not hide the body: upstream logs and keeps
		// default fields.
		document = nil
	}
	return ParsedSkillFile{Frontmatter: extractFields(document), Body: body}
}

// splitFrontmatter splits content on --- delimiters, returning the YAML text
// and the body after the closing delimiter.
func splitFrontmatter(content string) (string, string, bool) {
	trimmed := strings.TrimLeft(content, " \t\r\n")
	if !strings.HasPrefix(trimmed, "---") {
		return "", "", false
	}

	// Skip the rest of the opening delimiter line.
	afterOpen := trimmed[3:]
	if index := strings.IndexByte(afterOpen, '\n'); index >= 0 {
		afterOpen = afterOpen[index+1:]
	} else {
		afterOpen = ""
	}

	// Find the closing --- line. Offsets track the raw text so CRLF files do
	// not lose a byte.
	offset := 0
	closePos := -1
	for offset <= len(afterOpen) {
		lineEnd := strings.IndexByte(afterOpen[offset:], '\n')
		var line string
		if lineEnd < 0 {
			line = afterOpen[offset:]
		} else {
			line = afterOpen[offset : offset+lineEnd]
		}
		if strings.TrimSpace(line) == "---" {
			closePos = offset
			break
		}
		if lineEnd < 0 {
			break
		}
		offset += lineEnd + 1
	}
	if closePos < 0 {
		return "", "", false
	}

	yamlText := afterOpen[:closePos]
	rest := afterOpen[closePos:]
	rest = strings.TrimPrefix(rest, "---")
	if index := strings.IndexByte(rest, '\n'); index >= 0 {
		rest = rest[index+1:]
	} else {
		rest = ""
	}
	return yamlText, rest, true
}

func extractFields(document map[string]any) Frontmatter {
	frontmatter := Frontmatter{}
	if document == nil {
		return frontmatter
	}
	if value, ok := document["name"].(string); ok {
		frontmatter.Name = &value
	}
	if value, ok := document["description"].(string); ok {
		trimmed := strings.TrimSpace(value)
		frontmatter.Description = &trimmed
	}
	switch value := document["disable-model-invocation"].(type) {
	case bool:
		frontmatter.DisableModelInvocation = value
	case string:
		frontmatter.DisableModelInvocation = value == "true" || value == "yes" || value == "1"
	}
	return frontmatter
}
