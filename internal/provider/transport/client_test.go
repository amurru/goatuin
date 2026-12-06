package transport

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type staticResolver struct {
	answers map[string][]netip.Addr
	err     error
	calls   int
}

func (r *staticResolver) LookupNetIP(_ context.Context, _, host string) ([]netip.Addr, error) {
	r.calls++
	if r.err != nil {
		return nil, r.err
	}
	addrs, ok := r.answers[host]
	if !ok {
		return nil, fmt.Errorf("no fake answer for %q", host)
	}
	return addrs, nil
}

type resolverFunc func(context.Context, string, string) ([]netip.Addr, error)

func (f resolverFunc) LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error) {
	return f(ctx, network, host)
}

// recordingDialer records the numeric addresses the guarded dialer hands to
// the network layer. A net.Pipe conn stands in for a socket so most tests never
// touch the network.
type recordingDialer struct {
	addresses []string
	failures  int
}

func (r *recordingDialer) dial(_ context.Context, _, address string) (net.Conn, error) {
	r.addresses = append(r.addresses, address)
	if len(r.addresses) <= r.failures {
		return nil, fmt.Errorf("simulated dial failure for %s", address)
	}
	client, server := net.Pipe()
	_ = server.Close()
	return client, nil
}

func newTestDialer(t *testing.T, resolver Resolver) (*guardedDialer, *recordingDialer) {
	t.Helper()
	recorder := &recordingDialer{}
	return newGuardedDialer(resolver, recorder.dial), recorder
}

func TestDialRejectsLiteralForbiddenAddressesWithoutResolver(t *testing.T) {
	resolver := resolverFunc(func(context.Context, string, string) ([]netip.Addr, error) {
		t.Fatal("resolver was called for a literal IP address")
		return nil, nil
	})
	guard, recorder := newTestDialer(t, resolver)

	tests := []struct {
		name    string
		address string
		want    string
	}{
		{name: "metadata ipv4", address: "169.254.169.254:443", want: "169.254.169.254"},
		{name: "mapped metadata", address: "[::ffff:169.254.169.254]:443", want: "169.254.169.254"},
		{name: "alibaba metadata", address: "100.100.100.200:443", want: "100.100.100.200"},
		{name: "oracle metadata", address: "192.0.0.192:443", want: "192.0.0.192"},
		{name: "aws imds ipv6", address: "[fd00:ec2::254]:443", want: "fd00:ec2::254"},
		{name: "unspecified ipv4", address: "0.0.0.0:80", want: "0.0.0.0"},
		{name: "unspecified ipv6", address: "[::]:80", want: "::"},
		{name: "zoned link-local", address: "[fe80::1%eth0]:443", want: "fe80::1"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := guard.dialContext(context.Background(), "tcp", test.address)
			if err == nil {
				t.Fatalf("dialContext(%q) error = nil, want rejection", test.address)
			}
			if !strings.Contains(err.Error(), test.want) {
				t.Fatalf("error = %q, want it to name %q", err.Error(), test.want)
			}
		})
	}

	if len(recorder.addresses) != 0 {
		t.Fatalf("dialed %v, want no connection attempts", recorder.addresses)
	}
}

func TestDialRejectsHostnameResolvingToMetadata(t *testing.T) {
	resolver := &staticResolver{answers: map[string][]netip.Addr{
		"metadata.example": {netip.MustParseAddr("169.254.169.254")},
	}}
	guard, recorder := newTestDialer(t, resolver)

	_, err := guard.dialContext(context.Background(), "tcp", "metadata.example:443")
	if err == nil {
		t.Fatal("dialContext(metadata.example) error = nil, want rejection")
	}
	for _, part := range []string{"metadata.example", "169.254.169.254"} {
		if !strings.Contains(err.Error(), part) {
			t.Fatalf("error = %q, want it to contain %q", err.Error(), part)
		}
	}
	if len(recorder.addresses) != 0 {
		t.Fatalf("dialed %v, want no connection attempts", recorder.addresses)
	}
	if resolver.calls != 1 {
		t.Fatalf("resolver calls = %d, want 1", resolver.calls)
	}
}

func TestDialRejectsMixedAnswers(t *testing.T) {
	resolver := &staticResolver{answers: map[string][]netip.Addr{
		"mixed.example": {
			netip.MustParseAddr("93.184.216.34"),
			netip.MustParseAddr("169.254.169.254"),
		},
	}}
	guard, recorder := newTestDialer(t, resolver)

	_, err := guard.dialContext(context.Background(), "tcp", "mixed.example:443")
	if err == nil {
		t.Fatal("dialContext(mixed.example) error = nil, want fail-closed rejection")
	}
	if !strings.Contains(err.Error(), "169.254.169.254") {
		t.Fatalf("error = %q, want the offending address", err.Error())
	}
	if len(recorder.addresses) != 0 {
		t.Fatalf("dialed %v, want no connection attempts from a mixed answer", recorder.addresses)
	}
}

