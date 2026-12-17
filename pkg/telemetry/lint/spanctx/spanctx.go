// Package spanctx checks that spans keep their parent context and are ended.
//
//   - orphan-span: a span is started from context.Background()/TODO() inside a function that has a
//     context.Context in scope. The span becomes a new root trace, breaking the
//     frontend -> host -> plugin trace.
//   - lost-correlation: a metric is recorded, or a context-aware logger is called, with
//     context.Background()/TODO() while a ctx is in scope, so the measurement cannot carry an
//     exemplar and the log line cannot carry trace_id.
//   - unended-span: a span is discarded, never ended, or (heuristically) not ended on an early
//     return when there is no deferred End.
//   - root-span (opt-in, -roots): a span is started from context.Background() in a function with
//     no ctx, so every call starts a new trace.
package spanctx

import (
	"go/ast"
	"go/types"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/passes/inspect"
	"golang.org/x/tools/go/ast/astutil"

	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/lint/internal/otelx"
)

const doc = `check spans keep their parent context and are ended

Reports spans started from context.Background()/TODO() where a ctx is in scope (orphan root
spans), metric recordings and context-aware log calls that drop an in-scope ctx (no exemplar or
trace_id), and spans that are discarded or not ended on every path.`

const categoryUnended = "unended-span"

// Analyzer is the spanctx analyzer.
var Analyzer = newAnalyzer() //nolint:gochecknoglobals // go/analysis analyzers are package-level singletons

// config holds the analyzer's flags.
type config struct {
	roots       bool
	correlation bool
}

func newAnalyzer() *analysis.Analyzer {
	cfg := &config{correlation: true}
	a := &analysis.Analyzer{
		Name:     "spanctx",
		Doc:      doc,
		Run:      cfg.run,
		Requires: []*analysis.Analyzer{inspect.Analyzer},
	}
	a.Flags.BoolVar(&cfg.roots, "roots", false,
		"also report spans started from context.Background() in functions with no ctx "+
			"(new root traces; informational)")
	a.Flags.BoolVar(&cfg.correlation, "correlation", true,
		"also report metric recordings and log calls that pass context.Background() while a ctx is in scope")
	return a
}

type checker struct {
	*config

	pass *analysis.Pass
	rep  *otelx.Reporter
	seen map[types.Object]bool
}

func (cfg *config) run(pass *analysis.Pass) (any, error) {
	ins, err := otelx.Inspector(pass)
	if err != nil {
		return nil, err
	}
	c := &checker{config: cfg, pass: pass, rep: otelx.NewReporter(pass), seen: map[types.Object]bool{}}
	ins.WithStack([]ast.Node{(*ast.CallExpr)(nil), (*ast.AssignStmt)(nil), (*ast.ExprStmt)(nil)},
		func(n ast.Node, push bool, stack []ast.Node) bool {
			if !push || c.rep.Skip(n.Pos()) {
				return true
			}
			switch x := n.(type) {
			case *ast.CallExpr:
				c.checkBackground(x, stack)
			case *ast.ExprStmt:
				call, ok := ast.Unparen(x.X).(*ast.CallExpr)
				if ok && otelx.IsSpanStarter(pass.TypesInfo, call) {
					c.reportDiscarded(call)
				}
			case *ast.AssignStmt:
				c.checkStart(x, stack)
			}
			return true
		})
	return nil, nil //nolint:nilnil // go/analysis: this analyzer has no result
}

func (c *checker) reportDiscarded(call *ast.CallExpr) {
	c.rep.Reportf(call, categoryUnended, "span returned by %s is discarded and never ended",
		calleeName(c.pass.TypesInfo, call))
}

// checkStart checks "ctx, span := <span starter>(...)".
func (c *checker) checkStart(assign *ast.AssignStmt, stack []ast.Node) {
	info := c.pass.TypesInfo
	if len(assign.Rhs) != 1 || len(assign.Lhs) != 2 {
		return
	}
	call, ok := ast.Unparen(assign.Rhs[0]).(*ast.CallExpr)
	if !ok || !otelx.IsSpanStarter(info, call) {
		return
	}
	id, ok := assign.Lhs[1].(*ast.Ident)
	if !ok {
		return // stored into a field or index: escapes
	}
	if id.Name == "_" {
		c.reportDiscarded(call)
		return
	}
	obj := otelx.ObjOf(info, id)
	if obj == nil || c.seen[obj] {
		return
	}
	c.seen[obj] = true
	c.checkEnded(assign, obj, stack)
}

func calleeName(info *types.Info, call *ast.CallExpr) string {
	if fn := otelx.Callee(info, call); fn != nil {
		return fn.Name()
	}
	return "the span starter"
}

// What a context.Background()/TODO() argument was passed to.
const (
	kindSpan = iota + 1
	kindMetric
	kindLog
)

