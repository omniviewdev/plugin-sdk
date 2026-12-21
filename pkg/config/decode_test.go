package config_test

import (
	"go/ast"
	"go/types"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"
	"golang.org/x/tools/go/packages"
)

const (
	configPath = "github.com/omniviewdev/plugin-sdk/pkg/config"
	yamlPath   = "gopkg.in/yaml.v3"
	jsonPath   = "encoding/json"
)

// decodeHit is one decode that fills a PluginMeta: the function or package
// variable that holds it and its place.
type decodeHit struct {
	function string
	position string
}

// moduleRoot is the directory of go.mod, found from the test's directory.
func moduleRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	require.NoError(t, err)
	for {
		if _, err = os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		require.NotEqual(t, dir, parent, "no go.mod above the test directory")
		dir = parent
	}
}

// scan is what one pass of the decode test knows about the loaded packages.
type scan struct {
	// meta is config.PluginMeta.
	meta *types.Named
	// decoders holds, as "<package path>.<name>", each generic function that
	// decodes into a value of one of its type parameters.
	decoders map[string]bool
}

// decodesOfPluginMeta loads the packages that patterns name, with their
// non-test files only, and returns every decode that fills a PluginMeta
// outside exempt (slash-separated paths from the module root).
//
// It reports a call of yaml.Unmarshal, json.Unmarshal or a Decode method of
// yaml.v3 or encoding/json, in a function body or a package-level variable
// initialiser, whose target is a PluginMeta or a type that reaches one (through
// an alias, a defined type with its fields, a pointer, slice, array, map or a
// field, embedded or not). A call of a generic function that decodes into its
// type parameter is a hit when a type argument reaches a PluginMeta.
//
// It cannot see a decode whose target is an interface (any, or a reflect
// value), a decoder reached through a function or method value, a decode in a
// test file or another build constraint's file, a type parameter that a second
// generic function passes on, a generic method, or a decoder in a package the
// patterns do not load.
func decodesOfPluginMeta(t *testing.T, patterns []string, exempt ...string) []decodeHit {
	t.Helper()
	root := moduleRoot(t)
	cfg := &packages.Config{
		Mode: packages.NeedName | packages.NeedFiles | packages.NeedSyntax | packages.NeedTypes |
			packages.NeedTypesInfo | packages.NeedImports,
		Dir:   root,
		Env:   append(os.Environ(), "GOWORK=off"),
		Tests: false,
	}
	pkgs, err := packages.Load(cfg, patterns...)
	require.NoError(t, err)
	require.NotEmpty(t, pkgs)
	for _, pkg := range pkgs {
		require.Empty(t, pkg.Errors, "package %s does not type-check", pkg.PkgPath)
	}

	state := scan{meta: pluginMetaType(pkgs), decoders: map[string]bool{}}
	require.NotNil(t, state.meta, "the packages must reach pkg/config")
	for _, pkg := range pkgs {
		state.collectGenericDecoders(pkg)
	}

	var hits []decodeHit
	for _, pkg := range pkgs {
		for _, file := range pkg.Syntax {
			rel, relErr := filepath.Rel(root, pkg.Fset.File(file.Pos()).Name())
			require.NoError(t, relErr)
			if !slices.Contains(exempt, filepath.ToSlash(rel)) {
				hits = append(hits, state.decodesInFile(pkg, file, filepath.ToSlash(rel))...)
			}
		}
	}
	return hits
}

// pluginMetaType finds config.PluginMeta in the loaded packages or the ones
// they import.
func pluginMetaType(pkgs []*packages.Package) *types.Named {
	var found *types.Named
	packages.Visit(pkgs, nil, func(pkg *packages.Package) {
		if found != nil || pkg.PkgPath != configPath || pkg.Types == nil {
			return
		}
		if object := pkg.Types.Scope().Lookup("PluginMeta"); object != nil {
			found, _ = object.Type().(*types.Named)
		}
	})
	return found
}

// isPluginMeta matches PluginMeta and any defined type with its fields.
func (s scan) isPluginMeta(t types.Type) bool {
	named, ok := t.(*types.Named)
	if !ok {
		return false
	}
	if object := named.Obj(); object.Pkg() != nil && object.Pkg().Path() == configPath && object.Name() == "PluginMeta" {
		return true
	}
	return types.Identical(named.Underlying(), s.meta.Underlying())
}

func isTypeParam(t types.Type) bool {
	_, ok := t.(*types.TypeParam)
	return ok
}

// collectGenericDecoders records the generic functions of pkg that decode into
// a type parameter, so that a call that instantiates one with a PluginMeta is a
// decode of it.
func (s scan) collectGenericDecoders(pkg *packages.Package) {
	for _, file := range pkg.Syntax {
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil || fn.Type.TypeParams == nil || fn.Recv != nil {
				continue
			}
			ast.Inspect(fn.Body, func(node ast.Node) bool {
				call, isCall := node.(*ast.CallExpr)
				if !isCall {
					return true
				}
				if target := decodeTarget(pkg.TypesInfo, call); target != nil &&
					reaches(pkg.TypesInfo.TypeOf(target), isTypeParam, map[types.Type]bool{}) {
					s.decoders[pkg.PkgPath+"."+fn.Name.Name] = true
				}
				return true
			})
		}
	}
}

