package tui

// Rendering of tool calls, suggested commands and out-of-band output,
// following upstream client/src/tui/view/ (mod.rs, trunc.rs, turn.rs).

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"charm.land/lipgloss/v2"

	"github.com/amurru/goatuin/internal/client/conversation"
	"github.com/amurru/goatuin/internal/client/diff"
	"github.com/amurru/goatuin/internal/client/ellipsis"
	"github.com/amurru/goatuin/internal/client/fsm"
)

const (
	// maxShellPreviewLines is the shell output viewport height upstream uses.
	maxShellPreviewLines = 5
	// maxGroupEntries caps the rows listed under a tool group header.
	maxGroupEntries = 5
)

// inputField reads one string field from a tool call's JSON input.
func inputField(input json.RawMessage, key string) string {
	var fields map[string]any
	if err := json.Unmarshal(input, &fields); err != nil {
		return ""
	}
	value, _ := fields[key].(string)
	return value
}

// displayPath shortens a path for a tool row: relative to the working
// directory when it lives below it, else home-abbreviated.
func displayPath(path string) string {
	if path == "" {
		return ""
	}
	if cwd, err := os.Getwd(); err == nil {
		if relative, err := filepath.Rel(cwd, path); err == nil && !strings.HasPrefix(relative, "..") {
			return relative
		}
	}
	if home, err := os.UserHomeDir(); err == nil {
		if relative, err := filepath.Rel(home, path); err == nil && !strings.HasPrefix(relative, "..") {
			return "~/" + relative
		}
	}
	return path
}

// toolStatus is what rendering knows about one tool call.
type toolStatus struct {
	done    bool
	isError bool
	content string
	tracked *fsm.TrackedTool
}

// statusFor resolves a tool call from its result event (done) or its live
// tracked state (pending).
func statusFor(id string, ctx renderContext) toolStatus {
	status := toolStatus{tracked: ctx.tools[id]}
	if result, ok := ctx.results[id]; ok {
		status.done = true
		status.isError = result.IsError
		status.content = result.Content
	}
	return status
}

// errorLabel names a failed tool call from its result content.
func errorLabel(content string) string {
	switch content {
	case fsm.ResultDeniedByUser, fsm.ResultDeniedByRules:
		return "denied"
	case fsm.ResultUserCancelled:
		return "cancelled"
	default:
		return "failed"
	}
}

// toolPending is the in-flight marker plus label, in the app's yellow.
func toolPending(label string, ctx renderContext) string {
	glyph := ctx.spinner
	if glyph == "" {
		glyph = "⠋"
	}
	return toolPendingStyle.Render(glyph+" ") + toolPendingStyle.Render(label)
}

// toolDone is the finished marker plus label: a green checkmark, or no
// marker at all when the caller hides it.
func toolDone(label string, hideCheckmark bool) string {
	if hideCheckmark {
		return label
	}
	return toolDoneStyle.Render("✓ ") + label
}

// toolSpinner renders a tool status line.
func toolSpinner(label string, done, hideCheckmark bool, ctx renderContext) string {
	if done {
		return toolDone(label, hideCheckmark)
	}
	return toolPending(label, ctx)
}

// groupKindFor classifies a tool call for the grouping pass: consecutive
// calls of the same kind collapse into one view, as upstream does.
func groupKindFor(name string) string {
	switch name {
	case "read_file":
		return "read"
	case "atuin_history":
		return "history"
	case "suggest_command":
		return "suggest"
	case "load_skill":
		return "silent"
	case "execute_shell_command", "edit_file", "write_file":
		return ""
	default:
		return "remote"
	}
}

// renderGroup renders a run of consecutive same-kind tool calls.
func renderGroup(kind string, calls []conversation.ToolCall, ctx renderContext) []string {
	allDone := true
	for _, call := range calls {
		if !statusFor(call.ID, ctx).done {
			allDone = false
			break
		}
	}
	switch kind {
	case "read":
		label := fmt.Sprintf("Read %d file", len(calls))
		if len(calls) != 1 {
			label += "s"
		}
		lines := []string{toolSpinner(label, allDone, true, ctx)}
		for i, call := range visibleCalls(calls) {
			lines = append(lines, groupRow(i == 0, statusFor(call.ID, ctx), displayPath(inputField(call.Input, "file_path"))))
		}
		return lines
	case "history":
		lines := []string{toolSpinner("Searched Atuin history:", allDone, true, ctx)}
		for i, call := range visibleCalls(calls) {
			lines = append(lines, groupRow(i == 0, statusFor(call.ID, ctx), historyLabel(call.Input)))
		}
		return lines
	default: // remote tools collapse into a summary
		return []string{toolSpinner(remoteSummary(calls, allDone, ctx), allDone, false, ctx)}
	}
}

