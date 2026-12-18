// Package tuitest holds pty-driven end-to-end tests for the atuin-ai binary.
//
// It is test-only: this directory contains no production files, so nothing
// here is ever linked into a shipped binary. It is permitted to start a
// process (ADR 0020's test-only amendment) because driving a real terminal
// requires a real pty and a real binary.
package tuitest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/creack/pty"
)

// lockedBuffer is a concurrency-safe terminal output buffer.
type lockedBuffer struct {
	mu     sync.Mutex
	buffer bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buffer.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buffer.String()
}

// ansiSequence matches CSI sequences (with private markers) and OSC strings.
var ansiSequence = regexp.MustCompile("\x1b\\[[0-9;?$>!]*[A-Za-z]|\x1b\\][^\x07\x1b]*(\x07|\x1b\\\\ )|\x1b[()][A-Z0-9]|\x1b[=>]")

// stripANSI removes terminal control sequences so text assertions see what a
// user reads.
func stripANSI(text string) string {
	return ansiSequence.ReplaceAllString(text, "")
}

// waitFor polls until the rendered output contains substring or the deadline
// passes.
func waitFor(t *testing.T, output *lockedBuffer, substring string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if strings.Contains(stripANSI(output.String()), substring) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %q; output so far:\n%s", substring, stripANSI(output.String()))
}

// buildBinary compiles cmd/atuin-ai into a temp dir.
func buildBinary(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "atuin-ai")
	cmd := exec.Command("go", "build", "-o", path, "../../../cmd/atuin-ai")
	cmd.Dir = "."
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, output)
	}
	return path
}

// fakeServer answers one chat turn with a streamed text and done.
func fakeServer(t *testing.T, answer string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var request struct {
			Messages []struct {
				Content any `json:"content"`
			} `json:"messages"`
		}
		_ = json.Unmarshal(body, &request)
		w.Header().Set("content-type", "text/event-stream")
		w.Header().Set("x-atuin-ai-session-id", "pty-session")
		text, _ := json.Marshal(map[string]string{"content": answer})
		fmt.Fprintf(w, "event: text\ndata: %s\n\n", text)
		fmt.Fprintf(w, "event: done\ndata: {\"session_id\":\"pty-session\"}\n\n")
	}))
}

// TestTUIRoundTrip drives the real binary through a pty: type a message,
// submit it, see the streamed answer, then quit with Ctrl+D.
func TestTUIRoundTrip(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("pty tests are unix-only")
	}
	binary := buildBinary(t)
	server := fakeServer(t, "hello from the pty")
	defer server.Close()

	home := t.TempDir()
	cmd := exec.Command(binary, "inline", "--api-endpoint", server.URL)
	cmd.Env = append(os.Environ(),
		"HOME="+home,
		"ATUIN_HOME="+home,
		"TERM=xterm-256color",
	)
	terminal, err := pty.StartWithSize(cmd, &pty.Winsize{Rows: 24, Cols: 80})
	if err != nil {
		t.Skipf("cannot start a pty: %v", err)
	}
	defer terminal.Close()

	output := &lockedBuffer{}
	go func() { _, _ = io.Copy(output, terminal) }()

	// The TUI renders its input box before reading keys.
	waitFor(t, output, "Ask Atuin anything", 10*time.Second)

	if _, err := terminal.Write([]byte("hello there\r")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, output, "hello from the pty", 10*time.Second)

	// Ctrl+D on an empty prompt quits.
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
