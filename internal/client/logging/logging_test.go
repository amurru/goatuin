package logging

import (
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestWriterRotatesAndPrunes(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	writer, err := newWriter(dir, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()

	for day := 0; day < 6; day++ {
		now = now.AddDate(0, 0, 1)
		if _, err := writer.Write([]byte("day " + now.Format("2006-01-02") + "\n")); err != nil {
			t.Fatal(err)
		}
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != KeepDays {
		names := make([]string, len(entries))
		for i, entry := range entries {
			names[i] = entry.Name()
		}
		t.Fatalf("kept %d files, want %d: %v", len(entries), KeepDays, names)
	}
	// The newest day survives; the oldest does not.
	newest := filepath.Join(dir, FilePrefix+".2026-12-07")
	if _, err := os.Stat(newest); err != nil {
		t.Fatalf("newest file missing: %v", err)
	}
	oldest := filepath.Join(dir, FilePrefix+".2026-12-02")
	if _, err := os.Stat(oldest); !os.IsNotExist(err) {
		t.Fatalf("oldest file was not pruned: %v", err)
	}

	info, err := os.Stat(newest)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %o, want 600", info.Mode().Perm())
	}
}

func TestWriterSameDayAppends(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	writer, err := newWriter(dir, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Write([]byte("one\n")); err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Write([]byte("two\n")); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(filepath.Join(dir, FilePrefix+".2026-12-01"))
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "one\ntwo\n" {
		t.Fatalf("contents = %q", data)
	}
}

func TestParseLevel(t *testing.T) {
	cases := map[string]slog.Level{
		"":                    slog.LevelInfo,
		"debug":               slog.LevelDebug,
		"warn":                slog.LevelWarn,
		"error":               slog.LevelError,
		"info,atuin_ai=debug": slog.LevelInfo,
		"nonsense":            slog.LevelInfo,
	}
	for raw, want := range cases {
		if got := ParseLevel(raw); got != want {
			t.Errorf("ParseLevel(%q) = %v, want %v", raw, got, want)
		}
	}
}
