// Package otelx holds the type-based matchers the telemetrylint analyzers share: which calls are
// OpenTelemetry attribute constructors, span starters, metric instruments and loggers.
package otelx

import (
	"errors"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"path/filepath"
	"strings"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/passes/inspect"
	"golang.org/x/tools/go/ast/astutil"
	"golang.org/x/tools/go/ast/inspector"
	"golang.org/x/tools/go/types/typeutil"
)

// ErrNoInspector is returned by Inspector when the pass lacks the inspect analyzer's result.
var ErrNoInspector = errors.New("inspect.Analyzer result missing: add it to Requires")

// Inspector returns the inspect.Analyzer result of pass.
func Inspector(pass *analysis.Pass) (*inspector.Inspector, error) {
	ins, ok := pass.ResultOf[inspect.Analyzer].(*inspector.Inspector)
	if !ok {
		return nil, ErrNoInspector
	}
	return ins, nil
}

// Package paths.
const (
	AttributePkg = "go.opentelemetry.io/otel/attribute"
	TracePkg     = "go.opentelemetry.io/otel/trace"
	MetricPkg    = "go.opentelemetry.io/otel/metric"
	ContextPkg   = "context"
)

// Callee returns the function or method a call invokes, or nil (builtins, conversions, func values).
func Callee(info *types.Info, call *ast.CallExpr) *types.Func {
	fn, _ := typeutil.Callee(info, call).(*types.Func)
	return fn
}

// FuncPkg returns the package path of fn, or "".
func FuncPkg(fn *types.Func) string {
	if fn == nil || fn.Pkg() == nil {
		return ""
	}
	return fn.Pkg().Path()
}

// IsPkgFunc reports whether call invokes the package-level function pkg.name (one of names).
func IsPkgFunc(info *types.Info, call *ast.CallExpr, pkg string, names ...string) bool {
	fn := Callee(info, call)
	if fn == nil || FuncPkg(fn) != pkg {
		return false
	}
	if sig, ok := fn.Type().(*types.Signature); ok && sig.Recv() != nil {
		return false
	}
	for _, n := range names {
		if fn.Name() == n {
			return true
		}
	}
	return false
}

// RecvNamed returns the named type of a method's receiver (pointer stripped), or nil.
func RecvNamed(fn *types.Func) *types.Named {
	if fn == nil {
		return nil
	}
	sig, ok := fn.Type().(*types.Signature)
	if !ok || sig.Recv() == nil {
		return nil
	}
	t := sig.Recv().Type()
	if p, isPtr := t.(*types.Pointer); isPtr {
		t = p.Elem()
	}
	n, _ := types.Unalias(t).(*types.Named)
	return n
}

// IsNamed reports whether t (pointer stripped, aliases resolved) is pkg.name.
func IsNamed(t types.Type, pkg, name string) bool {
	if t == nil {
		return false
	}
	t = types.Unalias(t)
	if p, ok := t.(*types.Pointer); ok {
		t = types.Unalias(p.Elem())
	}
	n, ok := t.(*types.Named)
	if !ok || n.Obj().Pkg() == nil {
		return false
	}
	return n.Obj().Pkg().Path() == pkg && n.Obj().Name() == name
}

// IsContext reports whether t is context.Context.
func IsContext(t types.Type) bool { return IsNamed(t, ContextPkg, "Context") }

// IsBackgroundCtx reports whether e is a call to context.Background() or context.TODO().
func IsBackgroundCtx(info *types.Info, e ast.Expr) (string, bool) {
	call, ok := ast.Unparen(e).(*ast.CallExpr)
	if !ok {
		return "", false
	}
	if IsPkgFunc(info, call, ContextPkg, "Background", "TODO") {
		return "context." + Callee(info, call).Name() + "()", true
	}
	return "", false
}

// IsError reports whether t implements error (and is not the untyped nil).
func IsError(t types.Type) bool {
	if t == nil {
		return false
	}
	if b, ok := t.(*types.Basic); ok && b.Kind() == types.UntypedNil {
		return false
	}
	errorIface, ok := types.Universe.Lookup("error").Type().Underlying().(*types.Interface)
	return ok && types.Implements(t, errorIface)
}

