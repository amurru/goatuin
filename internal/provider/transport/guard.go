package transport

import (
	"fmt"
	"net/netip"
)

// Cloud-metadata endpoints that are not covered by the link-local ranges. The
// link-local IPv4 range already contains 169.254.169.254 and 169.254.170.2, so
// the non-link-local metadata addresses are listed explicitly here.
var (
	metadataIPv4Alibaba = netip.MustParseAddr("100.100.100.200")
	metadataIPv4Oracle  = netip.MustParseAddr("192.0.0.192")
	metadataIPv6AWS     = netip.MustParseAddr("fd00:ec2::254")
)

// CheckAddr reports whether addr is an allowed outbound dial destination.
//
// It rejects the dial-time half of the DEV-2 policy (blueprint 3.13/DEV-2,
// decision D30): link-local IPv4 169.254.0.0/16 and IPv6 fe80::/10 (including
// zoned forms), the known cloud-metadata endpoints 100.100.100.200,
// 192.0.0.192, and fd00:ec2::254, IPv4-mapped IPv6 spellings of any rejected
// address, multicast, and the unspecified addresses 0.0.0.0 and ::. Loopback,
// RFC1918, IPv6 ULA (except the AWS IMDS address), and other global unicast
// addresses stay reachable so local engines keep working.
//
// The classification is deliberately centralized here so a silent widening of
// the policy fails the pinned table test.
func CheckAddr(addr netip.Addr) error {
	if !addr.IsValid() {
		return fmt.Errorf("transport: invalid dial address")
	}

	normalized := normalizeAddr(addr)
	switch {
	case normalized.IsUnspecified():
		return forbiddenAddrError(normalized, "the unspecified address")
	case normalized.IsLinkLocalUnicast():
		return forbiddenAddrError(normalized, "a link-local address")
	case normalized.IsMulticast():
		return forbiddenAddrError(normalized, "a multicast address")
	case normalized == metadataIPv4Alibaba:
		return forbiddenAddrError(normalized, "the Alibaba cloud metadata address")
	case normalized == metadataIPv4Oracle:
		return forbiddenAddrError(normalized, "the Oracle cloud metadata address")
	case normalized == metadataIPv6AWS:
		return forbiddenAddrError(normalized, "the AWS IMDS IPv6 metadata address")
	}
	return nil
}

// normalizeAddr strips an IPv6 zone for range classification (a zone is
// routing information, not part of the address class) and unmaps IPv4-mapped
// IPv6 spellings so ::ffff:169.254.169.254 classifies as IPv4 link-local.
func normalizeAddr(addr netip.Addr) netip.Addr {
	if addr.Zone() != "" {
		addr = addr.WithZone("")
	}
	return addr.Unmap()
}

// dialAddr is the address form handed to the pinned dialer. It keeps a zone
// for the real connection (for example a global address with an interface) but
// collapses IPv4-mapped IPv6 spellings to plain IPv4.
func dialAddr(addr netip.Addr) netip.Addr {
	return addr.Unmap()
}

func forbiddenAddrError(addr netip.Addr, kind string) error {
	return fmt.Errorf(
		"transport: address %s is %s, which the dial-time egress guard rejects (3.13/DEV-2, D30)",
		addr,
		kind,
	)
}
