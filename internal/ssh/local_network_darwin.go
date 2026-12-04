//go:build nocx_local_ssh

package ssh

import (
	"net"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/net/route"
	"golang.org/x/sys/unix"
)

var hasLocalNetworkPrivacy = sync.OnceValue(func() bool {
	version, err := unix.Sysctl("kern.osproductversion")
	major, _, _ := strings.Cut(version, ".")
	number, parseErr := strconv.Atoi(major)
	return err == nil && parseErr == nil && number >= 15
})

var routeSequence atomic.Int32

func localPrivacyRoute(ip netip.Addr) bool {
	if !hasLocalNetworkPrivacy() {
		return false
	}
	selected := lookupTCPRoute(ip)
	if selected == nil || selected.Flags&(unix.RTF_GATEWAY|unix.RTF_REJECT|unix.RTF_BLACKHOLE) != 0 {
		return false
	}
	iface, err := net.InterfaceByIndex(selected.Index)
	if err != nil {
		return false
	}
	return iface.Flags&(net.FlagUp|net.FlagBroadcast) == net.FlagUp|net.FlagBroadcast &&
		iface.Flags&(net.FlagLoopback|net.FlagPointToPoint) == 0
}

// Query the kernel's route for the numeric endpoint without sending traffic
// or changing the SSH dial. RTM_GET also accounts for a VPN's more specific
// routes, which an interface-subnet or private-address check would miss.
func lookupTCPRoute(ip netip.Addr) *route.RouteMessage {
	seq := int(routeSequence.Add(1))
	msg := route.RouteMessage{Type: unix.RTM_GET, Seq: seq, Addrs: make([]route.Addr, unix.RTAX_MAX)}
	if ip.Is4() {
		msg.Addrs[unix.RTAX_DST] = &route.Inet4Addr{IP: ip.As4()}
	} else {
		addr := &route.Inet6Addr{IP: ip.As16()}
		if zone := ip.Zone(); zone != "" {
			index, err := strconv.Atoi(zone)
			if err != nil {
				iface, lookupErr := net.InterfaceByName(zone)
				if lookupErr != nil {
					return nil
				}
				index = iface.Index
			}
			addr.ZoneID = index
			msg.Index = index
			msg.Flags = unix.RTF_IFSCOPE
		}
		msg.Addrs[unix.RTAX_DST] = addr
	}
	raw, err := msg.Marshal()
	if err != nil {
		return nil
	}
	syscall.ForkLock.RLock()
	fd, err := unix.Socket(unix.AF_ROUTE, unix.SOCK_RAW, unix.AF_UNSPEC)
	if err == nil {
		unix.CloseOnExec(fd)
	}
	syscall.ForkLock.RUnlock()
	if err != nil {
		return nil
	}
	defer func() { _ = unix.Close(fd) }()
	const timeout = 200 * time.Millisecond
	limit := unix.NsecToTimeval(timeout.Nanoseconds())
	if unix.SetsockoptTimeval(fd, unix.SOL_SOCKET, unix.SO_RCVTIMEO, &limit) != nil ||
		unix.SetsockoptTimeval(fd, unix.SOL_SOCKET, unix.SO_SNDTIMEO, &limit) != nil {
		return nil
	}
	if n, err := unix.Write(fd, raw); err != nil || n != len(raw) {
		return nil
	}
	pid := uintptr(os.Getpid())
	deadline := time.Now().Add(timeout)
	var buf [8192]byte
	for time.Now().Before(deadline) {
		n, err := unix.Read(fd, buf[:])
		if err != nil {
			return nil
		}
		messages, err := route.ParseRIB(route.RIBTypeRoute, buf[:n])
		if err != nil {
			continue
		}
		for _, message := range messages {
			match, ok := message.(*route.RouteMessage)
			if ok && match.Type == unix.RTM_GET && match.Seq == seq && match.ID == pid && match.Err == nil {
				return match
			}
		}
	}
	return nil
}
