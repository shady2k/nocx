package sandbox

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/netip"
	"testing"
	"time"
)

// Documentation addresses are fixtures. No connection leaves the process.
const destination = "192.0.2.7:443"

type recordingDialer struct {
	calls []string
	peer  net.Conn
}

func (d *recordingDialer) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	d.calls = append(d.calls, network+" "+addr)
	if d.peer == nil {
		return nil, net.ErrClosed
	}
	return d.peer, ctx.Err()
}

func TestOnlyGrantedTCPReachesProxy(t *testing.T) {
	transport := &recordingDialer{}
	grant := []netip.AddrPort{netip.MustParseAddrPort(destination)}
	route, err := newRoute(netip.MustParseAddrPort("127.0.0.1:1080"), grant, transport)
	if err != nil {
		t.Fatal(err)
	}
	grant[0] = netip.MustParseAddrPort("192.0.2.8:443")
	for _, request := range [][2]string{
		{"udp", destination},
		{"tcp", "192.0.2.7:80"},
		{"tcp", "192.0.2.8:443"},
		{"tcp", "example.org:443"},
		{"tcp", "127.0.0.1:443"},
		{"tcp", "[::1]:443"},
		{"tcp", "[::ffff:192.0.2.7]:443"},
		{"tcp", "10.1.1.1:443"},
	} {
		if _, dialErr := route.DialContext(t.Context(), request[0], request[1]); !errors.Is(dialErr, ErrDenied) {
			t.Fatalf("%v: %v", request, dialErr)
		}
	}
	if len(transport.calls) != 0 {
		t.Fatal("denied request reached the network")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err = route.DialContext(ctx, "tcp", destination); !errors.Is(err, context.Canceled) {
		t.Fatal("cancellation ignored")
	}
	if _, err = route.DialContext(t.Context(), "tcp", destination); err == nil {
		t.Fatal("missing proxy accepted")
	}
	if len(transport.calls) != 1 || transport.calls[0] != "tcp 127.0.0.1:1080" {
		t.Fatalf("unexpected fallback: %v", transport.calls)
	}
}

func TestUnsafeGrantRefused(t *testing.T) {
	for _, target := range []string{"[::1]:443", "192.168.1.1:443", "100.64.0.1:443", "169.254.169.254:80", "[::ffff:127.0.0.1]:80", "192.0.2.7:0"} {
		if _, err := RestrictedTCP(netip.MustParseAddrPort("127.0.0.1:1080"), []netip.AddrPort{netip.MustParseAddrPort(target)}); !errors.Is(err, ErrDenied) {
			t.Fatalf("invalid grant accepted: %s", target)
		}
	}
}

func TestSOCKSConnect(t *testing.T) {
	for _, status := range []byte{0, 2} {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		client, server := net.Pipe()
		defer func() { _ = client.Close() }()
		defer func() { _ = server.Close() }()
		transport := &recordingDialer{peer: client}
		route, err := newRoute(netip.MustParseAddrPort("[::1]:1080"), []netip.AddrPort{netip.MustParseAddrPort(destination)}, transport)
		if err != nil {
			t.Fatal(err)
		}
		finished := make(chan error, 1)
		go func() {
			defer func() { _ = server.Close() }()
			finished <- serve(server, status)
		}()
		conn, dialErr := route.DialContext(ctx, "tcp", destination)
		if (dialErr == nil) != (status == 0) {
			t.Fatalf("status %d: %v", status, dialErr)
		}
		if conn != nil {
			var reply [2]byte
			if _, err = io.ReadFull(conn, reply[:]); err != nil || string(reply[:]) != "OK" {
				t.Fatalf("missing proxy payload: %v", err)
			}
			_ = conn.Close()
		}
		if err = <-finished; err != nil || len(transport.calls) != 1 {
			t.Fatalf("proxy exchange: %v, calls %v", err, transport.calls)
		}
	}
}

func serve(c net.Conn, status byte) error {
	for _, frame := range []struct{ request, response []byte }{
		{[]byte{5, 1, 0}, []byte{5, 0}},
		{[]byte{5, 1, 0, 1, 192, 0, 2, 7, 1, 187}, []byte{5, status, 0, 1}},
	} {
		buf := make([]byte, len(frame.request))
		if _, err := io.ReadFull(c, buf); err != nil || !bytes.Equal(buf, frame.request) {
			return errors.New("unexpected SOCKS frame")
		}
		if _, err := c.Write(frame.response); err != nil {
			return err
		}
	}
	if status == 0 {
		_, err := c.Write([]byte{0, 0, 0, 0, 0, 0, 'O', 'K'})
		return err
	}
	return nil
}