// backgroundKind classifies a call whose first argument is context.Background()/TODO(), or
// returns 0 when it is not checked.
func (c *checker) backgroundKind(call *ast.CallExpr) int {
	info := c.pass.TypesInfo
	switch {
	case otelx.IsSpanStarter(info, call):
		return kindSpan
	case !c.correlation:
		return 0
	case isMetricRecord(info, call):
		return kindMetric
	case isCtxLogCall(info, call):
		return kindLog
	}
	return 0
}

// checkBackground reports context.Background()/TODO() passed as the first argument of a span
// starter, metric recording or context-aware log call while a ctx is in scope.
func (c *checker) checkBackground(call *ast.CallExpr, stack []ast.Node) {
	info := c.pass.TypesInfo
	if len(call.Args) == 0 {
		return
	}
	bg, ok := otelx.IsBackgroundCtx(info, call.Args[0])
	if !ok {
		return
	}
	kind := c.backgroundKind(call)
	if kind == 0 {
		return
	}
	ctxName := ctxInScope(info, stack)
	if ctxName == "" {
		if kind == kindSpan && c.roots {
			c.rep.Reportf(call.Args[0], "root-span",
				"span started from %s in a function with no ctx: every call starts a new trace; "+
					"thread a ctx through if a caller has one", bg)
		}
		return
	}
	switch kind {
	case kindSpan:
		c.rep.Reportf(call.Args[0], "orphan-span",
			"span started from %s although %q is in scope: it becomes an orphan root span; "+
				"pass %s, or context.WithoutCancel(%s) to outlive its cancellation",
			bg, ctxName, ctxName, ctxName)
	case kindMetric:
		c.rep.Reportf(call.Args[0], "lost-correlation",
			"metric recorded with %s although %q is in scope: the measurement cannot carry a trace exemplar; pass %s",
			bg, ctxName, ctxName)
	case kindLog:
		c.rep.Reportf(call.Args[0], "lost-correlation",
			"log call uses %s although %q is in scope: the record loses trace_id/span_id; pass %s",
			bg, ctxName, ctxName)
	}
}

// ctxInScope returns the name of a context.Context parameter of the innermost enclosing function
// or, through closures, of any enclosing function up to the declaring FuncDecl.
func ctxInScope(info *types.Info, stack []ast.Node) string {
	for i := len(stack) - 1; i >= 0; i-- {
		switch f := stack[i].(type) {
		case *ast.FuncLit:
			if name := otelx.ContextParam(info, f); name != "" {
				return name
			}
		case *ast.FuncDecl:
			return otelx.ContextParam(info, f)
		}
	}
	return ""
}

// isMetricRecord matches Add/Record on synchronous metric instruments.
func isMetricRecord(info *types.Info, call *ast.CallExpr) bool {
	fn := otelx.Callee(info, call)
	if fn == nil || (fn.Name() != "Add" && fn.Name() != "Record") {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	t := types.Unalias(info.TypeOf(sel.X))
	if p, isPtr := t.(*types.Pointer); isPtr {
		t = types.Unalias(p.Elem())
	}
	n, ok := t.(*types.Named)
	return ok && n.Obj().Pkg() != nil && n.Obj().Pkg().Path() == otelx.MetricPkg
}

// isCtxLogCall matches logger methods/functions whose first parameter is a context.Context.
func isCtxLogCall(info *types.Info, call *ast.CallExpr) bool {
	fn := otelx.Callee(info, call)
	if !otelx.IsLoggerFunc(fn) {
		return false
	}
	sig, ok := fn.Type().(*types.Signature)
	return ok && sig.Params().Len() > 0 && otelx.IsContext(sig.Params().At(0).Type())
}

// enclosing returns the body of the function enclosing the top of stack and the innermost
// statement list (block, case or comm clause) holding it.
func enclosing(stack []ast.Node) (*ast.BlockStmt, ast.Node) {
	var block ast.Node
	for i := len(stack) - 1; i >= 0; i-- {
		if block == nil {
			switch stack[i].(type) {
			case *ast.BlockStmt, *ast.CaseClause, *ast.CommClause:
				block = stack[i]
			}
		}
		if _, body := otelx.FuncType(stack[i]); body != nil {
			return body, block
		}
	}
	return nil, block
}

// spanUse summarises how a function body uses a span variable.
type spanUse struct {
	ended, deferred, escapes bool
}

// useOf scans body for End calls on obj and for hand-offs of obj (arguments, returns,
// assignments, composite literals, channel sends) other than its own start assignment.
func useOf(info *types.Info, body *ast.BlockStmt, assign *ast.AssignStmt, obj types.Object) spanUse {
	var u spanUse
	ast.Inspect(body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.DeferStmt:
			if usesObj(info, x.Call, obj) {
				u.deferred, u.ended = true, true
			}
		case *ast.CallExpr:
			u.ended = u.ended || isEndCall(info, x, obj)
			// handed to a helper such as telemetryutil.EndSpan
			u.escapes = u.escapes || anyRefersTo(info, x.Args, obj)
		case *ast.ReturnStmt:
			u.escapes = u.escapes || anyRefersTo(info, x.Results, obj)
		case *ast.AssignStmt:
			u.escapes = u.escapes || (x != assign && anyRefersTo(info, x.Rhs, obj))
		case *ast.CompositeLit:
			u.escapes = u.escapes || anyRefersTo(info, eltValues(x), obj)
		case *ast.SendStmt:
			u.escapes = u.escapes || refersTo(info, x.Value, obj)
		}
		return true
	})
	return u
}

