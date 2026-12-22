package contractgen

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"strconv"
	"strings"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
)

// maxSourceBytes bounds a Go file that the search reads.
const maxSourceBytes = 4 << 20

// searchShims finds what a bump leaves behind in the Go source that reads the surface's constant (old.Native): a case
// on the old major in a switch, and a function, method or type whose name ends in V<old major> or v<old major>. Code
// that does not read the constant is about another number and is not searched. Tests, generated files and the folders
// testdata and vendor, and any folder that starts with a dot, are not code of the SDK and are skipped. A file that does
// not parse is a finding, since what the search could not read could hold a shim.
func searchShims(source fs.FS, old contract.Snapshot, oldMajor string) []Finding {
	if source == nil {
		return nil
	}
	var findings []Finding
	_ = fs.WalkDir(source, ".", func(name string, entry fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return fs.SkipDir // A folder that cannot be listed is left out; a file that cannot be read is skipped.
		case entry.IsDir():
			if skippedFolder(entry.Name()) && name != "." {
				return fs.SkipDir
			}
			return nil
		case !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go"):
			return nil
		}
		findings = append(findings, searchFile(source, name, old, oldMajor)...)
		return nil
	})
	return findings
}

func skippedFolder(name string) bool {
	return name == "testdata" || name == "vendor" || strings.HasPrefix(name, ".")
}

func searchFile(source fs.FS, name string, old contract.Snapshot, oldMajor string) []Finding {
	file, err := source.Open(name)
	if err != nil {
		return nil
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxSourceBytes+1))
	if err != nil {
		return nil
	}
	unreadable := Finding{Rule: "unreadable-source", Surface: old.ID, Detail: name}
	if len(data) > maxSourceBytes {
		return []Finding{unreadable}
	}
	fset := token.NewFileSet()
	parsed, err := parser.ParseFile(fset, name, data, parser.SkipObjectResolution|parser.ParseComments)
	if err != nil {
		return []Finding{unreadable}
	}
	if ast.IsGenerated(parsed) || !readsConstant(parsed, old.Native) {
		return nil
	}
	var findings []Finding
	ast.Inspect(parsed, func(node ast.Node) bool {
		switch n := node.(type) {
		case *ast.CaseClause:
			for _, expr := range n.List {
				if literalIs(expr, oldMajor) {
					findings = append(findings, Finding{
						Rule: "shim-case", Surface: old.ID, Detail: placeOf(fset, name, expr.Pos()),
					})
				}
			}
		case *ast.FuncDecl:
			findings = appendName(findings, old, oldMajor, n.Name)
		case *ast.TypeSpec:
			findings = appendName(findings, old, oldMajor, n.Name)
		}
		return true
	})
	return findings
}

func placeOf(fset *token.FileSet, name string, pos token.Pos) string {
	return name + ":" + strconv.Itoa(fset.Position(pos).Line)
}

// readsConstant is whether a file names the constant of the surface, as an identifier or as the member of a package.
func readsConstant(file *ast.File, native string) bool {
	found := false
	ast.Inspect(file, func(node ast.Node) bool {
		if ident, ok := node.(*ast.Ident); ok && ident.Name == native {
			found = true
		}
		return !found
	})
	return found
}

// literalIs is whether an expression is the number or the string of a major: 1 or "1".
func literalIs(expr ast.Expr, major string) bool {
	literal, ok := expr.(*ast.BasicLit)
	if !ok {
		return false
	}
	switch literal.Kind { //nolint:exhaustive // Only numbers and strings are a major.
	case token.INT:
		return literal.Value == major
	case token.STRING:
		text, err := strconv.Unquote(literal.Value)
		return err == nil && text == major
	}
	return false
}

func appendName(findings []Finding, old contract.Snapshot, oldMajor string, ident *ast.Ident) []Finding {
	if strings.HasSuffix(ident.Name, "V"+oldMajor) || strings.HasSuffix(ident.Name, "v"+oldMajor) {
		return append(findings, Finding{Rule: "shim-name", Surface: old.ID, Detail: ident.Name})
	}
	return findings
}
