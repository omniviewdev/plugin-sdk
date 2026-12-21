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

// decodeHit is one decode that fills a PluginMeta: the function that holds it
// and its place.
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

// decodesOfPluginMeta loads the packages that patterns name, with their
// non-test files only, and returns every call that decodes into a PluginMeta
// outside exempt (slash-separated paths from the module root).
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

	var hits []decodeHit
	for _, pkg := range pkgs {
		require.Empty(t, pkg.Errors, "package %s does not type-check", pkg.PkgPath)
		meta := pluginMetaType(pkg)
		if meta == nil {
			continue
		}
		for _, file := range pkg.Syntax {
			rel, relErr := filepath.Rel(root, pkg.Fset.File(file.Pos()).Name())
			require.NoError(t, relErr)
			rel = filepath.ToSlash(rel)
			if !slices.Contains(exempt, rel) {
				hits = append(hits, decodesInFile(pkg, file, meta, rel)...)
			}
		}
	}
	return hits
}

// decodesInFile returns the decodes into a PluginMeta in one file; rel is its
// path from the module root.
func decodesInFile(pkg *packages.Package, file *ast.File, meta types.Type, rel string) []decodeHit {
	var hits []decodeHit
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		ast.Inspect(fn.Body, func(node ast.Node) bool {
			call, isCall := node.(*ast.CallExpr)
			if !isCall {
				return true
			}
			if target := decodeTarget(pkg.TypesInfo, call); target != nil &&
				holdsPluginMeta(pkg.TypesInfo.TypeOf(target), meta, map[types.Type]bool{}) {
				hits = append(hits, decodeHit{
					function: fn.Name.Name,
					position: rel + ":" + strconv.Itoa(pkg.Fset.Position(call.Pos()).Line),
				})
			}
			return true
		})
	}
	return hits
}

// pluginMetaType is config.PluginMeta as the package sees it, or nil when the
// package neither is pkg/config nor imports it.
func pluginMetaType(pkg *packages.Package) types.Type {
	var configPackage *types.Package
	switch {
	case pkg.PkgPath == configPath:
		configPackage = pkg.Types
	case pkg.Imports[configPath] != nil:
		configPackage = pkg.Imports[configPath].Types
	}
	if configPackage == nil {
		return nil
	}
	object := configPackage.Scope().Lookup("PluginMeta")
	if object == nil {
		return nil
	}
	return object.Type()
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

// holdsPluginMeta reports whether decoding into t can fill a PluginMeta: t is
// one, has its fields, or reaches one through a pointer, slice, array, map or
// struct field.
func holdsPluginMeta(t, meta types.Type, seen map[types.Type]bool) bool {
	if t == nil || seen[t] {
		return false
	}
	seen[t] = true
	switch t := t.(type) {
	case *types.Named:
		if types.Identical(t.Underlying(), meta.Underlying()) {
			return true
		}
		return holdsPluginMeta(t.Underlying(), meta, seen)
	case *types.Pointer:
		return holdsPluginMeta(t.Elem(), meta, seen)
	case *types.Slice:
		return holdsPluginMeta(t.Elem(), meta, seen)
	case *types.Array:
		return holdsPluginMeta(t.Elem(), meta, seen)
	case *types.Map:
		return holdsPluginMeta(t.Key(), meta, seen) || holdsPluginMeta(t.Elem(), meta, seen)
	case *types.Struct:
		for field := range t.Fields() {
			if holdsPluginMeta(field.Type(), meta, seen) {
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
	hits := decodesOfPluginMeta(t, []string{"./pkg/config/testdata/decodeviolation"})
	require.Equal(t, []string{
		"DerivedType", "InsideAMap", "InsideAStruct", "JSONDecoder", "JSONUnmarshal",
		"YAMLDecoder", "YAMLNode", "YAMLUnmarshal",
	}, functions(hits))
}

// TestOnlyLoadDecodesPluginMeta is the one-decoder rule: every reader of a
// manifest goes through PluginMeta.Load, so the strict walk, the retired keys
// and the id rule run for each of them. meta.go holds Load and the lenient
// UnmarshalJSON; nothing else in the module decodes into a PluginMeta.
func TestOnlyLoadDecodesPluginMeta(t *testing.T) {
	hits := decodesOfPluginMeta(t, []string{"./..."}, "pkg/config/meta.go")
	require.Empty(t, hits, "decode a manifest with PluginMeta.Load")
}
