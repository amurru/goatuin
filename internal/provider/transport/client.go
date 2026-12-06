// Package transport provides the guarded HTTP client used for every upstream
// model request. It enforces the dial-time half of the SSRF policy in
// docs/BLUEPRINT.md section 3.13/DEV-2 and decision D30: the endpoint host is
// resolved once at dial time, every answer is checked, the validated address is
// pinned for the connection, and the address about to be connected is checked
// again in the dialer's Control hook. Resolution failure, an empty answer, or
// any forbidden address in a mixed answer fails the dial closed.
//
// The package also fixes the HTTP policy that keeps the checked destination
// authoritative: redirects are not followed (http.ErrUseLastResponse) and
// environment proxies are ignored (Transport.Proxy is nil), so neither can
// retarget the connection away from the validated address. It does not retry;
// retry policy belongs to P1-08, and a fail-closed resolution error is an
// ordinary pre-stream connection error there.
//
// NewClient intentionally sets no http.Client.Timeout: the per-model total
// deadline from configuration (config.Model.TimeoutSeconds) is applied by the
// driver through the request context, not hard-coded here. Transport-level
// timeouts are the exported Default* values and, because NewTransport returns
// an *http.Transport, callers can tune them on the returned value.
package transport

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"syscall"
	"time"
)

const (
	// DefaultDialTimeout bounds a single TCP connection attempt. It matches
	// the dialer timeout required by P1-12.
	DefaultDialTimeout = 10 * time.Second
	// DefaultTLSHandshakeTimeout bounds the TLS handshake after the guarded
	// connection is established.
	DefaultTLSHandshakeTimeout = 10 * time.Second
	// DefaultIdleConnTimeout bounds how long an idle upstream connection is
	// kept for reuse. Connection reuse is the only DNS cache in the guard.
	DefaultIdleConnTimeout = 90 * time.Second
	// DefaultExpectContinueTimeout bounds waiting for a 100-continue response.
	DefaultExpectContinueTimeout = time.Second
)

// dialFunc is the network connect operation. Production uses *net.Dialer;
// tests inject a recorder so dialing decisions are observable without sockets.
type dialFunc func(ctx context.Context, network, address string) (net.Conn, error)

// guardedDialer resolves, validates, and pins the destination for one
// connection. It holds no DNS cache: each dialContext call performs its own
// lookup unless the address is already a literal IP.
type guardedDialer struct {
	resolver Resolver
	dialer   *net.Dialer
	dial     dialFunc
}

// NewTransport returns an *http.Transport whose DialContext resolves the
// endpoint host once, validates every answer, pins the chosen address, and
// re-checks the address in ControlContext. The proxy is disabled so
// HTTP_PROXY/HTTPS_PROXY/ALL_PROXY cannot hide the destination from the guard.
func NewTransport(r Resolver) *http.Transport {
	guard := newGuardedDialer(r, nil)
	return &http.Transport{
		Proxy:                 nil,
		DialContext:           guard.dialContext,
		ForceAttemptHTTP2:     true,
		TLSHandshakeTimeout:   DefaultTLSHandshakeTimeout,
		IdleConnTimeout:       DefaultIdleConnTimeout,
		ExpectContinueTimeout: DefaultExpectContinueTimeout,
	}
}

// NewClient wraps the guarded transport and disables redirect following: a 3xx
// is returned to the caller with its body unclosed, and Location is never
// fetched, so a redirect cannot change the dial target. The client has no
// overall Timeout; the caller's per-call context supplies the configured
// deadline.
func NewClient(r Resolver) *http.Client {
	return &http.Client{
		Transport: NewTransport(r),
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func newGuardedDialer(r Resolver, dial dialFunc) *guardedDialer {
	if r == nil {
		r = DefaultResolver()
	}

	dialer := &net.Dialer{
		Timeout:        DefaultDialTimeout,
		ControlContext: controlDialAddress,
	}
	guard := &guardedDialer{resolver: r, dialer: dialer}
	if dial != nil {
		guard.dial = dial
	} else {
		guard.dial = func(ctx context.Context, network, address string) (net.Conn, error) {
			return dialer.DialContext(ctx, network, address)
		}
	}
	return guard
}

// dialContext resolves the host exactly once, validates every returned
// address, and pins one of the validated addresses for the connection. A mixed
// answer with any forbidden address is rejected as a whole (fail closed, D30).
func (g *guardedDialer) dialContext(ctx context.Context, network, address string) (net.Conn, error) {
	host, portText, err := net.SplitHostPort(address)
	if err != nil {
		return nil, fmt.Errorf("transport: invalid dial address %q: %w", address, err)
	}
	port, err := strconv.ParseUint(portText, 10, 16)
	if err != nil {
		return nil, fmt.Errorf("transport: invalid dial port in %q: %w", address, err)
	}

	// A literal IP never goes to the resolver; validate and pin it directly.
	if addr, err := netip.ParseAddr(host); err == nil {
		if err := CheckAddr(addr); err != nil {
			return nil, fmt.Errorf("transport: refusing to dial host %q: %w", host, err)
		}
		return g.dial(ctx, network, netip.AddrPortFrom(dialAddr(addr), uint16(port)).String())
	}

	addrs, err := g.resolver.LookupNetIP(ctx, lookupNetwork(network), host)
	if err != nil {
		return nil, fmt.Errorf(
			"transport: host %q could not be resolved for the SSRF check: %w",
			host,
			err,
		)
	}
	if len(addrs) == 0 {
		return nil, fmt.Errorf(
			"transport: host %q could not be resolved for the SSRF check: resolver returned no addresses",
			host,
		)
	}

	validated := make([]netip.Addr, 0, len(addrs))
	for _, addr := range addrs {
		if err := CheckAddr(addr); err != nil {
			return nil, fmt.Errorf("transport: refusing to dial host %q: %w", host, err)
		}
		validated = append(validated, dialAddr(addr))
	}

	// Sequential fallback is allowed only across the already-validated
	// addresses from this single lookup; no address is resolved again.
	var lastErr error
	for _, addr := range validated {
		conn, err := g.dial(ctx, network, netip.AddrPortFrom(addr, uint16(port)).String())
		if err == nil {
			return conn, nil
		}
		lastErr = err
		if ctx.Err() != nil {
			return nil, err
		}
	}
	if lastErr == nil {
		lastErr = errors.New("transport: no validated address was dialable")
	}
	return nil, lastErr
}

// controlDialAddress is the defense-in-depth re-check attached to
// net.Dialer.ControlContext. It runs on the numeric address about to be
// connected, so a future path that forgets to pin still cannot reach a
// forbidden destination.
func controlDialAddress(_ context.Context, _ string, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return fmt.Errorf("transport: SSRF control check: invalid dial address %q: %w", address, err)
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return fmt.Errorf("transport: SSRF control check: non-numeric dial address %q: %w", address, err)
	}
	return CheckAddr(addr)
}

// lookupNetwork maps a dial network to the network expected by LookupNetIP.
func lookupNetwork(network string) string {
	switch network {
	case "tcp4", "udp4", "ip4":
		return "ip4"
	case "tcp6", "udp6", "ip6":
		return "ip6"
	default:
		return "ip"
	}
}
