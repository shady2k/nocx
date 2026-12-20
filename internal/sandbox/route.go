package sandbox

import (
	"context"
	"errors"
	"net"
	"net/netip"

	"golang.org/x/net/proxy"

	"github.com/shady2k/nocx/internal/httppolicy"
)

var ErrDenied = errors.New("sandbox: destination or transport denied")

type route struct {
	allowed map[netip.AddrPort]struct{}
	tunnel  proxy.ContextDialer
}

// RestrictedTCP is the gateway's outbound connector. All addresses, including
// the trusted proxy endpoint, must be literals. It cannot capture host traffic.
func RestrictedTCP(endpoint netip.AddrPort, grants []netip.AddrPort) (proxy.ContextDialer, error) {
	return newRoute(endpoint, grants, httppolicy.Local())
}

// x/net/proxy requires the legacy Dial method even for a ContextDialer.
// Never create a connection without the gateway request's cancellation.
type proxyTransport struct{ httppolicy.Dialer }

func (proxyTransport) Dial(string, string) (net.Conn, error) { return nil, ErrDenied }

func newRoute(endpoint netip.AddrPort, grants []netip.AddrPort, transport httppolicy.Dialer) (proxy.ContextDialer, error) {
	if !endpoint.IsValid() || endpoint.Port() == 0 || endpoint.Addr().IsUnspecified() ||
		endpoint.Addr().IsMulticast() || endpoint.Addr().Zone() != "" || endpoint.Addr().Is4In6() {
		return nil, ErrDenied
	}
	allowed := make(map[netip.AddrPort]struct{}, len(grants))
	for _, grant := range grants {
		ip := grant.Addr()
		if grant.Port() == 0 || !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.Is4In6() ||
			ip.Zone() != "" || grant == endpoint || netip.MustParsePrefix("100.64.0.0/10").Contains(ip) {
			return nil, ErrDenied
		}
		allowed[grant] = struct{}{}
	}
	socks, err := proxy.SOCKS5("tcp", endpoint.String(), nil, proxyTransport{transport})
	if err != nil {
		return nil, err
	}
	tunnel, ok := socks.(proxy.ContextDialer)
	if !ok {
		return nil, errors.New("sandbox: cancellable proxy unavailable")
	}
	return &route{allowed: allowed, tunnel: tunnel}, nil
}

func (r *route) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	target, err := netip.ParseAddrPort(addr)
	if _, ok := r.allowed[target]; network != "tcp" || err != nil || !ok {
		return nil, ErrDenied
	}
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	return r.tunnel.DialContext(ctx, network, target.String())
}
