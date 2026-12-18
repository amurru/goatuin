package tui

// Feature tips shown under the turn indicator, one per turn. Ports upstream
// client/src/tui/tips.rs.

import "time"

// Tip is one hint. Relevant is nil when the tip always applies.
type Tip struct {
	// ID is a stable key.
	ID string
	// Text is rendered after a "tip: " prefix.
	Text string
	// Relevant gates the tip on current session state.
	Relevant func(*TipContext) bool
}

// TipContext is the state a tip's predicate may consult.
type TipContext struct {
	// ModelSet is true when a model is pinned by ai.toml or /model.
	ModelSet bool
	// SendCwd mirrors the opening setting (either spelling).
	SendCwd bool
	// SendLastCommand mirrors the opening setting.
	SendLastCommand bool
	// CommandExecution mirrors the shell-tool capability.
	CommandExecution bool
}

// Tips is the catalogue, in upstream order.
var Tips = []Tip{
	{ID: "esc-interrupt", Text: "press Esc to interrupt a response"},
	{ID: "ctrl-c-interrupt", Text: "Ctrl+C interrupts a running command",
		Relevant: func(ctx *TipContext) bool { return ctx.CommandExecution }},
	{ID: "model", Text: "Atuin AI supports multiple models; try a new one with /model",
		Relevant: func(ctx *TipContext) bool { return !ctx.ModelSet }},
	{ID: "recall", Text: "Press Up/Down to recall messages you've sent this session"},
	{ID: "tab-insert", Text: "Press Tab to place a suggested command in your prompt instead of running it"},
	{ID: "send-cwd", Text: "You can include your working directory in AI requests automatically: set `send_cwd = true` under `[opening]` in ai.toml",
		Relevant: func(ctx *TipContext) bool { return !ctx.SendCwd }},
	{ID: "new-session", Text: "/new archives this session and starts fresh"},
	{ID: "send-last-command", Text: "Send your last command to Atuin AI automatically: set `send_last_command = true` under `[opening]` in ai.toml",
		Relevant: func(ctx *TipContext) bool { return !ctx.SendLastCommand }},
	{ID: "newline", Text: "Shift+Enter or Ctrl+J inserts a newline"},
}

// TipRotation walks Tips in order, skipping tips whose predicate says no.
type TipRotation struct {
	cursor int
}

// NewTipRotation starts at an offset derived from the clock, so long-running
// users do not always see the head of the list.
func NewTipRotation() *TipRotation {
	nanos := time.Now().Nanosecond()
	return &TipRotation{cursor: nanos % max(len(Tips), 1)}
}

// NewTipRotationAt is a fixed start offset, for tests.
func NewTipRotationAt(cursor int) *TipRotation {
	return &TipRotation{cursor: cursor}
}

// Next returns the next relevant tip, or nil when nothing applies.
func (r *TipRotation) Next(ctx *TipContext) *Tip {
	for i := 0; i < len(Tips); i++ {
		index := (r.cursor + i) % len(Tips)
		tip := &Tips[index]
		if tip.Relevant == nil || tip.Relevant(ctx) {
			r.cursor = index + 1
			return tip
		}
	}
	return nil
}
