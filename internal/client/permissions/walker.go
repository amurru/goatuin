package permissions

// Finding and ordering the rule files that apply to a working directory.

import (
	"path/filepath"
)

// Walker collects permissions files from the working directory up to the
// filesystem root, plus the global file.
type Walker struct {
	start string
	// globalFile is the direct path of the global permissions file, e.g.
	// ~/.atuin/permissions.ai.toml.
	globalFile string
	rules      []RuleFile
	// loadError records the first unreadable or malformed file. The resolver
	// treats it as "ask for everything": failing open would let a broken deny
	// file silently drop its rules.
	loadError error
}

// NewWalker builds a walker rooted at start.
func NewWalker(start, globalFile string) *Walker {
	return &Walker{start: start, globalFile: globalFile}
}

// Rules returns the loaded files, deepest directory first, global last.
func (w *Walker) Rules() []RuleFile { return w.rules }

// LoadError returns the first load failure, if any.
func (w *Walker) LoadError() error { return w.loadError }

// Walk loads every applicable file. Per-file errors are recorded (see
// LoadError) and the remaining files still load; the walk itself never fails
// on a missing directory.
func (w *Walker) Walk() {
	// Ancestors from the working directory to the root, depth 0 first.
	var dirs []string
	absolute, err := filepath.Abs(w.start)
	if err != nil {
		absolute = w.start
	}
	for dir := absolute; ; dir = filepath.Dir(dir) {
		dirs = append(dirs, dir)
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
	}

	type found struct {
		depth int
		file  RuleFile
	}
	var loaded []found

	for depth, dir := range dirs {
		projectPath := ProjectPermissionsPath(dir)
		if w.globalFile != "" && samePath(projectPath, w.globalFile) {
			// Do not load ~/.atuin/permissions.ai.toml twice.
			continue
		}
		file, ok, err := LoadRuleFile(projectPath)
		if err != nil {
			if w.loadError == nil {
				w.loadError = err
			}
			continue
		}
		if ok {
			loaded = append(loaded, found{depth: depth, file: file})
		}
	}
	if w.globalFile != "" {
		file, ok, err := LoadRuleFile(w.globalFile)
		if err != nil {
			if w.loadError == nil {
				w.loadError = err
			}
		} else if ok {
			loaded = append(loaded, found{depth: len(dirs), file: file})
		}
	}

	// Sorted by depth: the working directory's file is most specific.
	for i := 0; i < len(loaded); i++ {
		for j := i + 1; j < len(loaded); j++ {
			if loaded[j].depth < loaded[i].depth {
				loaded[i], loaded[j] = loaded[j], loaded[i]
			}
		}
	}
	w.rules = make([]RuleFile, len(loaded))
	for i, entry := range loaded {
		w.rules[i] = entry.file
	}
}

// samePath reports whether a and b resolve to the same path, symlinks and all.
// Both must exist to be resolved; otherwise identical cleaned paths are equal.
func samePath(a, b string) bool {
	if a == b {
		return true
	}
	canonicalA, errA := filepath.EvalSymlinks(a)
	canonicalB, errB := filepath.EvalSymlinks(b)
	if errA == nil && errB == nil {
		return canonicalA == canonicalB
	}
	return filepath.Clean(a) == filepath.Clean(b)
}
