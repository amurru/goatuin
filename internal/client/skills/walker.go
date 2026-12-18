package skills

// Filesystem discovery for SKILL.md files: recursive scans of project and
// global .atuin/skills directories, supporting nested organization such as
// .atuin/skills/ops/deploy/SKILL.md.

import (
	"os"
	"path/filepath"

	"github.com/amurru/goatuin/internal/client/settings"
)

// SkillFilename is the file a skill directory must contain.
const SkillFilename = "SKILL.md"

// RawSkillFile is a skill file found on disk, before body interpolation.
type RawSkillFile struct {
	// Path is the full path to SKILL.md.
	Path string
	// DirName is the parent directory name, the fallback skill name.
	DirName string
	// IsProject reports a project-level skill (vs global).
	IsProject bool
	// Content is the raw file content.
	Content string
}

// DiscoverFiles finds every SKILL.md across the project and global skill
// directories. Project skills come first (higher priority for deduplication).
func DiscoverFiles(projectDir, globalDir string) []RawSkillFile {
	var files []RawSkillFile

	// Project first, unless it is the global directory (as ~/.atuin/skills
	// is by default).
	if projectDir != "" {
		if info, err := os.Stat(projectDir); err == nil && info.IsDir() && !samePath(projectDir, globalDir) {
			scanDir(projectDir, true, &files)
		}
	}
	if info, err := os.Stat(globalDir); err == nil && info.IsDir() {
		scanDir(globalDir, false, &files)
	}
	return files
}

// GlobalSkillsDir is the default global skills directory (~/.atuin/skills or
// the configured Atuin directory's skills).
func GlobalSkillsDir() (string, error) {
	dirs, err := settings.FromEnv()
	if err != nil {
		return "", err
	}
	return dirs.ConfigPath("skills")
}

// ProjectSkillsDir is <project root>/.atuin/skills.
func ProjectSkillsDir(projectRoot string) string {
	return filepath.Join(projectRoot, ".atuin", "skills")
}

// scanDir recursively collects SKILL.md files. Unreadable entries are
// skipped, as upstream logs and continues.
func scanDir(dir string, isProject bool, out *[]RawSkillFile) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	var subdirs []string
	for _, entry := range entries {
		path := filepath.Join(dir, entry.Name())
		if !isDir(entry, path) {
			continue
		}
		skillPath := filepath.Join(path, SkillFilename)
		if info, err := os.Stat(skillPath); err == nil && !info.IsDir() {
			if content, err := os.ReadFile(skillPath); err == nil {
				*out = append(*out, RawSkillFile{
					Path:      skillPath,
					DirName:   entry.Name(),
					IsProject: isProject,
					Content:   string(content),
				})
			}
		}
		subdirs = append(subdirs, path)
	}
	for _, subdir := range subdirs {
		scanDir(subdir, isProject, out)
	}
}

func isDir(entry os.DirEntry, path string) bool {
	if entry.IsDir() {
		return true
	}
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

// samePath reports whether two paths resolve to the same location.
func samePath(a, b string) bool {
	if a == b {
		return true
	}
	resolvedA, errA := filepath.EvalSymlinks(a)
	resolvedB, errB := filepath.EvalSymlinks(b)
	if errA == nil && errB == nil {
		return resolvedA == resolvedB
	}
	return filepath.Clean(a) == filepath.Clean(b)
}
