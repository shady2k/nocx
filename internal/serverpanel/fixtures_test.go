package serverpanel_test

import "github.com/shady2k/nocx/internal/serverpanel"

// fixedExecutable is the launcher's Executable for a caller that has already
// decided — the shape every test here needs and no build does. It lives in the
// tests rather than the package because an exported helper whose only callers
// are tests is a production export with no production path: the dead-code
// ratchet said exactly that about the `Fixed` it replaced, and it was right.
func fixedExecutable(path string) serverpanel.Executable {
	return func() (string, string) {
		if path == "" {
			return "", serverpanel.ReasonDavishNotInstalled
		}
		return path, ""
	}
}
