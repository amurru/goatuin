package tuitest

// Regression test for the shell-widget flow: the widget hands the agent a
// non-terminal stdin (command substitution can redirect it), while the
// keyboard is still on the controlling terminal.

import (
	"io"
	"os"
	"os/exec"
	"runtime"
	"syscall"
	"testing"
	"time"

	"github.com/creack/pty"
)

// TestTUIRunsFromTTYWhenStdinIsRedirected starts the binary with a regular
// file as stdin and a pty as stdout/stderr plus controlling terminal. The TUI
// must read keys from /dev/tty instead of failing on the non-pollable stdin.
func TestTUIRunsFromTTYWhenStdinIsRedirected(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("pty tests are unix-only")
	}
	binary := buildBinary(t)
	server := fakeServer(t, "hello from the tty")
	defer server.Close()

	stdin, err := os.CreateTemp(t.TempDir(), "stdin")
	if err != nil {
		t.Fatal(err)
	}
	defer stdin.Close()

	home := t.TempDir()
	cmd := exec.Command(binary, "inline", "--api-endpoint", server.URL)
	cmd.Env = append(os.Environ(), "HOME="+home, "ATUIN_HOME="+home, "TERM=xterm-256color")
	cmd.Stdin = stdin
	// The controlling terminal is the pty on the child's stdout (fd 1).
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 1}
	terminal, err := pty.StartWithSize(cmd, &pty.Winsize{Rows: 24, Cols: 80})
	if err != nil {
		t.Skipf("cannot start a pty: %v", err)
	}
	defer terminal.Close()

	output := &lockedBuffer{}
	go func() { _, _ = io.Copy(output, terminal) }()

	// The TUI renders its input box before reading keys.
	waitFor(t, output, "Type a message", 10*time.Second)

	if _, err := terminal.Write([]byte("hello there\r")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, output, "hello from the tty", 10*time.Second)

	time.Sleep(100 * time.Millisecond)
	if _, err := terminal.Write([]byte{0x04}); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatalf("binary did not exit after Ctrl+D; output:\n%s", output.String())
	}
}