// decodesInFile returns the decodes into a PluginMeta in one file; rel is its
// path from the module root.
func (s scan) decodesInFile(pkg *packages.Package, file *ast.File, rel string) []decodeHit {
	var hits []decodeHit
	inspect := func(holder string, root ast.Node) {
		ast.Inspect(root, func(node ast.Node) bool {
			if s.decodesPluginMeta(pkg.TypesInfo, node) {
				hits = append(hits, decodeHit{
					function: holder,
					position: rel + ":" + strconv.Itoa(pkg.Fset.Position(node.Pos()).Line),
				})
			}
			return true
		})
	}
	for _, decl := range file.Decls {
		for holder, roots := range executable(decl) {
			for _, root := range roots {
				inspect(holder, root)
			}
		}
	}
	return hits
}

// executable returns the code that a declaration runs, by the name of the
// function or package variable that holds it: a function body, or the
// initialiser of each variable.
func executable(decl ast.Decl) map[string][]ast.Node {
	code := map[string][]ast.Node{}
	switch decl := decl.(type) {
	case *ast.FuncDecl:
		if decl.Body != nil {
			code[decl.Name.Name] = []ast.Node{decl.Body}
		}
	case *ast.GenDecl:
		for _, spec := range decl.Specs {
			if value, ok := spec.(*ast.ValueSpec); ok {
				for _, expr := range value.Values {
					code[value.Names[0].Name] = append(code[value.Names[0].Name], expr)
				}
			}
		}
	}
	return code
}

// decodesPluginMeta reports whether node is a decode call into a PluginMeta, or
// the name of a generic decoder instantiated with one.
func (s scan) decodesPluginMeta(info *types.Info, node ast.Node) bool {
	reachesMeta := func(t types.Type) bool { return reaches(t, s.isPluginMeta, map[types.Type]bool{}) }
	switch node := node.(type) {
	case *ast.CallExpr:
		target := decodeTarget(info, node)
		return target != nil && reachesMeta(info.TypeOf(target))
	case *ast.Ident:
		instance, ok := info.Instances[node]
		function, isFunc := info.Uses[node].(*types.Func)
		if !ok || !isFunc || function.Pkg() == nil || !s.decoders[function.Pkg().Path()+"."+function.Name()] {
			return false
		}
		for argument := range instance.TypeArgs.Types() {
			if reachesMeta(argument) {
				return true
			}
		}
	}
	return false
}

// decodeTarget is the argument of a call that a YAML or JSON decoder fills:
// the second of Unmarshal, the first of a Decode method. It is nil for any
// other call.
func decodeTarget(info *types.Info, call *ast.CallExpr) ast.Expr {
	selector, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return nil
	}
	fn, ok := info.Uses[selector.Sel].(*types.Func)
	if !ok || fn.Pkg() == nil {
		return nil
	}
	switch path := fn.Pkg().Path(); {
	case path != yamlPath && path != jsonPath:
		return nil
	case fn.Name() == "Unmarshal" && fn.Signature().Recv() == nil && len(call.Args) == 2:
		return call.Args[1]
	case fn.Name() == "Decode" && fn.Signature().Recv() != nil && len(call.Args) == 1:
		return call.Args[0]
	default:
		return nil
	}
}

// reaches reports whether a decode into t can fill a type that is matches: t
// is one, or reaches one through an alias, a defined type, a pointer, slice,
// array, map or struct field (embedded or not).
func reaches(t types.Type, is func(types.Type) bool, seen map[types.Type]bool) bool {
	if t == nil {
		return false
	}
	t = types.Unalias(t)
	if seen[t] {
		return false
	}
	seen[t] = true
	if is(t) {
		return true
	}
	switch t := t.(type) {
	case *types.Named:
		return reaches(t.Underlying(), is, seen)
	case *types.Pointer:
		return reaches(t.Elem(), is, seen)
	case *types.Slice:
		return reaches(t.Elem(), is, seen)
	case *types.Array:
		return reaches(t.Elem(), is, seen)
	case *types.Map:
		return reaches(t.Key(), is, seen) || reaches(t.Elem(), is, seen)
	case *types.Struct:
		for field := range t.Fields() {
			if reaches(field.Type(), is, seen) {
				return true
			}
		}
	}
	return false
}

func functions(hits []decodeHit) []string {
	names := make([]string, 0, len(hits))
	for _, hit := range hits {
		names = append(names, hit.function)
	}
	slices.Sort(names)
	return names
}

// The scan must find a decode in every form that fills a manifest, and leave
// the decodes of other values alone. Without this test a scan that finds
// nothing would pass for a clean module.
func TestDecodeScanFindsTheSeededViolations(t *testing.T) {
	hits := decodesOfPluginMeta(t, []string{
		"./pkg/config/testdata/decodeviolation", "./pkg/config/testdata/decodeviolation/indirect",
	})
	require.Equal(t, []string{
		"AliasType", "DerivedType", "EmbeddingStruct", "GenericHelperWithExplicitType",
		"GenericHelperWithInferredType", "InsideAMap", "InsideAStruct", "JSONDecoder", "JSONUnmarshal",
		"ThroughAnotherPackage", "YAMLDecoder", "YAMLNode", "YAMLUnmarshal", "initErr",
	}, functions(hits))
}

// TestOnlyLoadDecodesPluginMeta is the one-decoder rule: every reader of a
// manifest goes through PluginMeta.Load, so the strict walk, the retired keys
// and the id rule run for each of them. meta.go holds Load and the lenient
// UnmarshalJSON; nothing else in the module decodes into a PluginMeta.
// decodesOfPluginMeta says what the scan cannot see.
func TestOnlyLoadDecodesPluginMeta(t *testing.T) {
	hits := decodesOfPluginMeta(t, []string{"./..."}, "pkg/config/meta.go")
	require.Empty(t, hits, "decode a manifest with PluginMeta.Load")
}
