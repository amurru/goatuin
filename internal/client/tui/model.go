// Package tui is the interactive frontend: a Bubble Tea (Elm-architecture)
// app over the conversation FSM and the driver.
//
// It ports upstream client/src/tui/ (app.rs, view/, input, recall, slash,
// tips). The Rust original is ratatui + eye-declare v2; this port keeps the
// same split - the FSM is the model, Update is the driver loop, View renders
// the live tail - on Bubble Tea v2 (ADR 0018).
package tui

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"charm.land/bubbles/v2/textarea"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/amurru/goatuin/internal/client/conversation"
	"github.com/amurru/goatuin/internal/client/diff"
	"github.com/amurru/goatuin/internal/client/driver"
	"github.com/amurru/goatuin/internal/client/fsm"
	"github.com/amurru/goatuin/internal/client/permissions"
)

// eventMsg delivers one FSM event from the driver's event channel.
type eventMsg fsm.Event

// spinnerTick advances the busy indicator.
type spinnerTickMsg struct{}

// permissionPrompt is the open permission dialog.
type permissionPrompt struct {
	tool    fsm.ToolCall
	respond func(fsm.PermissionChoice)
	cursor  int
}

// permissionOption is one dialog choice.
type permissionOption struct {
	label  string
	choice fsm.PermissionChoice
}

// permissionOptionsFor ports upstream's permission_options: file edits and
// writes offer a session grant for the file; other tools offer a project rule
// labelled by its scope, which is absent when the project root is home (a
// project rule there would be global).
func permissionOptionsFor(tool fsm.ToolCall, scope permissions.ProjectScope) []permissionOption {
	if _, isFile := tool.ResolvedFilePath(); isFile && (tool.RuleName() == "Write") {
		return []permissionOption{
			{"Allow", fsm.ChoiceAllow},
			{"Allow this file for this session", fsm.ChoiceAllowForSession},
			{"Always allow", fsm.ChoiceAlwaysAllow},
			{"Deny", fsm.ChoiceDeny},
		}
	}
	options := []permissionOption{{"Allow", fsm.ChoiceAllow}}
	switch scope {
	case permissions.ScopeWorkspace:
		options = append(options, permissionOption{"Always allow in this workspace", fsm.ChoiceAlwaysAllowInProject})
	case permissions.ScopeDirectory:
		options = append(options, permissionOption{"Always allow in this directory", fsm.ChoiceAlwaysAllowInProject})
	}
	options = append(options,
		permissionOption{"Always allow", fsm.ChoiceAlwaysAllow},
		permissionOption{"Deny", fsm.ChoiceDeny},
	)
	return options
}

// SlashCommand is one entry of the slash suggestion list.
type SlashCommand struct {
	Name        string
	Description string
	Builtin     bool
}

// Options configures a Model.
type Options struct {
	// InitialPrompt is submitted as the first turn, like upstream's
	// initial_prompt.
	InitialPrompt string
	// ResumeNotice is shown above the input when a session was resumed.
	ResumeNotice string
	// Skills are the discovered skill names, offered as slash commands.
	Skills []string
	// Tips rotates hints under the turn indicator; nil disables them.
	Tips *TipRotation
	// TipContext gates tips on the session's state.
	TipContext TipContext
	// ProjectScope labels the project permission option (and hides it at home).
	ProjectScope permissions.ProjectScope
}

// Model is the Bubble Tea model. It is also the driver's UI, so its callback
// methods run inside Update (the driver only calls them from the event loop).
type Model struct {
	app     *driver.App
	options Options

	width, height int
	input         textarea.Model

	permission   *permissionPrompt
	pickerCursor int
	spinner      int
	status       string

	slashCommands []SlashCommand
	slashCursor   int

	recall      []string
	recallIndex int
	tip         *Tip

	// printedIndex is the first event already committed to scrollback.
	printedIndex int
	// printPending asks Update to commit the finished turn.
	printPending bool
	// quitting stops the program on the next Update.
	quitting bool
}