// IsSpanStarter reports whether the call starts a span: it returns (context.Context, trace.Span)
// and takes a context.Context as its first parameter. This covers Tracer.Start and every wrapper
// (telemetryutil.StartOp, obs.Tracer().Start, diag helpers).
func IsSpanStarter(info *types.Info, call *ast.CallExpr) bool {
	tv, ok := info.Types[call.Fun]
	if !ok {
		return false
	}
	sig, ok := tv.Type.Underlying().(*types.Signature)
	if !ok || sig.Results().Len() != 2 || sig.Params().Len() < 1 {
		return false
	}
	return IsContext(sig.Params().At(0).Type()) &&
		IsContext(sig.Results().At(0).Type()) &&
		IsNamed(sig.Results().At(1).Type(), TracePkg, "Span")
}

// IsTracerStart reports whether call is a Start method on a trace.Tracer (interface or impl).
func IsTracerStart(info *types.Info, call *ast.CallExpr) bool {
	fn := Callee(info, call)
	if fn == nil || fn.Name() != "Start" {
		return false
	}
	return IsSpanStarter(info, call)
}

// Instrument kinds returned by InstrumentKind.
const (
	KindCounter       = "counter"
	KindUpDownCounter = "updowncounter"
	KindHistogram     = "histogram"
	KindGauge         = "gauge"
	KindObservable    = "observable"
)

// InstrumentKind maps a metric.Meter method name to the kind of instrument it creates.
func InstrumentKind(method string) (string, bool) {
	switch method {
	case "Int64Counter", "Float64Counter":
		return KindCounter, true
	case "Int64UpDownCounter", "Float64UpDownCounter":
		return KindUpDownCounter, true
	case "Int64Histogram", "Float64Histogram":
		return KindHistogram, true
	case "Int64Gauge", "Float64Gauge":
		return KindGauge, true
	case "Int64ObservableCounter", "Float64ObservableCounter",
		"Int64ObservableUpDownCounter", "Float64ObservableUpDownCounter",
		"Int64ObservableGauge", "Float64ObservableGauge":
		return KindObservable, true
	}
	return "", false
}

// MeterCall describes a metric instrument creation call.
type MeterCall struct {
	Call     *ast.CallExpr
	Method   string
	Kind     string
	Name     string // "" if not constant
	NameExpr ast.Expr
	Options  []ast.Expr
}

// AsMeterCall recognises meter.<Instrument>(name, opts...) on a metric.Meter.
func AsMeterCall(info *types.Info, call *ast.CallExpr) (MeterCall, bool) {
	fn := Callee(info, call)
	if fn == nil || len(call.Args) == 0 {
		return MeterCall{}, false
	}
	kind, ok := InstrumentKind(fn.Name())
	if !ok {
		return MeterCall{}, false
	}
	recv := RecvNamed(fn)
	sel, isSel := call.Fun.(*ast.SelectorExpr)
	isMeter := recv != nil && recv.Obj().Pkg() != nil &&
		recv.Obj().Pkg().Path() == MetricPkg && recv.Obj().Name() == "Meter"
	if !isMeter && isSel {
		// Interface method through embedding or a concrete SDK type: check the receiver expr.
		isMeter = IsNamed(info.TypeOf(sel.X), MetricPkg, "Meter")
	}
	if !isMeter {
		return MeterCall{}, false
	}
	mc := MeterCall{Call: call, Method: fn.Name(), Kind: kind, NameExpr: call.Args[0], Options: call.Args[1:]}
	if name, isConst := ConstString(info, call.Args[0]); isConst {
		mc.Name = name
	}
	return mc, true
}

// ConstString returns the constant string value of e.
func ConstString(info *types.Info, e ast.Expr) (string, bool) {
	tv, ok := info.Types[e]
	if !ok || tv.Value == nil || tv.Value.Kind() != constant.String {
		return "", false
	}
	return constant.StringVal(tv.Value), true
}

// ConstFloat returns the constant numeric value of e.
func ConstFloat(info *types.Info, e ast.Expr) (float64, bool) {
	tv, ok := info.Types[e]
	if !ok || tv.Value == nil {
		return 0, false
	}
	v := constant.ToFloat(tv.Value)
	if v.Kind() != constant.Float {
		return 0, false
	}
	f, _ := constant.Float64Val(v)
	return f, true
}

