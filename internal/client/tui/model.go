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

// SkillCommand is one discovered skill offered as a slash command.
type SkillCommand struct {
	Name        string
	Description string
}

// Options configures a Model.
type Options struct {
	// InitialPrompt is submitted as the first turn, like upstream's
	// initial_prompt.
	InitialPrompt string
	// ResumeNotice is shown above the input when a session was resumed.
	ResumeNotice string
	// Skills are the discovered skills, offered as slash commands.
	Skills []SkillCommand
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
	undo         *undoState

	slashCommands []SlashCommand

	recall recallState
	tip    *Tip

	// responded is the finished turn's summary line, cleared when the next
	// turn starts.
	responded *responded
	// turnStartedAt times the running turn for the responded line.
	turnStartedAt time.Time

	// markdown renders assistant text in the tail and scrollback.
	markdown markdownRenderer

	// printedIndex is the first event already committed to scrollback.
	printedIndex int
	// printPending asks Update to commit the finished turn.
	printPending bool
}

// responded is the post-turn line: how long it took and its tip.
type responded struct {
	elapsed time.Duration
	tip     *Tip
}

// recallState is readline-style recall of the session's submitted messages.
// index is -1 while the editor holds the live draft; draft is stashed on
// entering recall and restored when stepping forward past the newest message.
type recallState struct {
	index int
	draft string
}

// back steps to an older message, stashing current as the draft on entry.
func (r *recallState) back(messages []string, current string) (string, bool) {
	var next int
	if r.index < 0 {
		if len(messages) == 0 {
			return "", false
		}
		next = len(messages) - 1
		r.draft = current
	} else {
		if r.index == 0 {
			return "", false
		}
		next = r.index - 1
	}
	r.index = next
	return messages[next], true
}

// forward steps toward newer messages; past the newest it restores the draft.
func (r *recallState) forward(messages []string) (string, bool) {
	if r.index < 0 {
		return "", false
	}
	next := r.index + 1
	if next >= len(messages) {
		r.index = -1
		return r.draft, true
	}
	r.index = next
	return messages[next], true
}

// reset forgets the position and the draft.
func (r *recallState) reset() {
	r.index = -1
	r.draft = ""
}

