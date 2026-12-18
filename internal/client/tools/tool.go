// Package tools implements the client-side tools the agent runs in the user's
// environment: read_file, edit_file, write_file, execute_shell_command,
// atuin_history and load_skill.
//
// It ports upstream client/src/tools/ (mod.rs and descriptor.rs). Each call
// parses the model's JSON arguments, is checked against the permission rules,
// and executes locally. The conversation FSM sees only the small interfaces in
// internal/client/fsm.
package tools

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/amurru/goatuin/internal/client/fsm"
)

// Page bounds for atuin_history, mirrored in the server's tool schema.
const (
	DefaultHistoryResults = 10
	MaxHistoryResults     = 50
)

// File read bounds.
const (
	DefaultFileReadLines = 100
	MaxFileReadLines     = 1000
)

// maxStructuredOutputSize caps each of the captured stdout and stderr sent to
// the model (2 MB, the tail of the output).
const maxStructuredOutputSize = 2_000_000

// ToolDescriptor is the metadata for a tool type, client- or server-side. It
// is the single source of truth for display text and classification.
type ToolDescriptor struct {
	// CanonicalNames are the wire names the server sends.
	CanonicalNames []string
	// Capability is the capability string the client must advertise, or ""
	// for server-side tools.
	Capability string
	// DisplayVerb is the imperative verb for permission prompts.
	DisplayVerb string
	// ProgressiveVerb is the present-tense verb for spinners.
	ProgressiveVerb string
	// PastVerb is the past-tense verb for summaries.
	PastVerb string
	// IsClient reports client-side execution.
	IsClient bool
}

// HistoryV2Capability is sent in addition to AtuinHistory's capability by
// clients whose atuin_history parser accepts a missing or null filter_modes.
const HistoryV2Capability = "client_v2_atuin_history"

var (
	ReadDescriptor = ToolDescriptor{
		CanonicalNames: []string{"read_file"}, Capability: "client_v1_read_file",
		DisplayVerb: "read", ProgressiveVerb: "Reading file...", PastVerb: "Read file", IsClient: true,
	}
	EditDescriptor = ToolDescriptor{
		CanonicalNames: []string{"edit_file"}, Capability: "client_v1_edit_file",
		DisplayVerb: "edit", ProgressiveVerb: "Editing file...", PastVerb: "Edited file", IsClient: true,
	}
	WriteDescriptor = ToolDescriptor{
		CanonicalNames: []string{"write_file"}, Capability: "client_v1_write_file",
		DisplayVerb: "write to", ProgressiveVerb: "Writing file...", PastVerb: "Wrote file", IsClient: true,
	}
	ShellDescriptor = ToolDescriptor{
		CanonicalNames: []string{"execute_shell_command"}, Capability: "client_v1_execute_shell_command",
		DisplayVerb: "run", ProgressiveVerb: "Running command...", PastVerb: "Ran command", IsClient: true,
	}
	HistoryDescriptor = ToolDescriptor{
		CanonicalNames: []string{"atuin_history"}, Capability: "client_v1_atuin_history",
		DisplayVerb: "search your Atuin history for", ProgressiveVerb: "Searching...", PastVerb: "Searched", IsClient: true,
	}
	LoadSkillDescriptor = ToolDescriptor{
		CanonicalNames: []string{"load_skill"}, Capability: "client_v1_load_skill",
		DisplayVerb: "load skill", ProgressiveVerb: "Loading skill...", PastVerb: "Loaded skill", IsClient: true,
	}
	ServerSearchDescriptor = ToolDescriptor{
		CanonicalNames: []string{"web_search"},
		DisplayVerb:    "search", ProgressiveVerb: "Searching...", PastVerb: "Searched",
	}
	ServerScrapeDescriptor = ToolDescriptor{
		CanonicalNames: []string{"web_scrape"},
		DisplayVerb:    "scrape", ProgressiveVerb: "Scraping...", PastVerb: "Scraped",
	}
)

var allDescriptors = []*ToolDescriptor{
	&ReadDescriptor, &EditDescriptor, &WriteDescriptor, &ShellDescriptor,
	&HistoryDescriptor, &LoadSkillDescriptor, &ServerSearchDescriptor, &ServerScrapeDescriptor,
}

// DescriptorByName looks a tool up by its wire name.
func DescriptorByName(name string) *ToolDescriptor {
	for _, descriptor := range allDescriptors {
		for _, canonical := range descriptor.CanonicalNames {
			if canonical == name {
				return descriptor
			}
		}
	}
	return nil
}

