// Package hotpathalloc flags per-call telemetry overhead that is invisible on a fast development
// machine and shows up on small machines and under watch-event load.
//
//   - logger-per-call: a logger is derived with Named/With/WithGroup on every log call
//     (`zap.S().Named("source").Debugw(...)`, `logging.Default().Named("x").Warnw(...)`). Named and
//     With allocate a new logger (zap clones the core) before the level check, so the cost is paid
//     even when Debug is disabled. Found in informer event handlers in the Kubernetes plugin.
//   - dynamic-span-name: a span name is built at the call site by concatenation or fmt.Sprint*
//     (`"kubernetes."+kind+"."+action`). That
//     allocates on every call and, worse, makes span names unbounded: Tempo's metrics-generator
//     and span-metrics create series per span name, and the registry/allow-list cannot declare it.
//   - span-per-event: a span is started on every iteration of an event loop (range over a
//     channel, or for { select { case <-ch: } }), so span volume scales with watch traffic.
package hotpathalloc

import (
	"go/ast"
	"go/types"
	"strings"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/passes/inspect"

	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/lint/internal/otelx"
)

const doc = `flag per-call telemetry overhead on hot paths

Reports loggers derived with Named/With inside the log call, span names built at runtime and
spans started on every iteration of an event loop.`

// Analyzer is the hotpathalloc analyzer.
var Analyzer = &analysis.Analyzer{ //nolint:gochecknoglobals // go/analysis analyzers are package-level singletons
	Name:     "hotpathalloc",
	Doc:      doc,
	Run:      run,
	Requires: []*analysis.Analyzer{inspect.Analyzer},
}

// isDeriveMethod reports whether name derives a new logger from an existing one.
func isDeriveMethod(name string) bool {
	switch name {
	case "Named", "With", "WithGroup", "WithOptions", "ResetNamed":
		return true
	}
	return false
}

func isLogLevelMethod(name string) bool {
	for _, p := range [...]string{"Trace", "Debug", "Info", "Warn", "Error", "Log"} {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	return false
}

func run(pass *analysis.Pass) (any, error) {
	ins, err := otelx.Inspector(pass)
	if err != nil {
		return nil, err
	}
	rep := otelx.NewReporter(pass)
	ins.WithStack([]ast.Node{(*ast.CallExpr)(nil)}, func(n ast.Node, push bool, stack []ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || !push || rep.Skip(n.Pos()) {
			return true
		}
		checkLoggerPerCall(pass.TypesInfo, rep, call, stack)
		if otelx.IsSpanStarter(pass.TypesInfo, call) {
			checkSpanStart(pass, rep, call, stack)
		}
		return true
	})
	return nil, nil //nolint:nilnil // go/analysis: this analyzer has no result
}

// checkLoggerPerCall reports x.Named(..).Debugw(..) and the like.
func checkLoggerPerCall(info *types.Info, rep *otelx.Reporter, call *ast.CallExpr, stack []ast.Node) {
	fn := otelx.Callee(info, call)
	if fn == nil || !isLogLevelMethod(fn.Name()) || !otelx.IsLoggerFunc(fn) {
		return
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return
	}
	inner, ok := ast.Unparen(sel.X).(*ast.CallExpr)
	if !ok {
		return
	}
	ifn := otelx.Callee(info, inner)
	if ifn == nil || !isDeriveMethod(ifn.Name()) || !otelx.IsLoggerFunc(ifn) {
		return
	}
	where := ""
	if inLoopOrHandler(stack) {
		where = " inside a loop or callback"
	}
	rep.Reportf(inner, "logger-per-call",
		"logger derived with %s() on every %s call%s: it allocates (zap clones the core) before the level check, "+
			"even when the level is disabled; hoist it to a package variable or struct field",
		ifn.Name(), fn.Name(), where)
}

// checkSpanStart reports runtime-built span names and spans started per event.
func checkSpanStart(pass *analysis.Pass, rep *otelx.Reporter, call *ast.CallExpr, stack []ast.Node) {
	info := pass.TypesInfo
	if nameArg := spanNameArg(info, call); nameArg != nil {
		if _, isConst := otelx.ConstString(info, nameArg); !isConst && isBuiltName(info, nameArg) {
			rep.Reportf(nameArg, "dynamic-span-name",
				"span name is built at runtime: it allocates on every call and makes span names unbounded "+
					"(span-metrics series per name, cannot be declared in the registry); use a constant name and "+
					"put the variable part in an enum attribute such as omniview.op.name")
		}
	}
	if loop := enclosingEventLoop(info, stack); loop != nil {
		rep.Reportf(call, "span-per-event",
			"span started on every iteration of an event loop (line %d): span volume scales with event traffic; "+
				"record a counter/histogram per event and keep spans for the loop or for sampled events",
			pass.Fset.Position(loop.Pos()).Line)
	}
}

// spanNameArg returns the argument bound to the first string parameter after the context.
func spanNameArg(info *types.Info, call *ast.CallExpr) ast.Expr {
	sig, ok := info.TypeOf(call.Fun).Underlying().(*types.Signature)
	if !ok {
		return nil
	}
	for i := 1; i < sig.Params().Len() && i < len(call.Args); i++ {
		if b, isBasic := sig.Params().At(i).Type().Underlying().(*types.Basic); isBasic && b.Kind() == types.String {
			return call.Args[i]
		}
	}
	return nil
}

// isBuiltName reports whether a span name is assembled at the call site by string concatenation
// or fmt.Sprint*. Names that come from a variable, parameter or helper call (a gRPC method name, a
// lookup such as releaseOpSpanName(action)) are usually drawn from a closed set and are not
// reported; that trade-off removed 5 of 11 findings on the real code, all bounded.
func isBuiltName(info *types.Info, e ast.Expr) bool {
	switch x := ast.Unparen(e).(type) {
	case *ast.BinaryExpr:
		return x.Op.String() == "+"
	case *ast.CallExpr:
		fn := otelx.Callee(info, x)
		// fmt.Sprintf, fmt.Sprintln (fmt.Sprint alone usually wraps one value)
		return fn != nil && otelx.FuncPkg(fn) == "fmt" && strings.HasPrefix(fn.Name(), "Sprint") && fn.Name() != "Sprint"
	}
	return false
}

// enclosingEventLoop returns the innermost event loop around the call within the same function:
// a range over a channel, or a for loop whose body selects on or receives from a channel.
func enclosingEventLoop(info *types.Info, stack []ast.Node) ast.Node {
	for i := len(stack) - 1; i >= 0; i-- {
		switch l := stack[i].(type) {
		case *ast.FuncDecl:
			return nil
		case *ast.RangeStmt:
			if isChanRange(info, l) {
				return l
			}
		case *ast.ForStmt:
			if l.Cond == nil && hasReceive(l.Body) {
				return l
			}
		}
	}
	return nil
}

func isChanRange(info *types.Info, r *ast.RangeStmt) bool {
	t := info.TypeOf(r.X)
	if t == nil {
		return false
	}
	_, ok := t.Underlying().(*types.Chan)
	return ok
}

func hasReceive(body *ast.BlockStmt) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.SelectStmt:
			found = true
		case *ast.UnaryExpr:
			if x.Op.String() == "<-" {
				found = true
			}
		}
		return !found
	})
	return found
}

func inLoopOrHandler(stack []ast.Node) bool {
	for i := len(stack) - 1; i >= 0; i-- {
		switch stack[i].(type) {
		case *ast.RangeStmt, *ast.ForStmt, *ast.FuncLit:
			return true
		case *ast.FuncDecl:
			return false
		}
	}
	return false
}
