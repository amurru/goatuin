package tui

// Turn-based rendering of the conversation for the live tail and scrollback.
// Ports upstream client/src/tui/view/mod.rs and turn.rs: events group into
// user, agent and system turns, each with its label, and agent events render
// as markdown text or tool views separated by blank lines.

import (
	"strings"

	"charm.land/lipgloss/v2"

	"github.com/amurru/goatuin/internal/client/conversation"
	"github.com/amurru/goatuin/internal/client/fsm"
)

// markdownFunc renders assistant markdown as terminal lines. A nil func
// renders the text plain.
type markdownFunc func(string) []string

// renderContext carries what rendering needs beyond the event log.
type renderContext struct {
	markdown markdownFunc
	// width is the terminal width in columns.
	width int
	// spinner is the current spinner glyph for pending tools.
	spinner string
	// tools is the tracked tool lifecycle by tool-use ID.
	tools map[string]*fsm.TrackedTool
	// results is the tool result by tool-use ID, filled per rendered slice.
	results map[string]conversation.ToolResult
}

// withEvents indexes the tool results a slice of events carries.
func (ctx renderContext) withEvents(events []conversation.Event) renderContext {
	results := make(map[string]conversation.ToolResult)
	for _, event := range events {
		if result, ok := event.(conversation.ToolResult); ok {
			results[result.ToolUseID] = result
		}
	}
	ctx.results = results
	return ctx
}

// markdownLines renders markdown, falling back to plain lines when no
// renderer is configured.
func markdownLines(text string, ctx renderContext) []string {
	if strings.TrimSpace(text) == "" {
		return nil
	}
	if ctx.markdown != nil {
		if lines := ctx.markdown(text); lines != nil {
			return lines
		}
	}
	return plainLines(text)
}

// padLines prefixes every line.
func padLines(lines []string, prefix string) []string {
	padded := make([]string, len(lines))
	for i, line := range lines {
		padded[i] = prefix + line
	}
	return padded
}

// wrapStyled word-wraps one styled line to width, trimming the padding
// lipgloss adds. It is ANSI-aware, so styled spans survive the wrap.
func wrapStyled(line string, width int) []string {
	if width < 10 || lipgloss.Width(line) <= width {
		return []string{line}
	}
	wrapped := lipgloss.NewStyle().Width(width).Render(line)
	var lines []string
	for _, wrappedLine := range strings.Split(wrapped, "\n") {
		lines = append(lines, strings.TrimRight(wrappedLine, " "))
	}
	return lines
}

// turnKind is the speaker a run of events belongs to.
type turnKind int

const (
	turnUser turnKind = iota
	turnAgent
	turnSystem
)

// viewTurn is one speaker's run of events.
type viewTurn struct {
	kind   turnKind
	events []conversation.Event
}

// groupTurns is upstream's TurnBuilder: a new turn starts when the speaker
// changes (user message or skill invocation, agent text/tool events, system
// out-of-band output). System context is API-only and not rendered.
func groupTurns(events []conversation.Event) []viewTurn {
	var turns []viewTurn
	appendEvent := func(kind turnKind, event conversation.Event) {
		if len(turns) == 0 || turns[len(turns)-1].kind != kind {
			turns = append(turns, viewTurn{kind: kind})
		}
		turns[len(turns)-1].events = append(turns[len(turns)-1].events, event)
	}
	for _, event := range events {
		switch event.(type) {
		case conversation.UserMessage, conversation.SkillInvocation:
			appendEvent(turnUser, event)
		case conversation.Text, conversation.ToolCall, conversation.ToolResult:
			appendEvent(turnAgent, event)
		case conversation.OutOfBandOutput:
			appendEvent(turnSystem, event)
		}
	}
	return turns
}

// renderEvents renders a slice of the conversation log as terminal lines.
func renderEvents(events []conversation.Event, ctx renderContext) []string {
	ctx = ctx.withEvents(events)
	var lines []string
	for i, turn := range groupTurns(events) {
		if i > 0 {
			lines = append(lines, "")
		}
		lines = append(lines, renderTurn(turn, ctx)...)
	}
	return lines
}

// renderEventLines is renderEvents for a slice.
func renderEventLines(events []conversation.Event, ctx renderContext) []string {
	return renderEvents(events, ctx)
}

