package contractgen_test

import (
	"fmt"
	"go/ast"
	"go/types"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
	"golang.org/x/tools/go/packages"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"

	"github.com/omniviewdev/plugin-sdk/internal/contractgen"
)

const protoPackagePrefix = "github.com/omniviewdev/plugin-sdk/proto/"

//nolint:gochecknoglobals // The packages are type-checked once for the tests of this file.
var (
	loadOnce sync.Once
	loaded   []*packages.Package
	errLoad  error
)

// codecPackages type-checks the packages that the table names as the ones that encode and decode JSON fields.
func codecPackages(t *testing.T) []*packages.Package {
	t.Helper()
	loadOnce.Do(func() {
		seen := map[string]bool{}
		var patterns []string
		for _, field := range contractgen.JSONFields() {
			for _, codec := range field.Codec {
				if !seen[codec] {
					seen[codec] = true
					patterns = append(patterns, "./"+codec)
				}
			}
		}
		config := &packages.Config{
			Mode: packages.NeedName | packages.NeedSyntax | packages.NeedTypes | packages.NeedTypesInfo |
				packages.NeedImports | packages.NeedFiles,
			Dir: moduleRoot(t),
		}
		loaded, errLoad = packages.Load(config, patterns...)
	})
	require.NoError(t, errLoad)
	for _, pkg := range loaded {
		require.Empty(t, pkg.Errors, pkg.PkgPath)
	}
	return loaded
}

// goFieldName is the name protoc-gen-go gives a field: each word of the snake case capitalized.
func goFieldName(name protoreflect.Name) string {
	var out strings.Builder
	for _, word := range strings.Split(string(name), "_") {
		out.WriteString(strings.ToUpper(word[:1]) + word[1:])
	}
	return out.String()
}

// typeKey names a named type by package path and name; a pointer, slice, array or map is its element's.
func typeKey(t types.Type) string {
	for {
		switch u := t.(type) {
		case *types.Pointer:
			t = u.Elem()
		case *types.Slice:
			t = u.Elem()
		case *types.Array:
			t = u.Elem()
		case *types.Map:
			t = u.Elem()
		case *types.Named:
			if u.Obj().Pkg() == nil {
				return u.Obj().Name()
			}
			return u.Obj().Pkg().Path() + "." + u.Obj().Name()
		default:
			return ""
		}
	}
}

func reflectKey(t reflect.Type) string {
	for t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice || t.Kind() == reflect.Array || t.Kind() == reflect.Map {
		t = t.Elem()
	}
	return t.PkgPath() + "." + t.Name()
}

// source is one source file of the codec packages, with what the binding check needs to know about it.
type source struct {
	touches bool            // a function of it reads or writes the field
	seen    map[string]bool // the types of the expressions in it, by typeKey
}

// bindingProblems says what in the table is not true of the code: the field is read or written by no function of its
// codec packages, or a root type does not appear in a source file that does. The check is by file: the encoder of a
// field often takes an any, and the typed value is a few lines away in the function that calls it.
func bindingProblems(pkgs []*packages.Package, field contractgen.JSONField) []string {
	descriptor, err := protoregistry.GlobalFiles.FindDescriptorByName(protoreflect.FullName(field.Field))
	if err != nil {
		return []string{field.Field + " is not a field of the descriptors"}
	}
	goName := goFieldName(descriptor.Name())
	var sources []*source
	for _, pkg := range pkgs {
		if !contains(field.Codec, strings.TrimPrefix(pkg.PkgPath, "github.com/omniviewdev/plugin-sdk/")) {
			continue
		}
		for _, file := range pkg.Syntax {
			sources = append(sources, inspectFile(pkg, file, goName))
		}
	}
	var handling []*source
	for _, candidate := range sources {
		if candidate.touches {
			handling = append(handling, candidate)
		}
	}
	if len(handling) == 0 {
		return []string{field.Field + ": no function of " + strings.Join(field.Codec, ", ") + " reads or writes it"}
	}
	roots, err := field.FieldRoots()
	if err != nil {
		return []string{err.Error()}
	}
	var problems []string
	for _, root := range roots {
		key := reflectKey(root)
		if !slices.ContainsFunc(handling, func(s *source) bool { return s.seen[key] }) {
			problems = append(problems, fmt.Sprintf("%s: %s appears in no file that handles the field", field.Field, root))
		}
	}
	return problems
}

