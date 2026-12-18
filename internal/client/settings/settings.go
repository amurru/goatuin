// Package settings ports the standalone atuin-ai client's ai.toml settings and
// Atuin's directory rules (upstream client/src/settings.rs and dirs.rs).
//
// ai.toml lives beside Atuin's config.toml. Its keys are the old [ai] table
// from Atuin's config.toml, moved to the top level: [ai.opening] becomes
// [opening] and [ai.capabilities] becomes [capabilities]. An ATUIN_AI__<KEY>
// environment variable overrides a key, with __ between nested keys.
package settings

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/pelletier/go-toml/v2"
)

// Capabilities mirrors upstream AiCapabilities. A nil field means the default
// (enabled, asking permission per call).
type Capabilities struct {
	EnableHistorySearch    *bool
	EnableFileTools        *bool
	EnableCommandExecution *bool
}

// Opening mirrors upstream AiOpening: what the first request of a session
// tells the server about where the user is.
type Opening struct {
	SendCwd         *bool
	SendLastCommand *bool
}

// AI is the [ai]-table-equivalent of ai.toml.
type AI struct {
	// Endpoint is the Atuin AI server, e.g. http://localhost:8080. nil when
	// ai.toml does not set it.
	Endpoint *url.URL
	// APIToken is the bearer token for Endpoint. Empty means unauthenticated.
	APIToken string
	// DBPath is the agent's own conversation database (ai_sessions.db).
	DBPath string
	// SessionContinue is how long a past conversation in the same directory
	// stays resumable. nil disables resuming.
	SessionContinue *time.Duration
	// Model is the server's model alias to request; nil uses the default.
	Model *string
	// Yolo skips every permission prompt.
	Yolo bool
	// SendCwd is the deprecated top-level spelling of Opening.SendCwd.
	SendCwd      *bool
	Opening      Opening
	Capabilities Capabilities
	// Tips controls feature tips in the TUI; nil means shown.
	Tips *bool
}

// Settings is the resolved client configuration.
type Settings struct {
	// DataDir is Atuin's data directory, holding the agent's conversations,
	// snapshots and (by default) the history database.
	DataDir string
	// HistoryDBPath is Atuin's history database, read-only for the agent.
	HistoryDBPath string
	AI            AI

	// ConfigPath is the ai.toml this settings value was resolved from. A Go
	// addition, used for operator-facing error messages.
	ConfigPath string
	// Home is the user's home directory, if it could be determined. A Go
	// addition, used to abbreviate paths in error messages.
	Home string
}

// ResumeWindow is the effective resume window: none when the configured
// duration is zero or absent.
func (s Settings) ResumeWindow() (time.Duration, bool) {
	if s.AI.SessionContinue == nil || *s.AI.SessionContinue <= 0 {
		return 0, false
	}
	return *s.AI.SessionContinue, true
}

// DefaultSessionContinue matches upstream's one-hour default.
const DefaultSessionContinue = time.Hour

// ErrNoHome is returned when neither $HOME nor the OS can supply a home
// directory, matching upstream's HomeError.
var ErrNoHome = errors.New("could not determine home directory")

// raw is ai.toml as written, before paths are resolved and defaults filled in.
type raw struct {
	Endpoint             string  `toml:"endpoint"`
	APIToken             string  `toml:"api_token"`
	SessionContinueValue any     `toml:"session_continue_minutes"`
	Model                *string `toml:"model"`
	Yolo                 bool    `toml:"yolo"`
	SendCwd              *bool   `toml:"send_cwd"`
	Opening              struct {
		SendCwd         *bool `toml:"send_cwd"`
		SendLastCommand *bool `toml:"send_last_command"`
	} `toml:"opening"`
	Capabilities struct {
		EnableHistorySearch    *bool `toml:"enable_history_search"`
		EnableFileTools        *bool `toml:"enable_file_tools"`
		EnableCommandExecution *bool `toml:"enable_command_execution"`
	} `toml:"capabilities"`
	Tips          *bool   `toml:"tips"`
	HistoryDBPath *string `toml:"history_db_path"`
}

