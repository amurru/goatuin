package history

import (
	"strings"
	"testing"
	"time"
)

func historyForFormat(duration int64) History {
	return History{
		ID:        "018f011c9a0a70008000000000000001",
		Timestamp: time.Unix(0, 0),
		Duration:  duration,
		Exit:      2,
		Command:   "cargo test",
		Cwd:       "/repo",
		Hostname:  "box",
	}
}

func TestSearchResultsClipLongCommands(t *testing.T) {
	long := historyForFormat(0)
	long.Command = "cat <<'EOF'\n" + strings.Repeat("x", 5000) + "\nEOF"
	out := FormatHistorySearchResult(1, long, time.UTC)
	if len(out) >= 1000 {
		t.Fatalf("clipped output is %d bytes", len(out))
	}
	if !strings.Contains(out, "… [+4") {
		t.Fatalf("missing clip marker: %s", out)
	}
	if !strings.Contains(FormatHistorySearchResult(1, historyForFormat(0), time.UTC), "`cargo test`") {
		t.Fatal("short command was altered")
	}
}

func TestFormatsLastCommand(t *testing.T) {
	got := FormatLastCommand(historyForFormat(1_234_000_000), time.UTC)
	want := "History ID: 018f011c9a0a70008000000000000001 - `cargo test`\n[1970-01-01 00:00:00] (in `/repo`, exit 2), 1.234s"
	if got != want {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
}

func TestFormatsHistorySearchResult(t *testing.T) {
	got := FormatHistorySearchResult(3, historyForFormat(0), time.UTC)
	want := "## #3. (History ID: 018f011c9a0a70008000000000000001):\n`cargo test`\n[1970-01-01 00:00:00] (in `/repo`, exit 2)\n"
	if got != want {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
}

func TestStopwatchKeepsSubsecondResolution(t *testing.T) {
	cases := map[string]struct {
		nanos int64
		want  string
	}{
		"zero":               {0, "0ms"},
		"sub second only":    {814_000_000, "814ms"},
		"whole second":       {1_000_000_000, "1s"},
		"fractional second":  {1_234_000_000, "1.234s"},
		"minutes":            {90_000_000_000, "1m30s"},
		"hours":              {3_723_000_000_000, "1h2m3s"},
		"days stay in hours": {259_200_000_000_000, "72h0m0s"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if got := stopwatch(time.Duration(tc.nanos)); got != tc.want {
				t.Fatalf("stopwatch(%d) = %q, want %q", tc.nanos, got, tc.want)
			}
		})
	}
}

func TestAttributionMatrix(t *testing.T) {
	cases := map[string]struct {
		author string
		intent *string
		want   string
	}{
		"known with intent":        {"claude-code", strPtr("Run the test suite"), " - claude-code: Run the test suite"},
		"known no intent":          {"codex", nil, " - codex"},
		"unknown author intent":    {"deploy-bot", strPtr("ship it"), " - deploy-bot: ship it"},
		"empty author with intent": {"", strPtr("mystery"), " - intent: mystery"},
		"user no intent":           {"ellie", nil, ""},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			h := historyForFormat(0)
			h.Author = tc.author
			h.Intent = tc.intent
			if got := formatAttribution(h); got != tc.want {
				t.Fatalf("attribution = %q, want %q", got, tc.want)
			}
		})
	}
}

func strPtr(value string) *string { return &value }