func TestDialAcceptsMixedLocalAnswers(t *testing.T) {
	resolver := &staticResolver{answers: map[string][]netip.Addr{
		"local.example": {
			netip.MustParseAddr("127.0.0.1"),
			netip.MustParseAddr("10.0.0.5"),
		},
	}}
	guard, recorder := newTestDialer(t, resolver)

	conn, err := guard.dialContext(context.Background(), "tcp", "local.example:443")
	if err != nil {
		t.Fatalf("dialContext(local.example) error = %v", err)
	}
	conn.Close()
	if len(recorder.addresses) != 1 || recorder.addresses[0] != "127.0.0.1:443" {
		t.Fatalf("dialed %v, want exactly [127.0.0.1:443]", recorder.addresses)
	}
}

func TestDialRebindingDoesNotReachForbiddenAddress(t *testing.T) {
	var calls int
	resolver := resolverFunc(func(context.Context, string, string) ([]netip.Addr, error) {
		calls++
		if calls == 1 {
			return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
		}
		return []netip.Addr{netip.MustParseAddr("169.254.169.254")}, nil
	})
	guard, recorder := newTestDialer(t, resolver)

	conn, err := guard.dialContext(context.Background(), "tcp", "rebind.example:443")
	if err != nil {
		t.Fatalf("first dialContext() error = %v", err)
	}
	conn.Close()
	if len(recorder.addresses) != 1 || recorder.addresses[0] != "93.184.216.34:443" {
		t.Fatalf("first dial = %v, want exactly [93.184.216.34:443]", recorder.addresses)
	}

	_, err = guard.dialContext(context.Background(), "tcp", "rebind.example:443")
	if err == nil {
		t.Fatal("second dialContext() error = nil, want rejection after rebinding")
	}
	if !strings.Contains(err.Error(), "169.254.169.254") {
		t.Fatalf("error = %q, want the rebound address", err.Error())
	}
	if len(recorder.addresses) != 1 {
		t.Fatalf("dialed %v after rebinding, want no second connection", recorder.addresses)
	}
}

func TestDialMappedIPv6(t *testing.T) {
	t.Run("mapped metadata rejected", func(t *testing.T) {
		resolver := &staticResolver{answers: map[string][]netip.Addr{
			"mapped.example": {netip.MustParseAddr("::ffff:169.254.169.254")},
		}}
		guard, recorder := newTestDialer(t, resolver)

		_, err := guard.dialContext(context.Background(), "tcp", "mapped.example:443")
		if err == nil {
			t.Fatal("dialContext() error = nil, want rejection")
		}
		if !strings.Contains(err.Error(), "169.254.169.254") {
			t.Fatalf("error = %q, want the mapped address", err.Error())
		}
		if len(recorder.addresses) != 0 {
			t.Fatalf("dialed %v, want no connection attempts", recorder.addresses)
		}
	})

	t.Run("mapped loopback pinned as ipv4", func(t *testing.T) {
		resolver := &staticResolver{answers: map[string][]netip.Addr{
			"mapped-local.example": {netip.MustParseAddr("::ffff:127.0.0.1")},
		}}
		guard, recorder := newTestDialer(t, resolver)

		conn, err := guard.dialContext(context.Background(), "tcp", "mapped-local.example:443")
		if err != nil {
			t.Fatalf("dialContext() error = %v", err)
		}
		conn.Close()
		if len(recorder.addresses) != 1 || recorder.addresses[0] != "127.0.0.1:443" {
			t.Fatalf("dialed %v, want exactly [127.0.0.1:443]", recorder.addresses)
		}
	})
}

func TestDialZoneForms(t *testing.T) {
	resolver := &staticResolver{answers: map[string][]netip.Addr{
		"zoned.example": {netip.MustParseAddr("fe80::1%eth0")},
	}}
	guard, recorder := newTestDialer(t, resolver)

	_, err := guard.dialContext(context.Background(), "tcp", "zoned.example:443")
	if err == nil {
		t.Fatal("dialContext() error = nil, want zoned link-local rejection")
	}
	if !strings.Contains(err.Error(), "fe80::1") {
		t.Fatalf("error = %q, want the zoned address", err.Error())
	}
	if len(recorder.addresses) != 0 {
		t.Fatalf("dialed %v, want no connection attempts", recorder.addresses)
	}
}

