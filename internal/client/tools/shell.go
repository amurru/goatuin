package tools

// execute_shell_command: run a command in the user's shell, stream a VT100
// preview, and capture the output for the model.
//
// Ports upstream client/src/tools/mod.rs (ShellToolCall execution).

import (
	"errors"
	"os"
	"os/exec"
	"time"
	"unicode/utf8"

	"github.com/amurru/goatuin/internal/client/ansi"
)

// Preview viewport size for the VT100 emulation.
const (
	previewRows = 10
	previewCols = 120
)

// ExecuteShell runs the call. preview, when non-nil, receives the visible
// screen lines periodically. interrupt, when non-nil, aborts the command's
// whole process group on a receive.
func (e *Executor) ExecuteShell(call ShellCall, preview func([]string), interrupt <-chan struct{}) Outcome {
	start := time.Now()

	command := exec.Command(call.Shell, "-c", call.Command)
	// The TUI owns the terminal: a command cannot prompt on it.
	command.Stdin = nil
	if call.Dir != nil {
		command.Dir = *call.Dir
	}
	ownProcessGroup(command)

	stdoutReader, stdoutWriter, err := os.Pipe()
	if err != nil {
		return Errorf("Failed to spawn command: %v", err)
	}
	stderrReader, stderrWriter, err := os.Pipe()
	if err != nil {
		stdoutReader.Close()
		stdoutWriter.Close()
		return Errorf("Failed to spawn command: %v", err)
	}
	command.Stdout = stdoutWriter
	command.Stderr = stderrWriter

	if err := command.Start(); err != nil {
		stdoutReader.Close()
		stdoutWriter.Close()
		stderrReader.Close()
		stderrWriter.Close()
		return Errorf("Failed to spawn command: %v", err)
	}
	stdoutWriter.Close()
	stderrWriter.Close()

	terminal := ansi.NewTerminal(previewRows, previewCols)
	if preview != nil {
		preview(terminal.Lines())
	}

	type chunk struct {
		stderr bool
		data   []byte
	}
	chunks := make(chan chunk, 16)
	readPipe := func(reader *os.File, isStderr bool) {
		defer reader.Close()
		buffer := make([]byte, 4096)
		for {
			n, err := reader.Read(buffer)
			if n > 0 {
				data := make([]byte, n)
				copy(data, buffer[:n])
				chunks <- chunk{stderr: isStderr, data: data}
			}
			if err != nil {
				chunks <- chunk{stderr: isStderr}
				return
			}
		}
	}
	go readPipe(stdoutReader, false)
	go readPipe(stderrReader, true)

	status := make(chan error, 1)
	go func() { status <- command.Wait() }()

	fullStdout := &tailBuffer{limit: 2 * maxStructuredOutputSize}
	fullStderr := &tailBuffer{limit: 2 * maxStructuredOutputSize}

	stdoutDone, stderrDone, statusDone := false, false, false
	var waitErr error
	interrupted := false
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()

	// Until the shell has exited and its output closed, either of which can
	// come first: a background job can hold the output open after the shell
	// exits, and a command can close its output and keep running.
	for !statusDone || !stdoutDone || !stderrDone {
		select {
		case <-interrupt:
			if !interrupted {
				interrupted = true
				killProcessGroup(command)
			}
			interrupt = nil
		case err := <-status:
			waitErr = err
			statusDone = true
		case received := <-chunks:
			if len(received.data) == 0 {
				if received.stderr {
					stderrDone = true
				} else {
					stdoutDone = true
				}
				continue
			}
			if received.stderr {
				fullStderr.Write(received.data)
			} else {
				fullStdout.Write(received.data)
			}
			terminal.Process(ansi.Onlcr(received.data))
		case <-ticker.C:
			if preview != nil {
				preview(terminal.Lines())
			}
		}
	}

	// A non-zero exit is a normal result in Go's process API (an
	// *exec.ExitError), not a failure to wait, matching Rust's
	// Ok(ExitStatus) for any exit code.
	if waitErr != nil && !interrupted {
		var exitErr *exec.ExitError
		if !errors.As(waitErr, &exitErr) {
			return Errorf("Failed to wait for command: %v", waitErr)
		}
	}
	var exitCode *int
	if command.ProcessState != nil {
		if code := command.ProcessState.ExitCode(); code >= 0 {
			exitCode = &code
		}
	}

	duration := time.Since(start)
	if preview != nil {
		preview(terminal.Lines())
	}

	stdout := tailChars(ansi.ToPlainText(fullStdout.Bytes(), previewRows, previewCols), maxStructuredOutputSize)
	stderr := tailChars(ansi.ToPlainText(fullStderr.Bytes(), previewRows, previewCols), maxStructuredOutputSize)

	return Outcome{
		Kind:           OutcomeStructured,
		Stdout:         stdout,
		Stderr:         stderr,
		ExitCode:       exitCode,
		DurationMS:     uint64(duration.Milliseconds()),
		WasInterrupted: interrupted,
	}
}

// tailBuffer keeps the last limit bytes, trimming once it holds twice that so
// appending stays cheap.
type tailBuffer struct {
	limit int
	data  []byte
}

func (b *tailBuffer) Write(p []byte) {
	b.data = append(b.data, p...)
	if len(b.data) > 2*b.limit {
		b.data = append([]byte(nil), b.data[len(b.data)-b.limit:]...)
	}
}

func (b *tailBuffer) Bytes() []byte {
	if len(b.data) > b.limit {
		return b.data[len(b.data)-b.limit:]
	}
	return b.data
}

// tailChars keeps the last limit bytes of text on a rune boundary.
func tailChars(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	start := len(text) - limit
	for start < len(text) && !utf8.RuneStart(text[start]) {
		start++
	}
	return text[start:]
}
