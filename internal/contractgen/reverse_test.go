package contractgen_test

import (
	"go/ast"
	"go/types"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"golang.org/x/tools/go/packages"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"

	"github.com/omniviewdev/plugin-sdk/internal/contractgen"
	"github.com/omniviewdev/plugin-sdk/internal/jsonshape"
	"github.com/omniviewdev/plugin-sdk/pkg/activity"
)

const sdkPrefix = "github.com/omniviewdev/plugin-sdk/"

// closure is every named type a set of roots reaches through the members of their shapes, by typeKey.
func closure(roots []reflect.Type) map[string]bool {
	seen := map[string]bool{}
	var visit func(reflect.Type)
	visit = func(t reflect.Type) {
		for t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice || t.Kind() == reflect.Array || t.Kind() == reflect.Map {
			if shape, declared := jsonshape.Lookup(t); declared {
				_ = shape
				break
			}
			t = t.Elem()
		}
		key := reflectKey(t)
		if seen[key] {
			return
		}
		seen[key] = true
		shape, ok := jsonshape.ShapeOf(t)
		if !ok {
			return
		}
		if shape.Elem != nil {
			visit(shape.Elem)
		}
		for _, member := range shape.Members {
			if member.Of != nil {
				visit(member.Of)
			}
		}
	}
	for _, root := range roots {
		visit(root)
	}
	return seen
}

// jsonFunction is whether a function is encoding/json's Marshal, MarshalIndent or Unmarshal, or a method Decode or
// Encode of its Decoder or Encoder.
func jsonFunction(fn *types.Func) bool {
	if fn.Pkg() == nil || fn.Pkg().Path() != "encoding/json" {
		return false
	}
	switch fn.Name() {
	case "Marshal", "MarshalIndent", "Unmarshal", "Decode", "Encode":
		return true
	}
	return false
}

func callee(pkg *packages.Package, call *ast.CallExpr) *types.Func {
	var ident *ast.Ident
	switch fun := call.Fun.(type) {
	case *ast.Ident:
		ident = fun
	case *ast.SelectorExpr:
		ident = fun.Sel
	default:
		return nil
	}
	fn, _ := pkg.TypesInfo.Uses[ident].(*types.Func)
	return fn
}

// anyParameters are the positions of the parameters of a function whose type is the empty interface.
func anyParameters(pkg *packages.Package, fn *ast.FuncDecl) []int {
	var positions []int
	position := 0
	for _, field := range fn.Type.Params.List {
		width := max(1, len(field.Names))
		if iface, ok := pkg.TypesInfo.TypeOf(field.Type).Underlying().(*types.Interface); ok && iface.Empty() {
			for i := range width {
				positions = append(positions, position+i)
			}
		}
		position += width
	}
	return positions
}

// reachesJSON is whether a function calls encoding/json or a helper already found.
func reachesJSON(pkg *packages.Package, fn *ast.FuncDecl, found map[string][]int) bool {
	reaches := false
	ast.Inspect(fn.Body, func(node ast.Node) bool {
		if call, isCall := node.(*ast.CallExpr); isCall {
			if target := callee(pkg, call); target != nil &&
				(jsonFunction(target) || (target.Pkg() == pkg.Types && found[target.Name()] != nil)) {
				reaches = true
			}
		}
		return !reaches
	})
	return reaches
}

// wrappers are the helpers of a package that take an any and reach encoding/json with it, directly or through another
// helper: by name, with the positions of their any parameters. The value a caller hands to one is encoded or decoded.
func wrappers(pkg *packages.Package) map[string][]int {
	found := map[string][]int{}
	for changed := true; changed; {
		changed = false
		for _, file := range pkg.Syntax {
			for _, decl := range file.Decls {
				fn, ok := decl.(*ast.FuncDecl)
				if !ok || fn.Body == nil || found[fn.Name.Name] != nil {
					continue
				}
				positions := anyParameters(pkg, fn)
				if len(positions) > 0 && reachesJSON(pkg, fn, found) {
					found[fn.Name.Name] = positions
					changed = true
				}
			}
		}
	}
	return found
}

// handedArguments is the arguments of a call that are encoded or decoded: all of those of encoding/json's functions,
// and those at the any parameters of a helper of the package that reaches it.
func handedArguments(pkg *packages.Package, call *ast.CallExpr, reaching map[string][]int) []ast.Expr {
	target := callee(pkg, call)
	if target == nil {
		return nil
	}
	if jsonFunction(target) {
		return call.Args
	}
	positions, wrapped := reaching[target.Name()]
	if target.Pkg() != pkg.Types || !wrapped {
		return nil
	}
	var args []ast.Expr
	for _, position := range positions {
		if position < len(call.Args) {
			args = append(args, call.Args[position])
		}
	}
	return args
}

