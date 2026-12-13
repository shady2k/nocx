package serverpanel

import (
	"go/ast"
	"go/parser"
	"go/token"
	"strconv"
	"testing"
)

// Both admission and dispatch must name the same closed set of operations.
func TestFileOperationAdmissionMatchesDispatch(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "files.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	sets := map[string]map[string]bool{"isFileOperation": {}, "runFileCall": {}}
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || sets[fn.Name.Name] == nil {
			continue
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			clause, ok := n.(*ast.CaseClause)
			if !ok {
				return true
			}
			for _, expr := range clause.List {
				lit, ok := expr.(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					continue
				}
				value, err := strconv.Unquote(lit.Value)
				if err == nil && len(value) > 5 && value[:5] == "file." {
					sets[fn.Name.Name][value] = true
				}
			}
			return true
		})
	}
	// A renamed function would leave both sets empty and this test green while
	// it checked nothing, so the empty set is the failure it is.
	for _, name := range []string{"isFileOperation", "runFileCall"} {
		if len(sets[name]) == 0 {
			t.Fatalf("%s: no file.* operation found; did the function or its spelling change?", name)
		}
	}
	for op := range sets["isFileOperation"] {
		if !sets["runFileCall"][op] {
			t.Errorf("admitted operation %s has no handler", op)
		}
	}
	for op := range sets["runFileCall"] {
		if !sets["isFileOperation"][op] {
			t.Errorf("handler %s is not admitted", op)
		}
	}
}