// eltValues returns the element expressions of a composite literal (values of key: value pairs).
func eltValues(lit *ast.CompositeLit) []ast.Expr {
	out := make([]ast.Expr, 0, len(lit.Elts))
	for _, e := range lit.Elts {
		if kv, ok := e.(*ast.KeyValueExpr); ok {
			e = kv.Value
		}
		out = append(out, e)
	}
	return out
}

// checkEnded verifies that the span object is ended or escapes, and that every return after the
// start is covered when End is not deferred.
func (c *checker) checkEnded(assign *ast.AssignStmt, obj types.Object, stack []ast.Node) {
	info := c.pass.TypesInfo
	body, block := enclosing(stack)
	if body == nil {
		return
	}
	u := useOf(info, body, assign, obj)
	if u.escapes || u.deferred {
		return
	}
	if !u.ended {
		c.rep.Reportf(assign.Lhs[1], categoryUnended,
			"span %q is never ended: add defer %s.End() (or telemetryutil.EndSpan) right after the start",
			obj.Name(), obj.Name())
		return
	}
	// End is called, but not deferred: look for returns after the start that skip it.
	file := otelx.FileOf(c.pass, assign.Pos())
	if file == nil || block == nil {
		return
	}
	ast.Inspect(body, func(n ast.Node) bool {
		if _, ok := n.(*ast.FuncLit); ok {
			return false
		}
		ret, ok := n.(*ast.ReturnStmt)
		if !ok || ret.Pos() < assign.End() {
			return true
		}
		if returnCovered(info, file, ret, assign, block, obj) {
			return true
		}
		c.rep.Reportf(ret, categoryUnended,
			"span %q started at line %d is not ended on this return; use defer %s.End()",
			obj.Name(), c.pass.Fset.Position(assign.Pos()).Line, obj.Name())
		return true
	})
}

// returnCovered reports whether an End (or hand-off) of obj is guaranteed to run before ret, by
// looking at the statements preceding ret in each enclosing block up to the block of the start.
func returnCovered(
	info *types.Info, file *ast.File, ret *ast.ReturnStmt, assign *ast.AssignStmt, block ast.Node, obj types.Object,
) bool {
	for _, r := range ret.Results {
		if usesObj(info, r, obj) {
			return true
		}
	}
	path, _ := astutil.PathEnclosingInterval(file, ret.Pos(), ret.End())
	reachesStart := false
	for i := 1; i < len(path); i++ {
		n, child := path[i], path[i-1]
		var list []ast.Stmt
		switch b := n.(type) {
		case *ast.BlockStmt:
			list = b.List
		case *ast.CaseClause:
			list = b.Body
		case *ast.CommClause:
			list = b.Body
		case *ast.FuncLit:
			return true // return from a closure, not from the span's function
		}
		for _, s := range list {
			if s.Pos() >= child.Pos() {
				break
			}
			if s.Pos() < assign.End() {
				continue
			}
			if stmtEnds(info, s, obj) {
				return true
			}
		}
		if n == block {
			reachesStart = true
			break
		}
	}
	// A return in a branch the start does not dominate (e.g. an else of the block that started
	// the span) is not this span's concern.
	return !reachesStart
}

// stmtEnds reports whether s is an unconditional End or hand-off of obj.
func stmtEnds(info *types.Info, s ast.Stmt, obj types.Object) bool {
	switch x := s.(type) {
	case *ast.ExprStmt:
		if call, ok := ast.Unparen(x.X).(*ast.CallExpr); ok {
			return isEndCall(info, call, obj) || usesObjAsArg(info, call, obj)
		}
	case *ast.AssignStmt:
		for _, r := range x.Rhs {
			if call, ok := ast.Unparen(r).(*ast.CallExpr); ok && usesObjAsArg(info, call, obj) {
				return true
			}
		}
	}
	return false
}

func isEndCall(info *types.Info, call *ast.CallExpr, obj types.Object) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	return ok && sel.Sel.Name == "End" && refersTo(info, sel.X, obj)
}

func usesObjAsArg(info *types.Info, call *ast.CallExpr, obj types.Object) bool {
	return anyRefersTo(info, call.Args, obj)
}

func anyRefersTo(info *types.Info, es []ast.Expr, obj types.Object) bool {
	for _, e := range es {
		if refersTo(info, e, obj) {
			return true
		}
	}
	return false
}

func refersTo(info *types.Info, e ast.Expr, obj types.Object) bool {
	id, ok := ast.Unparen(e).(*ast.Ident)
	return ok && info.Uses[id] == obj
}

func usesObj(info *types.Info, n ast.Node, obj types.Object) bool {
	found := false
	ast.Inspect(n, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok && info.Uses[id] == obj {
			found = true
		}
		return !found
	})
	return found
}
