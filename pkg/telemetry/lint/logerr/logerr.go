// Package logerr flags raw error values logged at warn/error/fatal level.
//
// Error text from Kubernetes, gRPC, HTTP and file-system calls routinely contains namespaces,
// object names, server URLs, file paths and user names. Logs at warn and above are the ones the
// host ships upstream (pluginlog RemoteSink, OTel log bridge), so a raw `"error", err` at Error
// level is a latent leak (for example the SDK's gRPC logging interceptors).
// The fix is to log a bounded class (`error.type`, from telemetry Classify(err)) at warn/error and
// keep the raw error at Debug, which stays in the local store.
//
// It also reports sensitive-log-key: a warn/error key/value pair whose key looks like a raw
// infrastructure identifier (connection, namespace, resource_id, ...) with a non-constant value.
//
// Allowed: values wrapped in a call whose name contains Scrub, Classify, Sanitize or Redact, and
// keys declared class: local in the registry.
package logerr

import (
	"errors"
	"go/ast"
	"go/types"
	"regexp"
	"strings"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/passes/inspect"

	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/lint/internal/otelx"
	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/lint/internal/registry"
)

const doc = `flag raw error values logged at warn/error level

Logs at warn and above are shipped upstream; raw error text carries namespaces, object names,
URLs and paths. Log error.type (a bounded class) instead and keep the raw error at Debug.`

// Analyzer is the logerr analyzer.
var Analyzer = newAnalyzer() //nolint:gochecknoglobals // go/analysis analyzers are package-level singletons

// Levels reported by levelOf.
const (
	levelError = "error"
	levelWarn  = "warn"
)

// fieldArgs is the argument count of a key/value field constructor such as slog.Any(k, v).
const fieldArgs = 2

// config holds the analyzer's flags.
type config struct {
	skipWarn bool
}

func newAnalyzer() *analysis.Analyzer {
	cfg := &config{}
	a := &analysis.Analyzer{
		Name:     "logerr",
		Doc:      doc,
		Run:      cfg.run,
		Requires: []*analysis.Analyzer{inspect.Analyzer},
	}
	a.Flags.StringVar(&registry.Shared.Path, "registry", registry.DefaultPath, "telemetry registry YAML")
	a.Flags.BoolVar(&cfg.skipWarn, "skip-warn", false, "only check error/fatal level, not warn")
	return a
}

var scrubName = regexp.MustCompile(`(?i)(scrub|classify|sanitiz|redact)`)

// levelOf returns "error", "warn" or "" for a logging method name.
func levelOf(name string) string {
	switch {
	case strings.HasPrefix(name, "Error"), strings.HasPrefix(name, "Fatal"),
		strings.HasPrefix(name, "Panic"), strings.HasPrefix(name, "DPanic"):
		return levelError
	case strings.HasPrefix(name, "Warn"):
		return levelWarn
	}
	return ""
}

type checker struct {
	*config

	info *types.Info
	rep  *otelx.Reporter
	reg  *registry.Registry // nil when no registry was found
}

// logCall describes the log call whose arguments are being checked.
type logCall struct {
	level, method string
}

func (cfg *config) run(pass *analysis.Pass) (any, error) {
	ins, err := otelx.Inspector(pass)
	if err != nil {
		return nil, err
	}
	reg, err := registry.Shared.Find(otelx.PackageDir(pass))
	if err != nil && !errors.Is(err, registry.ErrNotFound) {
		return nil, err
	}
	c := &checker{config: cfg, info: pass.TypesInfo, rep: otelx.NewReporter(pass), reg: reg}
	ins.Preorder([]ast.Node{(*ast.CallExpr)(nil)}, func(n ast.Node) {
		if call, ok := n.(*ast.CallExpr); ok && !c.rep.Skip(call.Pos()) {
			c.checkCall(call)
		}
	})
	return nil, nil //nolint:nilnil // go/analysis: this analyzer has no result
}

// messageIndex returns the index of the first string parameter (the log message), or -1.
func messageIndex(sig *types.Signature) int {
	for i := range sig.Params().Len() {
		if b, ok := sig.Params().At(i).Type().Underlying().(*types.Basic); ok && b.Kind() == types.String {
			return i
		}
	}
	return -1
}

