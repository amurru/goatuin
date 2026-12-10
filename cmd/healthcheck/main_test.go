package main

import (
	"bytes"
	"net"
	"strings"
	"testing"
	"time"
)

// fakeServer listens on a loopback port and answers each connection with the
// given raw response, so probe is exercised over a real TCP socket.
func fakeServer(t *testing.T, response string) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			request := make([]byte, 512)
			_, _ = conn.Read(request)
			_, _ = conn.Write([]byte(response))
			conn.Close()
		}
	}()
	return listener.Addr().String()
}

func TestProbeAccepts200(t *testing.T) {
	addr := fakeServer(t, "HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nok")
	if err := probe(addr, "/healthz", time.Second); err != nil {
		t.Fatalf("probe() = %v, want nil for a 200", err)
	}
}

func TestProbeRejectsNon200(t *testing.T) {
	addr := fakeServer(t, "HTTP/1.1 503 Service Unavailable\r\nContent-Length: 0\r\n\r\n")
	err := probe(addr, "/healthz", time.Second)
	if err == nil {
		t.Fatal("probe() = nil, want an error for a 503")
	}
	if !strings.Contains(err.Error(), "returned 503") {
		t.Errorf("error = %q, want the status code named", err)
	}
}

func TestProbeRejectsMalformedResponse(t *testing.T) {
	addr := fakeServer(t, "not http at all\r\n\r\n")
	if err := probe(addr, "/healthz", time.Second); err == nil {
		t.Fatal("probe() = nil, want an error for a malformed response")
	}
}

func TestProbeDialFailure(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	addr := listener.Addr().String()
	listener.Close()

	if err := probe(addr, "/healthz", 200*time.Millisecond); err == nil {
		t.Fatal("probe() = nil, want a dial error on a closed port")
	}
}

// TestProbeFragmentedStatusLine pins the bufio read: a status line split
// across TCP writes must still parse, where a single Read would see only the
// first fragment.
func TestProbeFragmentedStatusLine(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { listener.Close() })
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		request := make([]byte, 512)
		_, _ = conn.Read(request)
		_, _ = conn.Write([]byte("HTTP/1.1 2"))
		time.Sleep(20 * time.Millisecond)
		_, _ = conn.Write([]byte("00 OK\r\nContent-Length: 0\r\n\r\n"))
		conn.Close()
	}()

	if err := probe(listener.Addr().String(), "/healthz", time.Second); err != nil {
		t.Fatalf("probe() = %v, want nil for a fragmented 200 status line", err)
	}
}

// TestProbeTimeoutOnSilentServer pins the deadline: a server that accepts but
// never responds must fail within the timeout, not hang.
func TestProbeTimeoutOnSilentServer(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { listener.Close() })
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		request := make([]byte, 512)
		_, _ = conn.Read(request)
		time.Sleep(2 * time.Second)
		conn.Close()
	}()

	start := time.Now()
	err = probe(listener.Addr().String(), "/healthz", 100*time.Millisecond)
	if err == nil {
		t.Fatal("probe() = nil, want a timeout error from a silent server")
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Errorf("probe took %v; the 100ms deadline did not apply", elapsed)
	}
}

func TestParseStatusLine(t *testing.T) {
	tests := []struct {
		name     string
		response string
		want     int
		wantErr  bool
	}{
		{name: "ok", response: "HTTP/1.1 200 OK\r\n", want: 200},
		{name: "unavailable", response: "HTTP/1.0 503 Service Unavailable\r\n", want: 503},
		{name: "no reason", response: "HTTP/1.1 204\r\n", want: 204},
		{name: "not http", response: "garbage\r\n", wantErr: true},
		{name: "no code", response: "HTTP/1.1\r\n", wantErr: true},
		{name: "non numeric", response: "HTTP/1.1 OK\r\n", wantErr: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := parseStatusLine(test.response)
			if test.wantErr {
				if err == nil {
					t.Fatalf("parseStatusLine(%q) = %d, want an error", test.response, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseStatusLine(%q) error = %v", test.response, err)
			}
			if got != test.want {
				t.Errorf("parseStatusLine(%q) = %d, want %d", test.response, got, test.want)
			}
		})
	}
}

func TestRunExitCodes(t *testing.T) {
	addr := fakeServer(t, "HTTP/1.1 200 OK\r\nContent-Length: 0\r\n\r\n")
	var stderr bytes.Buffer

	if code := run([]string{"-addr", addr}, &stderr); code != 0 {
		t.Errorf("run(healthy) = %d, want 0 (stderr %q)", code, stderr.String())
	}

	stderr.Reset()
	if code := run([]string{"-bogus"}, &stderr); code != 2 {
		t.Errorf("run(bad flag) = %d, want 2", code)
	}

	stderr.Reset()
	if code := run([]string{"-addr", "127.0.0.1:1", "-timeout", "100ms"}, &stderr); code != 1 {
		t.Errorf("run(unreachable) = %d, want 1", code)
	}
	if !strings.Contains(stderr.String(), "healthcheck:") {
		t.Errorf("stderr = %q, want the failure reported", stderr.String())
	}
}