// CapabilityStrings builds the capability list this build advertises, in the
// upstream order: invocations, skill loading, history (v1 and v2), the file
// tools, then shell execution. ATUIN_AI__ADDITIONAL_CAPS appends extra strings.
func CapabilityStrings(historySearch, fileTools, commandExecution bool) []string {
	capabilities := []string{"client_invocations", LoadSkillDescriptor.Capability}
	if historySearch {
		capabilities = append(capabilities, HistoryDescriptor.Capability, HistoryV2Capability)
	}
	if fileTools {
		capabilities = append(capabilities,
			ReadDescriptor.Capability, EditDescriptor.Capability, WriteDescriptor.Capability)
	}
	if commandExecution {
		capabilities = append(capabilities, ShellDescriptor.Capability)
	}
	if extra, ok := os.LookupEnv("ATUIN_AI__ADDITIONAL_CAPS"); ok {
		for _, value := range strings.Split(extra, ",") {
			if trimmed := strings.TrimSpace(value); trimmed != "" {
				capabilities = append(capabilities, trimmed)
			}
		}
	}
	return capabilities
}

// Registry implements fsm.ToolRegistry over the client tools.
type Registry struct{}

// Kind classifies a wire tool name.
func (Registry) Kind(name string) fsm.ToolKind {
	descriptor := DescriptorByName(name)
	switch {
	case descriptor == nil:
		return fsm.ToolUnknown
	case descriptor.IsClient:
		return fsm.ToolClient
	default:
		return fsm.ToolServer
	}
}

// Parse converts a client tool call.
func (Registry) Parse(name string, input json.RawMessage) (fsm.ToolCall, error) {
	switch name {
	case "read_file":
		return parseRead(input)
	case "edit_file":
		return parseEdit(input)
	case "write_file":
		return parseWrite(input)
	case "execute_shell_command":
		return parseShell(input)
	case "atuin_history":
		return parseHistory(input)
	case "load_skill":
		return parseLoadSkill(input)
	default:
		return nil, fmt.Errorf("Unknown tool call: %s", name)
	}
}

// OutcomeKind is the variant of an Outcome.
type OutcomeKind int

const (
	// OutcomeSuccess is a simple text success.
	OutcomeSuccess OutcomeKind = iota
	// OutcomeError is a failure with a message.
	OutcomeError
	// OutcomeStructured is a shell result with separated streams.
	OutcomeStructured
)

// Outcome is the result of executing a client tool. It implements
// fsm.ToolOutcome.
type Outcome struct {
	Kind OutcomeKind
	// Text is the message for success and error outcomes.
	Text string
	// The structured shell fields.
	Stdout         string
	Stderr         string
	ExitCode       *int
	DurationMS     uint64
	WasInterrupted bool
}

// Success builds a text success.
func Success(text string) Outcome { return Outcome{Kind: OutcomeSuccess, Text: text} }

// Errorf builds a failure.
func Errorf(format string, args ...any) Outcome {
	return Outcome{Kind: OutcomeError, Text: fmt.Sprintf(format, args...)}
}

// FormatForLLM renders the result sent to the server.
func (o Outcome) FormatForLLM(reason *fsm.InterruptReason) string {
	switch o.Kind {
	case OutcomeSuccess, OutcomeError:
		return o.Text
	default:
		var parts []string
		if o.ExitCode != nil {
			parts = append(parts, fmt.Sprintf("Exit code: %d", *o.ExitCode))
		}
		parts = append(parts, fmt.Sprintf("Duration: %dms", o.DurationMS))
		if o.Stdout == "" {
			parts = append(parts, "stdout: (empty)")
		} else {
			parts = append(parts, "stdout:\n"+o.Stdout)
		}
		if o.Stderr == "" {
			parts = append(parts, "stderr: (empty)")
		} else {
			parts = append(parts, "stderr:\n"+o.Stderr)
		}
		if o.WasInterrupted {
			message := "[Interrupted by user]"
			if reason != nil && reason.Kind == fsm.InterruptTimeout {
				message = fmt.Sprintf("[Timed out after %ds]", reason.TimeoutSeconds)
			}
			parts = append(parts, message)
		}
		return strings.Join(parts, "\n\n")
	}
}

// IsError reports whether the outcome is an error.
func (o Outcome) IsError() bool {
	if o.Kind == OutcomeError {
		return true
	}
	return o.Kind == OutcomeStructured && o.ExitCode != nil && *o.ExitCode != 0
}

// Interrupted reports a user-triggered abort.
func (o Outcome) Interrupted() bool { return o.WasInterrupted }

