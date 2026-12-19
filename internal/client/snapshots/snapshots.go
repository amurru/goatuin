// Package snapshots backs up files before the agent edits them, and provides
// the atomic write the tools use.
//
// Each session gets its own directory under the snapshots root:
// <data_dir>/ai/snapshots/<session_id>/. Files are stored with
// percent-encoded filenames derived from their canonical paths, alongside a
// manifest.json mapping filenames back to original paths with timestamps.
//
// Ports upstream client/src/snapshots.rs.
package snapshots

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// snapshotTimeLayout is how manifest timestamps are stored (UTC, second
// precision).
const snapshotTimeLayout = "2006-01-02T15:04:05Z"

// DefaultRetention is how long snapshot session directories are kept.
const DefaultRetention = 30 * 24 * time.Hour

// ErrCreated reports that a file did not exist before the agent created it,
// so it has no backed-up content to read.
var ErrCreated = errors.New("the file did not exist before the agent created it")

// Store is the snapshot store for one session.
type Store struct {
	sessionDir string
	manifest   manifest
	now        func() time.Time
}

type manifest struct {
	Files map[string]entry `json:"files"`
}

type entry struct {
	OriginalPath string `json:"original_path"`
	SnapshotAt   string `json:"snapshot_at"`
	SizeBytes    uint64 `json:"size_bytes"`
	// Created marks a file that did not exist before the agent wrote it:
	// restoring removes it instead of writing content back. Omitted for
	// ordinary snapshots, so manifests from older versions stay valid.
	Created bool `json:"created,omitempty"`
}

// Open opens or creates a store for a session directory. An existing manifest
// (from a prior invocation in the same session) is loaded so already-backed-up
// files are not snapshotted again.
func Open(sessionDir string) (*Store, error) {
	store := &Store{sessionDir: sessionDir, manifest: manifest{Files: map[string]entry{}}, now: time.Now}
	manifestPath := filepath.Join(sessionDir, "manifest.json")
	data, err := os.ReadFile(manifestPath)
	if errors.Is(err, fs.ErrNotExist) {
		return store, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(data, &store.manifest); err != nil {
		return nil, err
	}
	if store.manifest.Files == nil {
		store.manifest.Files = map[string]entry{}
	}
	return store, nil
}

// ForSession returns the store for another session, beside this one.
func (s *Store) ForSession(sessionID string) (*Store, error) {
	return Open(filepath.Join(filepath.Dir(s.sessionDir), sessionID))
}

// SessionDir is the directory backing the store.
func (s *Store) SessionDir() string { return s.sessionDir }

// EnsureSnapshot backs up content under canonicalPath unless it was already
// snapshotted this session. It reports whether a new snapshot was created.
func (s *Store) EnsureSnapshot(canonicalPath string, content []byte) (bool, error) {
	filename := SanitizePath(canonicalPath)
	if _, ok := s.manifest.Files[filename]; ok {
		return false, nil
	}
	if err := os.MkdirAll(s.sessionDir, 0o755); err != nil {
		return false, err
	}
	if err := AtomicWriteFile(filepath.Join(s.sessionDir, filename), content); err != nil {
		return false, err
	}
	s.manifest.Files[filename] = entry{
		OriginalPath: canonicalPath,
		SnapshotAt:   s.now().UTC().Format(snapshotTimeLayout),
		SizeBytes:    uint64(len(content)),
	}
	if err := s.saveManifest(); err != nil {
		return false, err
	}
	return true, nil
}

// HasSnapshot reports whether a path was already snapshotted this session.
func (s *Store) HasSnapshot(canonicalPath string) bool {
	_, ok := s.manifest.Files[SanitizePath(canonicalPath)]
	return ok
}

// WithClock overrides the clock used for snapshot timestamps (tests).
func (s *Store) WithClock(now func() time.Time) *Store {
	s.now = now
	return s
}

// Entry is one file backed up in this session.
type Entry struct {
	// OriginalPath is the absolute path the snapshot belongs to.
	OriginalPath string
	// SnapshotAt is when the file was first backed up this session.
	SnapshotAt time.Time
	// SizeBytes is the size of the backed-up content.
	SizeBytes uint64
	// Created reports that the file did not exist before the agent created
	// it, so restoring removes it.
	Created bool
}

// Entries lists this session's backed-up files, sorted by path.
func (s *Store) Entries() []Entry {
	entries := make([]Entry, 0, len(s.manifest.Files))
	for _, e := range s.manifest.Files {
		at, err := time.Parse(snapshotTimeLayout, e.SnapshotAt)
		if err != nil {
			at = time.Time{}
		}
		entries = append(entries, Entry{
			OriginalPath: e.OriginalPath,
			SnapshotAt:   at,
			SizeBytes:    e.SizeBytes,
			Created:      e.Created,
		})
	}
	sort.Slice(entries, func(i, j int) bool {
		return entries[i].OriginalPath < entries[j].OriginalPath
	})
	return entries
}

// ReadSnapshot returns the backed-up content for path. A file the agent
// created has no backed-up content and reports ErrCreated.
func (s *Store) ReadSnapshot(path string) ([]byte, error) {
	filename := SanitizePath(path)
	e, ok := s.manifest.Files[filename]
	if !ok {
		return nil, fmt.Errorf("no snapshot for %s", path)
	}
	if e.Created {
		return nil, fmt.Errorf("%s: %w", path, ErrCreated)
	}
	content, err := os.ReadFile(filepath.Join(s.sessionDir, filename))
	if err != nil {
		return nil, fmt.Errorf("snapshot for %s is missing: %w", path, err)
	}
	return content, nil
}

// Restore writes the snapshot for path back to its original location,
// atomically. A file the agent created is removed instead.
func (s *Store) Restore(path string) error {
	filename := SanitizePath(path)
	e, ok := s.manifest.Files[filename]
	if !ok {
		return fmt.Errorf("no snapshot for %s", path)
	}
	if e.Created {
		if err := os.Remove(e.OriginalPath); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	}
	content, err := os.ReadFile(filepath.Join(s.sessionDir, filename))
	if err != nil {
		return fmt.Errorf("snapshot for %s is missing: %w", path, err)
	}
	return AtomicWriteFile(e.OriginalPath, content)
}

// RestoreAll restores every snapshot, newest first. It returns the restored
// paths and one error per file that failed.
func (s *Store) RestoreAll() ([]string, []error) {
	entries := s.Entries()
	sort.SliceStable(entries, func(i, j int) bool {
		return entries[i].SnapshotAt.After(entries[j].SnapshotAt)
	})
	var restored []string
	var failures []error
	for _, entry := range entries {
		if err := s.Restore(entry.OriginalPath); err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", entry.OriginalPath, err))
			continue
		}
		restored = append(restored, entry.OriginalPath)
	}
	return restored, failures
}