func contains(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func inspectFile(pkg *packages.Package, file *ast.File, goName string) *source {
	found := &source{seen: map[string]bool{}}
	ast.Inspect(file, func(node ast.Node) bool {
		switch n := node.(type) {
		case *ast.SelectorExpr:
			if (n.Sel.Name == goName || n.Sel.Name == "Get"+goName) && isProtoValue(pkg, n.X) {
				found.touches = true
			}
		case *ast.KeyValueExpr:
			if key, ok := n.Key.(*ast.Ident); ok && key.Name == goName {
				found.touches = true
			}
		}
		if expr, ok := node.(ast.Expr); ok {
			if t := pkg.TypesInfo.TypeOf(expr); t != nil {
				if key := typeKey(t); key != "" {
					found.seen[key] = true
				}
			}
		}
		return true
	})
	return found
}

// isProtoValue is whether an expression is a value of a type of the generated proto packages.
func isProtoValue(pkg *packages.Package, expr ast.Expr) bool {
	t := pkg.TypesInfo.TypeOf(expr)
	return t != nil && strings.HasPrefix(typeKey(t), protoPackagePrefix)
}

// Every field that carries JSON is in the table, and every entry is such a field, holds something or says why not.
func TestEveryJSONFieldIsMapped(t *testing.T) {
	require.NoError(t, contractgen.CheckJSONFields(contractgen.JSONFieldNames(), contractgen.JSONFields()))
	names := contractgen.JSONFieldNames()
	require.Contains(t, names, "omniview.resource.v2.AncillaryRequest.access_json")
	require.Contains(t, names, "omniview.resource.v2.AncillaryResponse.json", "named json, in the explicit list")
	require.Contains(t, names, "omniview.activity.v1.ReportRequest.payload", "named payload, in the explicit list")
}

// The check fails for what it is meant to find: a field that carries JSON and has no entry, an entry for a field that
// does not exist, an entry that holds nothing and says no reason, a field mapped twice.
func TestTheFieldTableIsCheckedBothWays(t *testing.T) {
	roots := []reflect.Type{reflect.TypeFor[string]()}
	table := []contractgen.JSONField{
		{Field: "a.A.x_json", Roots: roots}, {Field: "a.A.y_json", Free: "a document"},
	}
	require.NoError(t, contractgen.CheckJSONFields([]string{"a.A.x_json", "a.A.y_json"}, table))
	require.ErrorContains(t, contractgen.CheckJSONFields([]string{"a.A.x_json", "a.A.y_json", "a.A.z_json"}, table),
		"a.A.z_json carries JSON and holds no mapped type")
	only := []string{"a.A.x_json"}
	require.ErrorContains(t, contractgen.CheckJSONFields(only, table), "a.A.y_json is mapped and is not")
	require.ErrorContains(t, contractgen.CheckJSONFields(only, []contractgen.JSONField{{Field: "a.A.x_json"}}),
		"holds no root type and gives no reason")
	require.ErrorContains(t, contractgen.CheckJSONFields(only, append(table[:1], table[0])), "mapped twice")
	require.ErrorContains(t, contractgen.CheckJSONFields(only,
		[]contractgen.JSONField{{Field: "a.A.x_json", Roots: roots, Free: "also"}}), "also free-form")
}

// The table is true of the code: for each field, a function of its codec packages reads or writes it, and each root
// type appears in a source file that does. A mapping to a type that is never encoded or decoded for the field
// fails, and so does a field that no codec package touches.
func TestEveryMappedTypeIsHandledWhereItsFieldIs(t *testing.T) {
	pkgs := codecPackages(t)
	for _, field := range contractgen.JSONFields() {
		if len(field.Roots)+len(field.Wires) == 0 {
			continue
		}
		require.Empty(t, bindingProblems(pkgs, field), field.Field)
	}
}

func TestTheBindingCheckFailsForAWrongMapping(t *testing.T) {
	pkgs := codecPackages(t)
	var extractor contractgen.JSONField
	for _, field := range contractgen.JSONFields() {
		if strings.HasSuffix(field.Field, ".extractor_json") {
			extractor = field
		}
	}
	require.NotEmpty(t, extractor.Field)

	wrong := extractor
	wrong.Roots = []reflect.Type{reflect.TypeFor[contractgen.WireJSONRoot]()}
	problems := bindingProblems(pkgs, wrong)
	require.Len(t, problems, 1)
	require.Contains(t, problems[0], "WireJSONRoot")

	elsewhere := extractor
	elsewhere.Codec = []string{"pkg/activity"}
	problems = bindingProblems(pkgs, elsewhere)
	require.Len(t, problems, 1)
	require.Contains(t, problems[0], "no function")
}
