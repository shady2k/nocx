package plainssh

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/shady2k/nocx/internal/helper/proto"
)

// LaunchArgs constructs the same destination invocation for the oracle and the PTY.
func LaunchArgs(launch proto.PlainSSHLaunch) ([]string, error) {
	if !sshWord(launch.Alias, ".:-_") || (launch.User != "" && !sshWord(launch.User, ".-_")) ||
		launch.Port < 0 || launch.Port > 65535 || strings.ContainsAny(launch.IdentityFile, "\x00\r\n") {
		return nil, errors.New("invalid system SSH destination or identity file")
	}
	// The process owns its connection and exits with it. A pre-existing
	// ControlMaster could otherwise skip the host-key and authentication checks.
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	config := filepath.Join(home, ".ssh", "config")
	if _, err := os.Stat(config); errors.Is(err, os.ErrNotExist) {
		config = os.DevNull
	}
	args := []string{"-F", config, "-o", "ControlMaster=no", "-o", "ControlPath=none"}
	if check := launch.HostKeyCheck; check != nil {
		if len(launch.Jumps) != 0 || !sshWord(check.Host, ".:-_") ||
			!sshWord(check.User, ".-_") || check.Port < 1 || check.Port > 65535 {
			return nil, errors.New("invalid system SSH host-key check")
		}
		launch.User, launch.Port = check.User, check.Port
		keyName := check.Host
		if check.Port != 22 {
			keyName = "[" + check.Host + "]:" + strconv.Itoa(check.Port)
		}
		knownHosts := filepath.Join(home, ".ssh", "known_hosts")
		if strings.ContainsAny(knownHosts, "\r\n%$") {
			return nil, errors.New("cannot pin the system SSH known_hosts path")
		}
		// Command-line values take precedence even if an Include or Match
		// stanza changes after the oracle ran.
		args = append(args,
			"-o", "HostName="+check.Host, "-o", "HostKeyAlias="+keyName,
			"-o", "CanonicalizeHostname=no", "-o", "ProxyCommand=none",
			"-o", "StrictHostKeyChecking=yes", "-o", "VerifyHostKeyDNS=no", "-o", "CheckHostIP=no",
			"-o", "UserKnownHostsFile="+strconv.Quote(knownHosts),
			"-o", "GlobalKnownHostsFile=none", "-o", "KnownHostsCommand=none",
		)
	}
	if launch.User != "" {
		args = append(args, "-l", launch.User)
	}
	if launch.Port != 0 {
		args = append(args, "-p", strconv.Itoa(launch.Port))
	}
	if launch.IdentityFile != "" {
		args = append(args, "-i", launch.IdentityFile, "-o", "IdentitiesOnly=yes")
	}
	if len(launch.Jumps) != 0 {
		hops := make([]string, 0, len(launch.Jumps))
		for _, hop := range launch.Jumps {
			if !sshWord(hop.Host, ".:-_") || (hop.User != "" && !sshWord(hop.User, ".-_")) ||
				hop.Port < 0 || hop.Port > 65535 {
				return nil, errors.New("invalid system SSH jump destination")
			}
			host := hop.Host
			if hop.Port > 0 {
				host = net.JoinHostPort(host, strconv.Itoa(hop.Port))
			} else if strings.Contains(host, ":") {
				host = "[" + host + "]"
			}
			if hop.User != "" {
				host = hop.User + "@" + host
			}
			hops = append(hops, host)
		}
		args = append(args, "-J", strings.Join(hops, ","))
	}
	return append(args, "--", launch.Alias), nil
}

// OpenSSH renders ProxyJump in a subprocess command. Keep shell syntax and
// percent expansions out of the typed destination components.
func sshWord(s, punctuation string) bool {
	if s == "" || s[0] == '-' {
		return false
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' ||
			strings.ContainsRune(punctuation, r)) {
			return false
		}
	}
	return true
}
