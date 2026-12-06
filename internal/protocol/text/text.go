// Package text is the single place grapheme-cluster semantics enter the
// codebase. The reference implementation counts and slices strings by
// grapheme cluster (Gleam's string.length/string.slice on the pinned
// gleam_stdlib), not by code point or byte, so every parity-facing length
// count and truncation goes through these helpers.
//
// github.com/rivo/uniseg may be imported only here; callers use GraphemeLen
// and Truncate instead of segmenting strings themselves.
package text

import "github.com/rivo/uniseg"

// GraphemeLen returns the number of grapheme clusters in s. For ASCII this
// equals the number of runes; for combining marks, emoji, flags, and ZWJ
// sequences it does not.
func GraphemeLen(s string) int {
	return uniseg.GraphemeClusterCount(s)
}

// Truncate returns s unchanged when it has at most max grapheme clusters.
// Otherwise it returns the first max clusters followed by "...". The cut
// always lands on a grapheme boundary, so a multi-rune cluster (a decomposed
// accent, an emoji, a ZWJ family, or a flag) is never split.
func Truncate(s string, max int) string {
	if max < 0 {
		max = 0
	}

	clusters := 0
	end := 0
	graphemes := uniseg.NewGraphemes(s)
	for graphemes.Next() {
		if clusters == max {
			return s[:end] + "..."
		}
		_, end = graphemes.Positions()
		clusters++
	}
	return s
}
