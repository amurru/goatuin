package session

import (
	"os"
	"path/filepath"
)

// mkdirAllParent creates the directory holding path.
func mkdirAllParent(path string) error {
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		return os.MkdirAll(dir, 0o755)
	}
	return nil
}

// chmodPrivate makes the database readable by the user alone, as upstream does
// after creating it.
func chmodPrivate(path string) error {
	if path == ":memory:" {
		return nil
	}
	if err := os.Chmod(path, 0o600); err != nil {
		return err
	}
	// WAL and shared-memory side files carry the same content.
	for _, suffix := range []string{"-wal", "-shm"} {
		if err := os.Chmod(path+suffix, 0o600); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}
