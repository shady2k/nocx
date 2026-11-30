package panedriver_test

// C19/C20 as a mechanical check: the driver and the open order reach no ssh
// client, and neither do their tests.
//
// It reads `go list -deps`, not the sources: a blank import, an import added
// two packages down, and a build tag that unexpectedly holds are all the same
// question to the compiler and only one of them to a grep. Run under both tag
// sets, because the tag is what would let a client in.

import (
	"os/exec"
	"strings"
	"testing"
)

// forbiddenPanedriverDeps are the packages the driver may never reach, directly
// or transitively (design §5.1.1, C19/C20). internal/ssh is this repository's
// client and the resolver sits on top of it; x/crypto is the client stack
// itself.
var forbiddenPanedriverDeps = []string{
	"github.com/shady2k/nocx/internal/ssh",
	"github.com/shady2k/nocx/internal/connection",
	"github.com/shady2k/nocx/internal/helper/sshsvc",
	"github.com/shady2k/nocx/internal/transport",
	"golang.org/x/crypto/ssh",
	"golang.org/x/crypto/ssh/agent",
	"golang.org/x/crypto/ssh/knownhosts",
}

func TestTheDriverAndItsTestsReachNoSSHClient(t *testing.T) {
	for _, tags := range []string{"gtk3", "gtk3,nocx_local_ssh"} {
		t.Run(tags, func(t *testing.T) {
			deps := panedriverDeps(t, tags)
			for _, forbidden := range forbiddenPanedriverDeps {
				if deps[forbidden] {
					t.Fatalf("internal/panedriver reaches %s with tags %q: the driver and its tests must build without an ssh client (C19/C20)", forbidden, tags)
				}
			}
			for dep := range deps {
				if strings.HasPrefix(dep, "golang.org/x/crypto/") {
					t.Fatalf("internal/panedriver reaches %s with tags %q: x/crypto belongs to the carrier, never the machine (C20)", dep, tags)
				}
			}
			// And the thing the check is for is present, so an empty answer
			// cannot pass for a clean one.
			if !deps["github.com/shady2k/nocx/internal/hostconn"] {
				t.Fatalf("the dependency list with tags %q does not even hold hostconn, so it answered nothing", tags)
			}
		})
	}
}

// panedriverDeps is `go list -deps -test` for this package, which is the
// compiler's own answer for "what would the test binary link".
func panedriverDeps(t *testing.T, tags string) map[string]bool {
	t.Helper()
	cmd := exec.Command("go", "list", "-deps", "-test", "-tags", tags, ".") // #nosec G204 — fixed literal arguments
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("go list -deps -test -tags %s ./internal/panedriver: %v\n%s", tags, err, output)
	}
	deps := make(map[string]bool)
	for _, pkg := range strings.Fields(string(output)) {
		deps[pkg] = true
	}
	return deps
}
