package diff

import (
	"strings"
	"testing"
)

func containsLine(lines []DiffLine, kind LineKind, text string) bool {
	for _, line := range lines {
		if line.Kind == kind && line.Text == text {
			return true
		}
	}
	return false
}

func TestNoChangesProducesEmptyPreview(t *testing.T) {
	preview := ComputeEditPreview("hello\nworld\n", "hello\nworld\n")
	if len(preview.Hunks) != 0 {
		t.Fatalf("hunks = %v", preview.Hunks)
	}
}

func TestSingleLineReplacement(t *testing.T) {
	preview := ComputeEditPreview("line1\nline2\nline3\n", "line1\nchanged\nline3\n")
	if len(preview.Hunks) != 1 {
		t.Fatalf("hunks = %d", len(preview.Hunks))
	}
	lines := preview.Hunks[0].Lines
	for _, want := range []struct {
		kind LineKind
		text string
	}{
		{Context, "line1"},
		{Removed, "line2"},
		{Added, "changed"},
		{Context, "line3"},
	} {
		if !containsLine(lines, want.kind, want.text) {
			t.Errorf("missing %v %q in %v", want.kind, want.text, lines)
		}
	}
}

func TestAdditionOnly(t *testing.T) {
	preview := ComputeEditPreview("aaa\nbbb\n", "aaa\nnew_line\nbbb\n")
	if len(preview.Hunks) != 1 {
		t.Fatalf("hunks = %d", len(preview.Hunks))
	}
	lines := preview.Hunks[0].Lines
	if !containsLine(lines, Added, "new_line") {
		t.Fatalf("lines = %v", lines)
	}
	if !containsLine(lines, Context, "aaa") || !containsLine(lines, Context, "bbb") {
		t.Fatalf("lines = %v", lines)
	}
}

func TestRemovalOnly(t *testing.T) {
	preview := ComputeEditPreview("aaa\nremove_me\nbbb\n", "aaa\nbbb\n")
	if len(preview.Hunks) != 1 {
		t.Fatalf("hunks = %d", len(preview.Hunks))
	}
	if !containsLine(preview.Hunks[0].Lines, Removed, "remove_me") {
		t.Fatalf("lines = %v", preview.Hunks[0].Lines)
	}
}

func TestHunkGrouping(t *testing.T) {
	cases := map[string]struct {
		old, new string
		want     int
	}{
		"distant separate": {"1\n2\n3\n4\n5\n6\n7\n8\n9\n10\n11\n12\n", "1\nX\n3\n4\n5\n6\n7\n8\n9\n10\n11\nY\n", 2},
		"close merge":      {"1\n2\n3\n4\n5\n", "X\n2\n3\n4\nY\n", 1},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if got := len(ComputeEditPreview(tc.old, tc.new).Hunks); got != tc.want {
				t.Fatalf("hunks = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestContextIsLimited(t *testing.T) {
	oldLines := make([]string, 20)
	for i := range oldLines {
		oldLines[i] = "unchanged"
	}
	oldLines[9] = "target"
	old := strings.Join(oldLines, "\n") + "\n"
	new := strings.ReplaceAll(old, "target", "replaced")

	preview := ComputeEditPreview(old, new)
	if len(preview.Hunks) != 1 {
		t.Fatalf("hunks = %d", len(preview.Hunks))
	}
	// 3 context before + 3 after + 1 removed + 1 added.
	if len(preview.Hunks[0].Lines) > 8 {
		t.Fatalf("lines = %d", len(preview.Hunks[0].Lines))
	}
}

func TestMaxLineNumberReflectsFilePosition(t *testing.T) {
	preview := ComputeEditPreview("a\nb\nc\n", "a\nX\nc\n")
	if got := preview.MaxLineNumber(); got != 3 {
		t.Fatalf("max = %d", got)
	}
}

func TestStartLineIsCorrectForLaterChanges(t *testing.T) {
	lines := make([]string, 15)
	for i := range lines {
		lines[i] = strings.Repeat("line", 1) + string(rune('a'+i))
	}
	old := strings.Join(lines, "\n") + "\n"
	lines[9] = "CHANGED"
	new := strings.Join(lines, "\n") + "\n"

	preview := ComputeEditPreview(old, new)
	if len(preview.Hunks) != 1 {
		t.Fatalf("hunks = %d", len(preview.Hunks))
	}
	if preview.Hunks[0].BeforeStart != 7 || preview.Hunks[0].AfterStart != 7 {
		t.Fatalf("starts = %d/%d, want 7/7", preview.Hunks[0].BeforeStart, preview.Hunks[0].AfterStart)
	}
}

func TestMultilineReplacement(t *testing.T) {
	old := "[section]\nkey1 = old1\nkey2 = old2\n[other]\n"
	new := "[section]\nkey1 = new1\nkey2 = new2\n[other]\n"
	preview := ComputeEditPreview(old, new)
	if len(preview.Hunks) != 1 {
		t.Fatalf("hunks = %d", len(preview.Hunks))
	}
	lines := preview.Hunks[0].Lines
	for _, want := range []struct {
		kind LineKind
		text string
	}{
		{Removed, "key1 = old1"}, {Removed, "key2 = old2"},
		{Added, "key1 = new1"}, {Added, "key2 = new2"},
	} {
		if !containsLine(lines, want.kind, want.text) {
			t.Errorf("missing %v %q", want.kind, want.text)
		}
	}
}

func TestWritePreview(t *testing.T) {
	content := strings.Repeat("line\n", 15)
	preview := WritePreviewFromContent(content)
	if preview.TotalLines != 15 || len(preview.Lines) != WritePreviewLines {
		t.Fatalf("preview = %+v", preview)
	}
	if preview.RemainingLines() != 5 {
		t.Fatalf("remaining = %d", preview.RemainingLines())
	}
	short := WritePreviewFromContent("a\nb")
	if short.TotalLines != 2 || short.RemainingLines() != 0 {
		t.Fatalf("short = %+v", short)
	}
}

// TestEditScriptReconstructs checks the Myers implementation: replaying the
// ops over the old lines yields the new lines, and equal ops are equal lines.
func TestEditScriptReconstructs(t *testing.T) {
	cases := map[string]struct{ old, new string }{
		"empty to empty":    {"", ""},
		"empty to content":  {"", "a\nb\n"},
		"content to empty":  {"a\nb\n", ""},
		"insertion":         {"a\nc\n", "a\nb\nc\n"},
		"deletion":          {"a\nb\nc\n", "a\nc\n"},
		"replacement":       {"a\nb\nc\n", "a\nx\nc\n"},
		"reorder-ish":       {"a\nb\nc\nd\n", "b\na\nd\nc\n"},
		"trailing no final": {"a\nb", "a\nb\n"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			oldLines, newLines := splitLines(tc.old), splitLines(tc.new)
			ops := myers(oldLines, newLines)
			var rebuilt []string
			oldPos := 0
			for _, op := range ops {
				switch op.kind {
				case opEqual:
					if oldLines[oldPos] != newLines[len(rebuilt)] {
						t.Fatalf("equal op mismatched at %d", oldPos)
					}
					rebuilt = append(rebuilt, oldLines[oldPos])
					oldPos++
				case opDelete:
					oldPos++
				case opInsert:
					rebuilt = append(rebuilt, newLines[len(rebuilt)])
				}
			}
			if strings.Join(rebuilt, "") != strings.Join(newLines, "") {
				t.Fatalf("rebuilt = %q, want %q", rebuilt, newLines)
			}
		})
	}
}
