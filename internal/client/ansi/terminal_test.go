package ansi

import (
	"strings"
	"testing"
)

func render(input string) string {
	return ToPlainText([]byte(input), 24, 80)
}

func assertNoTerminalControls(t *testing.T, text string) {
	t.Helper()
	for _, r := range text {
		if r < 0x20 && r != '\n' && r != '\t' {
			t.Fatalf("text still contains terminal controls: %q", text)
		}
	}
}

func TestRendersExpectedPlainText(t *testing.T) {
	cases := map[string]struct{ input, expected string }{
		"plain":                {"echo hi", "echo hi"},
		"empty":                {"", ""},
		"single backspace":     {"e\x08echo hi", "echo hi"},
		"backspace storm":      {"e\x08echo\x08 \x08\x08 \x08\x08\x08e \x08\x08 \x08e\x08echo hi", "echo hi"},
		"ansi and percent":     {"\x1b[32mhi\x1b[0m\r\n%                                    \r \r", "hi"},
		"utf8 after backspace": {"🦀x\x08 \x08 crab", "🦀 crab"},
		"carriage return":      {"aaaa\rbbbb", "bbbb"},
		"bare LF is newline":   {"line one\nline two", "line one\nline two"},
		"tab expands":          {"a\tb", "a       b"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := render(tc.input)
			if got != tc.expected {
				t.Fatalf("render(%q) = %q, want %q", tc.input, got, tc.expected)
			}
			assertNoTerminalControls(t, got)
		})
	}
}

func TestEmptyInputIsEmptyRegardlessOfSize(t *testing.T) {
	for _, rows := range []int{1, 24, 65535} {
		for _, cols := range []int{1, 80, 65535} {
			if got := ToPlainText(nil, rows, cols); got != "" {
				t.Fatalf("ToPlainText(nil, %d, %d) = %q", rows, cols, got)
			}
		}
	}
}

func TestTrailingBlankLinesAreTrimmed(t *testing.T) {
	if got := render("hi\r\n\r\n\r\n"); got != "hi" {
		t.Fatalf("got %q", got)
	}
}

func TestInteriorAndLeadingBlankLinesAreKept(t *testing.T) {
	if got := render("\r\n\r\nfirst\r\n\r\n\r\nlast\r\n"); got != "\n\nfirst\n\n\nlast" {
		t.Fatalf("got %q", got)
	}
}

func TestRowPaddingIsTrimmed(t *testing.T) {
	if got := ToPlainText([]byte("a  \r\nb  \r\nc  \r\n"), 24, 20); got != "a\nb\nc" {
		t.Fatalf("got %q", got)
	}
}

func TestLongLinesAreReturned(t *testing.T) {
	if got := ToPlainText([]byte("abcdefghij"), 24, 4); got != "abcdefghij" {
		t.Fatalf("got %q", got)
	}
}

func TestRowsScrolledOffAreStillReturned(t *testing.T) {
	var input strings.Builder
	var expected []string
	for i := 0; i < 20; i++ {
		input.WriteString("line" + string(rune('0'+i/10)) + string(rune('0'+i%10)) + "\r\n")
		expected = append(expected, "line"+string(rune('0'+i/10))+string(rune('0'+i%10)))
	}
	for _, rows := range []int{1, 3, 24} {
		if got := ToPlainText([]byte(input.String()), rows, 80); got != strings.Join(expected, "\n") {
			t.Fatalf("rows %d: got %q", rows, got)
		}
	}
}

func TestAlternateScreenOutputIsDroppedOnceLeft(t *testing.T) {
	input := []byte("before\r\n\x1b[?1049hinside the pager\r\n\x1b[?1049lafter\r\n")
	if got := ToPlainText(input, 24, 80); got != "before\nafter" {
		t.Fatalf("got %q", got)
	}
}

func TestOutputStillOnTheAlternateScreenIsReturned(t *testing.T) {
	input := []byte("before\r\n\x1b[?1049hinside the pager\r\n")
	if got := ToPlainText(input, 24, 80); got != "inside the pager" {
		t.Fatalf("got %q", got)
	}
}

func TestOnlcrMatchesByteAtATime(t *testing.T) {
	reference := func(bytes []byte) []byte {
		var out []byte
		var previous byte
		for _, b := range bytes {
			if b == '\n' && previous != '\r' {
				out = append(out, '\r')
			}
			out = append(out, b)
			previous = b
		}
		return out
	}
	cases := [][]byte{
		nil, []byte("\n"), []byte("\r\n"), []byte("a\nb"), []byte("a\r\nb"),
		[]byte("\n\n"), []byte("\r\n\r\n"), []byte("a\r"), []byte("\ra"), []byte("a\r\n\nb"),
	}
	for _, input := range cases {
		got := string(Onlcr(input))
		want := string(reference(input))
		if got != want {
			t.Errorf("Onlcr(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestPreviewLines(t *testing.T) {
	terminal := NewTerminal(2, 20)
	terminal.Process([]byte("one\r\ntwo\r\nthree\r\n"))
	lines := terminal.Lines()
	if len(lines) != 2 || lines[0] != "two" || lines[1] != "three" {
		t.Fatalf("lines = %v", lines)
	}
}