// EnsureTombstone records that path did not exist, so restoring can remove a
// file the agent creates. It reports whether a new entry was recorded.
func (s *Store) EnsureTombstone(canonicalPath string) (bool, error) {
	filename := SanitizePath(canonicalPath)
	if _, ok := s.manifest.Files[filename]; ok {
		return false, nil
	}
	if err := os.MkdirAll(s.sessionDir, 0o755); err != nil {
		return false, err
	}
	s.manifest.Files[filename] = entry{
		OriginalPath: canonicalPath,
		SnapshotAt:   s.now().UTC().Format(snapshotTimeLayout),
		Created:      true,
	}
	if err := s.saveManifest(); err != nil {
		return false, err
	}
	return true, nil
}

// PruneSessions removes sibling session directories whose newest snapshot is
// older than retention, and returns the removed directories. The current
// session is never removed, and neither is a directory whose manifest cannot
// be read or parsed.
func (s *Store) PruneSessions(retention time.Duration) ([]string, error) {
	root := filepath.Dir(s.sessionDir)
	dirs, err := os.ReadDir(root)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	cutoff := s.now().Add(-retention)
	var removed []string
	for _, dir := range dirs {
		if !dir.IsDir() {
			continue
		}
		path := filepath.Join(root, dir.Name())
		if path == s.sessionDir {
			continue
		}
		newest, ok := newestActivity(path)
		if !ok || !newest.Before(cutoff) {
			continue
		}
		if err := os.RemoveAll(path); err != nil {
			continue
		}
		removed = append(removed, path)
	}
	return removed, nil
}

// newestActivity reports the newest timestamp in a session directory: its
// latest manifest snapshot or its mtime. ok is false when the manifest exists
// but cannot be read or parsed, so the directory is kept.
func newestActivity(sessionDir string) (time.Time, bool) {
	info, err := os.Stat(sessionDir)
	if err != nil {
		return time.Time{}, false
	}
	newest := info.ModTime()
	data, err := os.ReadFile(filepath.Join(sessionDir, "manifest.json"))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return newest, true
		}
		return time.Time{}, false
	}
	var m manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return time.Time{}, false
	}
	for _, e := range m.Files {
		at, err := time.Parse(snapshotTimeLayout, e.SnapshotAt)
		if err == nil && at.After(newest) {
			newest = at
		}
	}
	return newest, true
}

func (s *Store) saveManifest() error {
	data, err := json.MarshalIndent(s.manifest, "", "  ")
	if err != nil {
		return err
	}
	return AtomicWriteFile(filepath.Join(s.sessionDir, "manifest.json"), data)
}

// SanitizePath percent-encodes a path as a flat filename: % as %25, / as %2F,
// \ as %5C, with leading separators and a Windows drive prefix stripped.
func SanitizePath(path string) string {
	stripped := strings.TrimPrefix(path, "/")
	if len(stripped) >= 3 &&
		isASCIILetter(stripped[0]) &&
		stripped[1] == ':' &&
		(stripped[2] == '\\' || stripped[2] == '/') {
		stripped = stripped[3:]
	}
	stripped = strings.ReplaceAll(stripped, "%", "%25")
	stripped = strings.ReplaceAll(stripped, "/", "%2F")
	return strings.ReplaceAll(stripped, "\\", "%5C")
}

func isASCIILetter(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

// AtomicWriteFile writes content to target via a temp file in the same
// directory, fsync, then rename. An existing file's permissions are kept.
func AtomicWriteFile(target string, content []byte) error {
	dir := filepath.Dir(target)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}

	tmp, err := os.CreateTemp(dir, ".atomic-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName) // no-op after a successful rename

	if _, err := tmp.Write(content); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if info, err := os.Stat(target); err == nil {
		if err := tmp.Chmod(info.Mode().Perm()); err != nil {
			tmp.Close()
			return err
		}
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, target); err != nil {
		return fmt.Errorf("failed to persist atomic write to %s: %w", target, err)
	}
	return nil
}
