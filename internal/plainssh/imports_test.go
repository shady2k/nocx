package plainssh_test

// C17 and C20, in the shape internal/farhelper/imports_test.go uses: `go list`
// answers what the COMPILER puts in the closure, so a transitive reach, a build
// constraint and a blank import are all the same question.
//
// The three boundaries this task lands:
//
//   - internal/plainssh is the system-ssh carrier, and it must not reach the SSH
//     client or the transport: its whole point is to be buildable, and testable,
//     without them (§5.1.1's row for the package).
//   - internal/panedriver is the coordinator's pane↔connection binding, and it
//     must not reach the resolver or the SSH client: it consumes a neutral
//     event and produces a neutral snapshot (C20).
//   - internal/connection is the resolver, and it must not reach the driver, the
//     wire or the composition root — the direction of §5.1.1's table.
//
// Both tag sets matter: the helper's SSH client is tag-gated, so a boundary that
// holds without the tag and breaks with it is exactly the defect a single run
// would miss.

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const modulePath = "github.com/shady2k/nocx"

var tagSets = [][]string{nil, {"nocx_local_ssh"}}

func TestTheSystemSSHCarrierReachesNoSSHClientOrTransport(t *testing.T) {
	forbidden := []string{
		modulePath + "/internal/ssh",
		modulePath + "/internal/transport",
		"golang.org/x/crypto/ssh",
	}
	assertGraphExcludes(t, "./internal/plainssh", forbidden)
}

func TestThePaneDriverReachesNeitherTheResolverNorTheSSHClient(t *testing.T) {
	forbidden := []string{
		modulePath + "/internal/connection",
		modulePath + "/internal/ssh",
	}
	assertGraphExcludes(t, "./internal/panedriver", forbidden)
}

func TestTheResolverReachesNeitherTheDriverTheWireNorTheRoot(t *testing.T) {
	forbidden := []string{
		modulePath + "/internal/panedriver",
		modulePath + "/internal/transport",
		modulePath + "/internal/app",
	}
	assertGraphExcludes(t, "./internal/connection", forbidden)
}

// assertGraphExcludes is the transitive check. The package itself must appear in
// its own dependency graph: a test that stopped naming it would pass while
// covering nothing.
func assertGraphExcludes(t *testing.T, pkg string, forbidden []string) {
	t.Helper()
	for _, tags := range tagSets {
		deps := goList(t, tags, "-deps", pkg)
		present := make(map[string]bool, len(deps))
		for _, dep := range deps {
			present[dep] = true
		}
		if !present[modulePath+"/"+strings.TrimPrefix(pkg, "./")] {
			t.Fatalf("the dependency graph does not name %s (tags %v)", pkg, tags)
		}
		for _, dep := range forbidden {
			if present[dep] {
				t.Errorf("%s reaches %s (tags %v): the import table in design §5.1.1 forbids it", pkg, dep, tags)
			}
		}
	}
}

func goList(t *testing.T, tags []string, args ...string) []string {
	t.Helper()
	root := moduleRoot(t)
	listArgs := []string{"list"}
	if len(tags) > 0 {
		listArgs = append(listArgs, "-tags", strings.Join(tags, ","))
	}
	listArgs = append(listArgs, args...)
	cmd := exec.Command("go", listArgs...) // #nosec G204 — "go", fixed flags and a fixed package
	cmd.Dir = root
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("go %s: %v\n%s", strings.Join(listArgs, " "), err, out)
	}
	return strings.Fields(string(out))
}

func moduleRoot(t *testing.T) string {
	t.Helper()
	cmd := exec.Command("go", "env", "GOMOD") // #nosec G204 — fixed compiler and argument
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go env GOMOD: %v", err)
	}
	gomod := strings.TrimSpace(string(out))
	if gomod == "" || gomod == os.DevNull {
		t.Fatalf("go env GOMOD returned %q", gomod)
	}
	return filepath.Dir(gomod)
}
