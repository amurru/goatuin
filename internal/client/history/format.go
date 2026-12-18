package history

import (
	"fmt"
	"time"
)

// LocalOffset is the local time zone, or UTC when it cannot be determined.
func LocalOffset() *time.Location {
	if time.Local != nil {
		return time.Local
	}
	return time.UTC
}

// FormatLastCommand renders the previous history entry for the request context.
func FormatLastCommand(h History, offset *time.Location) string {
	return fmt.Sprintf("History ID: %s - `%s`\n%s", h.ID, h.Command, formatMetadata(h, offset))
}

// searchResultCommandChars is how much of a command a search result shows.
// Agent-run commands are often multi-kilobyte heredocs or scripts; shown
// whole, a page of 30 results can run past 100k characters, which floods a
// model's context for what is a lookup. The opening shows what it was.
const searchResultCommandChars = 600

// FormatHistorySearchResult renders one numbered search hit for the model.
func FormatHistorySearchResult(ordinal int, h History, offset *time.Location) string {
	return fmt.Sprintf("## #%d. (History ID: %s):\n`%s`\n%s\n",
		ordinal, h.ID, clipCommand(h.Command), formatMetadata(h, offset))
}

func clipCommand(command string) string {
	runes := []rune(command)
	if len(runes) <= searchResultCommandChars {
		return command
	}
	head := string(runes[:searchResultCommandChars])
	return fmt.Sprintf("%s… [+%d chars]", head, len(runes)-searchResultCommandChars)
}

func formatMetadata(h History, offset *time.Location) string {
	return fmt.Sprintf("[%s] (in `%s`, exit %d)%s%s",
		formatTimestamp(h, offset), h.Cwd, h.Exit, formatDuration(h.Duration), formatAttribution(h))
}

// formatAttribution names the agent and its stated intent for agent-run
// commands. A stated intent marks a command as agent-run even when the entry
// is not recognized as one, so its author is still named. User-run commands
// (no intent, not an agent) get nothing.
//
// Divergence: upstream separates the fields with an em dash; this port uses a
// plain dash, per the repository's writing style.
func formatAttribution(h History) string {
	intent := ""
	if h.Intent != nil {
		intent = *h.Intent
	}
	switch {
	case h.IsAgent() && intent != "":
		return fmt.Sprintf(" - %s: %s", h.Author, intent)
	case h.IsAgent():
		return " - " + h.Author
	case intent != "" && h.Author != "":
		return fmt.Sprintf(" - %s: %s", h.Author, intent)
	case intent != "":
		return " - intent: " + intent
	default:
		return ""
	}
}

// formatTimestamp renders `2024-01-22 14:35:07` in offset.
func formatTimestamp(h History, offset *time.Location) string {
	return h.Timestamp.In(offset).Format("2006-01-02 15:04:05")
}

func formatDuration(nanos int64) string {
	if nanos < 1 {
		return ""
	}
	return ", " + stopwatch(time.Duration(nanos))
}

// stopwatch renders a duration as a stopwatch does, keeping milliseconds
// under a minute and rolling up to hours at most: 814ms, 1.234s, 1m30s,
// 72h0m0s.
func stopwatch(duration time.Duration) string {
	secs := int64(duration.Seconds())
	millis := duration.Milliseconds() % 1000
	switch {
	case secs >= 3600:
		return fmt.Sprintf("%dh%dm%ds", secs/3600, secs%3600/60, secs%60)
	case secs >= 60:
		return fmt.Sprintf("%dm%ds", secs/60, secs%60)
	case secs >= 1 && millis > 0:
		return fmt.Sprintf("%d.%03ds", secs, millis)
	case secs >= 1:
		return fmt.Sprintf("%ds", secs)
	default:
		return fmt.Sprintf("%dms", millis)
	}
}
