package filetracker

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestChunkedHashEqualsWholeHash(t *testing.T) {
	path := filepath.Join(t.TempDir(), "big.log")
	content := make([]byte, 200_000)
	for i := range content {
		content[i] = byte(i)
	}
	if err := os.WriteFile(path, content, 0o600); err != nil {
		t.Fatal(err)
	}
	state, err := Of(path)
	if err != nil {
		t.Fatal(err)
	}
	if state.ContentHash != hashContent(content) {
		t.Fatalf("chunked hash %d != whole hash %d", state.ContentHash, hashContent(content))
	}
}

func recorded(t *testing.T) (*Tracker, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "file.txt")
	if err := os.WriteFile(path, []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	content, _ := os.ReadFile(path)
	info, _ := os.Stat(path)
	tracker := &Tracker{}
	tracker.RecordRead(path, content, info.ModTime())
	return tracker, path
}

func TestRecordAndCheckFresh(t *testing.T) {
	tracker, path := recorded(t)
	freshness, err := tracker.CheckFreshness(path)
	if err != nil || freshness != Fresh {
		t.Fatalf("freshness = %v, err = %v", freshness, err)
	}
}

func TestCheckNotRead(t *testing.T) {
	tracker := &Tracker{}
	freshness, err := tracker.CheckFreshness("/nonexistent/file.txt")
	if err != nil || freshness != NotRead {
		t.Fatalf("freshness = %v, err = %v", freshness, err)
	}
}

func TestCheckStaleAfterModification(t *testing.T) {
	tracker, path := recorded(t)
	time.Sleep(10 * time.Millisecond)
	if err := os.WriteFile(path, []byte("modified"), 0o600); err != nil {
		t.Fatal(err)
	}
	freshness, err := tracker.CheckFreshness(path)
	if err != nil || freshness != Stale {
		t.Fatalf("freshness = %v, err = %v", freshness, err)
	}
}

func TestUpdateAfterEditMakesFresh(t *testing.T) {
	tracker, path := recorded(t)
	newContent := []byte("edited content")
	if err := os.WriteFile(path, newContent, 0o600); err != nil {
		t.Fatal(err)
	}
	info, _ := os.Stat(path)
	tracker.UpdateAfterEdit(path, newContent, info.ModTime())

	freshness, err := tracker.CheckFreshness(path)
	if err != nil || freshness != Fresh {
		t.Fatalf("freshness = %v, err = %v", freshness, err)
	}
}

func TestRoundtripJSON(t *testing.T) {
	tracker := &Tracker{}
	tracker.Record("/some/file.toml", FileReadState{ContentHash: 12345, MtimeMS: 1_700_000_000_000})

	data, err := tracker.ToJSON()
	if err != nil {
		t.Fatal(err)
	}
	restored, err := FromJSON(data)
	if err != nil {
		t.Fatal(err)
	}
	if len(restored.Reads) != 1 || restored.Reads["/some/file.toml"].ContentHash != 12345 {
		t.Fatalf("restored = %+v", restored)
	}
}
