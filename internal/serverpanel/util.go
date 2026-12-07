package serverpanel

import (
	"encoding/hex"
	"net/url"
	"strings"
)

// isLoopbackHTTP holds the child to the shape a frame can load: an http URL on
// IPv4 loopback. davish's own docs bind only to IPv4 loopback, so a URL that
// names anything else is a child this launcher will not hand to a webview.
func isLoopbackHTTP(raw string) bool {
	parsed, err := url.Parse(raw)
	if err != nil {
		return false
	}
	if parsed.Scheme != "http" {
		return false
	}
	if parsed.Hostname() != "127.0.0.1" {
		return false
	}
	if parsed.Port() == "" {
		return false
	}
	return !strings.Contains(parsed.Host, "@")
}

// hexDecode decodes the token spelling the contract fixes: 64 hexadecimal
// characters. It is a named helper rather than an inline call because both the
// minted and the presented token go through it, and one of them failing must not
// read as the other.
func hexDecode(s string) ([]byte, error) {
	if len(s) != 64 {
		return nil, hex.ErrLength
	}
	return hex.DecodeString(s)
}