// visibleCalls is the most recent entries of a group, as upstream shows.
func visibleCalls(calls []conversation.ToolCall) []conversation.ToolCall {
	if len(calls) > maxGroupEntries {
		return calls[len(calls)-maxGroupEntries:]
	}
	return calls
}

// historyLabel is the query plus its filter modes.
func historyLabel(input json.RawMessage) string {
	query := inputField(input, "query")
	var fields map[string]any
	_ = json.Unmarshal(input, &fields)
	var modes []string
	if raw, ok := fields["filter_modes"].([]any); ok {
		for _, mode := range raw {
			if text, ok := mode.(string); ok {
				modes = append(modes, text)
			}
		}
	}
	label := query
	if strings.TrimSpace(label) == "" {
		label = "recent commands"
	}
	if len(modes) > 0 {
		label += " (" + strings.Join(modes, ", ") + ")"
	}
	return label
}

// remoteSummary is the one-line summary for a run of server-side calls.
func remoteSummary(calls []conversation.ToolCall, allDone bool, ctx renderContext) string {
	if !allDone {
		for i := len(calls) - 1; i >= 0; i-- {
			if !statusFor(calls[i].ID, ctx).done {
				return progressiveVerb(calls[i].Name)
			}
		}
	}
	if len(calls) == 1 {
		return pastVerb(calls[0].Name)
	}
	return fmt.Sprintf("Used %d tools", len(calls))
}

// progressiveVerb is the present-tense label for a tool.
func progressiveVerb(name string) string {
	switch name {
	case "web_search", "atuin_history":
		return "Searching..."
	case "web_scrape":
		return "Scraping..."
	case "read_file":
		return "Reading file..."
	case "edit_file":
		return "Editing file..."
	case "write_file":
		return "Writing file..."
	case "execute_shell_command":
		return "Running command..."
	case "load_skill":
		return "Loading skill..."
	default:
		return "Running " + strings.ReplaceAll(name, "_", " ") + "..."
	}
}

// pastVerb is the past-tense label for a tool.
func pastVerb(name string) string {
	switch name {
	case "web_search", "atuin_history":
		return "Searched"
	case "web_scrape":
		return "Scraped"
	case "read_file":
		return "Read file"
	case "edit_file":
		return "Edited file"
	case "write_file":
		return "Wrote file"
	case "execute_shell_command":
		return "Ran command"
	case "load_skill":
		return "Loaded skill"
	default:
		return "Ran " + strings.ReplaceAll(name, "_", " ")
	}
}

// groupRow is one row under a group header: tree marker, status, content.
func groupRow(first bool, status toolStatus, content string) string {
	marker := "  "
	if first {
		marker = "└ "
	}
	return dimStyle.Render(marker) + statusMarker(status) + content
}

// statusMarker is the 2-column done/failed marker of a group row.
func statusMarker(status toolStatus) string {
	switch {
	case status.isError:
		return errorStyle.Render("✗ ")
	case status.done:
		return toolDoneStyle.Render("✓ ")
	default:
		return "  "
	}
}

// toolErrorView renders a failed tool call: subject, then why.
func toolErrorView(subject, content string) string {
	return errorStyle.Render("✗ " + subject + ": " + errorLabel(content))
}

// renderSingleTool renders the tool calls that keep their own view.
func renderSingleTool(call conversation.ToolCall, ctx renderContext) []string {
	switch call.Name {
	case "execute_shell_command":
		return shellToolView(call, ctx)
	case "edit_file":
		return fileEditToolView(call, ctx)
	case "write_file":
		return fileWriteToolView(call, ctx)
	default:
		status := statusFor(call.ID, ctx)
		if status.isError {
			return []string{toolErrorView(call.Name, status.content)}
		}
		if status.done {
			return []string{toolDone("Ran: "+call.Name, false)}
		}
		return []string{toolPending("Running: "+call.Name, ctx)}
	}
}

// --- Shell ---

