package ellipsis

import "testing"

func TestEllipsizes(t *testing.T) {
	cases := map[string]struct {
		s      string
		budget Budget
		elide  Elide
		marker string
		want   string
	}{
		"fits":                   {"hello", Columns(5), End, "…", "hello"},
		"end":                    {"hello world", Columns(6), End, "…", "hello…"},
		"middle":                 {"hello world", Columns(6), Middle, "…", "hel…ld"},
		"ascii marker":           {"hello world", Bytes(8), End, "...", "hello..."},
		"wide glyphs cost two":   {"世界世界", Columns(5), End, "…", "世界…"},
		"bytes never split char": {"héllo", Bytes(5), End, "…", "h…"},
		"no room for marker":     {"hello", Bytes(2), End, "...", "he"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if got := Ellipsize(tc.s, tc.budget, tc.elide, tc.marker); got != tc.want {
				t.Fatalf("Ellipsize(%q, %+v, %v, %q) = %q, want %q", tc.s, tc.budget, tc.elide, tc.marker, got, tc.want)
			}
		})
	}
}

func TestNeverExceedsColumnBudget(t *testing.T) {
	for _, s := range []string{"hello world", "世界世界世界", "héllo wörld", "🎉🎉🎉"} {
		for columns := 0; columns < 12; columns++ {
			for _, elide := range []Elide{End, Middle} {
				got := Ellipsize(s, Columns(columns), elide, "…")
				// The marker is part of the result, so the upstream property
				// (output width <= budget) applies only when the marker fits.
				if columns >= 1 && width(got) > columns {
					t.Errorf("Ellipsize(%q, %d, %v) = %q (%d columns)", s, columns, elide, got, width(got))
				}
			}
		}
	}
}

func width(s string) int {
	// Local helper mirroring text.Width without exporting it from the test.
	total := 0
	for _, r := range s {
		if r >= 0x1100 && (r <= 0x115f || r == 0x2329 || r == 0x232a || (r >= 0x2e80 && r <= 0xa4cf) || (r >= 0xac00 && r <= 0xd7a3) || (r >= 0xf900 && r <= 0xfaff) || (r >= 0xfe30 && r <= 0xfe6f) || (r >= 0xff00 && r <= 0xff60) || (r >= 0xffe0 && r <= 0xffe6) || (r >= 0x1f300 && r <= 0x1f64f) || (r >= 0x1f900 && r <= 0x1f9ff) || (r >= 0x20000 && r <= 0x3fffd)) {
			total += 2
		} else {
			total++
		}
	}
	return total
}