// EnclosingFuncs returns the function nodes (FuncDecl or FuncLit) enclosing pos in file,
// innermost first.
func EnclosingFuncs(file *ast.File, start, end token.Pos) []ast.Node {
	path, _ := astutil.PathEnclosingInterval(file, start, end)
	var out []ast.Node
	for _, n := range path {
		switch n.(type) {
		case *ast.FuncDecl, *ast.FuncLit:
			out = append(out, n)
		}
	}
	return out
}

// FuncType returns the type and body of a FuncDecl or FuncLit.
func FuncType(n ast.Node) (*ast.FuncType, *ast.BlockStmt) {
	switch f := n.(type) {
	case *ast.FuncDecl:
		return f.Type, f.Body
	case *ast.FuncLit:
		return f.Type, f.Body
	}
	return nil, nil
}

// ContextParam returns the name of the first named context.Context parameter of fn, or "".
func ContextParam(info *types.Info, n ast.Node) string {
	ft, _ := FuncType(n)
	if ft == nil || ft.Params == nil {
		return ""
	}
	for _, f := range ft.Params.List {
		if !IsContext(info.TypeOf(f.Type)) {
			continue
		}
		for _, name := range f.Names {
			if name.Name != "_" {
				return name.Name
			}
		}
	}
	return ""
}

// PackageDir returns the directory of the pass's first file, or "" when it has none.
func PackageDir(pass *analysis.Pass) string {
	if len(pass.Files) == 0 {
		return ""
	}
	return filepath.Dir(pass.Fset.Position(pass.Files[0].FileStart).Filename)
}

// FileOf returns the file of pass that contains pos.
func FileOf(pass *analysis.Pass, pos token.Pos) *ast.File {
	for _, f := range pass.Files {
		if f.FileStart <= pos && pos <= f.FileEnd {
			return f
		}
	}
	return nil
}

// IsTestFile reports whether pos is in a _test.go file.
func IsTestFile(pass *analysis.Pass, pos token.Pos) bool {
	return strings.HasSuffix(pass.Fset.Position(pos).Filename, "_test.go")
}

// IsGenerated reports whether the file has a "Code generated ... DO NOT EDIT." header.
func IsGenerated(f *ast.File) bool { return ast.IsGenerated(f) }

// ObjOf returns the object an identifier or selector refers to (field or variable), or nil.
func ObjOf(info *types.Info, e ast.Expr) types.Object {
	switch x := ast.Unparen(e).(type) {
	case *ast.Ident:
		if o := info.Defs[x]; o != nil {
			return o
		}
		return info.Uses[x]
	case *ast.SelectorExpr:
		if s := info.Selections[x]; s != nil {
			return s.Obj()
		}
		return info.Uses[x.Sel]
	}
	return nil
}

// IsLoggerPkg reports whether path is (or is under) a package whose Error/Warn functions and
// methods are log calls.
func IsLoggerPkg(path string) bool {
	for _, lp := range [...]string{
		"go.uber.org/zap",
		"github.com/hashicorp/go-hclog",
		"log/slog",
		"github.com/omniviewdev/plugin-sdk/log",
		"github.com/omniviewdev/plugin-sdk/pkg/logging",
		"github.com/sirupsen/logrus",
	} {
		if path == lp || strings.HasPrefix(path, lp+"/") {
			return true
		}
	}
	return false
}

// IsLoggerFunc reports whether fn belongs to a known logging package, or is a method on a type
// whose name ends in "Logger" (project facades).
func IsLoggerFunc(fn *types.Func) bool {
	if fn == nil {
		return false
	}
	if IsLoggerPkg(FuncPkg(fn)) {
		return true
	}
	if n := RecvNamed(fn); n != nil && strings.HasSuffix(n.Obj().Name(), "Logger") {
		return true
	}
	sig, ok := fn.Type().(*types.Signature)
	if !ok || sig.Recv() == nil {
		return false
	}
	if _, isIface := sig.Recv().Type().Underlying().(*types.Interface); !isIface {
		return false
	}
	n, isNamed := types.Unalias(sig.Recv().Type()).(*types.Named)
	return isNamed && strings.HasSuffix(n.Obj().Name(), "Logger")
}
