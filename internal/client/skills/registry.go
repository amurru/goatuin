package skills

// The skill registry: discovery, metadata packing and lazy loading.

import (
	"context"
	"fmt"
	"os"
	"strings"
	"unicode/utf8"
)

const (
	// MaxDescriptionLen is the per-skill description cap before budgeting.
	MaxDescriptionLen = 1024
	// DefaultDescriptionBudget is the total byte budget for descriptions
	// sent to the server.
	DefaultDescriptionBudget = 9992
	// perEntryOverhead is the JSON overhead per skill entry,
	// `{"name":"","description":""},` ~ 30 chars.
	perEntryOverhead = 30
)

// Descriptor is a discovered skill's metadata. The body is not read until
// Load.
type Descriptor struct {
	Name                   string
	Description            string
	SourcePath             string
	DisableModelInvocation bool
}

// Summary is a name/description pair for the request payload.
type Summary struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

// Registry holds discovered skills.
type Registry struct {
	skills []Descriptor
}

// Discover finds skills in the project and global directories. projectRoot
// may be empty (global only).
func Discover(projectRoot string) *Registry {
	globalDir, _ := GlobalSkillsDir()
	projectDir := ""
	if projectRoot != "" {
		projectDir = ProjectSkillsDir(projectRoot)
	}
	return DiscoverFromDirs(projectDir, globalDir)
}

// DiscoverFromDirs finds skills in explicit directories (tests, and callers
// that already resolved the paths).
func DiscoverFromDirs(projectDir, globalDir string) *Registry {
	raw := DiscoverFiles(projectDir, globalDir)

	var skills []Descriptor
	seen := map[string]bool{}
	for _, file := range raw {
		parsed := Parse(file.Content)
		name := sanitizeName(file.DirName)
		if parsed.Frontmatter.Name != nil {
			name = *parsed.Frontmatter.Name
		}
		// Deduplicate: first seen wins (project before global).
		if seen[name] {
			continue
		}
		seen[name] = true

		description := ""
		if parsed.Frontmatter.Description != nil {
			description = *parsed.Frontmatter.Description
		} else if paragraph, ok := firstParagraph(parsed.Body); ok {
			description = paragraph
		}
		skills = append(skills, Descriptor{
			Name:                   name,
			Description:            description,
			SourcePath:             file.Path,
			DisableModelInvocation: parsed.Frontmatter.DisableModelInvocation,
		})
	}
	return &Registry{skills: skills}
}

// Get looks a skill up by name.
func (r *Registry) Get(name string) (Descriptor, bool) {
	for _, skill := range r.skills {
		if skill.Name == name {
			return skill, true
		}
	}
	return Descriptor{}, false
}

// All returns every discovered skill.
func (r *Registry) All() []Descriptor { return r.skills }

// HasServerVisibleSkills reports whether any non-disabled skill exists.
func (r *Registry) HasServerVisibleSkills() bool {
	for _, skill := range r.skills {
		if !skill.DisableModelInvocation {
			return true
		}
	}
	return false
}

// ServerSkills packs descriptions under the default budget.
func (r *Registry) ServerSkills() ([]Summary, string) {
	return r.ServerSkillsWithBudget(DefaultDescriptionBudget)
}

// ServerSkillsWithBudget packs skill descriptions under a byte budget,
// returning the summaries that fit and an optional overflow message.
func (r *Registry) ServerSkillsWithBudget(budget int) ([]Summary, string) {
	var summaries []Summary
	used := 0
	var overflow []string

	for _, skill := range r.skills {
		if skill.DisableModelInvocation {
			continue
		}
		description := elideBytes(skill.Description, MaxDescriptionLen, "...")
		entrySize := len(skill.Name) + len(description) + perEntryOverhead
		if used+entrySize > budget && len(summaries) > 0 {
			overflow = append(overflow, skill.Name)
			continue
		}
		used += entrySize
		summaries = append(summaries, Summary{Name: skill.Name, Description: description})
	}

	message := ""
	if len(overflow) > 0 {
		message = fmt.Sprintf("%d additional skill(s) not listed due to size limits: %s",
			len(overflow), strings.Join(overflow, ", "))
	}
	return summaries, message
}

// RunsCommands reports whether loading name would run commands embedded in it.
// An unknown or unreadable skill runs none.
func (r *Registry) RunsCommands(name string) bool {
	skill, ok := r.Get(name)
	if !ok {
		return false
	}
	content, err := os.ReadFile(skill.SourcePath)
	if err != nil {
		return false
	}
	return HasCommands(Parse(string(content)).Body)
}

// Load reads a skill, substitutes $ARGUMENTS, and interpolates embedded
// commands through runner.
func (r *Registry) Load(ctx context.Context, name, arguments, shell string, runner Runner) (string, error) {
	skill, ok := r.Get(name)
	if !ok {
		return "", fmt.Errorf("Unknown skill: %s", name)
	}
	content, err := os.ReadFile(skill.SourcePath)
	if err != nil {
		return "", err
	}
	body := Parse(string(content)).Body
	if strings.TrimSpace(body) == "" {
		return fmt.Sprintf("(Skill '%s' has no body content)", name), nil
	}
	return Interpolate(ctx, SubstituteArguments(body, arguments), shell, runner), nil
}

// SubstituteArguments replaces $ARGUMENTS in a skill body. When the
// placeholder is absent and arguments were provided, they are appended as
// `ARGUMENTS: <value>`.
func SubstituteArguments(body, arguments string) string {
	if strings.Contains(body, "$ARGUMENTS") {
		return strings.ReplaceAll(body, "$ARGUMENTS", arguments)
	}
	if arguments != "" {
		return body + "\n\nARGUMENTS: " + arguments
	}
	return body
}

// sanitizeName turns a directory name into a valid skill name.
func sanitizeName(name string) string {
	var builder strings.Builder
	for _, r := range name {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' {
			builder.WriteRune(r)
		} else {
			builder.WriteRune('-')
		}
	}
	return strings.ToLower(builder.String())
}

// firstParagraph returns the first non-empty paragraph of a markdown body.
func firstParagraph(body string) (string, bool) {
	trimmed := strings.TrimSpace(body)
	if trimmed == "" {
		return "", false
	}
	var lines []string
	for _, line := range strings.Split(trimmed, "\n") {
		if strings.TrimSpace(line) == "" {
			break
		}
		lines = append(lines, line)
	}
	paragraph := strings.TrimSpace(strings.Join(lines, " "))
	if paragraph == "" {
		return "", false
	}
	return paragraph, true
}

// elideBytes truncates s to max bytes at a rune boundary, appending marker when
// there is room. It approximates upstream's grapheme-aware ellipsize (the cut
// can land between combining marks, never inside a UTF-8 rune).
func elideBytes(s string, max int, marker string) string {
	if len(s) <= max {
		return s
	}
	if max <= len(marker) {
		return s[:runeBoundary(s, max)]
	}
	head := runeBoundary(s, max-len(marker))
	return s[:head] + marker
}

func runeBoundary(s string, at int) int {
	if at > len(s) {
		at = len(s)
	}
	for at > 0 && !utf8.RuneStart(s[at]) {
		at--
	}
	return at
}