func TestDialAcceptsLocalAndULATargetsAndPinsNumericAddress(t *testing.T) {
	tests := []struct {
		name     string
		resolved string
		pinned   string
	}{
		{name: "loopback ipv4", resolved: "127.0.0.1", pinned: "127.0.0.1:443"},
		{name: "loopback ipv6", resolved: "::1", pinned: "[::1]:443"},
		{name: "rfc1918 10/8", resolved: "10.1.2.3", pinned: "10.1.2.3:443"},
		{name: "rfc1918 172.16/12", resolved: "172.16.5.4", pinned: "172.16.5.4:443"},
		{name: "rfc1918 192.168/16", resolved: "192.168.1.9", pinned: "192.168.1.9:443"},
		{name: "ipv6 ula", resolved: "fd12::1", pinned: "[fd12::1]:443"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			resolver := &staticResolver{answers: map[string][]netip.Addr{
				"engine.example": {mustParseAddr(t, test.resolved)},
			}}
			guard, recorder := newTestDialer(t, resolver)

			conn, err := guard.dialContext(context.Background(), "tcp", "engine.example:443")
			if err != nil {
				t.Fatalf("dialContext() error = %v", err)
			}
			conn.Close()
			if len(recorder.addresses) != 1 {
				t.Fatalf("dial addresses = %v, want exactly one", recorder.addresses)
			}
			if recorder.addresses[0] != test.pinned {
				t.Fatalf("dial address = %q, want pinned numeric %q", recorder.addresses[0], test.pinned)
			}
		})
	}
}

func TestDialFallsBackOnlyAcrossValidatedAddresses(t *testing.T) {
	resolver := &staticResolver{answers: map[string][]netip.Addr{
		"multi.example": {
			netip.MustParseAddr("93.184.216.34"),
			netip.MustParseAddr("10.0.0.5"),
		},
	}}
	recorder := &recordingDialer{failures: 1}
	guard := newGuardedDialer(resolver, recorder.dial)

	conn, err := guard.dialContext(context.Background(), "tcp", "multi.example:443")
	if err != nil {
		t.Fatalf("dialContext() error = %v", err)
	}
	conn.Close()
	want := []string{"93.184.216.34:443", "10.0.0.5:443"}
	if len(recorder.addresses) != len(want) {
		t.Fatalf("dial addresses = %v, want %v", recorder.addresses, want)
	}
	for i := range want {
		if recorder.addresses[i] != want[i] {
			t.Fatalf("dial addresses = %v, want %v", recorder.addresses, want)
		}
	}
}

func TestDialResolutionFailureFailsClosed(t *testing.T) {
	t.Run("lookup error", func(t *testing.T) {
		resolver := &staticResolver{err: errors.New("dns unavailable")}
		guard, recorder := newTestDialer(t, resolver)

		_, err := guard.dialContext(context.Background(), "tcp", "down.example:443")
		if err == nil {
			t.Fatal("dialContext() error = nil, want fail-closed rejection")
		}
		if !strings.Contains(err.Error(), "could not be resolved for the SSRF check") {
			t.Fatalf("error = %q, want the fail-closed wording", err.Error())
		}
		if len(recorder.addresses) != 0 {
			t.Fatalf("dialed %v, want no connection attempts", recorder.addresses)
		}
	})

	t.Run("empty answer", func(t *testing.T) {
		resolver := &staticResolver{answers: map[string][]netip.Addr{"empty.example": nil}}
		guard, recorder := newTestDialer(t, resolver)

		_, err := guard.dialContext(context.Background(), "tcp", "empty.example:443")
		if err == nil {
			t.Fatal("dialContext() error = nil, want fail-closed rejection")
		}
		if !strings.Contains(err.Error(), "could not be resolved for the SSRF check") {
			t.Fatalf("error = %q, want the fail-closed wording", err.Error())
		}
		if len(recorder.addresses) != 0 {
			t.Fatalf("dialed %v, want no connection attempts", recorder.addresses)
		}
	})
}

func TestControlRejectsForbiddenAddress(t *testing.T) {
	if err := controlDialAddress(context.Background(), "tcp", "169.254.169.254:443", nil); err == nil {
		t.Fatal("controlDialAddress(169.254.169.254:443) = nil, want rejection")
	}
	if err := controlDialAddress(context.Background(), "tcp", "127.0.0.1:443", nil); err != nil {
		t.Fatalf("controlDialAddress(127.0.0.1:443) error = %v, want acceptance", err)
	}
}

