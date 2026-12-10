package serverpanel

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestPanelUsesTheSharedTransportBoundary(t *testing.T) {
	t.Parallel()
	for _, pattern := range []string{
		"*.go",
		"../app/serverpanel*.go",
		"../transport/ws_server_panel*.go",
	} {
		files, err := filepath.Glob(pattern)
		if err != nil || len(files) == 0 {
			t.Fatalf("panel boundary sources %q = %v, %v", pattern, files, err)
		}
		for _, name := range files {
			if !strings.HasSuffix(name, "_test.go") {
				checkPanelSource(t, name)
			}
		}
	}
}

func checkPanelSource(t *testing.T, name string) {
	t.Helper()
	set := token.NewFileSet()
	file, err := parser.ParseFile(set, name, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, spec := range file.Imports {
		importPath, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			t.Fatal(err)
		}
		switch {
		case importPath == "github.com/shady2k/nocx/internal/ssh",
			strings.HasPrefix(importPath, "github.com/shady2k/nocx/internal/ssh/"),
			strings.HasPrefix(importPath, "github.com/shady2k/nocx/internal/filesystem/sftp"),
			strings.HasPrefix(importPath, "github.com/shady2k/nocx/internal/helper/ssh"),
			strings.HasPrefix(importPath, "golang.org/x/crypto/ssh"),
			strings.HasPrefix(importPath, "github.com/pkg/sftp"):
			t.Errorf("%s imports %s directly; use the captured helper filesystem", set.Position(spec.Pos()), importPath)
		}
	}
	ast.Inspect(file, func(node ast.Node) bool {
		switch n := node.(type) {
		case *ast.FuncDecl:
			checkPanelDispatch(t, set, n)
		case *ast.BasicLit:
			if n.Kind == token.STRING {
				value, _ := strconv.Unquote(n.Value)
				if strings.HasPrefix(value, "systemd.") || strings.HasPrefix(value, "services.") {
					t.Errorf("%s declares %q; use shared bridge operations", set.Position(n.Pos()), value)
				}
			}
		case *ast.SelectorExpr:
			if strings.HasPrefix(n.Sel.Name, "OpSystemd") {
				t.Errorf("%s calls %s; use shared bridge operations", set.Position(n.Pos()), n.Sel.Name)
			}
		}
		return true
	})
}

// The schema pins the other endpoint. Keep the launcher's dispatch limited
// to the same shared operation families, even if a new case is never reached
// by the current Davish binary or documented in its schema.
func checkPanelDispatch(t *testing.T, set *token.FileSet, decl *ast.FuncDecl) {
	t.Helper()
	var allowed []string
	switch decl.Name.Name {
	case "decodeBridgeRequest":
		allowed = []string{"bridgeOpExec", "bridgeOpStream", "exec.cancel", "stream.cancel"}
	case "isFileOperation":
		allowed = []string{
			"file.home", "file.list", "file.stat", "file.lstat", "file.readlink",
			"file.access", "file.mkdir", "file.rename", "file.read", "file.write",
		}
	default:
		return
	}
	ast.Inspect(decl.Body, func(node ast.Node) bool {
		if clause, ok := node.(*ast.CaseClause); ok {
			for _, expr := range clause.List {
				var name string
				switch v := expr.(type) {
				case *ast.Ident:
					name = v.Name
				case *ast.BasicLit:
					name, _ = strconv.Unquote(v.Value)
				}
				if !slices.Contains(allowed, name) {
					t.Errorf("%s dispatches %q outside the shared wire operations", set.Position(expr.Pos()), name)
				}
			}
		}
		return true
	})
}