func shellToolView(call conversation.ToolCall, ctx renderContext) []string {
	command := inputField(call.Input, "command")
	status := statusFor(call.ID, ctx)
	if status.isError {
		return []string{toolErrorView(command, status.content)}
	}
	var preview *fsm.ShellPreview
	if status.tracked != nil && status.tracked.Preview != nil {
		preview = status.tracked.Preview.Shell
	}
	done := status.done
	if preview != nil && (preview.ExitCode != nil || preview.Interrupted != nil) {
		done = true
	}
	prefix := "Running: "
	if done {
		prefix = "Ran: "
	}
	lines := []string{commandSpinner(prefix, command, done, ctx)}
	if preview == nil {
		return lines
	}
	shown := preview.Lines
	if len(shown) > maxShellPreviewLines {
		shown = shown[len(shown)-maxShellPreviewLines:]
	}
	for i, line := range shown {
		connector := "  "
		if i == 0 {
			connector = "└ "
		}
		lines = append(lines, dimStyle.Render(connector+line))
	}
	if footer := shellFooter(preview, done); footer != "" {
		lines = append(lines, footer)
	}
	return lines
}

// commandSpinner is a width-aware tool status line: the command collapses to
// one line and its middle is elided so both ends stay readable.
func commandSpinner(prefix, command string, done bool, ctx renderContext) string {
	oneLine := strings.Join(strings.Fields(command), " ")
	marker := ctx.spinner
	if marker == "" {
		marker = "⠋"
	}
	markerWidth := lipgloss.Width(marker) + 1
	if done {
		markerWidth = 0
	}
	label := oneLine
	if ctx.width > 0 {
		budget := ctx.width - 2 - lipgloss.Width(prefix) - markerWidth
		if budget < 8 {
			budget = 8
		}
		label = ellipsis.Ellipsize(oneLine, ellipsis.Columns(budget), ellipsis.Middle, "…")
	}
	label = prefix + label
	if done {
		return label
	}
	return toolPendingStyle.Render(marker+" ") + toolPendingStyle.Render(label)
}

func shellFooter(preview *fsm.ShellPreview, done bool) string {
	if preview.Interrupted != nil {
		label := "Interrupted"
		if preview.Interrupted.Kind == fsm.InterruptTimeout {
			label = fmt.Sprintf("Timed out (%ds)", preview.Interrupted.TimeoutSeconds)
		}
		return errorStyle.Bold(true).Render(label)
	}
	if !done {
		return dimStyle.Render("[Ctrl+C] Interrupt")
	}
	if preview.ExitCode != nil {
		style := toolDoneStyle
		if *preview.ExitCode != 0 {
			style = errorStyle
		}
		return style.Render(fmt.Sprintf("Exit code: %d", *preview.ExitCode))
	}
	return ""
}

// --- File edit / write ---

func fileEditToolView(call conversation.ToolCall, ctx renderContext) []string {
	path := displayPath(inputField(call.Input, "file_path"))
	status := statusFor(call.ID, ctx)
	if status.isError {
		return []string{toolErrorView("Edit "+path, status.content)}
	}
	var lines []string
	if status.done {
		lines = append(lines, toolSpinner("Edited: "+path, true, false, ctx))
	} else {
		lines = append(lines, toolSpinner("Editing: "+path, false, false, ctx))
	}
	if status.tracked == nil || status.tracked.Preview == nil {
		return lines
	}
	preview, ok := status.tracked.Preview.Other.(diff.EditPreview)
	if !ok || len(preview.Hunks) == 0 {
		return lines
	}
	lines = append(lines, renderHunks(preview)...)
	return lines
}

// renderHunks renders diff hunks with line-number gutters, as upstream does.
func renderHunks(preview diff.EditPreview) []string {
	gutter := gutterWidth(preview.MaxLineNumber())
	var lines []string
	for _, hunk := range preview.Hunks {
		before, after := hunk.BeforeStart, hunk.AfterStart
		for _, line := range hunk.Lines {
			var number int
			var prefix string
			style := dimStyle
			switch line.Kind {
			case diff.Removed:
				number, prefix, style = before, "-", errorStyle
				before++
			case diff.Added:
				number, prefix, style = after, "+", toolDoneStyle
				after++
			default:
				number, prefix = after, " "
				before++
				after++
			}
			lines = append(lines, "  "+style.Render(fmt.Sprintf("%*d %s%s", gutter, number, prefix, line.Text)))
		}
	}
	return lines
}

