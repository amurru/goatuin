package tui

import (
	"io"

	tea "charm.land/bubbletea/v2"
)

// ProgramOptions is the terminal wiring for Run.
type ProgramOptions struct {
	Input  io.Reader
	Output io.Writer
}

// Run starts the interactive program. It returns when the user exits or the
// agent resolves an exit action.
func Run(model *Model, options ProgramOptions) error {
	program := tea.NewProgram(model,
		tea.WithInput(options.Input),
		tea.WithOutput(options.Output),
	)
	_, err := program.Run()
	return err
}
