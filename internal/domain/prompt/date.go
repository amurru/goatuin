package prompt

import "time"

// DateLayout is the single date layout used by the turn-context block and the
// -dump-prompt path. It mirrors Elixir's "%B %d, %Y": full month name and a
// zero-padded day. The literal lives here once (blueprint 3.2's single-source
// helper rule); callers use DateLayout or FormatDate and must not repeat it.
const DateLayout = "January 02, 2006"

// FormatDate renders t in UTC using DateLayout. The reference computes the
// turn-context date from UTC, so callers pass any instant and the result is
// timezone independent.
func FormatDate(t time.Time) string {
	return t.UTC().Format(DateLayout)
}