// handedToJSON is the types, by typeKey, that a file passes to encoding/json or to a function of its package that
// reaches it: the values it encodes and decodes.
func handedToJSON(pkg *packages.Package, file *ast.File, reaching map[string][]int) []string {
	seen := map[string]bool{}
	ast.Inspect(file, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		for _, arg := range handedArguments(pkg, call, reaching) {
			if t := pkg.TypesInfo.TypeOf(arg); t != nil {
				if key := typeKey(t); strings.HasPrefix(key, sdkPrefix) && !strings.HasPrefix(key, protoPackagePrefix) {
					seen[key] = true
				}
			}
		}
		return true
	})
	keys := make([]string, 0, len(seen))
	for key := range seen {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// reverseProblems is the types that a codec file hands to encoding/json while it handles mapped fields, and that none
// of those fields' roots (nor the types they reach) is: a type the transport encodes that the table does not list.
// notJSONOfAField are types that the codec hands to encoding/json for something that is not one of the fields, each
// with the reason.
func reverseProblems(
	pkgs []*packages.Package, fields []contractgen.JSONField, notJSONOfAField map[string]string,
) []string {
	var problems []string
	for _, pkg := range pkgs {
		reaching := wrappers(pkg)
		for _, file := range pkg.Syntax {
			allowed, handled := allowedTypes(pkg, file, fields)
			if !handled {
				continue
			}
			for _, key := range handedToJSON(pkg, file, reaching) {
				if allowed[key] || notJSONOfAField[key] != "" {
					continue
				}
				problems = append(problems, pkg.Fset.File(file.Pos()).Name()+": "+key)
			}
		}
	}
	return problems
}

// allowedTypes is the types, by typeKey, that the roots of the fields a file handles reach, and whether it handles any.
func allowedTypes(pkg *packages.Package, file *ast.File, fields []contractgen.JSONField) (map[string]bool, bool) {
	allowed := map[string]bool{}
	handled := false
	for _, field := range fields {
		descriptor, err := protoregistry.GlobalFiles.FindDescriptorByName(protoreflect.FullName(field.Field))
		if err != nil || !contains(field.Codec, strings.TrimPrefix(pkg.PkgPath, sdkPrefix)) {
			continue
		}
		if !inspectFile(pkg, file, goFieldName(descriptor.Name())).touches {
			continue
		}
		roots, rootsErr := field.FieldRoots()
		if rootsErr != nil {
			continue
		}
		handled = true
		for key := range closure(roots) {
			allowed[key] = true
		}
	}
	return allowed, handled
}

// Every type that a codec file encodes or decodes while it handles JSON fields is one that the table lists for a field
// the file handles, or one the reverse list names with its reason. The check runs over the calls of encoding/json and
// of the package's own helpers that reach it, with the static types of their arguments.
func TestNoTypeIsEncodedThatTheTableDoesNotList(t *testing.T) {
	pkgs := codecPackages(t)
	require.Empty(t, reverseProblems(pkgs, contractgen.JSONFields(), notJSONOfAField),
		"types the codec files encode or decode that no field of the table lists")

	// The check finds what it is for: take the begin request out of the table and the transport that sends it is named.
	var without []contractgen.JSONField
	for _, field := range contractgen.JSONFields() {
		if field.Field == "omniview.activity.v1.ReportRequest.payload" {
			field.Roots = slices.DeleteFunc(slices.Clone(field.Roots), func(root reflect.Type) bool {
				return root == reflect.TypeFor[activity.BeginTaskRequest]()
			})
		}
		without = append(without, field)
	}
	problems := reverseProblems(pkgs, without, notJSONOfAField)
	require.Len(t, problems, 1)
	require.Contains(t, problems[0], "activity.BeginTaskRequest")
	require.Contains(t, problems[0], "transport.go")
}

// notJSONOfAField are the types that a codec file hands to encoding/json and that are no field's wire, each with why.
//
//nolint:gochecknoglobals // A table, read-only.
var notJSONOfAField = map[string]string{
	sdkPrefix + "pkg/activity.Record": "the client decodes the reply into Record, a superset of what the server writes " +
		"(replyRecord, which the table lists): a member the server adds is refused by Record's strict decode",
}
