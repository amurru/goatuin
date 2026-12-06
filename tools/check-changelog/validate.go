package main

import (
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
)

var (
	unreleasedHeading = regexp.MustCompile(`^##\s+\[Unreleased\]\s*$`)
	h2Heading         = regexp.MustCompile(`^##\s+`)
	h3Heading         = regexp.MustCompile(`^###\s+(.+?)\s*$`)
	linkDefinition    = regexp.MustCompile(`^\[[^\]]+\]:\s+\S`)
)

var allowedCategories = []string{
	"Added",
	"Changed",
	"Deprecated",
	"Removed",
	"Fixed",
	"Security",
}

func checkFile(path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read %s: %w", path, err)
	}
	if err := validate(data); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

// validate enforces the blueprint 3.12 changelog contract: a valid
// [Unreleased] section is always present and the only level-three headings in
// the file are the six standard Keep a Changelog categories.
func validate(data []byte) error {
	content := stripHTMLComments(string(data))
	if strings.TrimSpace(content) == "" {
		return errors.New("changelog is empty")
	}
	lines := strings.Split(content, "\n")

	unreleasedStart := -1
	unreleasedEnd := len(lines)
	for i, raw := range lines {
		line := strings.TrimSpace(raw)
		if unreleasedHeading.MatchString(line) {
			if unreleasedStart >= 0 {
				return fmt.Errorf("line %d: duplicate [Unreleased] section", i+1)
			}
			unreleasedStart = i
			continue
		}
		if unreleasedStart >= 0 && unreleasedEnd == len(lines) && h2Heading.MatchString(line) {
			unreleasedEnd = i
		}
	}
	if unreleasedStart < 0 {
		return errors.New("missing [Unreleased] section")
	}

	for i, raw := range lines {
		line := strings.TrimSpace(raw)
		match := h3Heading.FindStringSubmatch(line)
		if match == nil {
			continue
		}
		if !isAllowedCategory(match[1]) {
			return fmt.Errorf(
				"line %d: unsupported changelog heading %q (allowed: %s)",
				i+1,
				match[1],
				strings.Join(allowedCategories, ", "),
			)
		}
	}

	counts := make(map[string]int, len(allowedCategories))
	currentCategory := ""
	for i := unreleasedStart + 1; i < unreleasedEnd; i++ {
		line := strings.TrimSpace(lines[i])
		if line == "" || linkDefinition.MatchString(line) {
			continue
		}
		if match := h3Heading.FindStringSubmatch(line); match != nil {
			currentCategory = match[1]
			counts[currentCategory]++
			continue
		}
		if !strings.HasPrefix(line, "- ") {
			if currentCategory == "" {
				return fmt.Errorf("line %d: content in [Unreleased] must be inside a category", i+1)
			}
			return fmt.Errorf("line %d: expected a \"- \" list entry in %q", i+1, currentCategory)
		}
		if currentCategory == "" {
			return fmt.Errorf("line %d: list entry in [Unreleased] is outside a category", i+1)
		}
	}

	for _, category := range allowedCategories {
		switch counts[category] {
		case 0:
			return fmt.Errorf("[Unreleased] section is missing the %q category", category)
		case 1:
		default:
			return fmt.Errorf("[Unreleased] section has %d %q headings, want 1", counts[category], category)
		}
	}

	return nil
}

func isAllowedCategory(name string) bool {
	for _, category := range allowedCategories {
		if name == category {
			return true
		}
	}
	return false
}

// stripHTMLComments removes HTML comments while preserving newlines so line
// numbers in validation errors still point at the source file.
func stripHTMLComments(input string) string {
	var out strings.Builder
	rest := input
	for {
		start := strings.Index(rest, "<!--")
		if start < 0 {
			out.WriteString(rest)
			return out.String()
		}
		out.WriteString(rest[:start])
		tail := rest[start+4:]
		end := strings.Index(tail, "-->")
		if end < 0 {
			out.WriteString(strings.Repeat("\n", strings.Count(rest[start:], "\n")))
			return out.String()
		}
		removed := rest[start : start+4+end+3]
		out.WriteString(strings.Repeat("\n", strings.Count(removed, "\n")))
		rest = tail[end+3:]
	}
}
