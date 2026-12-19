package tools

// Parsed client tool calls and their permission semantics.

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/amurru/goatuin/internal/client/permissions"
)

// ReadCall is a parsed read_file call.
type ReadCall struct {
	Path   string
	Offset uint64
	Limit  uint64
}

// ResolvedPath is the canonical target path.
func (c ReadCall) ResolvedPath() string { return ResolveToolPath(c.Path) }

// MatchesRule reports whether a rule names this read. Write implies Read: a
// Write permission on a path also permits reading it.
func (c ReadCall) MatchesRule(rule permissions.Rule) bool {
	if rule.Tool != "Read" && rule.Tool != "Write" {
		return false
	}
	if rule.Scope == nil || *rule.Scope == "*" {
		return true
	}
	return FileMatchesScope(c.Path, *rule.Scope)
}

// EditCall is a parsed edit_file call.
type EditCall struct {
	Path       string
	OldString  string
	NewString  string
	ReplaceAll bool
}

// ResolvedPath is the canonical target path.
func (c EditCall) ResolvedPath() string { return ResolveToolPath(c.Path) }

// MatchesRule reports whether a rule names this edit. Edit and Write share the
// Write rule name.
func (c EditCall) MatchesRule(rule permissions.Rule) bool {
	if rule.Tool != "Write" {
		return false
	}
	if rule.Scope == nil || *rule.Scope == "*" {
		return true
	}
	return FileMatchesScope(c.Path, *rule.Scope)
}

// WriteCall is a parsed write_file call.
type WriteCall struct {
	Path      string
	Content   string
	Overwrite bool
}

// ResolvedPath is the canonical target path.
func (c WriteCall) ResolvedPath() string { return ResolveToolPath(c.Path) }

// MatchesRule reports whether a rule names this write.
func (c WriteCall) MatchesRule(rule permissions.Rule) bool {
	if rule.Tool != "Write" {
		return false
	}
	if rule.Scope == nil || *rule.Scope == "*" {
		return true
	}
	return FileMatchesScope(c.Path, *rule.Scope)
}

// ShellCall is a parsed execute_shell_command call.
type ShellCall struct {
	Dir         *string
	Command     string
	Shell       string
	TimeoutSecs uint64
	Description *string
}

// MatchesRule reports whether a rule names this shell command. For deny and
// ask rules, matching is broad: a bare `rm` rule catches `rm -rf /`.
func (c ShellCall) MatchesRule(rule permissions.Rule) bool {
	if rule.Tool != "Shell" {
		return false
	}
	if rule.Scope == nil {
		return true
	}
	parsed := permissions.ParseShellCommand(c.Command, permissions.ShellKindFromName(c.Shell))
	redirected := make([]permissions.ShellCommand, len(parsed.Subcommands))
	for i, subcommand := range parsed.Subcommands {
		redirected[i] = subcommand.AsRedirected()
	}
	return permissions.AnySubcommandMatches(parsed.Subcommands, true, *rule.Scope) ||
		permissions.AnySubcommandMatches(redirected, true, *rule.Scope)
}

// AllCoveredBy reports whether every subcommand of a compound shell command is
// covered by at least one allow rule, so `Shell(git *)` cannot silently permit
// `git add . && rm -rf /`.
func (c ShellCall) AllCoveredBy(rules []permissions.Rule) bool {
	for _, rule := range rules {
		if rule.Tool == "Shell" && (rule.Scope == nil || *rule.Scope == "*") {
			return true
		}
	}

	parsed := permissions.ParseShellCommand(c.Command, permissions.ShellKindFromName(c.Shell))
	if parsed.Opaque || len(parsed.Subcommands) == 0 {
		return false
	}
	for _, subcommand := range parsed.Subcommands {
		covered := false
		for _, rule := range rules {
			if rule.Tool != "Shell" {
				continue
			}
			if rule.Scope == nil || *rule.Scope == "*" {
				covered = true
				break
			}
			if permissions.AnySubcommandMatches(
				[]permissions.ShellCommand{subcommand.AsRedirected()}, false, *rule.Scope) {
				covered = true
				break
			}
		}
		if !covered {
			return false
		}
	}
	return true
}

// HistoryCall is a parsed atuin_history call.
type HistoryCall struct {
	FilterModes []string
	Query       string
	Limit       int64
}

// LoadSkillCall is a parsed load_skill call.
type LoadSkillCall struct {
	SkillName string
}

// --- fsm.ToolCall implementation ---

func (c ReadCall) Name() string      { return "read_file" }
func (c EditCall) Name() string      { return "edit_file" }
func (c WriteCall) Name() string     { return "write_file" }
func (c ShellCall) Name() string     { return "execute_shell_command" }
func (c HistoryCall) Name() string   { return "atuin_history" }
func (c LoadSkillCall) Name() string { return "load_skill" }