func (c *checker) checkCall(call *ast.CallExpr) {
	fn := otelx.Callee(c.info, call)
	if fn == nil || !otelx.IsLoggerFunc(fn) {
		return
	}
	lc := logCall{level: levelOf(fn.Name()), method: fn.Name()}
	if lc.level == "" || (lc.level == levelWarn && c.skipWarn) {
		return
	}
	sig, ok := fn.Type().(*types.Signature)
	if !ok {
		return
	}
	msgIdx := messageIndex(sig)
	if msgIdx < 0 {
		return // a field constructor such as zap.Error(err), not a log call
	}
	args := call.Args
	if msgIdx < len(args) && strings.HasSuffix(fn.Name(), "f") {
		// Errorf("...: %v", err): the message is built from the error.
		for _, a := range args[msgIdx+1:] {
			if leak := leakOf(c.info, a); leak != "" {
				c.report(a, lc, leak)
			}
		}
		return
	}
	if msgIdx < len(args) {
		if leak := leakOf(c.info, args[msgIdx]); leak != "" {
			c.report(args[msgIdx], lc, leak)
		}
	}
	c.checkArgs(lc, args[min(msgIdx+1, len(args)):])
}

// checkArgs inspects key/value or Field arguments, following append(...) and []any{...}.
func (c *checker) checkArgs(lc logCall, args []ast.Expr) {
	for i := range args {
		if nested, ok := c.nestedArgs(args[i]); ok {
			c.checkArgs(lc, nested)
			continue
		}
		c.checkArg(lc, args, i)
	}
}

// nestedArgs returns the elements of a composite literal or the arguments of the append builtin.
func (c *checker) nestedArgs(a ast.Expr) ([]ast.Expr, bool) {
	switch x := ast.Unparen(a).(type) {
	case *ast.CompositeLit:
		return x.Elts, true
	case *ast.CallExpr:
		if id, ok := x.Fun.(*ast.Ident); ok && id.Name == "append" {
			if _, isBuiltin := c.info.Uses[id].(*types.Builtin); isBuiltin {
				return x.Args, true
			}
		}
	}
	return nil, false
}

// checkArg checks args[i], a key, a value or a field.
func (c *checker) checkArg(lc logCall, args []ast.Expr, i int) {
	a := ast.Unparen(args[i])
	if k, ok := otelx.ConstString(c.info, a); ok && i+1 < len(args) {
		if _, constVal := otelx.ConstString(c.info, args[i+1]); !constVal {
			c.reportSensitiveKey(a, k, lc)
		}
	}
	fk := fieldKey(c.info, a)
	if fk != "" && fieldHasDynamicValue(c.info, a) {
		c.reportSensitiveKey(a, fk, lc)
	}
	leak := leakOf(c.info, a)
	if leak == "" {
		return
	}
	key := fk
	if key == "" && i > 0 {
		key, _ = otelx.ConstString(c.info, args[i-1])
	}
	if key != "" && c.reg.IsLocal(key) {
		return
	}
	c.report(a, lc, leak)
}

func (c *checker) reportSensitiveKey(at ast.Expr, key string, lc logCall) {
	why, ok := registry.Sensitive(key)
	if !ok || c.reg.AllowsSensitive(key) {
		return
	}
	c.rep.Reportf(at, "sensitive-log-key",
		"log key %q carries a raw %s at %s level (%s), which is shipped upstream; "+
			"log omniview.connection.ref/kind_class instead, move it to Debug, or declare the key class: local",
		key, why, lc.level, lc.method)
}

// fieldHasDynamicValue reports whether a field constructor's value argument is not a constant.
func fieldHasDynamicValue(info *types.Info, e ast.Expr) bool {
	call, ok := ast.Unparen(e).(*ast.CallExpr)
	if !ok || len(call.Args) < fieldArgs {
		return false
	}
	if !isFieldCtor(otelx.Callee(info, call)) {
		return false
	}
	_, isConst := otelx.ConstString(info, call.Args[1])
	return !isConst && !isRawErr(info, call.Args[1])
}

// isFieldCtor reports whether fn may build a log field (a logger package function or method).
func isFieldCtor(fn *types.Func) bool {
	if fn == nil {
		return false
	}
	p := otelx.FuncPkg(fn)
	return otelx.IsLoggerFunc(fn) || p == "go.uber.org/zap" || p == "log/slog"
}

func (c *checker) report(at ast.Expr, lc logCall, leak string) {
	c.rep.Reportf(at, "raw-error",
		"%s logged by %s (%s level, shipped upstream): error text carries namespaces, names, URLs and paths; "+
			"log error.type=Classify(err) here and the raw error at Debug",
		leak, lc.method, lc.level)
}

const leakRawValue = "raw error value"

// leakOf describes how e carries raw error text, or returns "".
func leakOf(info *types.Info, e ast.Expr) string {
	e = ast.Unparen(e)
	call, ok := e.(*ast.CallExpr)
	if !ok {
		if isRawErr(info, e) {
			return leakRawValue
		}
		return ""
	}
	if isScrub(info, call) {
		return ""
	}
	fn := otelx.Callee(info, call)
	if fn != nil {
		if leak, decided := leakOfCall(info, fn, call); decided {
			return leak
		}
	}
	// A call returning an error (errors.Join, wrapped errors); ctx.Err() is a fixed sentinel.
	if fn != nil && fn.Name() == "Err" && len(call.Args) == 0 {
		return ""
	}
	if isRawErr(info, call) {
		return leakRawValue
	}
	return ""
}

