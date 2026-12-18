// Package ansi renders ANSI-encoded terminal output: it strips control
// sequences, applies carriage returns and backspaces, tracks the alternate
// screen, and keeps everything that scrolled off the top.
//
// It ports upstream client/src/ansi.rs. Upstream drives a full vt100 emulator;
// this port implements the line-oriented subset the agent needs: a plain-text
// rendering for the model, and a small screen model for the live tool preview.
// Cursor-up/down redraws are approximated (they do not move text between
// lines), which is a documented parity limit (PB).
package ansi

import (
	"strings"
	"unicode/utf8"
)

// Terminal is a minimal VT100 screen.
type Terminal struct {
	rows, cols int
	main, alt  screen
	active     *screen
	inAlt      bool
}

type screen struct {
	lines  []string
	cells  []rune
	cursor int
}

func (s *screen) write(r rune) {
	for len(s.cells) < s.cursor {
		s.cells = append(s.cells, ' ')
	}
	if s.cursor < len(s.cells) {
		s.cells[s.cursor] = r
	} else {
		s.cells = append(s.cells, r)
	}
	s.cursor++
}

func (s *screen) newline() {
	s.lines = append(s.lines, strings.TrimRight(string(s.cells), " \t"))
	s.cells = nil
	s.cursor = 0
}

func (s *screen) text() string {
	lines := s.lines
	if len(s.cells) > 0 {
		lines = append(append([]string(nil), lines...), strings.TrimRight(string(s.cells), " \t"))
	}
	for len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return strings.Join(lines, "\n")
}

// NewTerminal builds a screen of rows x cols (the preview viewport).
func NewTerminal(rows, cols int) *Terminal {
	if rows < 1 {
		rows = 1
	}
	if cols < 1 {
		cols = 1
	}
	terminal := &Terminal{rows: rows, cols: cols}
	terminal.active = &terminal.main
	return terminal
}

// Process feeds raw terminal bytes to the screen.
func (t *Terminal) Process(input []byte) {
	for i := 0; i < len(input); {
		r, size := utf8.DecodeRune(input[i:])
		i += size
		if r != 0x1b {
			t.writeRune(r)
			continue
		}
		if i >= len(input) {
			break
		}
		switch input[i] {
		case '[':
			i++
			start := i
			for i < len(input) && (input[i] < 0x40 || input[i] > 0x7e) {
				i++
			}
			if i < len(input) {
				t.controlSequence(string(input[start:i]), input[i])
				i++
			}
		case ']':
			i++
			for i < len(input) {
				if input[i] == 0x07 {
					i++
					break
				}
				if input[i] == 0x1b && i+1 < len(input) && input[i+1] == '\\' {
					i += 2
					break
				}
				i++
			}
		default:
			i++
		}
	}
}

func (t *Terminal) writeRune(r rune) {
	switch r {
	case '\n':
		t.active.newline()
	case '\r':
		t.active.cursor = 0
	case '\b':
		if t.active.cursor > 0 {
			t.active.cursor--
		}
	case '\t':
		next := (t.active.cursor/8 + 1) * 8
		for t.active.cursor < next {
			t.active.write(' ')
		}
	default:
		if r < 0x20 || r == 0x7f {
			return
		}
		t.active.write(r)
	}
}

func (t *Terminal) controlSequence(params string, final byte) {
	// Private modes look like "?1049".
	private := strings.HasPrefix(params, "?")
	rawParams := strings.TrimPrefix(params, "?")
	first := rawParams
	if index := strings.IndexByte(rawParams, ';'); index >= 0 {
		first = rawParams[:index]
	}
	number := 0
	for _, c := range first {
		if c >= '0' && c <= '9' {
			number = number*10 + int(c-'0')
		}
	}

	switch final {
	case 'h', 'l':
		if private && (number == 1049 || number == 47 || number == 1047) {
			if final == 'h' {
				t.enterAlt()
			} else {
				t.leaveAlt()
			}
		}
	case 'm':
		// Styling: nothing to render in plain text.
	case 'K':
		switch number {
		case 0:
			t.active.cells = t.active.cells[:min(t.active.cursor, len(t.active.cells))]
		case 1:
			for i := 0; i <= t.active.cursor && i < len(t.active.cells); i++ {
				t.active.cells[i] = ' '
			}
		case 2:
			t.active.cells = nil
		}
	case 'J':
		switch number {
		case 0:
			if t.active.cursor < len(t.active.cells) {
				t.active.cells = t.active.cells[:t.active.cursor]
			}
		case 1:
			for i := 0; i <= t.active.cursor && i < len(t.active.cells); i++ {
				t.active.cells[i] = ' '
			}
		case 2:
			t.active.cells = nil
		}
	case 'C':
		for i := 0; i < max(number, 1); i++ {
			t.active.write(' ')
		}
	case 'D':
		t.active.cursor = max(0, t.active.cursor-max(number, 1))
	case 'G':
		column := max(number, 1) - 1
		if column > len(t.active.cells) {
			column = len(t.active.cells)
		}
		t.active.cursor = column
	}
	// Cursor-up/down and absolute positioning are not modeled: the text they
	// would move stays in place, which only affects redraw-heavy output.
}

func (t *Terminal) enterAlt() {
	if t.inAlt {
		return
	}
	t.inAlt = true
	t.active = &t.alt
}

func (t *Terminal) leaveAlt() {
	if !t.inAlt {
		return
	}
	t.inAlt = false
	// The alternate screen leaves nothing behind.
	t.alt = screen{}
	t.active = &t.main
}

// Text is the full plain-text rendering: everything that scrolled off is kept,
// except the alternate screen, which behaves as in a real terminal.
func (t *Terminal) Text() string {
	return t.active.text()
}

// Lines is the visible preview: the last rows lines of the active screen,
// trailing blanks trimmed.
func (t *Terminal) Lines() []string {
	text := t.active.text()
	if text == "" {
		return nil
	}
	lines := strings.Split(text, "\n")
	if len(lines) > t.rows {
		lines = lines[len(lines)-t.rows:]
	}
	return lines
}

// ToPlainText renders ANSI-encoded output to plain text. rows and cols size
// the emulated screen; every row is returned even if it scrolled off.
func ToPlainText(input []byte, rows, cols int) string {
	if len(input) == 0 {
		return ""
	}
	terminal := NewTerminal(rows, cols)
	terminal.Process(Onlcr(input))
	return terminal.Text()
}

// Onlcr inserts a \r before any \n not already preceded by one, mimicking
// stty onlcr.
func Onlcr(input []byte) []byte {
	output := make([]byte, 0, len(input)+8)
	var previous byte
	for _, b := range input {
		if b == '\n' && previous != '\r' {
			output = append(output, '\r')
		}
		output = append(output, b)
		previous = b
	}
	return output
}
