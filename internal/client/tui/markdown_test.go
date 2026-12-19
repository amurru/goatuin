package tui

import (
	"strings"
	"testing"
)

// plainRendered joins markdown lines with ANSI styles stripped.
func plainRendered(lines []string) string {
	return stripANSI(strings.Join(lines, "\n"))
}

func TestMarkdownRendersStyling(t *testing.T) {
	var renderer markdownRenderer
	renderer.setWidth(40)

	rendered := plainRendered(renderer.render("# Title\n\nSome **bold** and `code`.\n\n- one\n- two\n\n```go\nfmt.Println(\"hi\")\n```"))

	for _, want := range []string{"Title", "bold", "code", "• one", "• two", `fmt.Println("hi")`} {
		if !strings.Contains(rendered, want) {
			t.Errorf("rendered markdown is missing %q:\n%s", want, rendered)
		}
	}
	for _, unwanted := range []string{"# Title", "**bold**", "```"} {
		if strings.Contains(rendered, unwanted) {
			t.Errorf("rendered markdown still shows raw %q:\n%s", unwanted, rendered)
		}
	}
}

func TestMarkdownWithoutWidthStaysPlain(t *testing.T) {
	var renderer markdownRenderer
	if got := plainRendered(renderer.render("**bold**")); got != "**bold**" {
		t.Fatalf("rendered = %q, want the raw text", got)
	}
	if got := renderer.render("  \n"); got != nil {
		t.Fatalf("blank markdown rendered as %v", got)
	}
}

func TestMarkdownWrapsToWidth(t *testing.T) {
	var renderer markdownRenderer
	renderer.setWidth(20)

	for _, line := range renderer.render(strings.Repeat("word ", 20)) {
		if width := len([]rune(stripANSI(line))); width > 20 {
			t.Fatalf("line is %d columns wide, want <= 20: %q", width, line)
		}
	}
}

func TestMarkdownWidthChangeResetsRenderer(t *testing.T) {
	var renderer markdownRenderer
	renderer.setWidth(80)
	renderer.render("hello")
	if len(renderer.cache) == 0 {
		t.Fatal("render was not cached")
	}

	renderer.setWidth(40)
	if renderer.cache != nil || renderer.renderer != nil {
		t.Fatal("width change kept the old renderer or cache")
	}
}