// leakOfCall handles calls to known functions: err.Error(), log field constructors and fmt
// formatting. decided is false when the call is none of these.
func leakOfCall(info *types.Info, fn *types.Func, call *ast.CallExpr) (string, bool) {
	// err.Error()
	if sel, ok := call.Fun.(*ast.SelectorExpr); ok && fn.Name() == "Error" && len(call.Args) == 0 &&
		otelx.IsError(info.TypeOf(sel.X)) {
		if inner, isCall := ast.Unparen(sel.X).(*ast.CallExpr); isCall && isScrub(info, inner) {
			return "", true
		}
		return "err.Error() text", true
	}
	// zap.Error(err), zap.NamedError(k, err), slog.Any(k, err), log.Error(err) field ctors.
	if isFieldCtor(fn) {
		for _, a := range call.Args {
			if isRawErr(info, a) {
				return "raw error in " + fn.Name() + "(...) field", true
			}
		}
		return "", true
	}
	if otelx.FuncPkg(fn) == "fmt" && (strings.HasPrefix(fn.Name(), "Sprint") || fn.Name() == "Errorf") &&
		formatsError(info, fn, call) {
		return "error text formatted with fmt." + fn.Name(), true
	}
	return "", false
}

// formatsError reports whether a fmt.Sprint*/Errorf call formats an error's text (any verb but %T).
func formatsError(info *types.Info, fn *types.Func, call *ast.CallExpr) bool {
	verbs := formatVerbs(info, fn.Name(), call)
	for i, a := range call.Args {
		if verbs != nil {
			if i == 0 {
				continue // the format itself
			}
			if v, ok := verbs[i-1]; ok && v == 'T' {
				continue // %T prints the type name only
			}
		}
		if isRawErr(info, a) || leakOf(info, a) != "" {
			return true
		}
	}
	return false
}

func isRawErr(info *types.Info, e ast.Expr) bool {
	e = ast.Unparen(e)
	if id, ok := e.(*ast.Ident); ok && id.Name == "nil" {
		return false
	}
	if call, ok := e.(*ast.CallExpr); ok && isScrub(info, call) {
		return false
	}
	return otelx.IsError(info.TypeOf(e))
}

// isScrub reports whether call is a classification/scrubbing wrapper.
func isScrub(info *types.Info, call *ast.CallExpr) bool {
	if fn := otelx.Callee(info, call); fn != nil {
		return scrubName.MatchString(fn.Name())
	}
	if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
		return scrubName.MatchString(sel.Sel.Name)
	}
	if id, ok := call.Fun.(*ast.Ident); ok {
		return scrubName.MatchString(id.Name)
	}
	return false
}

// formatVerbs maps argument index (after the format) to its verb for fmt.Sprintf/Errorf with a
// constant format, or returns nil when the format is not constant or uses explicit indexes.
func formatVerbs(info *types.Info, name string, call *ast.CallExpr) map[int]rune {
	if !strings.HasSuffix(name, "f") || len(call.Args) == 0 {
		return nil
	}
	format, ok := otelx.ConstString(info, call.Args[0])
	if !ok || strings.Contains(format, "[") {
		return nil
	}
	verbs := map[int]rune{}
	arg := 0
	for i := 0; i < len(format); i++ {
		if format[i] != '%' {
			continue
		}
		i++
		for i < len(format) && strings.ContainsRune("+-# 0123456789.*", rune(format[i])) {
			if format[i] == '*' {
				arg++
			}
			i++
		}
		if i >= len(format) {
			break
		}
		if format[i] == '%' {
			continue
		}
		verbs[arg] = rune(format[i])
		arg++
	}
	return verbs
}

// fieldKey returns the constant key of a field constructor call (zap.NamedError("k", err),
// slog.Any("k", err)); zap.Error/log.Error use "error".
func fieldKey(info *types.Info, e ast.Expr) string {
	call, ok := ast.Unparen(e).(*ast.CallExpr)
	if !ok {
		return ""
	}
	fn := otelx.Callee(info, call)
	if fn == nil {
		return ""
	}
	if len(call.Args) >= fieldArgs {
		if k, isConst := otelx.ConstString(info, call.Args[0]); isConst {
			return k
		}
	}
	if fn.Name() == "Error" && len(call.Args) == 1 {
		return "error"
	}
	return ""
}
