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
	"strings"
	"time"
)

// Store is the snapshot store for one session.
type Store struct {
	sessionDir string
	manifest   manifest
}

type manifest struct {
	Files map[string]entry `json:"files"`
}

type entry struct {
	OriginalPath string `json:"original_path"`
	SnapshotAt   string `json:"snapshot_at"`
	SizeBytes    uint64 `json:"size_bytes"`
}

// Open opens or creates a store for a session directory. An existing manifest
// (from a prior invocation in the same session) is loaded so already-backed-up
// files are not snapshotted again.
func Open(sessionDir string) (*Store, error) {
	store := &Store{sessionDir: sessionDir, manifest: manifest{Files: map[string]entry{}}}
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
		SnapshotAt:   time.Now().UTC().Format("2006-01-02T15:04:05Z"),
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
