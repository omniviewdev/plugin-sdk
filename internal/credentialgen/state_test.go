package credentialgen_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"strings"
	"testing"
)

// TestPackageHoldsNoState keeps the seam static: binders are chosen by type
// argument, so the package declares no variable and no init function.
func TestPackageHoldsNoState(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	scanned := 0
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, parseErr := parser.ParseFile(fset, name, nil, 0)
		if parseErr != nil {
			t.Fatalf("parse %s: %v", name, parseErr)
		}
		scanned++
		for _, decl := range file.Decls {
			if what := stateDecl(decl); what != "" {
				t.Errorf("%s: %s", fset.Position(decl.Pos()), what)
			}
		}
	}
	if scanned == 0 {
		t.Fatal("no source files found in the package")
	}
}

// stateDecl names a package-level variable or init function, or returns "".
func stateDecl(decl ast.Decl) string {
	switch d := decl.(type) {
	case *ast.GenDecl:
		if d.Tok == token.VAR {
			return "package-level variable"
		}
	case *ast.FuncDecl:
		if d.Recv == nil && d.Name.Name == "init" {
			return "init function"
		}
	}
	return ""
}
