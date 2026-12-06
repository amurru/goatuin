package httpapi

import (
	"context"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/amurru/goatuin/internal/engine/driver"
)

// loopbackListener binds an ephemeral loopback port so lifecycle tests never
// touch the configured port. NewServe's Port path (all interfaces) is exercised
// only by production boot; the listener injection keeps the tests hermetic.
func loopbackListener(t *testing.T) net.Listener {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen(loopback) error = %v", err)
	}
	return listener
}

func testSurface(t *testing.T, chat ChatHandler) *Server {
	t.Helper()
	surface, err := New(Options{
		SnapshotSource: NewStaticSource(mustSnapshot(t, serverTestConfig)),
		Logger:         discardLogger(t),
		Chat:           chat,
		Models:         NewModels(),
	})
	if err != nil {
		t.Fatalf("httpapi.New() error = %v", err)
	}
	return surface
}

// TestServeBootsOnLoopbackAndShutsDownCleanly proves the production boot shape:
// a composed server, one listener, a served request, and a clean return after
// context cancellation with the listener closed.
func TestServeBootsOnLoopbackAndShutsDownCleanly(t *testing.T) {
	logger := discardLogger(t)
	surface := testSurface(t, NewController(driver.New(nil), logger))
	listener := loopbackListener(t)

	lifecycle, err := NewServe(ServeOptions{
		Server:   surface,
		Listener: listener,
		Logger:   logger,
	})
	if err != nil {
		t.Fatalf("NewServe() error = %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- lifecycle.Serve(ctx) }()

	client := &http.Client{Timeout: 5 * time.Second}
	response, err := client.Get("http://" + listener.Addr().String() + RouteHealthz)
	if err != nil {
		cancel()
		t.Fatalf("GET %s error = %v", RouteHealthz, err)
	}
	_, _ = io.Copy(io.Discard, response.Body)
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK {
		cancel()
		t.Fatalf("GET %s status = %d, want %d", RouteHealthz, response.StatusCode, http.StatusOK)
	}

	cancel()
	select {
	case serveErr := <-done:
		if serveErr != nil {
			t.Fatalf("Serve() error = %v, want nil after clean cancellation", serveErr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve() did not return after context cancellation")
	}

	if conn, dialErr := net.DialTimeout("tcp", listener.Addr().String(), 500*time.Millisecond); dialErr == nil {
		_ = conn.Close()
		t.Fatal("listener still accepting connections after shutdown")
	}
}

// TestServeGracefulShutdownWaitsForInflightRequest proves shutdown is graceful,
// not abrupt: an in-flight handler finishes and the request still succeeds
// after the stop signal.
func TestServeGracefulShutdownWaitsForInflightRequest(t *testing.T) {
	logger := discardLogger(t)
	started := make(chan struct{})
	release := make(chan struct{})
	var startOnce sync.Once

	blocking := chatHandlerFunc(func(writer http.ResponseWriter, _ *http.Request, _ *Scope) {
		startOnce.Do(func() { close(started) })
		<-release
		writer.Header().Set("Content-Type", "application/json")
		writer.WriteHeader(http.StatusOK)
		_, _ = writer.Write([]byte(`{}`))
	})

	surface := testSurface(t, blocking)
	listener := loopbackListener(t)
	lifecycle, err := NewServe(ServeOptions{Server: surface, Listener: listener, Logger: logger})
	if err != nil {
		t.Fatalf("NewServe() error = %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- lifecycle.Serve(ctx) }()

	requestDone := make(chan error, 1)
	go func() {
		client := &http.Client{Timeout: 10 * time.Second}
		response, requestErr := client.Post(
			"http://"+listener.Addr().String()+RouteChat,
			"application/json",
			strings.NewReader(`{"messages":[]}`),
		)
		if requestErr != nil {
			requestDone <- requestErr
			return
		}
		defer func() { _ = response.Body.Close() }()
		_, _ = io.Copy(io.Discard, response.Body)
		if response.StatusCode != http.StatusOK {
			requestDone <- &statusError{status: response.StatusCode}
			return
		}
		requestDone <- nil
	}()

	select {
	case <-started:
	case <-time.After(5 * time.Second):
		cancel()
		t.Fatal("chat handler never started")
	}

	cancel()
	// Shutdown must be waiting on the in-flight handler, so Serve cannot return.
	select {
	case serveErr := <-done:
		close(release)
		t.Fatalf("Serve() returned before the in-flight request finished: %v", serveErr)
	case <-time.After(200 * time.Millisecond):
	}

	close(release)

	select {
	case requestErr := <-requestDone:
		if requestErr != nil {
			t.Fatalf("in-flight request error = %v, want 200", requestErr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("in-flight request did not finish")
	}

	select {
	case serveErr := <-done:
		if serveErr != nil {
			t.Fatalf("Serve() error = %v, want nil after graceful shutdown", serveErr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve() did not return after graceful shutdown")
	}
}

// statusError is a tiny assertion helper so the request goroutine can report a
// non-200 without calling t.Fatalf off the test goroutine.
type statusError struct{ status int }

func (err *statusError) Error() string {
	return "unexpected status " + http.StatusText(err.status)
}

func TestNewServeRejectsInvalidWiring(t *testing.T) {
	if _, err := NewServe(ServeOptions{}); err == nil {
		t.Fatal("NewServe(nil server) error = nil, want error")
	}

	logger := discardLogger(t)
	surface := testSurface(t, nil)
	if _, err := NewServe(ServeOptions{Server: surface, Port: 70000}); err == nil {
		t.Fatal("NewServe(out-of-range port) error = nil, want error")
	}
	if _, err := NewServe(ServeOptions{Server: surface, Port: 0}); err == nil {
		t.Fatal("NewServe(zero port) error = nil, want error")
	}
	// A listener makes the port irrelevant, so a zero port is accepted there.
	if _, err := NewServe(ServeOptions{Server: surface, Listener: loopbackListener(t), Logger: logger}); err != nil {
		t.Fatalf("NewServe(with listener) error = %v", err)
	}
}
