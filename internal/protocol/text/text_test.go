package text

import (
	"strings"
	"testing"
	"unicode/utf8"
)

const (
	precomposedEAcute = "\u00e9"
	decomposedEAcute  = "e\u0301"
	// A four-person ZWJ family: man, woman, girl, boy -> 7 runes, 1 cluster.
	familyEmoji7 = "\U0001F468\u200D\U0001F469\u200D\U0001F467\u200D\U0001F466"
	// The three-person family named in P0-02: 5 runes, 1 cluster.
	familyEmoji5 = "\U0001F468\u200D\U0001F469\u200D\U0001F467"
	usFlag       = "\U0001F1FA\U0001F1F8"
)

func TestGraphemeLen(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want int
	}{
		{"empty", "", 0},
		{"ascii", "hello", 5},
		{"precomposed e-acute", precomposedEAcute, 1},
		{"decomposed e-acute", decomposedEAcute, 1},
		{"decomposed e-acute repeated", strings.Repeat(decomposedEAcute, 8), 8},
		{"precomposed accented word", "caf" + precomposedEAcute, 4},
		{"decomposed accented word", "cafe\u0301", 4},
		{"combining marks", "a\u0301\u0302", 1},
		{"zwj family five runes", familyEmoji5, 1},
		{"zwj family seven runes", familyEmoji7, 1},
		{"us flag", usFlag, 1},
		{"repeated flags", strings.Repeat(usFlag, 3), 3},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := GraphemeLen(tc.in); got != tc.want {
				t.Fatalf("GraphemeLen(%q) = %d, want %d", tc.in, got, tc.want)
			}
		})
	}
}

func TestTruncateASCII(t *testing.T) {
	if got, want := Truncate("abcdef", 4), "abcd..."; got != want {
		t.Fatalf("Truncate(ascii) = %q, want %q", got, want)
	}
}

func TestTruncateNoChangeAtOrBelowLimit(t *testing.T) {
	for _, s := range []string{"", "a", "abcde"} {
		if got := Truncate(s, 5); got != s {
			t.Fatalf("Truncate(%q, 5) = %q, want unchanged", s, got)
		}
	}
}

func TestTruncateEmptyAtZero(t *testing.T) {
	if got := Truncate("", 0); got != "" {
		t.Fatalf("Truncate(%q, 0) = %q, want empty", "", got)
	}
	if got := Truncate("a", 0); got != "..." {
		t.Fatalf("Truncate(%q, 0) = %q, want %q", "a", got, "...")
	}
}

// A decomposed accent is two runes but one grapheme: truncation must cut
// between clusters, not between the base letter and its combining mark.
func TestTruncateDecomposedAccentsOnBoundary(t *testing.T) {
	input := strings.Repeat(decomposedEAcute, 61)
	got := Truncate(input, 60)
	want := strings.Repeat(decomposedEAcute, 60) + "..."
	if got != want {
		t.Fatalf("Truncate(decomposed) = %q, want %q", got, want)
	}
	if !utf8.ValidString(got) {
		t.Fatal("Truncate produced invalid UTF-8")
	}
	if n := GraphemeLen(got); n != 63 {
		t.Fatalf("Truncate result has %d graphemes, want 63 (60 + ...)", n)
	}
}

// A ZWJ family is one grapheme made of seven runes; it must never be split,
// including when it is the last cluster kept by the cut.
func TestTruncateDoesNotSplitZWJFamily(t *testing.T) {
	input := strings.Repeat("a", 59) + familyEmoji7 + "b"
	got := Truncate(input, 60)
	want := strings.Repeat("a", 59) + familyEmoji7 + "..."
	if got != want {
		t.Fatalf("Truncate(zwj) = %q, want %q", got, want)
	}
	if !utf8.ValidString(got) {
		t.Fatal("Truncate split the ZWJ sequence into invalid UTF-8")
	}
	if n := GraphemeLen(got); n != 63 {
		t.Fatalf("Truncate result has %d graphemes, want 63 (60 + ...)", n)
	}
}

func TestTruncateFlagsOnBoundary(t *testing.T) {
	input := strings.Repeat(usFlag, 3)
	got := Truncate(input, 2)
	want := strings.Repeat(usFlag, 2) + "..."
	if got != want {
		t.Fatalf("Truncate(flags) = %q, want %q", got, want)
	}
	if n := GraphemeLen(got); n != 5 {
		t.Fatalf("Truncate result has %d graphemes, want 5", n)
	}
}

func TestTruncateCombiningMarksOnBoundary(t *testing.T) {
	cluster := "e\u0301\u0302"
	input := strings.Repeat(cluster, 2)
	got := Truncate(input, 1)
	want := cluster + "..."
	if got != want {
		t.Fatalf("Truncate(combining) = %q, want %q", got, want)
	}
}
