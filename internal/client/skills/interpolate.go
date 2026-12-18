package skills

// Interpolation of shell commands embedded in skill bodies.
//
// Two syntaxes: inline !`command` (a code span immediately preceded by !) and
// a fenced block whose info string is `!`. Commands are executed through an
// injected Runner, so this package never executes a process itself.
//
// Ports upstream client/src/skills/interpolate.rs; the markdown scanner is a
// minimal substitute for pulldown-cmark (only code spans and fenced blocks
// matter here).

import (
	"context"
	"sort"
	"strings"
	"sync"
)

// Command is a command to execute with its byte range in the source.
type Command struct {
	// Start and End bound the text to replace (including the leading ! for an
	// inline command, or the whole fence for a block).
	Start, End int
	Body       string
}

// Runner executes one embedded command and returns the replacement text,
// including any error marker. The caller wires it to the shell tool executor.
type Runner func(ctx context.Context, shell, command string) string

// ParseCommands finds the interpolation commands in a skill body.
func ParseCommands(source string) []Command {
	commands, excluded := scanFences(source)
	commands = append(commands, scanInline(source, excluded)...)
	sort.SliceStable(commands, func(i, j int) bool { return commands[i].Start < commands[j].Start })
	return commands
}

// HasCommands reports whether source embeds any commands.
func HasCommands(source string) bool {
	return len(ParseCommands(source)) > 0
}

// Interpolate runs every embedded command and returns source with each command
// replaced by its output. Commands run in parallel; with a nil runner the
// source is returned unchanged.
func Interpolate(ctx context.Context, source, shell string, runner Runner) string {
	commands := ParseCommands(source)
	if len(commands) == 0 || runner == nil {
		return source
	}

	outputs := make([]string, len(commands))
	var wait sync.WaitGroup
	for i, command := range commands {
		wait.Add(1)
		go func() {
			defer wait.Done()
			outputs[i] = runner(ctx, shell, command.Body)
		}()
	}
	wait.Wait()

	var builder strings.Builder
	cursor := 0
	for i, command := range commands {
		builder.WriteString(source[cursor:command.Start])
		builder.WriteString(outputs[i])
		cursor = command.End
	}
	builder.WriteString(source[cursor:])
	return builder.String()
}

// byteRange is a half-open range in the source.
type byteRange struct{ start, end int }

// scanFences finds fenced code blocks. It returns the commands from ```! blocks
// and the ranges inline scanning must skip.
func scanFences(source string) ([]Command, []byteRange) {
	var commands []Command
	var excluded []byteRange

	offset := 0
	for offset < len(source) {
		lineEnd := strings.IndexByte(source[offset:], '\n')
		lineLen := len(source) - offset
		next := len(source)
		if lineEnd >= 0 {
			lineLen = lineEnd
			next = offset + lineEnd + 1
		}
		line := source[offset : offset+lineLen]

		trimmed := strings.TrimLeft(line, " ")
		indent := len(line) - len(trimmed)
		if indent > 3 || len(trimmed) < 3 || (trimmed[0] != '`' && trimmed[0] != '~') {
			offset = next
			continue
		}
		fenceChar := trimmed[0]
		run := 0
		for run < len(trimmed) && trimmed[run] == fenceChar {
			run++
		}
		if run < 3 {
			offset = next
			continue
		}
		info := strings.TrimSpace(trimmed[run:])

		bodyStart := next
		search := next
		closed := false
		for search <= len(source) {
			closeEnd := strings.IndexByte(source[search:], '\n')
			closeLen := len(source) - search
			if closeEnd >= 0 {
				closeLen = closeEnd
			}
			closeLine := source[search : search+closeLen]
			closeTrimmed := strings.TrimSpace(closeLine)
			if isClosingFence(closeTrimmed, fenceChar, run) {
				body := source[bodyStart:search]
				blockEnd := search + closeLen
				if info == "!" {
					if trimmedBody := strings.TrimSpace(body); trimmedBody != "" {
						commands = append(commands, Command{Start: offset, End: blockEnd, Body: trimmedBody})
					}
				}
				excluded = append(excluded, byteRange{offset, blockEnd})
				if closeEnd >= 0 {
					offset = search + closeLen + 1
				} else {
					offset = len(source)
				}
				closed = true
				break
			}
			if closeEnd < 0 {
				break
			}
			search += closeLen + 1
		}
		if !closed {
			// The fence runs to the end of the document.
			body := source[bodyStart:]
			if info == "!" {
				if trimmedBody := strings.TrimSpace(body); trimmedBody != "" {
					commands = append(commands, Command{Start: offset, End: len(source), Body: trimmedBody})
				}
			}
			excluded = append(excluded, byteRange{offset, len(source)})
			return commands, excluded
		}
	}
	return commands, excluded
}

func isClosingFence(trimmed string, fenceChar byte, run int) bool {
	if len(trimmed) < run || trimmed[0] != fenceChar {
		return false
	}
	count := 0
	for count < len(trimmed) && trimmed[count] == fenceChar {
		count++
	}
	return count >= run && strings.TrimSpace(trimmed[count:]) == ""
}

// scanInline finds !`command` spans outside the fenced ranges.
func scanInline(source string, excluded []byteRange) []Command {
	var commands []Command
	for _, region := range regionsOutside(source, excluded) {
		text := source[region.start:region.end]
		i := 0
		for i < len(text) {
			if text[i] != '`' {
				i++
				continue
			}
			openRun := runLength(text, i)
			closeAt := findClosingRun(text, i+openRun, openRun)
			if closeAt < 0 {
				i += openRun
				continue
			}
			content := text[i+openRun : closeAt]
			globalStart := region.start + i
			if globalStart > 0 && source[globalStart-1] == '!' {
				commands = append(commands, Command{
					Start: globalStart - 1,
					End:   region.start + closeAt + openRun,
					Body:  normalizeCodeSpan(content),
				})
			}
			i = closeAt + openRun
		}
	}
	return commands
}

// regionsOutside returns source ranges not covered by excluded.
func regionsOutside(source string, excluded []byteRange) []byteRange {
	if len(excluded) == 0 {
		return []byteRange{{0, len(source)}}
	}
	sorted := append([]byteRange(nil), excluded...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].start < sorted[j].start })

	var regions []byteRange
	cursor := 0
	for _, gap := range sorted {
		if gap.start > cursor {
			regions = append(regions, byteRange{cursor, gap.start})
		}
		if gap.end > cursor {
			cursor = gap.end
		}
	}
	if cursor < len(source) {
		regions = append(regions, byteRange{cursor, len(source)})
	}
	return regions
}

func runLength(text string, at int) int {
	count := 0
	for at+count < len(text) && text[at+count] == '`' {
		count++
	}
	return count
}

// findClosingRun returns the offset of the next run of exactly length
// backticks, or -1.
func findClosingRun(text string, from, length int) int {
	i := from
	for i < len(text) {
		if text[i] != '`' {
			i++
			continue
		}
		run := runLength(text, i)
		if run == length {
			return i
		}
		i += run
	}
	return -1
}

// normalizeCodeSpan matches markdown code span semantics: newlines become
// spaces, and one leading and trailing space is stripped when both exist and
// the content is not all spaces.
func normalizeCodeSpan(content string) string {
	normalized := strings.ReplaceAll(content, "\n", " ")
	if len(normalized) >= 2 && strings.HasPrefix(normalized, " ") && strings.HasSuffix(normalized, " ") &&
		strings.TrimSpace(normalized) != "" {
		normalized = normalized[1 : len(normalized)-1]
	}
	return normalized
}
