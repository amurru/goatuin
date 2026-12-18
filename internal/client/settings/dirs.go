package settings

// Atuin's directory rules, ported from upstream client/src/dirs.rs.
//
// The agent shares Atuin's config and data directories: ai.toml sits beside
// Atuin's config.toml, and the agent reads Atuin's history database.
//
// Precedence for ai.toml:
//  1. $ATUIN_CONFIG_DIR/ai.toml, when the variable is non-empty
//  2. $ATUIN_HOME/ai.toml, when the variable holds an absolute path
//  3. ~/.atuin/ai.toml, when that file already exists
//  4. $XDG_CONFIG_HOME/atuin/ai.toml (or ~/.config/atuin/ai.toml), when it exists
//  5. ~/.atuin/ai.toml
//
// Data directory: $ATUIN_HOME/data when ATUIN_HOME is set; otherwise
// ~/.atuin/data, unless it does not exist and a legacy data directory
// ($XDG_DATA_HOME/atuin or ~/.local/share/atuin) does.

import (
	"os"
	"path/filepath"
)

// Dirs holds the environment-derived locations the rules operate on. The
// fields are raw environment values so tests can construct any combination.
type Dirs struct {
	// Home is the user's home directory.
	Home string
	// AtuinHome is $ATUIN_HOME (only used when absolute).
	AtuinHome string
	// AtuinConfigDir is $ATUIN_CONFIG_DIR.
	AtuinConfigDir string
	// XDGConfigHome is $XDG_CONFIG_HOME.
	XDGConfigHome string
	// XDGDataHome is $XDG_DATA_HOME.
	XDGDataHome string
}

// FromEnv reads the process environment.
func FromEnv() (Dirs, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return Dirs{}, ErrNoHome
	}
	return Dirs{
		Home:           home,
		AtuinHome:      os.Getenv("ATUIN_HOME"),
		AtuinConfigDir: os.Getenv("ATUIN_CONFIG_DIR"),
		XDGConfigHome:  os.Getenv("XDG_CONFIG_HOME"),
		XDGDataHome:    os.Getenv("XDG_DATA_HOME"),
	}, nil
}

// AtuinHomeSet reports whether $ATUIN_HOME supplies the Atuin home.
func (d Dirs) AtuinHomeSet() bool {
	return absPath(d.AtuinHome) != ""
}

// atuinHome is $ATUIN_HOME when absolute, else ~/.atuin.
func (d Dirs) atuinHome() (string, bool, error) {
	if set := absPath(d.AtuinHome); set != "" {
		return set, true, nil
	}
	if d.Home == "" {
		return "", false, ErrNoHome
	}
	return filepath.Join(d.Home, ".atuin"), false, nil
}

// LegacyConfigDir is $XDG_CONFIG_HOME/atuin, or ~/.config/atuin.
func (d Dirs) LegacyConfigDir() (string, error) {
	if xdg := absPath(d.XDGConfigHome); xdg != "" {
		return filepath.Join(xdg, "atuin"), nil
	}
	if d.Home == "" {
		return "", ErrNoHome
	}
	return filepath.Join(d.Home, ".config", "atuin"), nil
}

// LegacyDataDir is $XDG_DATA_HOME/atuin, or ~/.local/share/atuin.
func (d Dirs) LegacyDataDir() (string, error) {
	if xdg := absPath(d.XDGDataHome); xdg != "" {
		return filepath.Join(xdg, "atuin"), nil
	}
	if d.Home == "" {
		return "", ErrNoHome
	}
	return filepath.Join(d.Home, ".local", "share", "atuin"), nil
}

// ConfigPath resolves one config item, e.g. "ai.toml", by the precedence in
// the package comment.
func (d Dirs) ConfigPath(child string) (string, error) {
	if d.AtuinConfigDir != "" {
		return filepath.Join(d.AtuinConfigDir, child), nil
	}

	home, homeSet, homeErr := d.atuinHome()
	if homeErr == nil {
		if homeSet {
			return filepath.Join(home, child), nil
		}
		if exists(filepath.Join(home, child)) {
			return filepath.Join(home, child), nil
		}
	}

	legacy, legacyErr := d.LegacyConfigDir()
	if legacyErr == nil && exists(filepath.Join(legacy, child)) {
		return filepath.Join(legacy, child), nil
	}

	// An ai.toml in ~/.config/atuin keeps winning even when XDG_CONFIG_HOME
	// points elsewhere, so /model does not create a ~/.atuin one that would
	// shadow it.
	if defaultLegacy, err := d.legacyConfigDirDefault(); err == nil && exists(filepath.Join(defaultLegacy, child)) {
		if legacyErr != nil {
			return "", legacyErr
		}
		return filepath.Join(legacy, child), nil
	}

	if homeErr != nil {
		return "", homeErr
	}
	return filepath.Join(home, child), nil
}

// legacyConfigDirDefault is ~/.config/atuin, ignoring XDG_CONFIG_HOME.
func (d Dirs) legacyConfigDirDefault() (string, error) {
	if d.Home == "" {
		return "", ErrNoHome
	}
	return filepath.Join(d.Home, ".config", "atuin"), nil
}

// DataDir resolves Atuin's data directory by the rules in the package
// comment.
func (d Dirs) DataDir() (string, error) {
	if set := absPath(d.AtuinHome); set != "" {
		return filepath.Join(set, "data"), nil
	}
	if d.Home == "" {
		return "", ErrNoHome
	}
	data := filepath.Join(d.Home, ".atuin", "data")
	if !exists(data) && d.anyLegacyDataDirExists() {
		return d.LegacyDataDir()
	}
	return data, nil
}

// anyLegacyDataDirExists checks $XDG_DATA_HOME/atuin when set, and
// ~/.local/share/atuin. Mirrors upstream's existing_legacy_data_dirs.
func (d Dirs) anyLegacyDataDirExists() bool {
	if xdg := absPath(d.XDGDataHome); xdg != "" {
		if exists(filepath.Join(xdg, "atuin")) {
			return true
		}
	}
	if d.Home != "" && exists(filepath.Join(d.Home, ".local", "share", "atuin")) {
		return true
	}
	return false
}

// LogsDir is $ATUIN_HOME/logs or ~/.atuin/logs.
func (d Dirs) LogsDir() (string, error) {
	home, _, err := d.atuinHome()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, "logs"), nil
}

// absPath returns value when it is a non-empty absolute path, else "".
func absPath(value string) string {
	if value == "" || !filepath.IsAbs(value) {
		return ""
	}
	return value
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
