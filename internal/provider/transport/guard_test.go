package transport

import (
	"net/netip"
	"strings"
	"testing"
)

func mustParseAddr(t *testing.T, value string) netip.Addr {
	t.Helper()
	addr, err := netip.ParseAddr(value)
	if err != nil {
		t.Fatalf("netip.ParseAddr(%q) error = %v", value, err)
	}
	return addr
}

// TestCheckAddrPinnedTable drives the reject/allow classification directly. A
// silent widening or narrowing of the policy fails here.
func TestCheckAddrPinnedTable(t *testing.T) {
	tests := []struct {
		name       string
		addr       string
		wantReject bool
	}{
		// Rejected: link-local IPv4 (includes 169.254.169.254 and
		// 169.254.170.2).
		{name: "link-local ipv4", addr: "169.254.0.1", wantReject: true},
		{name: "aws imds ipv4", addr: "169.254.169.254", wantReject: true},
		{name: "aws ecs metadata ipv4", addr: "169.254.170.2", wantReject: true},
		// Rejected: other known cloud-metadata endpoints.
		{name: "alibaba metadata", addr: "100.100.100.200", wantReject: true},
		{name: "oracle metadata", addr: "192.0.0.192", wantReject: true},
		{name: "aws imds ipv6", addr: "fd00:ec2::254", wantReject: true},
		// Rejected: link-local IPv6, bare and zoned.
		{name: "link-local ipv6", addr: "fe80::1", wantReject: true},
		{name: "zoned link-local ipv6", addr: "fe80::1%eth0", wantReject: true},
		// Rejected: unspecified and multicast.
		{name: "unspecified ipv4", addr: "0.0.0.0", wantReject: true},
		{name: "unspecified ipv6", addr: "::", wantReject: true},
		{name: "multicast ipv4", addr: "224.0.0.1", wantReject: true},
		// Rejected: IPv4-mapped IPv6 spellings.
		{name: "mapped link-local", addr: "::ffff:169.254.169.254", wantReject: true},
		{name: "mapped alibaba metadata", addr: "::ffff:100.100.100.200", wantReject: true},
		// Allowed: loopback, RFC1918, ULA, and global unicast.
		{name: "loopback ipv4", addr: "127.0.0.1", wantReject: false},
		{name: "loopback ipv6", addr: "::1", wantReject: false},
		{name: "rfc1918 10/8", addr: "10.1.2.3", wantReject: false},
		{name: "rfc1918 172.16/12", addr: "172.16.5.4", wantReject: false},
		{name: "rfc1918 192.168/16", addr: "192.168.1.9", wantReject: false},
		{name: "ipv6 ula", addr: "fd12::1", wantReject: false},
		{name: "mapped loopback", addr: "::ffff:127.0.0.1", wantReject: false},
		{name: "global ipv4", addr: "93.184.216.34", wantReject: false},
		{name: "global ipv6", addr: "2001:db8::1", wantReject: false},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := CheckAddr(mustParseAddr(t, test.addr))
			if test.wantReject {
				if err == nil {
					t.Fatalf("CheckAddr(%s) = nil, want rejection", test.addr)
				}
				return
			}
			if err != nil {
				t.Fatalf("CheckAddr(%s) error = %v, want acceptance", test.addr, err)
			}
		})
	}
}

func TestCheckAddrRejectsMappedIPv6(t *testing.T) {
	for _, value := range []string{
		"::ffff:169.254.169.254",
		"::ffff:169.254.170.2",
		"::ffff:100.100.100.200",
		"::ffff:192.0.0.192",
		"::ffff:0.0.0.0",
	} {
		t.Run(value, func(t *testing.T) {
			if err := CheckAddr(mustParseAddr(t, value)); err == nil {
				t.Fatalf("CheckAddr(%s) = nil, want rejection", value)
			}
		})
	}

	if err := CheckAddr(mustParseAddr(t, "::ffff:127.0.0.1")); err != nil {
		t.Fatalf("CheckAddr(::ffff:127.0.0.1) error = %v, want acceptance", err)
	}
}

func TestCheckAddrRejectsZoneForms(t *testing.T) {
	for _, value := range []string{
		"fe80::1%eth0",
		"fe80::1%25eth0.100",
		"::ffff:169.254.169.254%eth0",
		"ff02::1%eth0",
	} {
		t.Run(value, func(t *testing.T) {
			if err := CheckAddr(mustParseAddr(t, value)); err == nil {
				t.Fatalf("CheckAddr(%s) = nil, want rejection", value)
			}
		})
	}
}

func TestCheckAddrAllowsLocalRanges(t *testing.T) {
	for _, value := range []string{
		"127.0.0.1",
		"::1",
		"10.1.2.3",
		"172.16.5.4",
		"192.168.1.9",
		"fd12::1",
	} {
		t.Run(value, func(t *testing.T) {
			if err := CheckAddr(mustParseAddr(t, value)); err != nil {
				t.Fatalf("CheckAddr(%s) error = %v, want acceptance", value, err)
			}
		})
	}
}

func TestCheckAddrErrorNamesAddress(t *testing.T) {
	err := CheckAddr(mustParseAddr(t, "169.254.169.254"))
	if err == nil {
		t.Fatal("CheckAddr(169.254.169.254) = nil, want rejection")
	}
	for _, part := range []string{"169.254.169.254", "3.13/DEV-2", "D30"} {
		if !strings.Contains(err.Error(), part) {
			t.Fatalf("error = %q, want it to contain %q", err.Error(), part)
		}
	}
}
