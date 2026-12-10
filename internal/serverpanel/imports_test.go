package serverpanel_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestPanelHostAdapterUsesTheSharedTransport(t *testing.T) {
	t.Parallel()
	name := filepath.Join("..", "app", "serverpanel_wiring.go")
	file, err := parser.ParseFile(token.NewFileSet(), name, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range file.Imports {
		path, _ := strconv.Unquote(item.Path.Value)
		switch path {
		case "golang.org/x/crypto/ssh", "github.com/pkg/sftp",
			"github.com/shady2k/nocx/internal/ssh",
			"github.com/shady2k/nocx/internal/helper/systemd":
			t.Errorf("%s imports %s outside the shared transport", name, path)
		}
	}
	ast.Inspect(file, func(node ast.Node) bool {
		selector, ok := node.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		if selector.Sel.Name == "ServiceSystemd" || strings.HasPrefix(selector.Sel.Name, "OpSystemd") {
			t.Errorf("%s uses the retired per-module operation %s", name, selector.Sel.Name)
		}
		return true
	})
}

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