// New builds the model. Attach must provide the driver App before Init.
func New(options Options) *Model {
	input := textarea.New()
	input.Placeholder = "Ask Atuin anything... (Enter to send, Esc to cancel)"
	input.ShowLineNumbers = false
	input.Prompt = ""
	input.CharLimit = 0

	commands := []SlashCommand{
		{Name: "help", Description: "Show help information", Builtin: true},
		{Name: "model", Description: "Select the AI model for this and future sessions", Builtin: true},
		{Name: "new", Description: "Start a new conversation, archiving the current one", Builtin: true},
	}
	for _, skill := range options.Skills {
		commands = append(commands, SlashCommand{Name: skill, Description: "Run the " + skill + " skill"})
	}

	return &Model{
		options:       options,
		input:         input,
		slashCommands: commands,
		recallIndex:   0,
	}
}

// Attach wires the driver app (which needs this model as its UI).
func (m *Model) Attach(app *driver.App) { m.app = app }

// Init implements tea.Model.
func (m *Model) Init() tea.Cmd {
	focus := m.input.Focus()
	if m.options.InitialPrompt != "" {
		m.app.Send(fsm.UserSubmit{Message: m.options.InitialPrompt})
	}
	return tea.Batch(waitForEvent(m.app.Events()), focus)
}

// waitForEvent reads one event from the driver's channel.
func waitForEvent(events <-chan fsm.Event) tea.Cmd {
	return func() tea.Msg {
		event, ok := <-events
		if !ok {
			return tea.Quit()
		}
		return eventMsg(event)
	}
}

func spinnerTick() tea.Cmd {
	return tea.Tick(120*time.Millisecond, func(time.Time) tea.Msg { return spinnerTickMsg{} })
}

// Update implements tea.Model.
func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		m.layout()
		return m, nil

	case eventMsg:
		return m, m.handleEvent(fsm.Event(msg))

	case spinnerTickMsg:
		if m.inTurn() {
			m.spinner++
			return m, spinnerTick()
		}
		return m, nil

	case tea.KeyPressMsg:
		return m, m.handleKey(msg)
	}

	var command tea.Cmd
	m.input, command = m.input.Update(msg)
	return m, command
}

// View implements tea.Model.
func (m *Model) View() tea.View {
	if m.width == 0 && m.height == 0 {
		return tea.NewView("")
	}
	var builder strings.Builder

	switch {
	case m.permission != nil:
		builder.WriteString(m.renderPermission())
	case m.app != nil && m.app.Fsm.Ctx.ModelPicker != nil:
		builder.WriteString(m.renderPicker())
	default:
		if tail := m.renderTail(); tail != "" {
			builder.WriteString(tail)
			builder.WriteString("\n")
		}
		if m.options.ResumeNotice != "" {
			builder.WriteString(dimStyle.Render(m.options.ResumeNotice))
			builder.WriteString("\n")
		}
		if m.tip != nil {
			builder.WriteString(dimStyle.Render("  tip: " + m.tip.Text))
			builder.WriteString("\n")
		}
		builder.WriteString(m.renderStatus())
		builder.WriteString(m.renderInput())
		builder.WriteString(m.renderHints())
		if suggestions := m.slashSuggestions(); len(suggestions) > 0 {
			builder.WriteString(m.renderSlash(suggestions))
		}
	}
	return tea.NewView(builder.String())
}

// handleEvent feeds one event to the driver and re-arms the reader.
func (m *Model) handleEvent(event fsm.Event) tea.Cmd {
	m.app.HandleEvent(event)

	if m.printPending {
		m.printPending = false
		committed := m.flushPrinted()
		if m.app.Exited() {
			return tea.Sequence(tea.Println(committed), tea.Quit)
		}
		return tea.Batch(tea.Println(committed), waitForEvent(m.app.Events()), m.spinnerIfBusy())
	}
	if m.app.Exited() {
		return tea.Quit
	}
	return tea.Batch(waitForEvent(m.app.Events()), m.spinnerIfBusy())
}

func (m *Model) spinnerIfBusy() tea.Cmd {
	if m.inTurn() {
		return spinnerTick()
	}
	return nil
}

// flushPrinted renders the events not yet committed to scrollback and marks
// them printed.
func (m *Model) flushPrinted() string {
	events := m.app.Fsm.Ctx.Events
	if m.printedIndex > len(events) {
		m.printedIndex = 0
	}
	rendered := renderEvents(events[m.printedIndex:])
	m.printedIndex = len(events)
	return strings.Join(rendered, "\n")
}

