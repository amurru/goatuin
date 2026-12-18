// Package filetracker records which files were read in a session, for
// freshness checking before edits: before an edit it verifies the file has not
// changed since it was last read.
//
// The state is persisted as JSON in session metadata so it survives across
// invocations of the same logical session. Ports upstream
// client/src/file_tracker.rs.
package filetracker

import (
	"encoding/json"
	"hash/fnv"
	"io"
	"os"
	"time"
)

// MetadataKey is the session metadata key for persistence.
const MetadataKey = "file_read_tracker"

// FileReadState is what was recorded for one file read.
type FileReadState struct {
	// ContentHash is the hash of the contents at the last read.
	ContentHash uint64 `json:"content_hash"`
	// MtimeMS is the file mtime in milliseconds since the epoch.
	MtimeMS int64 `json:"mtime_ms"`
}

// Of records the file at path as it is now. It hashes in chunks, so a huge
// file costs no more memory than a small one.
func Of(path string) (FileReadState, error) {
	info, err := os.Stat(path)
	if err != nil {
		return FileReadState{}, err
	}
	hash, err := hashFile(path)
	if err != nil {
		return FileReadState{}, err
	}
	return FileReadState{ContentHash: hash, MtimeMS: unixMillis(info.ModTime())}, nil
}

// hashFile hashes a file's contents in 64 KiB chunks.
func hashFile(path string) (uint64, error) {
	file, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer file.Close()

	hasher := fnv.New64a()
	buffer := make([]byte, 64*1024)
	for {
		n, err := file.Read(buffer)
		if n > 0 {
			hasher.Write(buffer[:n])
		}
		if err == io.EOF {
			return hasher.Sum64(), nil
		}
		if err != nil {
			return 0, err
		}
	}
}

// Tracker tracks file read state for freshness checking.
type Tracker struct {
	Reads map[string]FileReadState `json:"reads"`
}

// Freshness is the result of a freshness check.
type Freshness int

const (
	// Fresh: the content has not changed since the last read.
	Fresh Freshness = iota
	// NotRead: the file was never read in this session.
	NotRead
	// Stale: the file was modified since the last read.
	Stale
)

// Record stores what a read saw of path (which should be canonical).
func (t *Tracker) Record(path string, state FileReadState) {
	if t.Reads == nil {
		t.Reads = map[string]FileReadState{}
	}
	t.Reads[path] = state
}

// RecordRead records a read with known content and mtime.
func (t *Tracker) RecordRead(path string, content []byte, mtime time.Time) {
	t.Record(path, FileReadState{
		ContentHash: hashContent(content),
		MtimeMS:     unixMillis(mtime),
	})
}

// CheckFreshness reports whether path is unchanged since its last read. The
// mtime is a fast path: the content is re-hashed only when it differs.
func (t *Tracker) CheckFreshness(path string) (Freshness, error) {
	state, ok := t.Reads[path]
	if !ok {
		return NotRead, nil
	}
	info, err := os.Stat(path)
	if err != nil {
		// Deleted or inaccessible.
		return Stale, nil
	}
	currentMtime := unixMillis(info.ModTime())
	if currentMtime == state.MtimeMS {
		return Fresh, nil
	}
	currentHash, err := hashFile(path)
	if err != nil {
		return Stale, err
	}
	if currentHash == state.ContentHash {
		return Fresh, nil
	}
	return Stale, nil
}

// UpdateAfterEdit refreshes the entry after a successful edit.
func (t *Tracker) UpdateAfterEdit(path string, newContent []byte, newMtime time.Time) {
	t.Record(path, FileReadState{
		ContentHash: hashContent(newContent),
		MtimeMS:     unixMillis(newMtime),
	})
}

// ToJSON serializes for session metadata.
func (t *Tracker) ToJSON() (string, error) {
	data, err := json.Marshal(t)
	if err != nil {
		return "", err
	}
	return string(data), nil
}

// FromJSON restores from session metadata.
func FromJSON(data string) (*Tracker, error) {
	tracker := &Tracker{}
	if err := json.Unmarshal([]byte(data), tracker); err != nil {
		return nil, err
	}
	if tracker.Reads == nil {
		tracker.Reads = map[string]FileReadState{}
	}
	return tracker, nil
}

func hashContent(content []byte) uint64 {
	hasher := fnv.New64a()
	hasher.Write(content)
	return hasher.Sum64()
}

// unixMillis is milliseconds since the epoch, clamped like upstream.
func unixMillis(value time.Time) int64 {
	return value.UnixMilli()
}
