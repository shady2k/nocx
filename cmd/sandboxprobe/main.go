//go:build linux || darwin

// Command sandboxprobe checks the host's native offline launcher with disposable fixtures.
package main

import (
	"context"
	"flag"
	"fmt"
	"net/netip"
	"os"
	"time"

	"github.com/shady2k/nocx/internal/sandbox"
)

func main() {
	endpoint := flag.String("socks5", "", "test a trusted SOCKS5 endpoint (literal IP:port) separately from the offline shell")
	target := flag.String("target", "", "grant and connect to one TCP destination (literal IP:port) via -socks5")
	flag.Parse()
	if *endpoint != "" || *target != "" {
		if err := checkProxy(*endpoint, *target); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		_, _ = fmt.Fprintln(os.Stdout, "PASS: gateway SOCKS5 CONNECT only; no shell traffic captured")
		return
	}
	if err := sandbox.Probe(context.Background()); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	_, _ = fmt.Fprintln(os.Stdout, "PASS: native shell, private HOME and TMPDIR, file grants, IPv4 and IPv6 host TCP denial")
}

func checkProxy(endpoint, target string) error {
	addr, err := netip.ParseAddrPort(endpoint)
	if err != nil {
		return fmt.Errorf("expected -socks5 IP:port")
	}
	dest, err := netip.ParseAddrPort(target)
	if err != nil {
		return fmt.Errorf("expected -target IP:port")
	}
	dialer, err := sandbox.RestrictedTCP(addr, []netip.AddrPort{dest})
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	conn, err := dialer.DialContext(ctx, "tcp", dest.String())
	if err != nil {
		return err
	}
	return conn.Close()
}
