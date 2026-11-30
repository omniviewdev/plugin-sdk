package credentialgen_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// hookName matches the identifiers of the credential-generation hook, which is
// module-internal and must never become author-facing API.
var hookName = regexp.MustCompile(`Credential.*Provider|BindCredential`)

// TestAuthorPackagesExportNoCredentialHook parses the public packages that once
// carried the hook and rejects any exported declaration, method, field or
// interface method that names it again.
func TestAuthorPackagesExportNoCredentialHook(t *testing.T) {
	fset := token.NewFileSet()
	for _, dir := range []string{"../../pkg/resource/v2", "../../pkg/credential"} {
		if scanned := scanPackage(t, fset, dir); scanned == 0 {
			t.Fatalf("no source files found in %s", dir)
		}
	}
}

func scanPackage(t *testing.T, fset *token.FileSet, dir string) int {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read %s: %v", dir, err)
	}
	scanned := 0
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, parseErr := parser.ParseFile(fset, filepath.Join(dir, name), nil, 0)
		if parseErr != nil {
			t.Fatalf("parse %s: %v", name, parseErr)
		}
		scanned++
		ast.Inspect(file, func(n ast.Node) bool {
			for _, id := range declaredNames(n) {
				if id.IsExported() && hookName.MatchString(id.Name) {
					t.Errorf("%s: exported %s names the credential-generation hook", fset.Position(id.Pos()), id.Name)
				}
			}
			return true
		})
	}
	return scanned
}

// declaredNames returns the identifiers n declares: functions, methods, types,
// values, struct fields and interface methods. A method of an unexported type
// is not reachable from another module, so it is not declared author surface.
func declaredNames(n ast.Node) []*ast.Ident {
	switch d := n.(type) {
	case *ast.FuncDecl:
		if d.Recv != nil && !ast.IsExported(receiverName(d.Recv.List[0].Type)) {
			return nil
		}
		return []*ast.Ident{d.Name}
	case *ast.TypeSpec:
		return []*ast.Ident{d.Name}
	case *ast.ValueSpec:
		return d.Names
	case *ast.Field:
		return d.Names
	}
	return nil
}

// receiverName returns the base type name of a method receiver, looking through
// pointers and type arguments.
func receiverName(expr ast.Expr) string {
	for {
		switch e := expr.(type) {
		case *ast.StarExpr:
			expr = e.X
		case *ast.IndexExpr:
			expr = e.X
		case *ast.IndexListExpr:
			expr = e.X
		case *ast.ParenExpr:
			expr = e.X
		case *ast.Ident:
			return e.Name
		default:
			return ""
		}
	}
}