func (m *Model) inTurn() bool {
	return m.app != nil && m.app.Fsm.State.IsTurn()
}

func (m *Model) layout() {
	width := m.width - 4
	if width < 20 {
		width = 20
	}
	if width > 120 {
		width = 120
	}
	m.input.SetWidth(width)
	m.input.SetHeight(3)
}

// --- driver.UI implementation ---

// Text is a no-op: the TUI renders streamed text from the FSM in View.
func (m *Model) Text(string) {}

// Status is a no-op: the status is rendered from the FSM state in View.
// (The driver may call it from the stream goroutine, so it must not touch the
// model.)
func (m *Model) Status(string) {}

// ToolCall is a no-op: tool calls are FSM events rendered from state.
func (m *Model) ToolCall(string, json.RawMessage) {}

// AskPermission opens the dialog; the answer arrives from a key press.
func (m *Model) AskPermission(tool fsm.ToolCall, respond func(fsm.PermissionChoice)) {
	m.permission = &permissionPrompt{tool: tool, respond: respond}
}

// TurnEnded commits the finished turn to scrollback and advances the tip.
func (m *Model) TurnEnded() {
	m.printPending = true
	if m.options.Tips != nil {
		m.tip = m.options.Tips.Next(&m.options.TipContext)
	}
}

// --- keys ---

func (m *Model) handleKey(msg tea.KeyPressMsg) tea.Cmd {
	key := msg.String()

	if m.permission != nil {
		return m.handlePermissionKey(key)
	}
	if m.app != nil && m.app.Fsm.Ctx.ModelPicker != nil {
		return m.handlePickerKey(key)
	}

	switch key {
	case "ctrl+c":
		if m.inTurn() {
			if len(m.app.Fsm.Ctx.Tools.ExecutingIDs()) > 0 {
				m.app.Send(fsm.InterruptTools{})
			} else {
				m.app.Send(fsm.Cancel{})
			}
			return nil
		}
		return tea.Quit
	case "ctrl+d":
		if strings.TrimSpace(m.input.Value()) == "" {
			return tea.Quit
		}
	case "esc":
		if m.inTurn() {
			m.app.Send(fsm.Cancel{})
			return nil
		}
		if m.input.Value() != "" {
			m.input.Reset()
			return nil
		}
		return tea.Quit
	case "enter":
		// A failed turn offers retry: the model may have been switched first.
		if m.app != nil && m.app.Fsm.State.IsError() && strings.TrimSpace(m.input.Value()) == "" {
			m.app.Send(fsm.Retry{})
			return nil
		}
		if m.app != nil && m.app.Fsm.State.IsIdle() && m.app.Fsm.State.Confirmation != nil {
			m.app.Send(fsm.ExecuteCommand{})
			return nil
		}
		if strings.TrimSpace(m.input.Value()) == "" {
			if m.app != nil && m.app.Fsm.State.IsIdle() && m.hasSuggestedCommand() {
				m.app.Send(fsm.ExecuteCommand{})
			}
			return nil
		}
		return m.submit()
	case "shift+enter", "ctrl+j":
		m.input.InsertString("\n")
		return nil
	case "tab":
		if suggestion, ok := m.selectedSuggestion(); ok {
			m.input.SetValue("/" + suggestion.Name + " ")
			m.slashCursor = 0
			return nil
		}
		if m.app != nil && m.app.Fsm.State.IsIdle() && m.hasSuggestedCommand() {
			m.app.Send(fsm.InsertCommand{})
		}
		return nil
	case "up":
		if suggestions := m.slashSuggestions(); len(suggestions) > 0 {
			m.slashCursor = (m.slashCursor + len(suggestions) - 1) % len(suggestions)
			return nil
		}
		if m.input.Value() == "" {
			m.recallPrevious()
			return nil
		}
	case "down":
		if suggestions := m.slashSuggestions(); len(suggestions) > 0 {
			m.slashCursor = (m.slashCursor + 1) % len(suggestions)
			return nil
		}
		if m.input.Value() == "" {
			m.recallNext()
			return nil
		}
	}

	var command tea.Cmd
	m.input, command = m.input.Update(msg)
	// The suggestion list changes as the user types; keep the selection valid.
	if suggestions := m.slashSuggestions(); m.slashCursor >= len(suggestions) {
		m.slashCursor = 0
	}
	return command
}

