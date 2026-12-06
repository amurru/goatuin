package httpapi

// Production HTTP lifecycle (blueprint 3.2/3.10). The server shell in
// server.go owns routing and middleware only; this file owns the listener,
// http.Server, signal handling, and graceful shutdown so cmd/goatuin can stay
// a flag/config/signal shim that never imports net/http.

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/amurru/goatuin/internal/observability"
)

const (
	// defaultShutdownTimeout bounds graceful shutdown so a wedged connection
	// cannot hang the process forever.
	defaultShutdownTimeout = 10 * time.Second
	// defaultReadHeaderTimeout protects the listener from slow-header clients.
	defaultReadHeaderTimeout = 10 * time.Second
)

// ServeOptions configures the production lifecycle.
type ServeOptions struct {
	// Server is the composed CLI surface. Required.
	Server *Server
	// Port is the configured listen port. It is ignored when Listener is set.
	Port int
	// Listener overrides the port-derived listener. Tests pass a loopback
	// ephemeral listener so they never bind the configured port; production
	// leaves it nil and Serve listens on all interfaces at Port.
	Listener net.Listener
	// Logger emits lifecycle lines. Optional.
	Logger *observability.Logger
	// ShutdownTimeout bounds graceful shutdown. Zero or negative selects
	// defaultShutdownTimeout.
	ShutdownTimeout time.Duration
}

// Serve is the production http.Server lifecycle: one constructed server, one
// listener, and a Serve call that returns after shutdown has finished.
type Serve struct {
	server          *http.Server
	listener        net.Listener
	address         string
	logger          *observability.Logger
	shutdownTimeout time.Duration
}

// NewServe builds the lifecycle around a composed Server. Invalid wiring is
// reported as an error so boot can fail with an operator-facing message.
func NewServe(options ServeOptions) (*Serve, error) {
	if options.Server == nil {
		return nil, errors.New("httpapi: ServeOptions.Server is required")
	}

	address := ""
	if options.Listener == nil {
		if options.Port < 1 || options.Port > 65535 {
			return nil, fmt.Errorf("httpapi: port %d is out of range", options.Port)
		}
		address = net.JoinHostPort("", strconv.Itoa(options.Port))
	}

	shutdownTimeout := options.ShutdownTimeout
	if shutdownTimeout <= 0 {
		shutdownTimeout = defaultShutdownTimeout
	}

	return &Serve{
		server: &http.Server{
			Addr:              address,
			Handler:           options.Server.Handler(),
			ReadHeaderTimeout: defaultReadHeaderTimeout,
		},
		listener:        options.Listener,
		address:         address,
		logger:          options.Logger,
		shutdownTimeout: shutdownTimeout,
	}, nil
}

// Serve listens and serves until ctx is cancelled or the process receives
// SIGINT/SIGTERM, then shuts down gracefully within the bounded timeout.
//
// A clean stop (context cancellation, signal, or http.ErrServerClosed) returns
// nil. A bind failure, an unexpected Serve error, or a shutdown timeout is
// returned to the caller.
func (serve *Serve) Serve(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()

	listener := serve.listener
	if listener == nil {
		bound, err := net.Listen("tcp", serve.address)
		if err != nil {
			return fmt.Errorf("httpapi: listen on %s: %w", serve.address, err)
		}
		listener = bound
	}

	if serve.logger != nil {
		serve.logger.Info("[server] listening", "addr", listener.Addr().String())
	}

	serveErr := make(chan error, 1)
	go func() {
		serveErr <- serve.server.Serve(listener)
	}()

	select {
	case err := <-serveErr:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			return fmt.Errorf("httpapi: serve: %w", err)
		}
		return nil
	case <-ctx.Done():
	}

	if serve.logger != nil {
		serve.logger.Info("[server] shutting down", "timeout", serve.shutdownTimeout)
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), serve.shutdownTimeout)
	defer cancel()

	shutdownErr := serve.server.Shutdown(shutdownCtx)
	// Serve returns ErrServerClosed once Shutdown has closed the listener; drain
	// it so the goroutine cannot outlive the call.
	serveResult := <-serveErr

	if shutdownErr != nil {
		// Shutdown gave up waiting; close the remaining connections so the
		// process can exit.
		_ = serve.server.Close()
		return fmt.Errorf("httpapi: graceful shutdown: %w", shutdownErr)
	}
	if serveResult != nil && !errors.Is(serveResult, http.ErrServerClosed) {
		return fmt.Errorf("httpapi: serve: %w", serveResult)
	}
	return nil
}
