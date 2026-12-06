package prompt

import (
	"strings"
	"testing"
	"time"
)

// TestFormatDateUTC pins the zero-padded turn-context date and proves the
// conversion happens in UTC rather than the time's location.
func TestFormatDateUTC(t *testing.T) {
	cases := []struct {
		name string
		time time.Time
		want string
	}{
		{
			name: "zero-padded day",
			time: time.Date(2026, time.December, 4, 12, 0, 0, 0, time.UTC),
			want: "December 04, 2026",
		},
		{
			name: "late local time is the previous UTC day",
			time: time.Date(2026, time.December, 5, 1, 0, 0, 0, time.FixedZone("UTC+2", 2*60*60)),
			want: "December 04, 2026",
		},
		{
			name: "early local time is the same UTC day",
			time: time.Date(2026, time.December, 4, 1, 0, 0, 0, time.FixedZone("UTC-5", -5*60*60)),
			want: "December 04, 2026",
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			if got := FormatDate(testCase.time); got != testCase.want {
				t.Fatalf("FormatDate(%v) = %q, want %q", testCase.time, got, testCase.want)
			}
		})
	}
}

// TestFormatDateFeedsTurnContext is the P1-03 acceptance path: on
// 2026-12-04 UTC the turn-context block carries the zero-padded date inside
// <current_date_utc>.
func TestFormatDateFeedsTurnContext(t *testing.T) {
	now := time.Date(2026, time.December, 4, 23, 59, 0, 0, time.UTC)

	turnContext := TurnContext(EmptyContext(), FormatDate(now))

	want := "<current_date_utc>December 04, 2026</current_date_utc>"
	if !strings.Contains(turnContext, want) {
		t.Fatalf("TurnContext() = %q, want it to contain %q", turnContext, want)
	}
}