// selectedSuggestion is the highlighted slash command, when the list is open.
func (m *Model) selectedSuggestion() (SlashCommand, bool) {
	suggestions := m.slashSuggestions()
	if len(suggestions) == 0 {
		return SlashCommand{}, false
	}
	cursor := m.slashCursor
	if cursor < 0 || cursor >= len(suggestions) {
		cursor = 0
	}
	return suggestions[cursor], true
}

func (m *Model) handlePermissionKey(key string) tea.Cmd {
	prompt := m.permission
	options := permissionOptionsFor(prompt.tool, m.options.ProjectScope)
	switch key {
	case "up", "k":
		prompt.cursor = (prompt.cursor + len(options) - 1) % len(options)
	case "down", "j":
		prompt.cursor = (prompt.cursor + 1) % len(options)
	case "enter":
		if prompt.cursor >= len(options) {
			prompt.cursor = len(options) - 1
		}
		m.permission = nil
		prompt.respond(options[prompt.cursor].choice)
	case "esc":
		m.permission = nil
		prompt.respond(fsm.ChoiceDeny)
	case "y":
		m.permission = nil
		prompt.respond(fsm.ChoiceAllow)
	}
	return nil
}

func (m *Model) handlePickerKey(key string) tea.Cmd {
	picker := m.app.Fsm.Ctx.ModelPicker
	if picker == nil || picker.List == nil {
		if key == "esc" {
			m.app.Send(fsm.Cancel{})
		}
		return nil
	}
	count := len(picker.List.Models)
	switch key {
	case "up", "k":
		if count > 0 {
			m.pickerCursor = (m.pickerCursor + count - 1) % count
		}
	case "down", "j":
		if count > 0 {
			m.pickerCursor = (m.pickerCursor + 1) % count
		}
	case "enter":
		if count > 0 {
			cursor := m.pickerCursor
			if cursor >= count {
				cursor = count - 1
			}
			m.app.Send(fsm.ModelSelected{Alias: picker.List.Models[cursor].Alias})
		}
	case "esc":
		m.app.Send(fsm.Cancel{})
	}
	return nil
}

// submit sends the input as a user message or runs a slash command.
func (m *Model) submit() tea.Cmd {
	value := strings.TrimSpace(m.input.Value())
	if value == "" {
		return nil
	}
	if strings.HasPrefix(value, "/") {
		m.input.Reset()
		return m.runSlash(value)
	}
	m.recall = append(m.recall, value)
	m.recallIndex = len(m.recall)
	m.input.Reset()
	m.app.Send(fsm.UserSubmit{Message: value})
	return nil
}

func (m *Model) runSlash(value string) tea.Cmd {
	body := strings.TrimPrefix(value, "/")
	name, args, _ := strings.Cut(body, " ")
	switch name {
	case "help":
		m.app.Send(fsm.SlashCommand{Command: "/help", Content: helpText})
	case "model":
		m.app.Send(fsm.OpenModelPicker{})
	case "new":
		m.app.Send(fsm.NewSession{})
	case "quit", "exit":
		return tea.Quit
	default:
		for _, command := range m.slashCommands {
			if command.Name == name && !command.Builtin {
				arguments := strings.TrimSpace(args)
				var argumentsPtr *string
				if arguments != "" {
					argumentsPtr = &arguments
				}
				m.app.Send(fsm.RequestSkillLoad{Name: name, Arguments: argumentsPtr})
				return nil
			}
		}
		m.app.Send(fsm.SlashCommand{Command: "/" + name, Content: "Unknown command: /" + name})
	}
	return nil
}

const helpText = `Atuin AI help:
  /model  pick the model
  /new    start a new session (the old one is archived)
  /help   this help
  /<skill> run a discovered skill

Keys: Enter sends, Shift+Enter adds a line, Tab completes/inserts,
Esc cancels a generation, Ctrl+C interrupts a tool or quits,
Ctrl+D quits an empty prompt.`

