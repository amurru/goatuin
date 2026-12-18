// Package vcs finds the repository a directory is in. It ports upstream
// client/src/vcs.rs.
package vcs

import (
	"os"
	"path/filepath"
	"strings"
)

// Root returns the nearest repository at or above path, whichever VCS owns
// it. A git worktree resolves to its main repository so all worktrees share
// one scope; a jj workspace keeps its own root.
func Root(path string) (string, bool) {
	dir, err := filepath.Abs(path)
	if err != nil {
		dir = path
	}
	for dir != "" {
		if info, err := os.Stat(filepath.Join(dir, ".jj", "repo")); err == nil && info.IsDir() {
			return dir, true
		}
		if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
			if main, ok := mainWorktree(dir); ok {
				return main, true
			}
			return dir, true
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return "", false
}

// mainWorktree returns the main repository of the linked git worktree checked
// out at path, if it is one. A linked worktree's .git is a file holding
// `gitdir: <main>/.git/worktrees/<name>`, whose commondir points on to the main
// .git. Like git, a relative pointer resolves from the real location of its
// file, so .. applies after symlinks.
func mainWorktree(path string) (string, bool) {
	gitPath := filepath.Join(path, ".git")
	info, err := os.Stat(gitPath)
	if err != nil || info.IsDir() {
		return "", false
	}

	contents, err := os.ReadFile(gitPath)
	if err != nil {
		return "", false
	}
	rest, ok := strings.CutPrefix(string(contents), "gitdir: ")
	if !ok {
		return "", false
	}
	gitdirRef := strings.TrimSpace(rest)
	if !filepath.IsAbs(gitdirRef) {
		gitdirRef = filepath.Join(path, gitdirRef)
	}
	gitdir, err := filepath.EvalSymlinks(gitdirRef)
	if err != nil {
		return "", false
	}

	commonContents, err := os.ReadFile(filepath.Join(gitdir, "commondir"))
	if err != nil {
		return "", false
	}
	commondirRef := strings.TrimSpace(string(commonContents))
	if !filepath.IsAbs(commondirRef) {
		commondirRef = filepath.Join(gitdir, commondirRef)
	}
	commondir, err := filepath.EvalSymlinks(commondirRef)
	if err != nil {
		return "", false
	}

	// A bare repository has no main worktree to share.
	if filepath.Base(commondir) != ".git" {
		return "", false
	}
	return filepath.Dir(commondir), true
}
