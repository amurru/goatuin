package cli

// Plain-line mode: the driver's UI on stdin/stdout. It is the C1 stand-in for
// the TUI (C3) and stays as a usable fallback when the terminal is not
// interactive.

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/amurru/goatuin/internal/client/fsm"
)

// plainUI renders the conversation as lines and reads decisions from stdin.
type plainUI struct {
	reader *bufio.Reader
	out    io.Writer
	hook   bool
}

func newPlainUI(reader *bufio.Reader, out io.Writer, hook bool) *plainUI {
	return &plainUI{reader: reader, out: out, hook: hook}
}

func (u *plainUI) Text(chunk string) {
	fmt.Fprint(u.out, chunk)
}

func (u *plainUI) Status(status string) {
	fmt.Fprintf(u.out, "\n[%s]\n", status)
}

func (u *plainUI) ToolCall(name string, input json.RawMessage) {
	display := string(input)
	if len(display) > 200 {
		display = display[:200] + "..."
	}
	fmt.Fprintf(u.out, "\n[%s] %s\n", name, display)
}

func (u *plainUI) TurnEnded() {
	fmt.Fprintln(u.out)
}

// AskPermission prompts for a tool decision and answers immediately.
// Anything but an explicit allow is a deny.
func (u *plainUI) AskPermission(tool fsm.ToolCall, respond func(fsm.PermissionChoice)) {
	fmt.Fprintf(u.out, "\nAllow %s? [y] once, [a] this session, [p] always in project, [g] always global, [n] deny: ", tool.RuleName())
	line, ok := u.readLine()
	if !ok {
		respond(fsm.ChoiceDeny)
		return
	}
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes":
		respond(fsm.ChoiceAllow)
	case "a":
		respond(fsm.ChoiceAllowForSession)
	case "p":
		respond(fsm.ChoiceAlwaysAllowInProject)
	case "g":
		respond(fsm.ChoiceAlwaysAllow)
	default:
		respond(fsm.ChoiceDeny)
	}
}

func (u *plainUI) readLine() (string, bool) {
	line, err := u.reader.ReadString('\n')
	if err != nil && line == "" {
		return "", false
	}
	return strings.TrimRight(line, "\r\n"), true
}