// slashSuggestions lists commands matching the current "/query".
func (m *Model) slashSuggestions() []SlashCommand {
	value := m.input.Value()
	if !strings.HasPrefix(value, "/") || strings.Contains(value, " ") {
		return nil
	}
	query := strings.ToLower(strings.TrimPrefix(value, "/"))
	var matches []SlashCommand
	for _, command := range m.slashCommands {
		if strings.Contains(strings.ToLower(command.Name), query) {
			matches = append(matches, command)
		}
	}
	return matches
}

func (m *Model) recallPrevious() {
	if len(m.recall) == 0 || m.recallIndex == 0 {
		return
	}
	m.recallIndex--
	m.input.SetValue(m.recall[m.recallIndex])
	m.input.CursorEnd()
}

func (m *Model) recallNext() {
	if m.recallIndex >= len(m.recall) {
		return
	}
	m.recallIndex++
	if m.recallIndex == len(m.recall) {
		m.input.Reset()
		return
	}
	m.input.SetValue(m.recall[m.recallIndex])
	m.input.CursorEnd()
}

// hasSuggestedCommand reports a suggest_command in this invocation's events.
func (m *Model) hasSuggestedCommand() bool {
	for i := len(m.app.Fsm.Ctx.Events) - 1; i >= m.printedIndex; i-- {
		if call, ok := m.app.Fsm.Ctx.Events[i].(conversation.ToolCall); ok && call.Name == "suggest_command" {
			return true
		}
	}
	return false
}

// renderPermission renders the dialog.
func (m *Model) renderPermission() string {
	var builder strings.Builder
	builder.WriteString(boldStyle.Render("Permission needed") + "\n")
	builder.WriteString(fmt.Sprintf("%s wants to %s.\n\n", m.permission.tool.Name(), m.permission.tool.RuleName()))
	for i, option := range permissionOptionsFor(m.permission.tool, m.options.ProjectScope) {
		cursor := "  "
		style := plainStyle
		if i == m.permission.cursor {
			cursor = "> "
			style = selectedStyle
		}
		builder.WriteString(style.Render(cursor + option.label))
		builder.WriteString("\n")
	}
	builder.WriteString(dimStyle.Render("[Up/Down] choose  [Enter] confirm  [Esc] deny"))
	return builder.String()
}

// renderPicker renders the /model selection list.
func (m *Model) renderPicker() string {
	picker := m.app.Fsm.Ctx.ModelPicker
	if picker.Loading || picker.List == nil {
		return dimStyle.Render("Loading models...")
	}
	var builder strings.Builder
	builder.WriteString(boldStyle.Render("Select a model") + "\n")
	for i, model := range picker.List.Models {
		cursor := "  "
		style := plainStyle
		if i == m.pickerCursor {
			cursor = "> "
			style = selectedStyle
		}
		line := fmt.Sprintf("%s%s - %s", cursor, model.Name, model.Description)
		builder.WriteString(style.Render(line) + "\n")
	}
	builder.WriteString(dimStyle.Render("[Up/Down] choose  [Enter] select  [Esc] cancel"))
	return builder.String()
}

// renderTail renders the current turn's events plus live text and tool state.
func (m *Model) renderTail() string {
	if m.app == nil {
		return ""
	}
	events := m.app.Fsm.Ctx.Events
	if m.printedIndex > len(events) {
		m.printedIndex = 0
	}
	lines := renderEventLines(events[m.printedIndex:])
	if text := m.app.Fsm.Ctx.CurrentResponse; text != "" {
		lines = append(lines, strings.TrimRight(text, " \t\n"))
	}
	for _, tool := range m.app.Fsm.Ctx.Tools.All() {
		if !tool.IsResolved() {
			lines = append(lines, dimStyle.Render(fmt.Sprintf("  ⏳ %s...", tool.Tool.Name())))
			continue
		}
		if tool.Preview == nil {
			continue
		}
		if tool.Preview.Shell != nil {
			preview := tool.Preview.Shell.Lines
			if len(preview) > 4 {
				preview = preview[len(preview)-4:]
			}
			for _, line := range preview {
				lines = append(lines, dimStyle.Render("  │ "+line))
			}
		}
		switch preview := tool.Preview.Other.(type) {
		case diff.EditPreview:
			for _, hunk := range preview.Hunks {
				for _, line := range hunk.Lines {
					switch line.Kind {
					case diff.Added:
						lines = append(lines, diffAddedStyle.Render("  + "+line.Text))
					case diff.Removed:
						lines = append(lines, diffRemovedStyle.Render("  - "+line.Text))
					}
				}
			}
		case diff.WritePreview:
			for _, line := range preview.Lines {
				lines = append(lines, diffAddedStyle.Render("  + "+line))
			}
			if preview.RemainingLines() > 0 {
				lines = append(lines, dimStyle.Render(fmt.Sprintf("  ... %d more lines", preview.RemainingLines())))
			}
		}
	}

	// Keep the tail within the screen: the input and hints need the rest.
	max := m.height - 8
	if max < 3 {
		max = 3
	}
	if len(lines) > max {
		dropped := len(lines) - max
		lines = append([]string{dimStyle.Render(fmt.Sprintf("  ... %d earlier lines", dropped))}, lines[len(lines)-max:]...)
	}
	return strings.Join(lines, "\n")
}

