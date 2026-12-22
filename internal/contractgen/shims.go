package contractgen

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
)

// maxSourceBytes bounds a Go file that the search reads.
const maxSourceBytes = 4 << 20

// searchShims finds what a bump leaves behind, in the packages that own the surface: the folders of Go files where
// one of them names the surface's constant (old.Native).
//
//   - shim-case: a switch on the old major. A switch is one when its tag is the constant or a name that the package
//     sets from the constant (an alias, `wire := c.Native`, `var wire = c.Native`, `s.wire = c.Native`), or when one of
//     its cases is the constant or such a name; a case clause of it, and a comparison of the constant or an alias with
//     a literal, that is the old major (the number or its string) is a finding.
//   - shim-name: a function, method or type of the package whose name ends in V<old major> or v<old major>.
//   - unreadable-source: a Go file of such a folder that does not parse, or is larger than the search reads: what it
//     could not read could hold a shim.
//
// What it does not see, and a review has to: a switch on a value read from a message or a function and not set from
// the constant (resp.GetWire(), a parameter), a decoder that is chosen by a map, a table or a reflect call, an alias
// that is passed through a function or a struct field of another name, code in a package that never names the
// constant, a name that is not spelled with V<major>, and anything that is not Go. Tests, generated files, and the
// folders testdata and vendor and those that start with a dot are not code of the SDK and are skipped.
func searchShims(source fs.FS, old contract.Snapshot, oldMajor string) []Finding {
	if source == nil {
		return nil
	}
	folders := map[string][]string{}
	_ = fs.WalkDir(source, ".", func(name string, entry fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return fs.SkipDir // A folder that cannot be listed is left out; a file that cannot be read is skipped.
		case entry.IsDir():
			if skippedFolder(entry.Name()) && name != "." {
				return fs.SkipDir
			}
		case strings.HasSuffix(name, ".go") && !strings.HasSuffix(name, "_test.go"):
			folders[path.Dir(name)] = append(folders[path.Dir(name)], name)
		}
		return nil
	})
	names := make([]string, 0, len(folders))
	for folder := range folders {
		names = append(names, folder)
	}
	slices.Sort(names)

	var findings []Finding
	for _, folder := range names {
		findings = append(findings, searchFolder(source, folders[folder], old, oldMajor)...)
	}
	return findings
}

func skippedFolder(name string) bool {
	return name == "testdata" || name == "vendor" || strings.HasPrefix(name, ".")
}

// sourceFile is a Go file that was parsed.
type sourceFile struct {
	name string
	fset *token.FileSet
	file *ast.File
}

// searchFolder searches the files of one folder, when one of them names the constant.
func searchFolder(source fs.FS, files []string, old contract.Snapshot, oldMajor string) []Finding {
	unreadable := func(name string) Finding {
		return Finding{Rule: "unreadable-source", Surface: old.ID, Detail: name}
	}
	contents := make([][]byte, len(files))
	mentions := false
	for i, name := range files {
		data, err := readSource(source, name)
		if err != nil {
			continue
		}
		contents[i] = data
		mentions = mentions || bytes.Contains(data, []byte(old.Native))
	}
	if !mentions {
		return nil
	}
	var findings []Finding
	var parsed []sourceFile
	reads := false
	for i, name := range files {
		if contents[i] == nil {
			continue
		}
		if len(contents[i]) > maxSourceBytes {
			findings = append(findings, unreadable(name))
			continue
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, name, contents[i], parser.SkipObjectResolution|parser.ParseComments)
		if err != nil {
			findings = append(findings, unreadable(name))
			continue
		}
		if ast.IsGenerated(file) {
			continue
		}
		parsed = append(parsed, sourceFile{name: name, fset: fset, file: file})
		reads = reads || namesConstant(file, old.Native)
	}
	if !reads {
		return findings
	}
	aliases := aliasesOf(parsed, old.Native)
	for _, f := range parsed {
		findings = append(findings, searchFile(f, old, oldMajor, aliases)...)
	}
	return findings
}

// readSource reads a Go file through a limit, one byte past it, so that a file over the limit is known without being
// held.
func readSource(source fs.FS, name string) ([]byte, error) {
	file, err := source.Open(name)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxSourceBytes+1))
	if err != nil {
		return nil, err
	}
	if data == nil {
		data = []byte{}
	}
	return data, nil
}

