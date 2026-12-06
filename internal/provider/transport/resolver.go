package transport

import (
	"context"
	"net"
	"net/netip"
)

// Resolver is the injectable DNS seam; *net.Resolver satisfies it. The guarded
// transport calls it once per new connection, immediately before dialing, so a
// name that answers public at configuration time cannot rebind to a link-local
// or metadata address at dial time.
type Resolver interface {
	LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
}

// DefaultResolver returns the process resolver used by the production
// transport. CGO is disabled in goatuin builds, so this is the same pure-Go
// resolver the dialer would use, which is why a failed guard lookup can safely
// fail closed (D30).
func DefaultResolver() Resolver {
	return net.DefaultResolver
}

var _ Resolver = (*net.Resolver)(nil)