// renderStatus is the spinner/status line of an active turn, or the error.
func (m *Model) renderStatus() string {
	if m.app != nil && m.app.Fsm.State.IsError() {
		return errorStyle.Render("Error: "+m.app.Fsm.State.Err) + "\n"
	}
	if m.app == nil || !m.app.Fsm.State.IsTurn() {
		if m.status != "" {
			defer func() { m.status = "" }()
			return dimStyle.Render(m.status) + "\n"
		}
		return ""
	}
	frames := "⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏"
	frame := string([]rune(frames)[m.spinner%len([]rune(frames))])
	label := m.status
	if label == "" {
		label = "thinking"
	}
	if status := m.app.Fsm.State.Status; status != nil {
		label = string(*status)
	}
	return dimStyle.Render(fmt.Sprintf("%s %s...", frame, label)) + "\n"
}

// renderInput renders the editor box.
func (m *Model) renderInput() string {
	width := m.width
	if width > 124 {
		width = 124
	}
	if width < 24 {
		width = 24
	}
	box := inputStyle.Width(width - 4).Render(m.input.View())
	return box + "\n"
}

// renderHints renders the key hint line.
func (m *Model) renderHints() string {
	var hint string
	switch {
	case m.app != nil && m.app.Fsm.State.IsError():
		hint = "[Enter] retry  [Esc] exit  -  type /model to switch models"
	case m.inTurn():
		hint = "[Esc] cancel  [Ctrl+C] interrupt  [Ctrl+D] quit"
	case m.app != nil && m.app.Fsm.State.IsIdle() && m.app.Fsm.State.Confirmation != nil:
		hint = "[Enter] confirm dangerous command  [Esc] cancel"
	default:
		hint = "[Enter] send  [Tab] insert command  [Esc] cancel  [Ctrl+C] quit"
	}
	return dimStyle.Render(hint) + "\n"
}

// renderSlash renders slash suggestions.
func (m *Model) renderSlash(suggestions []SlashCommand) string {
	if m.slashCursor >= len(suggestions) {
		m.slashCursor = 0
	}
	var builder strings.Builder
	for i, command := range suggestions {
		cursor := "  "
		style := plainStyle
		if i == m.slashCursor {
			cursor = "> "
			style = selectedStyle
		}
		builder.WriteString(style.Render(fmt.Sprintf("%s/%s - %s", cursor, command.Name, command.Description)))
		builder.WriteString("\n")
	}
	return builder.String()
}

// --- styles ---

var (
	boldStyle        = lipgloss.NewStyle().Bold(true)
	dimStyle         = lipgloss.NewStyle().Faint(true)
	plainStyle       = lipgloss.NewStyle()
	selectedStyle    = lipgloss.NewStyle().Foreground(lipgloss.Color("6")).Bold(true)
	userStyle        = lipgloss.NewStyle().Bold(true)
	toolStyle        = lipgloss.NewStyle().Foreground(lipgloss.Color("5"))
	errorStyle       = lipgloss.NewStyle().Foreground(lipgloss.Color("1"))
	inputStyle       = lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(lipgloss.Color("8"))
	diffAddedStyle   = lipgloss.NewStyle().Foreground(lipgloss.Color("2"))
	diffRemovedStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("1"))
)
