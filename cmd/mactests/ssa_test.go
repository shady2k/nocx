package main

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/tools/go/callgraph/cha"
	"golang.org/x/tools/go/packages"
)

func TestBuildSSAKeepsSourceFallbackDependenciesAsStubs(t *testing.T) {
	dir := t.TempDir()
	const source = `package root
import "example.test/fixture/dep"
func Root() string { return dep.Produce() }
`
	for name, contents := range map[string]string{
		"go.mod":  "module example.test/fixture\ngo 1.26\n",
		"root.go": source,
		"dep/dep.go": `package dep
import "example.test/fixture/value"
func Produce() string { return value.Read() }
`,
		"value/value.go": `package value
func Read() string { return "value" }
`,
	} {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	cfg := &packages.Config{
		Mode: packages.LoadSyntax,
		Dir:  dir,
		Env:  append(os.Environ(), "GOWORK=off"),
		// An overlay asks go/packages to fall back to the dependency's
		// source. LoadSyntax still type-checks only its declarations.
		Overlay: map[string][]byte{filepath.Join(dir, "root.go"): []byte(source)},
	}
	roots, err := packages.Load(cfg, ".")
	if err != nil {
		t.Fatal(err)
	}
	if len(roots) != 1 || packages.PrintErrors(roots) != 0 {
		t.Fatal("the fixture must load as one well-typed root package")
	}
	dependency := roots[0].Imports["example.test/fixture/dep"]
	if len(dependency.Syntax) == 0 {
		t.Fatal("the dependency did not fall back to source")
	}

	prog, ssaRoots := buildSSA(roots)
	root := ssaRoots[0].Func("Root")
	produce := prog.Package(dependency.Types).Func("Produce")
	if len(produce.Blocks) != 0 {
		t.Fatal("SSA built the body of a dependency outside the analysed package")
	}
	for _, edge := range cha.CallGraph(prog).Nodes[root].Out {
		if edge.Callee.Func == produce {
			return
		}
	}
	t.Fatal("the root's call to the dependency was lost")
}
