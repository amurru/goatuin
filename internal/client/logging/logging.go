// Package logging writes the client's log file, porting upstream main.rs's
// tracing setup: atuin-ai.log in Atuin's logs directory, rotated daily, four
// days kept, readable by the user alone, filtered by ATUIN_LOG.
package logging

import (
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// FilePrefix is the log file name prefix; daily files are
// atuin-ai.log.YYYY-MM-DD.
const FilePrefix = "atuin-ai.log"

// KeepDays is how many daily files are kept.
const KeepDays = 4

// Writer is a daily-rotating log file writer. It is safe for concurrent use.
type Writer struct {
	dir  string
	now  func() time.Time
	mu   sync.Mutex
	file *os.File
	day  string
}

// NewWriter opens (creating as needed) today's log file in dir.
func NewWriter(dir string) (*Writer, error) {
	return newWriter(dir, func() time.Time { return time.Now().UTC() })
}

func newWriter(dir string, now func() time.Time) (*Writer, error) {
	w := &Writer{dir: dir, now: now}
	if _, err := w.fileFor(now()); err != nil {
		return nil, err
	}
	return w, nil
}

// Write appends p to the current day's file, rotating first when the day
// changed.
func (w *Writer) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	file, err := w.fileFor(w.now())
	if err != nil {
		return 0, err
	}
	return file.Write(p)
}

// Close closes the current file.
func (w *Writer) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.file == nil {
		return nil
	}
	err := w.file.Close()
	w.file = nil
	return err
}

// fileFor returns the open file for day, rotating and pruning as needed.
// Callers hold the lock (or are the constructor).
func (w *Writer) fileFor(day time.Time) (*os.File, error) {
	name := day.Format("2006-01-02")
	if w.file != nil && w.day == name {
		return w.file, nil
	}
	if w.file != nil {
		_ = w.file.Close()
		w.file = nil
	}
	if err := os.MkdirAll(w.dir, 0o755); err != nil {
		return nil, fmt.Errorf("logging: create %s: %w", w.dir, err)
	}
	path := filepath.Join(w.dir, FilePrefix+"."+name)
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, fmt.Errorf("logging: open %s: %w", path, err)
	}
	w.file, w.day = file, name
	w.prune()
	return file, nil
}

// prune keeps the newest KeepDays files and makes every kept file private.
// Errors are ignored: logging must not fail the command.
func (w *Writer) prune() {
	entries, err := os.ReadDir(w.dir)
	if err != nil {
		return
	}
	var names []string
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if name == FilePrefix || strings.HasPrefix(name, FilePrefix+".") {
			names = append(names, name)
		}
	}
	// Daily names sort chronologically, so the tail is the newest set.
	sort.Strings(names)
	if len(names) > KeepDays {
		for _, name := range names[:len(names)-KeepDays] {
			_ = os.Remove(filepath.Join(w.dir, name))
		}
		names = names[len(names)-KeepDays:]
	}
	for _, name := range names {
		_ = os.Chmod(filepath.Join(w.dir, name), 0o600)
	}
}

// ParseLevel reads ATUIN_LOG: a plain level (debug, info, warn, error), or an
// EnvFilter-style list whose first plain directive wins
// ("info,atuin_ai=debug"). Unknown directives are ignored; an unset variable
// means info.
func ParseLevel(raw string) slog.Level {
	if strings.TrimSpace(raw) == "" {
		return slog.LevelInfo
	}
	for _, directive := range strings.Split(raw, ",") {
		directive = strings.TrimSpace(directive)
		if directive == "" || strings.Contains(directive, "=") {
			continue
		}
		switch strings.ToLower(directive) {
		case "trace", "debug":
			return slog.LevelDebug
		case "info":
			return slog.LevelInfo
		case "warn", "warning":
			return slog.LevelWarn
		case "error":
			return slog.LevelError
		}
	}
	return slog.LevelInfo
}

// New builds the file logger. stderr, when non-nil, mirrors records there (the
// --verbose flag).
func New(writer io.Writer, stderr io.Writer, level slog.Level) *slog.Logger {
	output := writer
	if stderr != nil {
		output = io.MultiWriter(writer, stderr)
	}
	return slog.New(slog.NewTextHandler(output, &slog.HandlerOptions{Level: level}))
}
