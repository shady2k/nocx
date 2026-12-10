package serverpanel_test

import (
	"os/exec"
	"strings"
	"testing"
)

func TestPanelDependsOnNoSSHOrSFTPClient(t *testing.T) {
	const panel = "github.com/shady2k/nocx/internal/serverpanel"
	forbidden := []string{
		"github.com/shady2k/nocx/internal/ssh",
		"golang.org/x/crypto/ssh",
		"github.com/pkg/sftp",
	}
	for _, tags := range []string{"", "nocx_local_ssh"} {
		cmd := exec.CommandContext(t.Context(), "go", "list", "-deps", "-tags", tags, ".") // #nosec G204 -- fixed compiler, package, and tags.
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("go list (tags %q): %v\n%s", tags, err, out)
		}
		found := false
		for _, dep := range strings.Fields(string(out)) {
			found = found || dep == panel
			for _, denied := range forbidden {
				if dep == denied || strings.HasPrefix(dep, denied+"/") {
					t.Errorf("panel reaches %s (tags %q), bypassing the helper", dep, tags)
				}
			}
		}
		if !found {
			t.Fatalf("go list (tags %q) did not include %s", tags, panel)
		}
	}
}
