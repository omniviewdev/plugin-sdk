// Package telemetryattrs checks OpenTelemetry attribute keys against the telemetry registry.
//
// Every attribute.String/Int/Bool/... constructor, attribute.Key(...) conversion, method call on a
// constant attribute.Key and attribute.KeyValue{Key: ...} literal is checked, wherever it is used
// (span.SetAttributes, trace.WithAttributes, metric.WithAttributes, span events, resources):
//
//   - variable-key: the key is not a compile-time constant, so neither this linter nor the
//     export-time allow-list can know it (plans/00 section 1.3 "declared, not discovered").
//   - undeclared-key: the key is not declared in telemetry/registry.yaml.
//   - sensitive-key: the key name looks like it carries raw identifiers of the user's
//     infrastructure (connection_id, namespace, resource.id, url.path, ...) and is not declared
//     class: local, pseudonymous, or as a closed enum (plans/00 section 1.4).
package telemetryattrs

import (
	"errors"
	"go/ast"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/passes/inspect"

	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/lint/internal/otelx"
	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/lint/internal/registry"
)

const doc = `check OpenTelemetry attribute keys are constant, declared in the registry and not sensitive

Flags attribute keys that are not constants, keys missing from telemetry/registry.yaml (when a
registry is found) and keys whose names suggest raw infrastructure identifiers unless the
registry declares them class: local, pseudonymous or a closed enum.`

// Analyzer is the telemetryattrs analyzer.
var Analyzer = newAnalyzer() //nolint:gochecknoglobals // go/analysis analyzers are package-level singletons

func newAnalyzer() *analysis.Analyzer {
	a := &analysis.Analyzer{
		Name:     "telemetryattrs",
		Doc:      doc,
		Run:      run,
		Requires: []*analysis.Analyzer{inspect.Analyzer},
	}
	a.Flags.StringVar(&registry.Shared.Path, "registry", registry.DefaultPath,
		"telemetry registry YAML; relative paths are searched from the working directory and each "+
			"parent of the package directory")
	return a
}

// isAttrCtor reports whether name is one of the attribute package's KeyValue constructors whose
// first argument is the key.
func isAttrCtor(name string) bool {
	switch name {
	case "String", "Int", "Int64", "Bool", "Float64", "Stringer",
		"StringSlice", "IntSlice", "Int64Slice", "BoolSlice", "Float64Slice":
		return true
	}
	return false
}

type checker struct {
	pass *analysis.Pass
	rep  *otelx.Reporter
	reg  *registry.Registry // nil when no registry was found
}

func run(pass *analysis.Pass) (any, error) {
	ins, err := otelx.Inspector(pass)
	if err != nil {
		return nil, err
	}
	reg, err := registry.Shared.Find(otelx.PackageDir(pass))
	if err != nil && !errors.Is(err, registry.ErrNotFound) {
		return nil, err
	}
	c := &checker{pass: pass, rep: otelx.NewReporter(pass), reg: reg}
	ins.Preorder([]ast.Node{(*ast.CallExpr)(nil), (*ast.CompositeLit)(nil)}, func(n ast.Node) {
		switch x := n.(type) {
		case *ast.CallExpr:
			c.checkCall(x)
		case *ast.CompositeLit:
			c.checkKeyValueLit(x)
		}
	})
	return nil, nil //nolint:nilnil // go/analysis: this analyzer has no result
}

// isConversion reports whether call is a type conversion such as attribute.Key(x).
func (c *checker) isConversion(call *ast.CallExpr) bool {
	tv, ok := c.pass.TypesInfo.Types[call.Fun]
	return ok && tv.IsType()
}

// check checks a key expression found at node at.
func (c *checker) check(keyExpr ast.Expr, at ast.Node) {
	if c.rep.Skip(at.Pos()) {
		return
	}
	key, ok := otelx.ConstString(c.pass.TypesInfo, keyExpr)
	if !ok {
		c.rep.Reportf(keyExpr, "variable-key",
			"attribute key is not a constant; declare it in %s and use the generated constant", registryName(c.reg))
		return
	}
	c.checkKey(key, keyExpr)
}

func (c *checker) checkCall(call *ast.CallExpr) {
	info := c.pass.TypesInfo
	// attribute.Key(x) conversion.
	if c.isConversion(call) {
		if otelx.IsNamed(info.Types[call.Fun].Type, otelx.AttributePkg, "Key") && len(call.Args) == 1 {
			c.check(call.Args[0], call)
		}
		return
	}
	fn := otelx.Callee(info, call)
	if len(call.Args) >= 1 && fn != nil && isAttrCtor(fn.Name()) &&
		otelx.IsPkgFunc(info, call, otelx.AttributePkg, fn.Name()) {
		c.check(call.Args[0], call)
		return
	}
	// k.String(v) etc. on a constant attribute.Key (e.g. a generated or semconv constant).
	recv := otelx.RecvNamed(fn)
	if recv == nil || !otelx.IsNamed(recv, otelx.AttributePkg, "Key") {
		return
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return
	}
	if inner, isCall := sel.X.(*ast.CallExpr); isCall && c.isConversion(inner) {
		return // attribute.Key("k").String(v): checked at the conversion.
	}
	if key, isConst := otelx.ConstString(info, sel.X); isConst && !c.rep.Skip(call.Pos()) {
		c.checkKey(key, sel.X)
	}
}

func (c *checker) checkKeyValueLit(lit *ast.CompositeLit) {
	if !otelx.IsNamed(c.pass.TypesInfo.TypeOf(lit), otelx.AttributePkg, "KeyValue") {
		return
	}
	for _, elt := range lit.Elts {
		kv, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		if id, isIdent := kv.Key.(*ast.Ident); !isIdent || id.Name != "Key" {
			continue
		}
		if conv, isCall := kv.Value.(*ast.CallExpr); isCall && c.isConversion(conv) {
			continue // attribute.Key(x): checked at the conversion
		}
		c.check(kv.Value, lit)
	}
}

func (c *checker) checkKey(key string, at ast.Expr) {
	_, declared := c.reg.Attr(key)
	if why, sensitive := registry.Sensitive(key); sensitive && !c.reg.AllowsSensitive(key) {
		suffix := ""
		if c.reg != nil && !declared {
			suffix = " (also undeclared)"
		}
		c.rep.Reportf(at, "sensitive-key",
			"attribute key %q looks like a raw %s%s; use a pseudonym/enum key (e.g. omniview.connection.ref, "+
				"omniview.resource.kind_class) or declare it class: local",
			key, why, suffix)
		return
	}
	if c.reg != nil && !declared {
		c.rep.Reportf(at, "undeclared-key", "attribute key %q is not declared in %s", key, registryName(c.reg))
	}
}

func registryName(reg *registry.Registry) string {
	if reg == nil || reg.Path == "" {
		return registry.DefaultPath
	}
	return "the telemetry registry"
}