func TestClientPolicy(t *testing.T) {
	client := NewClient(nil)

	if client.Timeout != 0 {
		t.Fatalf("client.Timeout = %v, want 0 (the per-model deadline comes from config via context)", client.Timeout)
	}
	transport, ok := client.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("client.Transport = %T, want *http.Transport", client.Transport)
	}
	if transport.Proxy != nil {
		t.Fatal("transport.Proxy != nil, want environment proxies ignored")
	}

	request, err := http.NewRequest(http.MethodGet, "https://example.com", nil)
	if err != nil {
		t.Fatalf("http.NewRequest() error = %v", err)
	}
	if err := client.CheckRedirect(request, nil); !errors.Is(err, http.ErrUseLastResponse) {
		t.Fatalf("CheckRedirect() = %v, want http.ErrUseLastResponse", err)
	}
}

func TestClientDoesNotFollowRedirects(t *testing.T) {
	var targetHits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		targetHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer target.Close()

	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusFound)
	}))
	defer redirector.Close()

	client := NewClient(nil)
	response, err := client.Get(redirector.URL)
	if err != nil {
		t.Fatalf("client.Get() error = %v, want the 302 response", err)
	}
	defer response.Body.Close()

	if response.StatusCode != http.StatusFound {
		t.Fatalf("status = %d, want %d", response.StatusCode, http.StatusFound)
	}
	if targetHits.Load() != 0 {
		t.Fatalf("redirect target hits = %d, want 0 (Location must not be fetched)", targetHits.Load())
	}
}

func TestClientIgnoresEnvironmentProxy(t *testing.T) {
	var proxyHits atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		proxyHits.Add(1)
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer proxy.Close()

	for _, key := range []string{
		"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY",
		"http_proxy", "https_proxy", "all_proxy",
	} {
		t.Setenv(key, proxy.URL)
	}

	var targetHits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		targetHits.Add(1)
		_, _ = w.Write([]byte("ok"))
	}))
	defer target.Close()

	targetURL, err := url.Parse(target.URL)
	if err != nil {
		t.Fatalf("url.Parse(%q) error = %v", target.URL, err)
	}
	endpoint := "http://model.example:" + targetURL.Port() + "/"

	resolver := &staticResolver{answers: map[string][]netip.Addr{
		"model.example": {netip.MustParseAddr("127.0.0.1")},
	}}
	client := NewClient(resolver)
	response, err := client.Get(endpoint)
	if err != nil {
		t.Fatalf("client.Get() error = %v", err)
	}
	defer response.Body.Close()

	if response.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want %d", response.StatusCode, http.StatusOK)
	}
	if targetHits.Load() != 1 {
		t.Fatalf("target hits = %d, want 1 direct connection", targetHits.Load())
	}
	if proxyHits.Load() != 0 {
		t.Fatalf("proxy hits = %d, want 0 (Proxy must be nil)", proxyHits.Load())
	}
}

func TestTransportPreservesTLSHostname(t *testing.T) {
	certificate := newLocalhostCertificate(t)

	var hits atomic.Int32
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte("ok"))
	}))
	server.TLS = &tls.Config{Certificates: []tls.Certificate{certificate}}
	server.StartTLS()
	defer server.Close()

	serverURL, err := url.Parse(server.URL)
	if err != nil {
		t.Fatalf("url.Parse(%q) error = %v", server.URL, err)
	}

	resolver := &staticResolver{answers: map[string][]netip.Addr{
		"localhost": {netip.MustParseAddr("127.0.0.1")},
	}}
	transport := NewTransport(resolver)
	roots := x509.NewCertPool()
	roots.AddCert(certificate.Leaf)
	transport.TLSClientConfig = &tls.Config{RootCAs: roots}
	client := &http.Client{Transport: transport}

	response, err := client.Get("https://localhost:" + serverURL.Port() + "/")
	if err != nil {
		t.Fatalf("TLS request error = %v, want certificate for localhost to validate", err)
	}
	defer response.Body.Close()

	if response.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want %d", response.StatusCode, http.StatusOK)
	}
	if hits.Load() != 1 {
		t.Fatalf("server hits = %d, want 1", hits.Load())
	}
}

func newLocalhostCertificate(t *testing.T) tls.Certificate {
	t.Helper()

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("ecdsa.GenerateKey() error = %v", err)
	}
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "localhost"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
		DNSNames:              []string{"localhost"},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("x509.CreateCertificate() error = %v", err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatalf("x509.ParseCertificate() error = %v", err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}
}
