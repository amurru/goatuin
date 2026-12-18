package tools

// Execution dispatch for the client tools, as the conversation driver calls it.

import (
	"context"
	"os"

	"github.com/amurru/goatuin/internal/client/diff"
	"github.com/amurru/goatuin/internal/client/filetracker"
	"github.com/amurru/goatuin/internal/client/fsm"
)

// Execute runs one client tool call, returning its outcome and any preview
// data for the UI. preview receives live shell output lines. interrupt aborts
// a running shell command's process group.
func (e *Executor) Execute(ctx context.Context, call fsm.ToolCall, preview func([]string), interrupt <-chan struct{}) (fsm.ToolOutcome, *fsm.Preview) {
	switch typed := call.(type) {
	case ReadCall:
		outcome := e.ExecuteRead(typed)
		if outcome.Kind == OutcomeSuccess && e.FileTracker != nil {
			if state, err := filetracker.Of(typed.ResolvedPath()); err == nil {
				e.FileTracker.Record(typed.ResolvedPath(), state)
			}
		}
		return outcome, nil

	case EditCall:
		resolved := typed.ResolvedPath()
		original, _ := os.ReadFile(resolved)
		outcome, newContent := e.ExecuteEdit(typed)
		if outcome.Kind != OutcomeSuccess {
			return outcome, nil
		}
		e.recordEdit(resolved, newContent)
		return outcome, &fsm.Preview{Other: diff.ComputeEditPreview(string(original), string(newContent))}

	case WriteCall:
		resolved := typed.ResolvedPath()
		original, readErr := os.ReadFile(resolved)
		outcome, content := e.ExecuteWrite(typed)
		if outcome.Kind != OutcomeSuccess {
			return outcome, nil
		}
		e.recordEdit(resolved, content)
		if readErr == nil {
			return outcome, &fsm.Preview{Other: diff.ComputeEditPreview(string(original), string(content))}
		}
		return outcome, &fsm.Preview{Other: diff.WritePreviewFromContent(string(content))}

	case ShellCall:
		var lastLines []string
		outcome := e.ExecuteShell(typed, func(lines []string) {
			lastLines = lines
			if preview != nil {
				preview(lines)
			}
		}, interrupt)
		return outcome, &fsm.Preview{Shell: &fsm.ShellPreview{Lines: lastLines, ExitCode: outcome.ExitCode}}

	case HistoryCall:
		return e.ExecuteHistory(ctx, typed), nil

	case LoadSkillCall:
		return e.ExecuteLoadSkill(typed), nil

	default:
		return Errorf("Error: unsupported tool call"), nil
	}
}

// recordEdit refreshes the freshness tracker after a successful change.
func (e *Executor) recordEdit(resolved string, content []byte) {
	if e.FileTracker == nil {
		return
	}
	if info, err := os.Stat(resolved); err == nil {
		e.FileTracker.UpdateAfterEdit(resolved, content, info.ModTime())
	}
}