// --- Paths ---

// ExpandPath expands `~` in a path string. Tool call paths arrive raw from the
// API without shell expansion.
func ExpandPath(path string) string {
	if path == "~" {
		if home, err := os.UserHomeDir(); err == nil {
			return home
		}
	}
	if strings.HasPrefix(path, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, path[2:])
		}
	}
	return path
}

// ResolveToolPath makes a tool path absolute with `.`, `..` and symlinks
// resolved, so a write goes through a symlink rather than replacing it. A path
// that does not exist yet resolves component by component, in order, as the
// kernel would once the missing directories exist.
func ResolveToolPath(path string) string {
	absolute, err := filepath.Abs(path)
	if err != nil {
		absolute = path
	}
	if real, err := filepath.EvalSymlinks(absolute); err == nil {
		return real
	}

	volume := filepath.VolumeName(absolute)
	rest := strings.TrimPrefix(absolute, volume)
	resolved := volume + string(filepath.Separator)
	for _, component := range strings.Split(rest, string(filepath.Separator)) {
		switch component {
		case "", ".":
			continue
		case "..":
			resolved = filepath.Dir(resolved)
		default:
			candidate := filepath.Join(resolved, component)
			if real, err := filepath.EvalSymlinks(candidate); err == nil {
				candidate = real
			}
			resolved = candidate
		}
	}
	return resolved
}

// PermissionDir is the directory whose permission files apply to a resolved
// file target: the target itself when it is a directory (read_file lists one),
// else its parent.
func PermissionDir(resolved string) (string, bool) {
	if info, err := os.Stat(resolved); err == nil && info.IsDir() {
		return resolved, true
	}
	parent := filepath.Dir(resolved)
	if parent == "" {
		return "", false
	}
	return parent, true
}

// FileMatchesScope reports whether a scope glob matches path, spelled either
// as written or resolved: a deny rule then catches an alias of the file it
// names (a/../secret, a symlink), and a rule written through a symlinked
// directory still matches.
func FileMatchesScope(path, scope string) bool {
	absolute, err := filepath.Abs(path)
	if err != nil {
		absolute = path
	}
	for _, spelling := range []string{absolute, ResolveToolPath(path)} {
		if pathMatchesScope(spelling, scope) {
			return true
		}
	}
	return false
}

func pathMatchesScope(path, scope string) bool {
	path = filepath.ToSlash(path)

	if !strings.HasPrefix(scope, "/") {
		if globMatch(scope, filepath.Base(path)) {
			return true
		}
		if globMatch(scope, path) {
			return true
		}
		cwd, err := os.Getwd()
		if err != nil {
			return false
		}
		candidates := []string{cwd}
		if resolved, err := filepath.EvalSymlinks(cwd); err == nil {
			candidates = append(candidates, resolved)
		}
		for _, base := range candidates {
			if relative, err := filepath.Rel(base, path); err == nil {
				if globMatch(scope, filepath.ToSlash(relative)) {
					return true
				}
			}
		}
		return false
	}
	return globMatch(scope, path)
}

// globMatch matches a glob with `*` (no separator), `**` (any), `?` and
// `[...]`. It is the subset of the glob-match crate the permission scopes use;
// brace alternation is not supported.
func globMatch(pattern, name string) bool {
	expression, err := globToRegexp(pattern)
	if err != nil {
		return false
	}
	return expression.MatchString(name)
}

var globCache = map[string]*regexp.Regexp{}

func globToRegexp(pattern string) (*regexp.Regexp, error) {
	if compiled, ok := globCache[pattern]; ok {
		return compiled, nil
	}
	var builder strings.Builder
	builder.WriteString("^")
	for i := 0; i < len(pattern); i++ {
		c := pattern[i]
		switch c {
		case '*':
			if i+1 < len(pattern) && pattern[i+1] == '*' {
				builder.WriteString(".*")
				i++
			} else {
				builder.WriteString("[^/]*")
			}
		case '?':
			builder.WriteString("[^/]")
		case '[':
			end := strings.IndexByte(pattern[i:], ']')
			if end < 0 {
				builder.WriteString(`\[`)
				continue
			}
			class := pattern[i : i+end+1]
			if strings.HasPrefix(class, "[!") {
				class = "[^" + class[2:]
			}
			builder.WriteString(class)
			i += end
		default:
			builder.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	builder.WriteString("$")
	compiled, err := regexp.Compile(builder.String())
	if err != nil {
		return nil, err
	}
	globCache[pattern] = compiled
	return compiled, nil
}