// namesConstant is whether a file names the constant of the surface, as an identifier or as the member of a package.
func namesConstant(file *ast.File, native string) bool {
	found := false
	ast.Inspect(file, func(node ast.Node) bool {
		if ident, ok := node.(*ast.Ident); ok && ident.Name == native {
			found = true
		}
		return !found
	})
	return found
}

// aliasesOf are the names that the files set from the constant, or from another such name: the names of variables
// and constants declared with it, of identifiers assigned it, and of struct fields assigned it. It is by name, across
// the package, so it takes a name that is used for something else too: that is a finding to read, not a miss.
func aliasesOf(files []sourceFile, native string) map[string]bool {
	aliases := map[string]bool{native: true}
	for changed := true; changed; {
		changed = false
		for _, f := range files {
			ast.Inspect(f.file, func(node ast.Node) bool {
				for _, name := range assignedFrom(node, aliases) {
					if name != "" && name != "_" && !aliases[name] {
						aliases[name] = true
						changed = true
					}
				}
				return true
			})
		}
	}
	return aliases
}

// assignedFrom are the names that a declaration or an assignment sets from an alias.
func assignedFrom(node ast.Node, aliases map[string]bool) []string {
	var names []string
	var left, right []ast.Expr
	switch n := node.(type) {
	case *ast.ValueSpec:
		for _, ident := range n.Names {
			left = append(left, ident)
		}
		right = n.Values
	case *ast.AssignStmt:
		left, right = n.Lhs, n.Rhs
	}
	for i, value := range right {
		if i < len(left) && isAlias(value, aliases) {
			names = append(names, nameOf(left[i]))
		}
	}
	return names
}

// nameOf is the name an expression is known by: an identifier, or the field of a selector.
func nameOf(expr ast.Expr) string {
	switch e := ast.Unparen(expr).(type) {
	case *ast.Ident:
		return e.Name
	case *ast.SelectorExpr:
		return e.Sel.Name
	}
	return ""
}

// isAlias is whether an expression is the constant or a name that was set from it: a conversion of one is too.
func isAlias(expr ast.Expr, aliases map[string]bool) bool {
	expr = ast.Unparen(expr)
	if call, ok := expr.(*ast.CallExpr); ok && len(call.Args) == 1 {
		if _, isType := ast.Unparen(call.Fun).(*ast.Ident); isType {
			return isAlias(call.Args[0], aliases)
		}
	}
	name := nameOf(expr)
	return name != "" && aliases[name]
}

func searchFile(f sourceFile, old contract.Snapshot, oldMajor string, aliases map[string]bool) []Finding {
	var findings []Finding
	ast.Inspect(f.file, func(node ast.Node) bool {
		switch n := node.(type) {
		case *ast.SwitchStmt:
			for _, expr := range casesOnOldMajor(n, aliases, oldMajor) {
				findings = append(findings, shimCase(f, old, expr.Pos()))
			}
		case *ast.BinaryExpr:
			if comparesOldMajor(n, aliases, oldMajor) {
				findings = append(findings, shimCase(f, old, n.Pos()))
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

func shimCase(f sourceFile, old contract.Snapshot, pos token.Pos) Finding {
	return Finding{Rule: "shim-case", Surface: old.ID, Detail: f.name + ":" + strconv.Itoa(f.fset.Position(pos).Line)}
}

// comparesOldMajor is whether an expression is == or != between an alias and the old major.
func comparesOldMajor(expr *ast.BinaryExpr, aliases map[string]bool, oldMajor string) bool {
	if expr.Op != token.EQL && expr.Op != token.NEQ {
		return false
	}
	return (isAlias(expr.X, aliases) && literalIs(expr.Y, oldMajor)) ||
		(isAlias(expr.Y, aliases) && literalIs(expr.X, oldMajor))
}

// casesOnOldMajor are the cases of a switch on the constant that are the old major. A switch is on the constant when
// its tag is the constant or an alias of it, or one of its cases is.
func casesOnOldMajor(stmt *ast.SwitchStmt, aliases map[string]bool, oldMajor string) []ast.Expr {
	var cases []ast.Expr
	for _, clause := range stmt.Body.List {
		if clause, ok := clause.(*ast.CaseClause); ok {
			cases = append(cases, clause.List...)
		}
	}
	on := stmt.Tag != nil && isAlias(stmt.Tag, aliases)
	for _, expr := range cases {
		on = on || isAlias(expr, aliases)
	}
	if !on {
		return nil
	}
	return slices.DeleteFunc(cases, func(expr ast.Expr) bool { return !literalIs(expr, oldMajor) })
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