// Load resolves settings from the environment: the ai.toml path follows
// Atuin's directory rules and $ATUIN_AI__* overrides apply on top.
func Load() (Settings, error) {
	dirs, err := FromEnv()
	if err != nil {
		return Settings{}, err
	}
	return LoadFrom(dirs, os.LookupEnv)
}

// LoadFrom is Load with explicit directories and environment lookup, the seam
// tests use.
func LoadFrom(dirs Dirs, lookupEnv func(string) (string, bool)) (Settings, error) {
	path, err := dirs.ConfigPath("ai.toml")
	if err != nil {
		return Settings{}, err
	}
	dataDir, err := dirs.DataDir()
	if err != nil {
		return Settings{}, err
	}
	settings, err := loadFile(path, dataDir, lookupEnv)
	if err != nil {
		return Settings{}, err
	}
	settings.Home = dirs.Home
	return settings, nil
}

// loadFile reads and resolves one ai.toml. A missing file is empty settings,
// as upstream's config source is optional; a dataDir that is empty falls back
// to "." for relative paths (only in tests).
func loadFile(path, dataDir string, lookupEnv func(string) (string, bool)) (Settings, error) {
	var document map[string]any
	if data, err := os.ReadFile(path); err == nil {
		if err := toml.Unmarshal(data, &document); err != nil {
			return Settings{}, fmt.Errorf("failed to load settings from %s: %w", path, err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return Settings{}, fmt.Errorf("failed to load settings from %s: %w", path, err)
	}

	var written raw
	if document != nil {
		if _, ok := document["ai"]; ok {
			return Settings{}, fmt.Errorf(
				"%s has an `[ai]` table: write its keys at the top level instead, without the "+
					"`[ai]` header, and `[ai.opening]` and `[ai.capabilities]` as `[opening]` and "+
					"`[capabilities]`",
				path,
			)
		}
		data, err := toml.Marshal(document)
		if err != nil {
			return Settings{}, fmt.Errorf("failed to load settings from %s: %w", path, err)
		}
		if err := toml.Unmarshal(data, &written); err != nil {
			return Settings{}, fmt.Errorf("failed to load settings from %s: %w", path, err)
		}
	}
	if err := applyEnv(&written, lookupEnv); err != nil {
		return Settings{}, fmt.Errorf("failed to load settings from %s: %w", path, err)
	}

	return resolve(written, path, dataDir)
}

// resolve mirrors upstream Settings::resolve.
func resolve(written raw, file, dataDir string) (Settings, error) {
	configDir := filepath.Dir(file)

	historyDBPath := filepath.Join(dataDir, "history.db")
	if written.HistoryDBPath != nil && *written.HistoryDBPath != "" {
		expanded, err := expandFull(*written.HistoryDBPath)
		if err != nil {
			return Settings{}, fmt.Errorf("failed to expand the path %q: %w", *written.HistoryDBPath, err)
		}
		if !filepath.IsAbs(expanded) {
			expanded = filepath.Join(configDir, expanded)
		}
		historyDBPath = expanded
	}

	var endpoint *url.URL
	if written.Endpoint != "" {
		parsed, err := url.Parse(written.Endpoint)
		if err != nil || !parsed.IsAbs() || parsed.Host == "" {
			return Settings{}, fmt.Errorf("failed to load settings from %s: invalid endpoint %q", file, written.Endpoint)
		}
		endpoint = parsed
	}

	sessionContinue, err := parseSessionContinue(written.SessionContinueValue)
	if err != nil {
		return Settings{}, fmt.Errorf("failed to load settings from %s: %w", file, err)
	}

	return Settings{
		DataDir:       dataDir,
		HistoryDBPath: historyDBPath,
		ConfigPath:    file,
		AI: AI{
			Endpoint:        endpoint,
			APIToken:        written.APIToken,
			DBPath:          filepath.Join(dataDir, "ai_sessions.db"),
			SessionContinue: sessionContinue,
			Model:           written.Model,
			Yolo:            written.Yolo,
			SendCwd:         written.SendCwd,
			Opening: Opening{
				SendCwd:         written.Opening.SendCwd,
				SendLastCommand: written.Opening.SendLastCommand,
			},
			Capabilities: Capabilities{
				EnableHistorySearch:    written.Capabilities.EnableHistorySearch,
				EnableFileTools:        written.Capabilities.EnableFileTools,
				EnableCommandExecution: written.Capabilities.EnableCommandExecution,
			},
			Tips: written.Tips,
		},
	}, nil
}

// parseSessionContinue: absent is one hour, a bare number is minutes, and a
// string is a human duration ("90s", "2h"). Zero disables resuming.
func parseSessionContinue(value any) (*time.Duration, error) {
	if value == nil {
		d := DefaultSessionContinue
		return &d, nil
	}
	duration, err := parseDuration(value)
	if err != nil {
		return nil, err
	}
	if duration <= 0 {
		return nil, nil
	}
	return &duration, nil
}

// applyEnv overlays the ATUIN_AI__* overrides for every key ai.toml knows.
// Unknown ATUIN_AI__* variables are ignored, as serde ignores unknown fields.
func applyEnv(written *raw, lookupEnv func(string) (string, bool)) error {
	get := func(key string) (string, bool) {
		return lookupEnv("ATUIN_AI__" + key)
	}
	setBool := func(key string, target **bool) error {
		if value, ok := get(key); ok {
			parsed, err := strconv.ParseBool(strings.TrimSpace(value))
			if err != nil {
				return fmt.Errorf("environment variable ATUIN_AI__%s: %q is not a boolean", key, value)
			}
			*target = &parsed
		}
		return nil
	}

	if value, ok := get("ENDPOINT"); ok {
		written.Endpoint = value
	}
	if value, ok := get("API_TOKEN"); ok {
		written.APIToken = value
	}
	if value, ok := get("MODEL"); ok {
		written.Model = &value
	}
	if value, ok := get("SESSION_CONTINUE_MINUTES"); ok {
		written.SessionContinueValue = value
	}
	if value, ok := get("YOLO"); ok {
		parsed, err := strconv.ParseBool(strings.TrimSpace(value))
		if err != nil {
			return fmt.Errorf("environment variable ATUIN_AI__YOLO: %q is not a boolean", value)
		}
		written.Yolo = parsed
	}
	if err := setBool("SEND_CWD", &written.SendCwd); err != nil {
		return err
	}
	if err := setBool("OPENING__SEND_CWD", &written.Opening.SendCwd); err != nil {
		return err
	}
	if err := setBool("OPENING__SEND_LAST_COMMAND", &written.Opening.SendLastCommand); err != nil {
		return err
	}
	if err := setBool("CAPABILITIES__ENABLE_HISTORY_SEARCH", &written.Capabilities.EnableHistorySearch); err != nil {
		return err
	}
	if err := setBool("CAPABILITIES__ENABLE_FILE_TOOLS", &written.Capabilities.EnableFileTools); err != nil {
		return err
	}
	if err := setBool("CAPABILITIES__ENABLE_COMMAND_EXECUTION", &written.Capabilities.EnableCommandExecution); err != nil {
		return err
	}
	if err := setBool("TIPS", &written.Tips); err != nil {
		return err
	}
	if value, ok := get("HISTORY_DB_PATH"); ok {
		written.HistoryDBPath = &value
	}
	return nil
}

// NoEndpointError is upstream's error for a missing endpoint: it points at
// ai.toml, and at the old [ai] table when the file does not exist yet.
func NoEndpointError(file, home string) error {
	shown := DisplayFromHome(file, home)
	if _, err := os.Stat(file); err == nil {
		return fmt.Errorf("%s sets no `endpoint`; add one, e.g. `endpoint = \"http://localhost:8080\"`", shown)
	}
	return fmt.Errorf("could not find %s. Coming from Atuin's config.toml? Move its [ai] table there", shown)
}

// DisplayFromHome abbreviates a path in the home directory with "~".
func DisplayFromHome(path, home string) string {
	if home == "" {
		return path
	}
	relative, err := filepath.Rel(home, path)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return path
	}
	if relative == "." {
		return "~"
	}
	return filepath.Join("~", relative)
}
