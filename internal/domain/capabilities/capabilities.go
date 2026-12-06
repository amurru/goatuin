// Package capabilities ports Atuin AI core's domain/capabilities.gleam.
//
// Capabilities tell the server which client-side tools the CLI is willing and
// able to execute on behalf of the model. They are carried on the wire as a
// raw list of strings (e.g. "client_v1_read_file"); this package is the
// canonical typed form. Unknown or misspelled wire strings are dropped at the
// boundary rather than silently mismatching later in the pipeline.
package capabilities

import "strings"

// Capabilities is the typed form of the client capability list.
type Capabilities struct {
	ReadFile            bool
	EditFile            bool
	WriteFile           bool
	ExecuteShellCommand bool
	AtuinHistory        bool
	AtuinOutput         bool
	Invocations         bool
	LoadSkill           bool
}

// New returns the zero capability set (everything disabled).
func New() Capabilities {
	return Capabilities{}
}

// FromList builds a Capabilities from wire strings. Unknown entries are
// silently dropped; surrounding whitespace is tolerated.
func FromList(wireStrings []string) Capabilities {
	caps := New()
	for _, wire := range wireStrings {
		caps = enable(caps, strings.TrimSpace(wire))
	}
	return caps
}

func enable(caps Capabilities, wire string) Capabilities {
	switch wire {
	case "client_v1_read_file":
		caps.ReadFile = true
	case "client_v1_edit_file":
		caps.EditFile = true
	case "client_v1_write_file":
		caps.WriteFile = true
	case "client_v1_execute_shell_command":
		caps.ExecuteShellCommand = true
	case "client_v1_atuin_history":
		caps.AtuinHistory = true
	case "client_v1_atuin_output":
		caps.AtuinOutput = true
	case "client_invocations":
		caps.Invocations = true
	case "client_v1_load_skill":
		caps.LoadSkill = true
	}
	return caps
}

// ToList returns the wire strings for all enabled capabilities in sorted
// wire-string order: "client_invocations" first, then the client_v1_* set
// alphabetically.
func ToList(caps Capabilities) []string {
	entries := [...]struct {
		wire    string
		enabled bool
	}{
		{"client_invocations", caps.Invocations},
		{"client_v1_atuin_history", caps.AtuinHistory},
		{"client_v1_atuin_output", caps.AtuinOutput},
		{"client_v1_edit_file", caps.EditFile},
		{"client_v1_execute_shell_command", caps.ExecuteShellCommand},
		{"client_v1_load_skill", caps.LoadSkill},
		{"client_v1_read_file", caps.ReadFile},
		{"client_v1_write_file", caps.WriteFile},
	}

	out := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.enabled {
			out = append(out, entry.wire)
		}
	}
	return out
}

// Has reports whether the capability named by a wire string is enabled.
// Unknown strings return false. Unlike FromList, the lookup is exact - no
// whitespace trimming - matching the historical boundary behavior.
func Has(caps Capabilities, wire string) bool {
	switch wire {
	case "client_v1_read_file":
		return caps.ReadFile
	case "client_v1_edit_file":
		return caps.EditFile
	case "client_v1_write_file":
		return caps.WriteFile
	case "client_v1_execute_shell_command":
		return caps.ExecuteShellCommand
	case "client_v1_atuin_history":
		return caps.AtuinHistory
	case "client_v1_atuin_output":
		return caps.AtuinOutput
	case "client_invocations":
		return caps.Invocations
	case "client_v1_load_skill":
		return caps.LoadSkill
	default:
		return false
	}
}

// Merge unions two capability sets: enabled in either means enabled in the
// result.
func Merge(a, b Capabilities) Capabilities {
	return Capabilities{
		ReadFile:            a.ReadFile || b.ReadFile,
		EditFile:            a.EditFile || b.EditFile,
		WriteFile:           a.WriteFile || b.WriteFile,
		ExecuteShellCommand: a.ExecuteShellCommand || b.ExecuteShellCommand,
		AtuinHistory:        a.AtuinHistory || b.AtuinHistory,
		AtuinOutput:         a.AtuinOutput || b.AtuinOutput,
		Invocations:         a.Invocations || b.Invocations,
		LoadSkill:           a.LoadSkill || b.LoadSkill,
	}
}
