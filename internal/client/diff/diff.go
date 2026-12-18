// Package diff computes the structured previews the agent renders and sends
// to the model: line-level edit diffs and write-file content previews.
//
// It ports upstream client/src/diff.rs. Upstream uses imara-diff's Histogram
// algorithm; this port uses a Myers line diff with the same hunk grouping and
// context rules (three context lines, hunks closer than 2*context merged).
package diff

import (
	"strings"
)

// ContextLines is the number of context lines shown around each change.
const ContextLines = 3

// LineKind is the type of one diff line.
type LineKind int

const (
	// Context is an unchanged line shown for context.
	Context LineKind = iota
	// Added is a line added in the new version.
	Added
	// Removed is a line removed from the old version.
	Removed
)

// DiffLine is one line of a hunk.
type DiffLine struct {
	Kind LineKind
	Text string
}

// DiffHunk is a contiguous group of context and changed lines.
type DiffHunk struct {
	// BeforeStart is the 1-indexed first line in the original file.
	BeforeStart int
	// AfterStart is the 1-indexed first line in the new file.
	AfterStart int
	Lines      []DiffLine
}

// EditPreview is a structured preview of a file edit.
type EditPreview struct {
	Hunks []DiffHunk
}

// ComputeEditPreview diffs old against new at line granularity.
func ComputeEditPreview(old, new string) EditPreview {
	oldLines := splitLines(old)
	newLines := splitLines(new)
	rawHunks := lineHunks(oldLines, newLines)
	if len(rawHunks) == 0 {
		return EditPreview{}
	}

	// Merge hunks within 2*ContextLines of each other, as unified diff does.
	var groups [][]hunk
	current := []hunk{rawHunks[0]}
	for _, next := range rawHunks[1:] {
		previous := current[len(current)-1]
		if next.beforeStart >= previous.beforeEnd {
			if next.beforeStart-previous.beforeEnd <= 2*ContextLines {
				current = append(current, next)
				continue
			}
		} else if previous.beforeEnd-next.beforeStart <= 2*ContextLines {
			current = append(current, next)
			continue
		}
		groups = append(groups, current)
		current = []hunk{next}
	}
	groups = append(groups, current)

	preview := EditPreview{Hunks: make([]DiffHunk, 0, len(groups))}
	for _, group := range groups {
		preview.Hunks = append(preview.Hunks, buildHunk(group, oldLines, newLines))
	}
	return preview
}

// MaxLineNumber is the highest line number (from either file) that will be
// displayed, for gutter width.
func (p EditPreview) MaxLineNumber() int {
	max := 0
	for _, hunk := range p.Hunks {
		before, after := hunk.BeforeStart, hunk.AfterStart
		for _, line := range hunk.Lines {
			switch line.Kind {
			case Context:
				before++
				after++
			case Removed:
				before++
			case Added:
				after++
			}
		}
		if before > after {
			if before-1 > max {
				max = before - 1
			}
		} else if after-1 > max {
			max = after - 1
		}
	}
	return max
}

// WritePreviewLines is the maximum number of lines shown in a write preview.
const WritePreviewLines = 10

// WritePreview is the content preview for a write_file operation.
type WritePreview struct {
	// Lines are the first lines of the content.
	Lines []string
	// TotalLines is the number of lines in the written file.
	TotalLines int
}

// WritePreviewFromContent builds a preview of content.
func WritePreviewFromContent(content string) WritePreview {
	all := splitContentLines(content)
	preview := WritePreview{TotalLines: len(all)}
	limit := WritePreviewLines
	if len(all) < limit {
		limit = len(all)
	}
	preview.Lines = append(preview.Lines, all[:limit]...)
	return preview
}

// RemainingLines is the number of lines not shown.
func (p WritePreview) RemainingLines() int {
	if p.TotalLines < len(p.Lines) {
		return 0
	}
	return p.TotalLines - len(p.Lines)
}

// hunk is one contiguous change region: [beforeStart, beforeEnd) in the old
// file and [afterStart, afterEnd) in the new one.
type hunk struct {
	beforeStart, beforeEnd int
	afterStart, afterEnd   int
}

// buildHunk renders one merged group with leading and trailing context.
func buildHunk(group []hunk, oldLines, newLines []string) DiffHunk {
	first, last := group[0], group[len(group)-1]

	contextStart := first.beforeStart - ContextLines
	if contextStart < 0 {
		contextStart = 0
	}
	contextEnd := last.beforeEnd + ContextLines
	if contextEnd > len(oldLines) {
		contextEnd = len(oldLines)
	}

	// Context before the first change is identical in both files, so the
	// after-file position shares the same offset.
	afterContextStart := first.afterStart - (first.beforeStart - contextStart)

	var lines []DiffLine
	position := contextStart
	for _, h := range group {
		for i := position; i < h.beforeStart; i++ {
			lines = append(lines, DiffLine{Kind: Context, Text: tokenText(oldLines[i])})
		}
		for i := h.beforeStart; i < h.beforeEnd; i++ {
			lines = append(lines, DiffLine{Kind: Removed, Text: tokenText(oldLines[i])})
		}
		for i := h.afterStart; i < h.afterEnd; i++ {
			lines = append(lines, DiffLine{Kind: Added, Text: tokenText(newLines[i])})
		}
		position = h.beforeEnd
	}
	for i := position; i < contextEnd; i++ {
		lines = append(lines, DiffLine{Kind: Context, Text: tokenText(oldLines[i])})
	}

	return DiffHunk{BeforeStart: contextStart + 1, AfterStart: afterContextStart + 1, Lines: lines}
}

// tokenText trims the line terminator imara-diff keeps in its tokens.
func tokenText(line string) string {
	line = strings.TrimSuffix(line, "\n")
	return strings.TrimSuffix(line, "\r")
}

// splitLines splits content into line tokens that keep their terminator, as
// imara-diff's default line tokenizer does. An empty input has no tokens.
func splitLines(content string) []string {
	var lines []string
	for content != "" {
		if index := strings.IndexByte(content, '\n'); index >= 0 {
			lines = append(lines, content[:index+1])
			content = content[index+1:]
		} else {
			lines = append(lines, content)
			break
		}
	}
	return lines
}

// splitContentLines splits without terminators, for the write preview
// (upstream's str::lines()).
func splitContentLines(content string) []string {
	if content == "" {
		return nil
	}
	lines := strings.Split(content, "\n")
	// str::lines() drops a final empty element after a trailing newline and
	// strips \r.
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	for i, line := range lines {
		lines[i] = strings.TrimSuffix(line, "\r")
	}
	return lines
}