func (c ReadCall) Capability() string      { return ReadDescriptor.Capability }
func (c EditCall) Capability() string      { return EditDescriptor.Capability }
func (c WriteCall) Capability() string     { return WriteDescriptor.Capability }
func (c ShellCall) Capability() string     { return ShellDescriptor.Capability }
func (c HistoryCall) Capability() string   { return HistoryDescriptor.Capability }
func (c LoadSkillCall) Capability() string { return LoadSkillDescriptor.Capability }

func (c ReadCall) RuleName() string      { return "Read" }
func (c EditCall) RuleName() string      { return "Write" }
func (c WriteCall) RuleName() string     { return "Write" }
func (c ShellCall) RuleName() string     { return "Shell" }
func (c HistoryCall) RuleName() string   { return "AtuinHistory" }
func (c LoadSkillCall) RuleName() string { return "LoadSkill" }

func (c ReadCall) ResolvedFilePath() (string, bool)      { return c.ResolvedPath(), true }
func (c EditCall) ResolvedFilePath() (string, bool)      { return c.ResolvedPath(), true }
func (c WriteCall) ResolvedFilePath() (string, bool)     { return c.ResolvedPath(), true }
func (c ShellCall) ResolvedFilePath() (string, bool)     { return "", false }
func (c HistoryCall) ResolvedFilePath() (string, bool)   { return "", false }
func (c LoadSkillCall) ResolvedFilePath() (string, bool) { return "", false }

func (c ReadCall) DisplayTarget() string      { return c.Path }
func (c EditCall) DisplayTarget() string      { return c.Path }
func (c WriteCall) DisplayTarget() string     { return c.Path }
func (c ShellCall) DisplayTarget() string     { return c.Command }
func (c HistoryCall) DisplayTarget() string   { return c.Query }
func (c LoadSkillCall) DisplayTarget() string { return c.SkillName }

func (c ShellCall) ShellTimeout() (time.Duration, bool) {
	return time.Duration(c.TimeoutSecs) * time.Second, true
}
func (c ReadCall) ShellTimeout() (time.Duration, bool)      { return 0, false }
func (c EditCall) ShellTimeout() (time.Duration, bool)      { return 0, false }
func (c WriteCall) ShellTimeout() (time.Duration, bool)     { return 0, false }
func (c HistoryCall) ShellTimeout() (time.Duration, bool)   { return 0, false }
func (c LoadSkillCall) ShellTimeout() (time.Duration, bool) { return 0, false }

// MatchesRule for tools without a scope.
func (c HistoryCall) MatchesRule(rule permissions.Rule) bool {
	return rule.Tool == "AtuinHistory"
}

func (c LoadSkillCall) MatchesRule(rule permissions.Rule) bool {
	return rule.Tool == "LoadSkill"
}

// --- Parsing ---

func parseRead(input json.RawMessage) (toolCall, error) {
	var args struct {
		FilePath *string `json:"file_path"`
		Offset   *uint64 `json:"offset"`
		Limit    *uint64 `json:"limit"`
	}
	if err := json.Unmarshal(input, &args); err != nil {
		return nil, err
	}
	if args.FilePath == nil {
		return nil, fmt.Errorf("Missing path")
	}
	offset := uint64(0)
	if args.Offset != nil {
		offset = *args.Offset
	}
	limit := uint64(DefaultFileReadLines)
	if args.Limit != nil {
		limit = *args.Limit
		if limit > MaxFileReadLines {
			limit = MaxFileReadLines
		}
	}
	return ReadCall{Path: ExpandPath(*args.FilePath), Offset: offset, Limit: limit}, nil
}

func parseEdit(input json.RawMessage) (toolCall, error) {
	var args struct {
		FilePath   *string `json:"file_path"`
		OldString  *string `json:"old_string"`
		NewString  *string `json:"new_string"`
		ReplaceAll *bool   `json:"replace_all"`
	}
	if err := json.Unmarshal(input, &args); err != nil {
		return nil, err
	}
	if args.FilePath == nil {
		return nil, fmt.Errorf("Missing file_path")
	}
	if args.OldString == nil {
		return nil, fmt.Errorf("Missing old_string")
	}
	if args.NewString == nil {
		return nil, fmt.Errorf("Missing new_string")
	}
	replaceAll := args.ReplaceAll != nil && *args.ReplaceAll
	return EditCall{
		Path: ExpandPath(*args.FilePath), OldString: *args.OldString,
		NewString: *args.NewString, ReplaceAll: replaceAll,
	}, nil
}

