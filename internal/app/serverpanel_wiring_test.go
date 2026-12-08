package app

// The panel's binary is FOUND, not assumed: nocx installs nothing, so "there is
// no davish" is an ordinary state of a machine and one the panel has to be able
// to say (`davish not installed`) instead of framing nothing.
//
// An explicit NOCX_DAVISH_BIN that names no file is the same emptiness and not a
// path to pass on: a build pointed at a checkout that moved would otherwise
// start a child per tab, each of them failing at exec time with nothing a person
// can read.

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDavishBinary_AnExplicitPathThatIsNotThereIsNoBinary(t *testing.T) {
	t.Setenv("NOCX_DAVISH_BIN", "/nonexistent/davish")

	if got := davishBinary(); got != "" {
		t.Fatalf("davishBinary() = %q, want the empty answer that makes the panel say davish is not installed", got)
	}
}

// The paired half: on a machine where the binary IS there, the same call has to
// find it. A test that only ever proved the missing case would go on passing if
// the lookup silently answered "" for everything — which is exactly the state
// the panel draws as "not installed" on every host.
//
// The stand-in is this test binary itself: an executable file that exists on
// every machine that can run the test, so nothing is written and no permission
// is invented (a written stand-in would need mode 0755, which the lint forbids).
func TestDavishBinary_AnExplicitPathThatIsThereIsFound(t *testing.T) {
	binary, err := os.Executable()
	if err != nil {
		t.Fatalf("locate this test binary: %v", err)
	}
	t.Setenv("NOCX_DAVISH_BIN", binary)

	// Compared by name, not by path: on macOS a temporary directory is reached
	// through a symlink and git answers the RESOLVED spelling (nocx-xn63t.1).
	if got := davishBinary(); got == "" || filepath.Base(got) != filepath.Base(binary) {
		t.Fatalf("davishBinary() = %q, want the executable at %s", got, binary)
	}
}
