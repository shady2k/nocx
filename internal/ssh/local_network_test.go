//go:build nocx_local_ssh

package ssh

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"syscall"
	"testing"
)

func TestClassifyLocalNetworkDialUsesAttemptedTCPAddress(t *testing.T) {
	lan := netip.MustParseAddr("192.168.0.234")
	for _, tc := range []struct {
		name   string
		op     string
		ip     net.IP
		cause  error
		local  bool
		check  bool
		marked bool
		cancel bool
	}{
		{name: "resolved NAS on direct LAN", op: "dial", ip: net.IP(lan.AsSlice()), cause: syscall.EHOSTUNREACH, local: true, check: true, marked: true},
		{name: "private address routed through VPN", op: "dial", ip: net.IP(lan.AsSlice()), cause: syscall.EHOSTUNREACH, check: true},
		{name: "closed LAN port", op: "dial", ip: net.IP(lan.AsSlice()), cause: syscall.ECONNREFUSED, local: true},
		{name: "dial timeout", op: "dial", ip: net.IP(lan.AsSlice()), cause: context.DeadlineExceeded, local: true},
		{name: "network unreachable", op: "dial", ip: net.IP(lan.AsSlice()), cause: syscall.ENETUNREACH, local: true},
		{name: "handshake failure", op: "read", ip: net.IP(lan.AsSlice()), cause: syscall.EHOSTUNREACH, local: true},
		{name: "cancelled", op: "dial", ip: net.IP(lan.AsSlice()), cause: syscall.EHOSTUNREACH, local: true, cancel: true},
		{name: "loopback", op: "dial", ip: net.IPv4(127, 0, 0, 1), cause: syscall.EHOSTUNREACH},
		{name: "resolution failure", op: "dial", cause: &net.DNSError{Err: "no such host", Name: "nas.home.arpa"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tc.cancel {
				cancel()
			}
			dialErr := &net.OpError{Op: tc.op, Net: "tcp", Err: os.NewSyscallError("connect", tc.cause)}
			if tc.ip != nil {
				dialErr.Addr = &net.TCPAddr{IP: tc.ip, Port: 22}
			}
			checked := false
			got := classifyLocalNetworkDial(ctx, fmt.Errorf("open SSH: %w", dialErr), func(ip netip.Addr) bool {
				checked = true
				if ip != lan {
					t.Fatalf("checked address %v, want the attempted address %v", ip, lan)
				}
				return tc.local
			})
			if checked != tc.check || IsLocalNetworkUnreachable(got) != tc.marked || !errors.Is(got, dialErr) {
				t.Fatalf("route checked = %v, error = %v; want checked = %v and local marker = %v", checked, got, tc.check, tc.marked)
			}
		})
	}
}

func TestJumpDialDoesNotInheritTheBastionsLocalNetworkRefusal(t *testing.T) {
	ctx := context.Background()
	tcpErr := &net.OpError{
		Op: "dial", Net: "tcp",
		Addr: &net.TCPAddr{IP: net.IPv4(192, 168, 1, 2), Port: 22},
		Err:  os.NewSyscallError("connect", syscall.EHOSTUNREACH),
	}
	hopRefusal := classifyLocalNetworkDial(ctx, tcpErr, func(netip.Addr) bool { return true })
	var client RealClient
	_, err := client.dialRoute(ctx, []PooledHop{{Host: "bastion.home.arpa"}}, routeHop{}, func(
		context.Context, PooledHop, []PooledHop,
	) (*PooledConn, error) {
		return nil, hopRefusal
	})
	if IsLocalNetworkUnreachable(err) || !errors.Is(err, tcpErr) {
		t.Fatalf("got %v, want the ordinary jump dial error", err)
	}
}