func parseWrite(input json.RawMessage) (toolCall, error) {
	var args struct {
		FilePath  *string `json:"file_path"`
		Content   *string `json:"content"`
		Overwrite *bool   `json:"overwrite"`
	}
	if err := json.Unmarshal(input, &args); err != nil {
		return nil, err
	}
	if args.FilePath == nil {
		return nil, fmt.Errorf("Missing file_path")
	}
	if args.Content == nil {
		return nil, fmt.Errorf("Missing content")
	}
	overwrite := args.Overwrite != nil && *args.Overwrite
	return WriteCall{Path: ExpandPath(*args.FilePath), Content: *args.Content, Overwrite: overwrite}, nil
}

func parseShell(input json.RawMessage) (toolCall, error) {
	var args struct {
		Dir         *string `json:"dir"`
		Command     *string `json:"command"`
		Shell       *string `json:"shell"`
		Timeout     *uint64 `json:"timeout"`
		Description *string `json:"description"`
	}
	if err := json.Unmarshal(input, &args); err != nil {
		return nil, err
	}
	if args.Command == nil {
		return nil, fmt.Errorf("Missing command")
	}
	shell := "bash"
	if args.Shell != nil {
		shell = *args.Shell
	}
	timeout := uint64(30)
	if args.Timeout != nil && *args.Timeout > 0 {
		timeout = *args.Timeout
		if timeout > 600 {
			timeout = 600
		}
	}
	var dir *string
	if args.Dir != nil {
		expanded := ExpandPath(*args.Dir)
		dir = &expanded
	}
	return ShellCall{
		Dir: dir, Command: *args.Command, Shell: shell,
		TimeoutSecs: timeout, Description: args.Description,
	}, nil
}

func parseHistory(input json.RawMessage) (toolCall, error) {
	// deny_unknown_fields: an argument the schema doesn't list is an error.
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(input, &fields); err != nil {
		return nil, err
	}
	for key := range fields {
		switch key {
		case "query", "filter_modes", "limit":
		default:
			return nil, fmt.Errorf("unknown field `%s`", key)
		}
	}

	var args struct {
		Query       *string  `json:"query"`
		FilterModes []string `json:"filter_modes"`
		Limit       *int64   `json:"limit"`
	}
	if err := json.Unmarshal(input, &args); err != nil {
		return nil, err
	}
	if args.Query == nil {
		return nil, fmt.Errorf("missing field `query`")
	}
	valid := map[string]bool{"global": true, "host": true, "session": true, "directory": true, "workspace": true}
	for _, mode := range args.FilterModes {
		if !valid[mode] {
			return nil, fmt.Errorf("Invalid filter mode: %s", mode)
		}
	}
	limit := int64(DefaultHistoryResults)
	if args.Limit != nil {
		limit = *args.Limit
	}
	if limit < 1 {
		limit = 1
	}
	if limit > MaxHistoryResults {
		limit = MaxHistoryResults
	}
	return HistoryCall{FilterModes: args.FilterModes, Query: *args.Query, Limit: limit}, nil
}

func parseLoadSkill(input json.RawMessage) (toolCall, error) {
	var args struct {
		Name *string `json:"name"`
	}
	if err := json.Unmarshal(input, &args); err != nil {
		return nil, err
	}
	if args.Name == nil {
		return nil, fmt.Errorf("Missing skill name")
	}
	return LoadSkillCall{SkillName: *args.Name}, nil
}

// toolCall is the concrete union type: every variant implements
// fsm.ToolCall plus the permission methods.
type toolCall interface {
	Name() string
	Capability() string
	RuleName() string
	ResolvedFilePath() (string, bool)
	DisplayTarget() string
	ShellTimeout() (time.Duration, bool)
	MatchesRule(rule permissions.Rule) bool
	AllCoveredBy(rules []permissions.Rule) bool
}

// AllCoveredBy is the default for atomic tools: any single matching rule is
// sufficient.
func (c ReadCall) AllCoveredBy(rules []permissions.Rule) bool {
	return anyMatches(rules, c)
}
func (c EditCall) AllCoveredBy(rules []permissions.Rule) bool {
	return anyMatches(rules, c)
}
func (c WriteCall) AllCoveredBy(rules []permissions.Rule) bool {
	return anyMatches(rules, c)
}
func (c HistoryCall) AllCoveredBy(rules []permissions.Rule) bool {
	return anyMatches(rules, c)
}
func (c LoadSkillCall) AllCoveredBy(rules []permissions.Rule) bool {
	return anyMatches(rules, c)
}

type ruleMatcher interface {
	MatchesRule(rule permissions.Rule) bool
}

func anyMatches(rules []permissions.Rule, call ruleMatcher) bool {
	for _, rule := range rules {
		if call.MatchesRule(rule) {
			return true
		}
	}
	return false
}
