package tui

// Markdown rendering of assistant text with glamour. The renderer is a TUI
// concern only: line mode keeps streaming raw text so pipes and hooks stay
// machine-readable.

import (
	"strings"

	"charm.land/glamour/v2"
	"charm.land/glamour/v2/ansi"
	"charm.land/glamour/v2/styles"
)

// markdownCacheLimit bounds the memo of rendered blocks. Streaming text
// changes every event, so the cache mainly serves the repeated View calls
// between events (spinner ticks) and the stable events above the live tail.
const markdownCacheLimit = 16

// markdownRenderer renders assistant markdown at the current terminal width.
// A glamour renderer is bound to one width, so a width change rebuilds it and
// drops the memo.
type markdownRenderer struct {
	width    int
	renderer *glamour.TermRenderer
	cache    map[string][]string
}

// setWidth configures the wrap width. Zero leaves the renderer plain.
func (r *markdownRenderer) setWidth(width int) {
	if width < 0 {
		width = 0
	}
	if r.width == width {
		return
	}
	r.width = width
	r.renderer = nil
	r.cache = nil
}

// render returns text as styled lines. It never fails: broken or empty
// markdown falls back to the plain lines.
func (r *markdownRenderer) render(text string) []string {
	if strings.TrimSpace(text) == "" {
		return nil
	}
	if lines, ok := r.cache[text]; ok {
		return lines
	}
	lines := r.renderUncached(text)
	if r.cache == nil {
		r.cache = make(map[string][]string)
	}
	if len(r.cache) >= markdownCacheLimit {
		clear(r.cache)
	}
	r.cache[text] = lines
	return lines
}

func (r *markdownRenderer) renderUncached(text string) []string {
	renderer := r.ensureRenderer()
	if renderer == nil {
		return plainLines(text)
	}
	rendered, err := renderer.Render(text)
	if err != nil {
		return plainLines(text)
	}
	lines := strings.Split(strings.TrimRight(rendered, "\n"), "\n")
	for i, line := range lines {
		lines[i] = strings.TrimRight(line, " \t")
	}
	return trimBlankLines(lines)
}

func (r *markdownRenderer) ensureRenderer() *glamour.TermRenderer {
	if r.renderer != nil {
		return r.renderer
	}
	if r.width <= 0 {
		return nil
	}
	renderer, err := glamour.NewTermRenderer(
		glamour.WithStyles(markdownStyle()),
		glamour.WithWordWrap(r.width),
	)
	if err != nil {
		return nil
	}
	r.renderer = renderer
	return renderer
}

// markdownStyle is glamour's dark style tuned to upstream's markdown palette
// (inline code yellow, code blocks green, headings cyan and bold) and
// de-indented to sit flush with the rest of the tail: no document margin or
// surrounding blank lines, and code blocks aligned with the prose.
func markdownStyle() ansi.StyleConfig {
	style := styles.DarkStyleConfig
	style.Document.Margin = uintPtr(0)
	style.Document.BlockPrefix = ""
	style.Document.BlockSuffix = ""
	style.Document.Color = nil
	style.CodeBlock.Margin = uintPtr(0)

	style.Code.Color = stringPtr("3")
	style.Code.BackgroundColor = nil
	style.Code.Prefix = ""
	style.Code.Suffix = ""
	style.CodeBlock.Color = stringPtr("2")
	style.Heading.Color = stringPtr("6")
	style.Heading.Bold = boolPtr(true)
	for _, heading := range []*ansi.StyleBlock{&style.H1, &style.H2, &style.H3, &style.H4, &style.H5, &style.H6} {
		heading.Color = stringPtr("6")
		heading.Bold = boolPtr(true)
		heading.BackgroundColor = nil
		heading.Prefix = ""
		heading.Suffix = ""
	}
	return style
}

// plainLines splits raw text into lines, the fallback when glamour is not
// configured (no width yet) or fails.
func plainLines(text string) []string {
	return strings.Split(strings.TrimRight(text, " \t\n"), "\n")
}

// trimBlankLines drops leading and trailing blank lines, which glamour emits
// around block elements.
func trimBlankLines(lines []string) []string {
	start, end := 0, len(lines)
	for start < end && strings.TrimSpace(lines[start]) == "" {
		start++
	}
	for end > start && strings.TrimSpace(lines[end-1]) == "" {
		end--
	}
	if start == end {
		return nil
	}
	return lines[start:end]
}

func uintPtr(value uint) *uint { return &value }

func stringPtr(value string) *string { return &value }

func boolPtr(value bool) *bool { return &value }
