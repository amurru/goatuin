// Command healthcheck probes a running goatuin server's liveness endpoint.
//
// It exists for the container image (P4-01): the final image is scratch, which
// has no shell, curl, or wget, so a Docker HEALTHCHECK can only exec a static
// binary. The probe is a minimal HTTP/1.1 GET over net.Dial - deliberately not
// net/http, which blueprint 3.2 confines to the server surfaces.
package main

import (
	"bufio"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"strconv"
	"strings"
	"time"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stderr))
}

// run parses flags and returns the process exit code: 0 when the endpoint
// answers 200, 1 on any probe failure, 2 on flag misuse. It is split out from
// main so the contract is testable without spawning a process.
func run(args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("healthcheck", flag.ContinueOnError)
	fs.SetOutput(stderr)
	addr := fs.String("addr", "127.0.0.1:8080", "TCP host:port of the goatuin server")
	path := fs.String("path", "/healthz", "HTTP path to probe")
	timeout := fs.Duration("timeout", 3*time.Second, "dial and response timeout")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if err := probe(*addr, *path, *timeout); err != nil {
		fmt.Fprintf(stderr, "healthcheck: %v\n", err)
		return 1
	}
	return 0
}

// probe performs one HTTP/1.1 GET and accepts only a 200 status line.
func probe(addr, path string, timeout time.Duration) error {
	conn, err := net.DialTimeout("tcp", addr, timeout)
	if err != nil {
		return fmt.Errorf("dial %s: %w", addr, err)
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(timeout)); err != nil {
		return fmt.Errorf("set deadline: %w", err)
	}
	request := "GET " + path + " HTTP/1.1\r\nHost: " + addr + "\r\n" +
		"User-Agent: goatuin-healthcheck\r\nConnection: close\r\n\r\n"
	if _, err := conn.Write([]byte(request)); err != nil {
		return fmt.Errorf("write request: %w", err)
	}
	// Read the whole status line: a single Read may stop mid-line when the
	// response arrives fragmented across TCP segments.
	line, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil && line == "" {
		return fmt.Errorf("read response: %w", err)
	}
	status, err := parseStatusLine(line)
	if err != nil {
		return err
	}
	if status != 200 {
		return fmt.Errorf("GET %s returned %d", path, status)
	}
	return nil
}

// parseStatusLine extracts the numeric status from an "HTTP/1.1 200 OK" line.
func parseStatusLine(response string) (int, error) {
	line, _, _ := strings.Cut(response, "\r\n")
	fields := strings.SplitN(line, " ", 3)
	if len(fields) < 2 || !strings.HasPrefix(fields[0], "HTTP/1.") {
		return 0, fmt.Errorf("malformed status line %q", line)
	}
	code, err := strconv.Atoi(fields[1])
	if err != nil {
		return 0, fmt.Errorf("malformed status code in %q", line)
	}
	return code, nil
}