func renderTurn(turn viewTurn, ctx renderContext) []string {
	switch turn.kind {
	case turnUser:
		lines := []string{userLabelStyle.Render(" You ")}
		for _, event := range turn.events {
			switch typed := event.(type) {
			case conversation.UserMessage:
				lines = append(lines, padLines(plainLines(typed.Content), "  ")...)
			case conversation.SkillInvocation:
				display := "/" + typed.Name
				if typed.Arguments != nil {
					display += " " + *typed.Arguments
				}
				lines = append(lines, padLines([]string{display}, "  ")...)
			}
		}
		return lines
	case turnAgent:
		lines := []string{agentLabelStyle.Render(" Atuin AI ")}
		return append(lines, agentBlocks(turn.events, ctx)...)
	case turnSystem:
		lines := []string{systemLabelStyle.Render(" System ")}
		for _, event := range turn.events {
			if output, ok := event.(conversation.OutOfBandOutput); ok {
				lines = append(lines, outOfBandOutputView(output, ctx)...)
			}
		}
		return lines
	}
	return nil
}

// agentBlocks renders an agent turn's events as blocks separated by blank
// lines, collapsing consecutive same-kind tool calls like upstream.
func agentBlocks(events []conversation.Event, ctx renderContext) []string {
	var lines []string
	appendBlock := func(block []string) {
		if len(block) == 0 {
			return
		}
		if len(lines) > 0 {
			lines = append(lines, "")
		}
		lines = append(lines, block...)
	}

	var pendingKind string
	var pending []conversation.ToolCall
	flush := func() {
		if len(pending) == 0 {
			return
		}
		appendBlock(renderGroup(pendingKind, pending, ctx))
		pending, pendingKind = nil, ""
	}

	for _, event := range events {
		switch typed := event.(type) {
		case conversation.Text:
			flush()
			appendBlock(padLines(markdownLines(typed.Content, ctx), "  "))
		case conversation.ToolCall:
			switch kind := groupKindFor(typed.Name); kind {
			case "suggest":
				flush()
				appendBlock(suggestedCommandView(typed.Input, ctx))
			case "silent":
				flush()
			case "":
				flush()
				appendBlock(padLines(renderSingleTool(typed, ctx), "  "))
			default:
				if pendingKind != kind {
					flush()
					pendingKind = kind
				}
				pending = append(pending, typed)
			}
		}
		// Tool results update the matching call's status through ctx.results.
	}
	flush()
	return lines
}

// --- styles used by the turn renderer ---

var (
	userLabelStyle   = lipgloss.NewStyle().Foreground(lipgloss.Color("6")).Bold(true).Reverse(true)
	agentLabelStyle  = lipgloss.NewStyle().Foreground(lipgloss.Color("3")).Bold(true).Reverse(true)
	systemLabelStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("4")).Bold(true).Reverse(true)

	toolPendingStyle     = lipgloss.NewStyle().Foreground(lipgloss.Color("3"))
	toolDoneStyle        = lipgloss.NewStyle().Foreground(lipgloss.Color("2"))
	suggestHeaderStyle   = lipgloss.NewStyle().Foreground(lipgloss.Color("6"))
	commandMarkerStyle   = lipgloss.NewStyle().Foreground(lipgloss.Color("4"))
	commandStyle         = lipgloss.NewStyle().Foreground(lipgloss.Color("2"))
	suggestWarnStyle     = lipgloss.NewStyle().Foreground(lipgloss.Color("3"))
	confidenceStyle      = lipgloss.NewStyle().Foreground(lipgloss.Color("4"))
	reversedLineStyle    = lipgloss.NewStyle().Reverse(true)
	resumeNoticeStyle    = lipgloss.NewStyle().Faint(true).Italic(true)
	boldDimStyle         = lipgloss.NewStyle().Bold(true).Faint(true)
	slashNameStyle       = lipgloss.NewStyle().Foreground(lipgloss.Color("4"))
	slashMatchStyle      = lipgloss.NewStyle().Foreground(lipgloss.Color("4")).Underline(true)
	slashHintStyle       = lipgloss.NewStyle().Faint(true).Italic(true)
	inputBorderStyle     = lipgloss.NewStyle().Foreground(lipgloss.Color("8"))
	inputTitleStyle      = lipgloss.NewStyle().Foreground(lipgloss.Color("7")).Bold(true)
	suggestedTargetStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("3"))
)