// New builds the model. Attach must provide the driver App before Init.
func New(options Options) *Model {
	input := textarea.New()
	input.Placeholder = "Type a message..."
	input.ShowLineNumbers = false
	input.Prompt = ""
	input.CharLimit = 0
	styles := input.Styles()
	styles.Focused.Placeholder = lipgloss.NewStyle().Foreground(lipgloss.Color("8")).Italic(true)
	styles.Blurred.Placeholder = styles.Focused.Placeholder
	// Upstream draws no highlight behind the cursor line.
	styles.Focused.CursorLine = lipgloss.NewStyle()
	styles.Blurred.CursorLine = lipgloss.NewStyle()
	input.SetStyles(styles)

	commands := []SlashCommand{
		{Name: "help", Description: "Show help information", Builtin: true},
		{Name: "model", Description: "Select the AI model to use for this and future sessions", Builtin: true},
		{Name: "new", Description: "Start a new conversation, archiving the current one", Builtin: true},
		{Name: "undo", Description: "Restore a file the agent changed this session", Builtin: true},
	}
	for _, skill := range options.Skills {
		commands = append(commands, SlashCommand{Name: skill.Name, Description: skill.Description})
	}

	return &Model{
		options:       options,
		input:         input,
		slashCommands: commands,
		recall:        recallState{index: -1},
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

	if tail := m.renderTail(); tail != "" {
		builder.WriteString(tail)
		builder.WriteString("\n")
	}

	var picker *fsm.ModelPicker
	if m.app != nil {
		picker = m.app.Fsm.Ctx.ModelPicker
	}
	switch {
	case m.permission != nil:
		builder.WriteString(m.renderPermission())
	case picker != nil && picker.List != nil:
		builder.WriteString(m.renderPicker(picker))
	case m.undo != nil:
		builder.WriteString(m.renderUndo())
	default:
		if picker != nil && picker.Loading {
			builder.WriteString("\n")
			builder.WriteString("  " + toolPendingStyle.Render(m.spinnerGlyph()+" ") + dimStyle.Render("Loading models…"))
			builder.WriteString("\n")
		}
		builder.WriteString(m.renderInputArea())
		builder.WriteString(m.renderSlash(m.slashSuggestions()))
		builder.WriteString(m.renderStatusBar())
	}
	return tea.NewView(builder.String())
}

// handleEvent feeds one event to the driver and re-arms the reader.
func (m *Model) handleEvent(event fsm.Event) tea.Cmd {
	wasBusy := m.inTurn()
	m.app.HandleEvent(event)
	// A turn just started: time it and pull its tip, as upstream does when
	// the FSM goes from idle to busy.
	if !wasBusy && m.inTurn() {
		m.turnStartedAt = time.Now()
		m.responded = nil
		if m.options.Tips != nil {
			m.tip = m.options.Tips.Next(&m.options.TipContext)
		}
	}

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
	rendered := renderEvents(events[m.printedIndex:], m.renderContext())
	m.printedIndex = len(events)
	return strings.Join(rendered, "\n")
}

func (m *Model) inTurn() bool {
	return m.app != nil && m.app.Fsm.State.IsTurn()
}

func (m *Model) layout() {
	width := m.width
	if width < 24 {
		width = 24
	}
	m.input.SetWidth(width - 4)
	m.markdown.setWidth(width - 2)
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

// TurnEnded commits the finished turn to scrollback and records its
// responded line.
func (m *Model) TurnEnded() {
	m.printPending = true
	elapsed := time.Duration(0)
	if !m.turnStartedAt.IsZero() {
		elapsed = time.Since(m.turnStartedAt)
	}
	var tip *Tip
	if m.tip != nil {
		tip, m.tip = m.tip, nil
	}
	m.responded = &responded{elapsed: elapsed, tip: tip}
}

// --- keys ---

func (m *Model) handleKey(msg tea.KeyPressMsg) tea.Cmd {
	key := msg.String()

	if m.permission != nil {
		return m.handlePermissionKey(key)
	}
	if m.undo != nil {
		return m.handleUndoKey(key)
	}
	if m.app != nil && m.app.Fsm.Ctx.ModelPicker != nil && m.app.Fsm.Ctx.ModelPicker.List != nil {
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
		if m.app != nil {
			m.app.Send(fsm.Cancel{})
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
	case "r":
		if m.app != nil && m.app.Fsm.State.IsError() && strings.TrimSpace(m.input.Value()) == "" {
			m.app.Send(fsm.Retry{})
			return nil
		}
	case "shift+enter", "ctrl+j":
		m.input.InsertString("\n")
		return nil
	case "tab":
		if suggestions := m.slashSuggestions(); len(suggestions) > 0 {
			m.input.SetValue("/" + suggestions[0].Name)
			return nil
		}
		if m.app != nil && m.app.Fsm.State.IsIdle() && m.hasSuggestedCommand() {
			m.app.Send(fsm.InsertCommand{})
			return nil
		}
	case "up", "down":
		before := m.input.Cursor()
		var command tea.Cmd
		m.input, command = m.input.Update(msg)
		// A plain Up/Down whose cursor had nowhere to go recalls session
		// messages instead, like upstream.
		if sameCursor(before, m.input.Cursor()) {
			if key == "up" {
				m.recallBack()
			} else {
				m.recallForward()
			}
		}
		return command
	}

	var command tea.Cmd
	m.input, command = m.input.Update(msg)
	return command
}

func (m *Model) handlePermissionKey(key string) tea.Cmd {
	prompt := m.permission
	options := permissionOptionsFor(prompt.tool, m.options.ProjectScope)
	switch key {
	case "up":
		prompt.cursor = (prompt.cursor + len(options) - 1) % len(options)
	case "down":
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
	case "ctrl+c":
		m.permission = nil
		prompt.respond(fsm.ChoiceDeny)
		return tea.Quit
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
	case "ctrl+c":
		return tea.Quit
	case "up":
		if count > 0 {
			m.pickerCursor = (m.pickerCursor + count - 1) % count
		}
	case "down":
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
	m.recall.reset()
	if strings.HasPrefix(value, "/") {
		m.input.Reset()
		return m.runSlash(value)
	}
	m.input.Reset()
	m.app.Send(fsm.UserSubmit{Message: value})
	return nil
}

func (m *Model) runSlash(value string) tea.Cmd {
	body := strings.TrimPrefix(value, "/")
	name, args, _ := strings.Cut(body, " ")
	switch name {
	case "help":
		m.app.Send(fsm.SlashCommand{Command: "/help", Content: m.helpText()})
	case "model":
		m.pickerCursor = 0
		m.app.Send(fsm.OpenModelPicker{})
	case "new":
		m.responded = nil
		m.tip = nil
		m.app.Send(fsm.NewSession{})
	case "undo":
		m.openUndo()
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
		m.app.Send(fsm.SlashCommand{Command: value, Content: "Unknown command: " + value})
	}
	return nil
}

// docsURL is where /help sends the user.
const docsURL = "https://github.com/amurru/goatuin/tree/main/docs"

// helpTemplate is the /help message, ported from upstream's help.md.
const helpTemplate = `Welcome to Atuin AI, an AI assistant in your terminal. You can ask it to generate a shell command for you, or ask general terminal or software questions.

Commands:
{commands}

For more information, see [{docs_url}]({docs_url})`

// helpText fills the template with the registered commands.
func (m *Model) helpText() string {
	commands := make([]string, 0, len(m.slashCommands))
	for _, command := range m.slashCommands {
		commands = append(commands, fmt.Sprintf("- `/%s` - %s", command.Name, command.Description))
	}
	text := strings.ReplaceAll(helpTemplate, "{commands}", strings.Join(commands, "\n"))
	return strings.ReplaceAll(text, "{docs_url}", docsURL)
}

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

// recallMessages is this session's recallable submissions, as upstream
// defines them: user messages, slash invocations (out-of-band with a command)
// and skill invocations.
func (m *Model) recallMessages() []string {
	if m.app == nil {
		return nil
	}
	var messages []string
	for _, event := range m.app.Fsm.Ctx.Events {
		switch typed := event.(type) {
		case conversation.UserMessage:
			messages = append(messages, typed.Content)
		case conversation.OutOfBandOutput:
			if typed.Command != nil && strings.HasPrefix(*typed.Command, "/") {
				messages = append(messages, *typed.Command)
			}
		case conversation.SkillInvocation:
			display := "/" + typed.Name
			if typed.Arguments != nil {
				display += " " + *typed.Arguments
			}
			messages = append(messages, display)
		}
	}
	return messages
}

// recallBack loads the previous session message into the editor.
func (m *Model) recallBack() {
	text, ok := m.recall.back(m.recallMessages(), m.input.Value())
	if !ok {
		return
	}
	m.input.SetValue(text)
	m.input.CursorEnd()
}

// recallForward steps toward newer messages, restoring the draft at the end.
func (m *Model) recallForward() {
	text, ok := m.recall.forward(m.recallMessages())
	if !ok {
		return
	}
	m.input.SetValue(text)
	m.input.CursorEnd()
}

// sameCursor reports two editor cursors at the same position.
func sameCursor(a, b *tea.Cursor) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.X == b.X && a.Y == b.Y
}

// hasSuggestedCommand reports a suggest_command in this invocation's events.
func (m *Model) hasSuggestedCommand() bool {
	if m.app == nil {
		return false
	}
	for i := len(m.app.Fsm.Ctx.Events) - 1; i >= m.printedIndex; i-- {
		if call, ok := m.app.Fsm.Ctx.Events[i].(conversation.ToolCall); ok && call.Name == "suggest_command" {
			return true
		}
	}
	return false
}

// renderPermission renders the permission prompt below the conversation.
// The input area is hidden while it is open, as upstream does.
func (m *Model) renderPermission() string {
	tool := m.permission.tool
	verb, target := permissionVerbAndTarget(tool)
	var builder strings.Builder
	builder.WriteString("\n")
	header := "Atuin AI would like to " + verb + ": " + suggestedTargetStyle.Render(target)
	for _, line := range wrapStyled(header, max(m.width-2, 10)) {
		builder.WriteString("  " + line + "\n")
	}
	for i, option := range permissionOptionsFor(tool, m.options.ProjectScope) {
		if i == m.permission.cursor {
			builder.WriteString("    " + reversedLineStyle.Render(option.label))
		} else {
			builder.WriteString("    " + option.label)
		}
		builder.WriteString("\n")
	}
	return builder.String()
}

// permissionVerbAndTarget is the header of the permission prompt: the
// imperative verb for the tool and what it acts on.
func permissionVerbAndTarget(tool fsm.ToolCall) (verb, target string) {
	name := tool.Name()
	target = tool.DisplayTarget()
	if path, ok := tool.ResolvedFilePath(); ok {
		target = displayPath(path)
	}
	switch name {
	case "read_file":
		verb = "read"
	case "edit_file":
		verb = "edit"
	case "write_file":
		verb = "write to"
	case "execute_shell_command":
		verb = "run"
	case "atuin_history":
		verb = "search your Atuin history for"
	case "load_skill":
		verb = "load skill"
		target += ", which runs the shell commands in it"
	default:
		verb = "use"
		target = name
	}
	if target == "" {
		target = name
	}
	return verb, target
}

// renderPicker renders the /model selection list below the conversation.
func (m *Model) renderPicker(picker *fsm.ModelPicker) string {
	if picker.List == nil {
		return ""
	}
	inUse := picker.List.Default
	if m.app != nil && m.app.Fsm.Ctx.Model != nil {
		inUse = *m.app.Fsm.Ctx.Model
	}
	var builder strings.Builder
	builder.WriteString("\n")
	builder.WriteString("  " + boldStyle.Render("Select a model:") + "\n")
	for i, model := range picker.List.Models {
		marker := ""
		if model.Alias == inUse {
			marker = " (current)"
		}
		label := fmt.Sprintf("%s - %s%s", model.Name, model.Description, marker)
		if i == m.pickerCursor {
			builder.WriteString("    " + reversedLineStyle.Render(label))
		} else {
			builder.WriteString("    " + label)
		}
		builder.WriteString("\n")
	}
	builder.WriteString("  " + dimStyle.Render("[Esc] Cancel") + "\n")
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
	shown := append([]conversation.Event(nil), events[m.printedIndex:]...)
	if text := strings.TrimRight(m.app.Fsm.Ctx.CurrentResponse, " \t\n"); text != "" {
		shown = append(shown, conversation.Text{Content: text})
	}

	var lines []string
	if m.options.ResumeNotice != "" && m.printedIndex == 0 {
		lines = append(lines, resumeNoticeStyle.Render(m.options.ResumeNotice))
	}
	lines = append(lines, renderEvents(shown, m.renderContext())...)

	if m.inTurn() && m.permission == nil {
		lines = append(lines, m.renderWorking()...)
	} else if !m.inTurn() && m.responded != nil {
		lines = append(lines, m.renderResponded()...)
	}
	if m.app.Fsm.State.IsError() {
		lines = append(lines, "")
		lines = append(lines, "  "+errorStyle.Bold(true).Render("Error: ")+errorStyle.Render(m.app.Fsm.State.Err))
	}

	// Keep the tail within the screen: the input area needs the rest.
	max := m.height - 10
	if max < 3 {
		max = 3
	}
	if len(lines) > max {
		dropped := len(lines) - max
		notice := fmt.Sprintf("  ... %d earlier lines", dropped)
		if dropped == 1 {
			notice = "  ... 1 earlier line"
		}
		lines = append([]string{dimStyle.Render(notice)}, lines[len(lines)-max:]...)
	}
	return strings.Join(lines, "\n")
}

// renderContext is the render environment for the current frame.
func (m *Model) renderContext() renderContext {
	tools := make(map[string]*fsm.TrackedTool)
	if m.app != nil && m.app.Fsm.Ctx.Tools != nil {
		for _, tool := range m.app.Fsm.Ctx.Tools.All() {
			tools[tool.ID] = tool
		}
	}
	return renderContext{
		markdown: m.markdown.render,
		width:    m.width,
		spinner:  m.spinnerGlyph(),
		tools:    tools,
	}
}

// spinnerFrames is the busy indicator cycle.
const spinnerFrames = "⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏"

func (m *Model) spinnerGlyph() string {
	frames := []rune(spinnerFrames)
	return string(frames[m.spinner%len(frames)])
}

// renderWorking is the in-flight indicator hung off the last turn: the
// spinner, the status label and the turn's tip.
func (m *Model) renderWorking() []string {
	status := "Thinking"
	if s := m.app.Fsm.State.Status; s != nil {
		status = capitalizeFirst(strings.ReplaceAll(string(*s), "_", " "))
	}
	line := toolPendingStyle.Render(m.spinnerGlyph()+" ") + boldDimStyle.Render(status)
	lines := []string{"", "  " + line}
	if m.tip != nil {
		lines = append(lines, dimStyle.Render("  └ Tip: "+m.tip.Text))
	}
	return lines
}

// renderResponded is the post-turn line: elapsed time and the turn's tip.
func (m *Model) renderResponded() []string {
	lines := []string{"", "  " + dimStyle.Render("Responded in "+formatElapsed(m.responded.elapsed))}
	if m.responded.tip != nil {
		lines = append(lines, dimStyle.Render("  └ Tip: "+m.responded.tip.Text))
	}
	return lines
}

// formatElapsed humanizes a duration the way upstream does: sub-minute in
// seconds, longer as "2m 05s".
func formatElapsed(elapsed time.Duration) string {
	seconds := elapsed.Seconds()
	switch {
	case seconds < 10:
		return fmt.Sprintf("%.1f seconds", seconds)
	case seconds < 60:
		return fmt.Sprintf("%.0f seconds", seconds)
	default:
		total := int(elapsed / time.Second)
		return fmt.Sprintf("%dm %02ds", total/60, total%60)
	}
}

func capitalizeFirst(text string) string {
	if text == "" {
		return text
	}
	return strings.ToUpper(text[:1]) + text[1:]
}

// maxInputRows is how tall the editor grows before scrolling internally.
const maxInputRows = 5

// renderInputArea renders the bordered editor, its title and footer, and the
// command hint line.
func (m *Model) renderInputArea() string {
	width := m.width
	if width < 24 {
		width = 24
	}
	rows := m.input.LineCount()
	if rows < 1 {
		rows = 1
	}
	if rows > maxInputRows {
		rows = maxInputRows
	}
	m.input.SetHeight(rows)
	m.input.SetWidth(width - 4)

	var builder strings.Builder
	builder.WriteString("\n")
	builder.WriteString(panelTop(width, "Generate a command or ask a question", "Atuin AI"))
	builder.WriteString("\n")
	for _, line := range strings.Split(m.input.View(), "\n") {
		builder.WriteString(inputBorderStyle.Render("│") + " " + padTo(line, width-4) + " " + inputBorderStyle.Render("│"))
		builder.WriteString("\n")
	}
	builder.WriteString(panelBottom(width, m.footerText()))
	builder.WriteString("\n")
	if m.hasSuggestedCommand() && strings.TrimSpace(m.input.Value()) == "" {
		builder.WriteString(dimStyle.Render("[Enter] Execute suggested command  [Tab] Insert Command"))
		builder.WriteString("\n")
	}
	return builder.String()
}

// panelTop is the input panel's top border with both titles.
func panelTop(width int, title, right string) string {
	inner := width - 2
	fill := inner - lipgloss.Width("─ "+title+" ") - lipgloss.Width(" "+right+" ─")
	if fill < 1 || width < 12 {
		return inputBorderStyle.Render("╭" + strings.Repeat("─", inner) + "╮")
	}
	return inputBorderStyle.Render("╭─ ") + inputTitleStyle.Render(title) +
		inputBorderStyle.Render(" "+strings.Repeat("─", fill)+" ") +
		inputTitleStyle.Render(right) + inputBorderStyle.Render(" ─╮")
}

// panelBottom is the input panel's bottom border with the footer hint.
func panelBottom(width int, footer string) string {
	inner := width - 2
	if footer == "" {
		return inputBorderStyle.Render("╰" + strings.Repeat("─", inner) + "╯")
	}
	middle := "─ " + footer + " "
	fill := inner - lipgloss.Width(middle) - 1
	if fill < 1 {
		return inputBorderStyle.Render("╰" + strings.Repeat("─", inner) + "╯")
	}
	return inputBorderStyle.Render("╰" + middle + strings.Repeat("─", fill) + "─╯")
}

// padTo right-pads a line to width display columns.
func padTo(line string, width int) string {
	gap := width - lipgloss.Width(line)
	if gap <= 0 {
		return line
	}
	return line + strings.Repeat(" ", gap)
}

// footerText is the contextual hint in the input panel's bottom border.
func (m *Model) footerText() string {
	if m.app == nil {
		return ""
	}
	state := m.app.Fsm.State
	switch {
	case state.IsIdle() && state.Confirmation != nil:
		return "[Enter] Confirm dangerous command  [Esc] Cancel"
	case state.IsIdle():
		if m.hasSuggestedCommand() && strings.TrimSpace(m.input.Value()) == "" {
			return "[Enter] Execute suggested command  [Tab] Insert Command"
		}
		return "[Enter] Send  [Shift+Enter] New line  [Esc] Exit"
	case state.IsTurn():
		return "[Esc] Cancel"
	case state.IsError():
		return "[Enter]/[r] Retry  [Esc] Exit"
	}
	return ""
}

// renderStatusBar is the model line under the input panel.
func (m *Model) renderStatusBar() string {
	model := "default"
	if m.app != nil && m.app.Fsm.Ctx.Model != nil {
		model = *m.app.Fsm.Ctx.Model
	}
	return " Model: " + boldStyle.Render(model) + dimStyle.Render(" (/model to change)") + "\n"
}

// renderSlash renders the top slash suggestions: name in blue with the
// matched span underlined, description after a dash, and the Tab hint on the
// first row.
func (m *Model) renderSlash(suggestions []SlashCommand) string {
	if len(suggestions) == 0 {
		return ""
	}
	query := strings.ToLower(strings.TrimPrefix(m.input.Value(), "/"))
	var builder strings.Builder
	for i, command := range suggestions {
		if i >= 4 {
			break
		}
		name := command.Name
		start, end := 0, 0
		if query != "" {
			if index := strings.Index(strings.ToLower(name), query); index >= 0 {
				start, end = index, index+len(query)
			}
		}
		builder.WriteString(slashNameStyle.Render("/" + name[:start]))
		builder.WriteString(slashMatchStyle.Render(name[start:end]))
		builder.WriteString(slashNameStyle.Render(name[end:]))
		builder.WriteString(" - " + command.Description)
		if i == 0 {
			builder.WriteString(slashHintStyle.Render(" [Tab] Insert"))
		}
		builder.WriteString("\n")
	}
	return builder.String()
}

// --- styles ---

var (
	boldStyle  = lipgloss.NewStyle().Bold(true)
	dimStyle   = lipgloss.NewStyle().Faint(true)
	errorStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("1"))
)
