package settings

// Path expansion and duration parsing for ai.toml values.
//
// Upstream uses shellexpand::full (tilde and $VAR expansion, erroring on an
// unset variable) and humantime (bare numbers with a unit). This port keeps
// the same accepted forms for the values ai.toml carries.

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// expandFull expands a leading ~ or ~/ and $VAR / ${VAR} references. An unset
// variable is an error, as shellexpand::full returns one.
func expandFull(raw string) (string, error) {
	expanded := raw
	if expanded == "~" || strings.HasPrefix(expanded, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", ErrNoHome
		}
		expanded = home + strings.TrimPrefix(expanded, "~")
	}

	var missing string
	result := os.Expand(expanded, func(name string) string {
		value, ok := os.LookupEnv(name)
		if !ok && missing == "" {
			missing = name
		}
		return value
	})
	if missing != "" {
		return "", fmt.Errorf("environment variable %s is not set", missing)
	}
	return result, nil
}

// parseDuration parses session_continue_minutes: a bare number is minutes, a
// string is a duration with units ("90s", "2h", "1h 30m", "1d").
func parseDuration(value any) (time.Duration, error) {
	switch written := value.(type) {
	case int64:
		return time.Duration(written) * time.Minute, nil
	case float64:
		return time.Duration(written * float64(time.Minute)), nil
	case string:
		text := strings.TrimSpace(written)
		if number, err := strconv.ParseFloat(text, 64); err == nil {
			return time.Duration(number * float64(time.Minute)), nil
		}
		if parsed, err := time.ParseDuration(strings.ReplaceAll(text, " ", "")); err == nil {
			return parsed, nil
		}
		if parsed, ok := parseHumanDuration(text); ok {
			return parsed, nil
		}
		return 0, fmt.Errorf("invalid duration %q", written)
	default:
		return 0, fmt.Errorf("invalid duration %v", value)
	}
}

// parseHumanDuration covers the humantime spellings time.ParseDuration does
// not: bare units and day/week units, e.g. "2days", "1h 30m", "1w".
func parseHumanDuration(text string) (time.Duration, bool) {
	units := map[string]time.Duration{
		"ns": time.Nanosecond, "nsec": time.Nanosecond, "nsecs": time.Nanosecond,
		"us": time.Microsecond, "usec": time.Microsecond, "usecs": time.Microsecond,
		"ms": time.Millisecond, "msec": time.Millisecond, "msecs": time.Millisecond,
		"s": time.Second, "sec": time.Second, "secs": time.Second, "second": time.Second, "seconds": time.Second,
		"m": time.Minute, "min": time.Minute, "mins": time.Minute, "minute": time.Minute, "minutes": time.Minute,
		"h": time.Hour, "hr": time.Hour, "hrs": time.Hour, "hour": time.Hour, "hours": time.Hour,
		"d": 24 * time.Hour, "day": 24 * time.Hour, "days": 24 * time.Hour,
		"w": 7 * 24 * time.Hour, "week": 7 * 24 * time.Hour, "weeks": 7 * 24 * time.Hour,
	}

	var total time.Duration
	rest := strings.TrimSpace(text)
	matched := false
	for rest != "" {
		i := 0
		for i < len(rest) && (rest[i] >= '0' && rest[i] <= '9' || rest[i] == '.') {
			i++
		}
		if i == 0 {
			return 0, false
		}
		number, err := strconv.ParseFloat(rest[:i], 64)
		if err != nil {
			return 0, false
		}
		rest = strings.TrimSpace(rest[i:])
		j := 0
		for j < len(rest) && (rest[j] >= 'a' && rest[j] <= 'z') {
			j++
		}
		unit, ok := units[strings.ToLower(rest[:j])]
		if !ok {
			return 0, false
		}
		total += time.Duration(number * float64(unit))
		matched = true
		rest = strings.TrimSpace(rest[j:])
	}
	return total, matched
}
