package observability

import (
	"bytes"
	"strings"
	"testing"
)

// TestSetLevelIsLive proves the D22 reload path for [log] level: a shared
// LevelVar means every logger derived before the change honours it, and an
// invalid level is rejected without changing the running verbosity.
func TestSetLevelIsLive(t *testing.T) {
	var output bytes.Buffer
	logger, err := New(Config{Level: "info", Format: FormatText, Output: &output})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	child := logger.With("turn", 1)

	logger.Debug("hidden before")
	if strings.Contains(output.String(), "hidden before") {
		t.Fatal("debug record emitted at info level")
	}

	if err := logger.SetLevel("debug"); err != nil {
		t.Fatalf("SetLevel(debug) error = %v", err)
	}
	child.Debug("visible after")
	if !strings.Contains(output.String(), "visible after") {
		t.Fatalf("child logger did not follow the level change; output = %q", output.String())
	}

	if err := logger.SetLevel("banana"); err == nil {
		t.Fatal("SetLevel(banana) = nil, want an error")
	}
	child.Debug("still visible")
	if !strings.Contains(output.String(), "still visible") {
		t.Fatalf("an invalid level changed the running level; output = %q", output.String())
	}

	// Nil-safe: a nil logger accepts the call and does nothing.
	var absent *Logger
	if err := absent.SetLevel("warn"); err != nil {
		t.Fatalf("nil SetLevel error = %v", err)
	}
}