func fileWriteToolView(call conversation.ToolCall, ctx renderContext) []string {
	path := displayPath(inputField(call.Input, "file_path"))
	status := statusFor(call.ID, ctx)
	if status.isError {
		return []string{toolErrorView("Write "+path, status.content)}
	}
	var preview *diff.WritePreview
	if status.tracked != nil && status.tracked.Preview != nil {
		if value, ok := status.tracked.Preview.Other.(diff.WritePreview); ok {
			preview = &value
		}
	}
	suffix := ""
	if status.done && preview != nil {
		suffix = fmt.Sprintf(" (%d lines)", preview.TotalLines)
	}
	var lines []string
	if status.done {
		lines = append(lines, toolSpinner("Wrote: "+path+suffix, true, false, ctx))
	} else {
		lines = append(lines, toolSpinner("Writing: "+path, false, false, ctx))
	}
	if preview == nil {
		return lines
	}
	gutter := gutterWidth(preview.TotalLines)
	for index, line := range preview.Lines {
		lines = append(lines, "  "+dimStyle.Render(fmt.Sprintf("%*d %s", gutter, index+1, line)))
	}
	if remaining := preview.RemainingLines(); remaining > 0 {
		lines = append(lines, "  "+dimStyle.Render(fmt.Sprintf("... +%d more lines", remaining)))
	}
	return lines
}

// gutterWidth is the width of the line-number gutter: at least 2 digits plus
// one space.
func gutterWidth(maxLine int) int {
	digits := len(fmt.Sprintf("%d", maxLine))
	if digits < 2 {
		digits = 2
	}
	return digits
}

// --- Suggested command ---

// suggestedCommandView renders a suggest_command tool call.
func suggestedCommandView(input json.RawMessage, ctx renderContext) []string {
	command := inputField(input, "command")
	if command == "" {
		return nil
	}
	danger := inputField(input, "danger")
	dangerNotes := inputField(input, "danger_notes")
	confidence := inputField(input, "confidence")
	confidenceNotes := inputField(input, "confidence_notes")

	isDangerous := danger == "high" || danger == "medium" || danger == "med"
	lowConfidence := confidence == "low" || confidence == "medium" || confidence == "med"

	marker, markerStyle := "$ ", commandMarkerStyle
	if isDangerous || lowConfidence {
		marker, markerStyle = "! ", suggestWarnStyle
	}
	lines := []string{suggestHeaderStyle.Render("  Suggested command:")}
	for i, line := range wrapStyled(commandStyle.Render(command), max(ctx.width-2, 10)) {
		if i == 0 {
			lines = append(lines, markerStyle.Render(marker)+line)
		} else {
			lines = append(lines, "  "+line)
		}
	}
	if isDangerous {
		style, label := dangerStyle(danger), dangerLabel(danger)
		lines = append(lines, "  "+style.Render("Danger: ")+style.Bold(true).Render(label))
		if notes := renderNotes(dangerNotes, ctx); len(notes) > 0 {
			lines = append(lines, notes...)
		}
	}
	if lowConfidence {
		lines = append(lines, "  "+confidenceStyle.Render("Confidence: ")+confidenceStyle.Bold(true).Render(confidenceLabel(confidence)))
		if notes := renderNotes(confidenceNotes, ctx); len(notes) > 0 {
			lines = append(lines, notes...)
		}
	}
	return lines
}

// renderNotes renders markdown notes under a "└" connector.
func renderNotes(notes string, ctx renderContext) []string {
	if strings.TrimSpace(notes) == "" {
		return nil
	}
	rendered := markdownLines(notes, ctx)
	var lines []string
	for i, line := range rendered {
		if i == 0 {
			lines = append(lines, "  "+dimStyle.Render("└")+" "+line)
			continue
		}
		lines = append(lines, "    "+line)
	}
	return lines
}

func dangerStyle(level string) lipgloss.Style {
	switch level {
	case "high":
		return errorStyle
	case "medium", "med":
		return suggestWarnStyle
	default:
		return toolDoneStyle
	}
}

func dangerLabel(level string) string {
	switch level {
	case "high":
		return "High"
	case "medium", "med":
		return "Medium"
	case "low":
		return "Low"
	default:
		return "Unknown"
	}
}

func confidenceLabel(level string) string {
	switch level {
	case "low":
		return "Low"
	case "medium", "med":
		return "Medium"
	case "high":
		return "High"
	default:
		return "Unknown"
	}
}

// --- Out of band ---

// outOfBandOutputView renders one out-of-band block.
func outOfBandOutputView(output conversation.OutOfBandOutput, ctx renderContext) []string {
	var lines []string
	if output.Command != nil && *output.Command != "" {
		lines = append(lines, "  "+commandMarkerStyle.Render(*output.Command))
	}
	for _, line := range markdownLines(output.Content, ctx) {
		lines = append(lines, "  "+line)
	}
	return lines
}
