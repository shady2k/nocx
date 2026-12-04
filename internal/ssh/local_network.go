//go:build nocx_local_ssh

package ssh

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"os"
	"syscall"
)

type localNetworkDialError struct{ error }

func (e *localNetworkDialError) Unwrap() error { return e.error }

// IsLocalNetworkUnreachable identifies an EHOSTUNREACH from a direct TCP dial
// with a LAN route on macOS 15 or later.
func IsLocalNetworkUnreachable(err error) bool {
	var local *localNetworkDialError
	return errors.As(err, &local)
}

func classifyLocalNetworkDial(ctx context.Context, err error, onLocalNetwork func(netip.Addr) bool) error {
	if ctx.Err() != nil || !errors.Is(err, syscall.EHOSTUNREACH) {
		return err
	}
	var op *net.OpError
	if !errors.As(err, &op) || op.Op != "dial" || op.Net != "tcp" {
		return err
	}
	var call *os.SyscallError
	if !errors.As(op.Err, &call) || call.Syscall != "connect" {
		return err
	}
	endpoint, ok := op.Addr.(*net.TCPAddr)
	if !ok || endpoint == nil {
		return err
	}
	// net.Dialer has already selected and attempted this address. Looking at
	// the hostname or resolving it again could describe a different route.
	ip := endpoint.AddrPort().Addr().Unmap()
	if ip.IsLoopback() || !(ip.IsGlobalUnicast() || ip.IsLinkLocalUnicast()) || !onLocalNetwork(ip) {
		return err
	}
	if ctx.Err() != nil {
		return err
	}
	return &localNetworkDialError{error: err}
}
