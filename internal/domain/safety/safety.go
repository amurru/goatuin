// Package safety hardens the reference shell-command safety scan: dangerous
// constructs are detected directly instead of being gated behind a keyword
// whitelist (DEV-1, blueprint section 3.13). The scan is advisory only; its
// consumer (the SSE encoder) escalates danger and never blocks a tool call.
package safety

import "strings"

// Category classifies a safety warning.
type Category int

const (
	DestructiveDelete Category = iota
	DiskOverwrite
	FilesystemDestroy
	PermissionRisk
	PipeToShell
	ForkBomb
	// PipeToInterpreter is a goatuin-only category: the reference lumped
	// non-shell interpreters into the shell pattern (DEV-1).
	PipeToInterpreter
)

// Warning is one matched dangerous construct.
type Warning struct {
	Category Category
	Message  string
}

// Verdict is either Safe or Unsafe.
type Verdict interface {
	isVerdict()
}

// Safe means no dangerous construct matched.
type Safe struct{}

func (Safe) isVerdict() {}

// Unsafe means at least one dangerous construct matched. Warnings are
// advisory: the caller escalates danger but still lets the command through.
type Unsafe struct {
	Warnings []Warning
}

func (Unsafe) isVerdict() {}

// CheckSafety scans a shell command and reports whether it contains a known
// dangerous construct.
//
// The reference implementation gated most checks behind a tier-one keyword
// whitelist (rm/dd/mkfs/wipefs/format/shred), which made chmod -R 777 /,
// curl|sh, wget|bash, and fork bombs Safe. That gate is deliberately removed
// (DEV-1, section 3.13): detection fires on the dangerous construct itself.
// The comment gate is preserved - a trimmed command starting with "#" is not
// executed and is therefore Safe.
func CheckSafety(command string) Verdict {
	if isComment(command) {
		return Safe{}
	}

	var warnings []Warning
	warnings = append(warnings, detectDeletion(command)...)
	warnings = append(warnings, detectPermissions(command)...)
	warnings = append(warnings, detectFilesystemDestruction(command)...)
	warnings = append(warnings, detectRemoteExecution(command)...)
	warnings = append(warnings, detectForkBomb(command)...)
	warnings = append(warnings, detectDiskWrites(command)...)

	warnings = dedupeWarnings(warnings)
	if len(warnings) == 0 {
		return Safe{}
	}
	return Unsafe{Warnings: warnings}
}

// isComment is the preserved second tier: anything whose trimmed form starts
// with "#" is not executable.
func isComment(command string) bool {
	return strings.HasPrefix(strings.TrimSpace(command), "#")
}

// dedupeWarnings keeps the class order while collapsing a construct that more
// than one sub-check notices (for example --no-preserve-root also implies a
// recursive delete of a critical root).
func dedupeWarnings(warnings []Warning) []Warning {
	if len(warnings) < 2 {
		return warnings
	}
	seen := make(map[Warning]struct{}, len(warnings))
	unique := warnings[:0]
	for _, warning := range warnings {
		if _, ok := seen[warning]; ok {
			continue
		}
		seen[warning] = struct{}{}
		unique = append(unique, warning)
	}
	return unique
}
