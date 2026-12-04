//go:build nocx_local_ssh && !darwin

package ssh

import "net/netip"

func localPrivacyRoute(netip.Addr) bool { return false }
