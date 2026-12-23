package eval

import (
	"maps"
	"slices"
	"strings"

	"cel.dev/cel-go/cel"
	celast "cel.dev/cel-go/common/ast"
	"cel.dev/cel-go/common/operators"
	"cel.dev/cel-go/common/types"
)

// The bounds of what is said of the reads of a fix. Over either, the reads are not known.
const (
	// MaxReadPaths is the most paths of the body, and the most names of facts and of bindings.
	MaxReadPaths = 32
	// MaxReadDepth is the most segments of one path.
	MaxReadDepth = 16
)

// EveryElement is the segment of a path that stands for every element of a list or every member of a map.
const EveryElement = "*"

// ParamReads is what the params of a fix and of its rollback read of the object, from the syntax of the check: the
// expressions themselves, and through them the evidence and the element of each that they read. It does not depend on
// the subject. A host uses it to refuse a param that reads what it would not show.
type ParamReads struct {
	// Known says the rest is all that is read. It is false for a read by a key that the check does not write, and for
	// more reads than the bounds admit: a host then holds the fix to read anything.
	Known bool
	// Body holds the paths read of self.body, sorted. A path means the value it names and everything under it; the
	// empty path is the whole body. A segment is a member name, or EveryElement.
	Body [][]string
	// Facts and Bindings hold the names of the facts and of the bindings read, sorted.
	Facts, Bindings []string
}

// The roots of a value that a walk can follow further.
type rootKind int

const (
	rootSelf rootKind = iota
	rootBody
	rootEvidence
)

// readValue is a value that is reached by members alone from a root: what is selected from it can still be told. A
// body value that nothing selects further from is read whole.
type readValue struct {
	root rootKind
	path []string
}

// readWalk gathers the reads of the expressions of one fix.
type readWalk struct {
	evidence map[string]celast.Expr
	element  string
	in       celast.Expr
	bindings map[string]bool

	body         map[string][]string
	facts, bound map[string]bool
	unknown      bool
}

// fixReads is what the params of one fix and of its rollback read. Each expression parsed when the check was compiled.
func (c *Check) fixReads(env *cel.Env, fix int, expressions []fixExpression) ParamReads {
	w := &readWalk{
		evidence: make(map[string]celast.Expr, len(c.evidence)), element: "", in: nil, bindings: map[string]bool{},
		body: map[string][]string{}, facts: map[string]bool{}, bound: map[string]bool{}, unknown: false,
	}
	parsed := func(source string) celast.Expr {
		ast, problem := c.parse(env, source)
		if problem != "" {
			w.unknown = true
			return nil
		}
		return ast.NativeRep().Expr()
	}
	for _, source := range c.evidence {
		if expr := parsed(source.expression); expr != nil {
			w.evidence[source.name] = expr
		}
	}
	if each := c.data.Each; each != nil {
		w.element, w.in = each.As, parsed(each.In)
	}
	for i := range c.bindings {
		w.bindings[c.bindings[i].name] = true
	}
	for _, e := range expressions {
		if e.fix != fix {
			continue
		}
		if expr := parsed(e.source); expr != nil {
			w.consume(w.walk(expr, nil))
		}
	}
	return w.reads()
}

// consume records that the values are read whole.
func (w *readWalk) consume(values []readValue) {
	for _, v := range values {
		switch v.root {
		case rootBody:
			if len(v.path) > MaxReadDepth || len(w.body) > MaxReadPaths {
				w.unknown = true
				continue
			}
			// A segment is never empty, so the empty path has a key of its own.
			w.body[strings.Join(v.path, "\x00")] = v.path
		case rootSelf:
			w.unknown = true
		case rootEvidence:
			for _, name := range slices.Sorted(maps.Keys(w.evidence)) {
				w.consume(w.item(name))
			}
		}
	}
}

// item is the value of one evidence item.
func (w *readWalk) item(name string) []readValue {
	expr, declared := w.evidence[name]
	if !declared {
		w.unknown = true
		return nil
	}
	return w.walk(expr, nil)
}

// member is what selecting a member of the values by a written name gives.
func (w *readWalk) member(values []readValue, name string) []readValue {
	var out []readValue
	for _, v := range values {
		switch {
		case v.root == rootSelf && len(v.path) == 0 && name == bodyField:
			out = append(out, readValue{root: rootBody, path: []string{}})
		case v.root == rootSelf && len(v.path) == 0 && name == factsField:
			out = append(out, readValue{root: rootSelf, path: []string{factsField}})
		case v.root == rootSelf && len(v.path) == 1:
			w.facts[name] = true
		case v.root == rootEvidence:
			out = append(out, w.item(name)...)
		case v.root == rootBody:
			// The path is bounded before it is copied.
			if len(v.path) > MaxReadDepth {
				w.unknown = true
				continue
			}
			out = append(out, readValue{root: rootBody, path: append(slices.Clip(v.path), name)})
		}
	}
	return out
}

// walk records what the expression reads and returns the values it gives that a member can still be selected from.
// vars are the variables of the comprehensions around it.
func (w *readWalk) walk(expr celast.Expr, vars map[string][]readValue) []readValue {
	switch expr.Kind() {
	case celast.IdentKind:
		return w.ident(expr.AsIdent(), vars)
	case celast.SelectKind:
		selected := expr.AsSelect()
		values := w.member(w.walk(selected.Operand(), vars), selected.FieldName())
		if selected.IsTestOnly() {
			w.consume(values)
			return nil
		}
		return values
	case celast.CallKind:
		return w.call(expr.AsCall(), vars)
	case celast.ComprehensionKind:
		w.comprehension(expr.AsComprehension(), vars)
	case celast.UnspecifiedExprKind, celast.ListKind, celast.LiteralKind, celast.MapKind, celast.StructKind:
		for _, child := range children(expr) {
			w.consume(w.walk(child, vars))
		}
	}
	return nil
}

func (w *readWalk) ident(name string, vars map[string][]readValue) []readValue {
	if values, scoped := vars[name]; scoped {
		return values
	}
	switch {
	case name == selfVar:
		return []readValue{{root: rootSelf, path: nil}}
	case name == evidenceVar:
		return []readValue{{root: rootEvidence, path: nil}}
	case name == w.element && w.in != nil:
		return w.member(w.walk(w.in, nil), EveryElement)
	case w.bindings[name]:
		w.bound[name] = true
	}
	return nil
}

func (w *readWalk) call(call celast.CallExpr, vars map[string][]readValue) []readValue {
	args := call.Args()
	switch name := call.FunctionName(); name {
	case operators.In:
		// "name" in self.facts reads one fact.
		of := w.walk(args[1], vars)
		if key, written := writtenKey(args[0]); written && len(of) == 1 && of[0].root == rootSelf && len(of[0].path) == 1 {
			w.facts[key] = true
			return nil
		}
		w.consume(w.walk(args[0], vars))
		w.consume(of)
		return nil
	case operators.Index, operators.OptIndex:
		of := w.walk(args[0], vars)
		key, written := writtenKey(args[1])
		if !written {
			w.unknown = true
			w.consume(w.walk(args[1], vars))
			return nil
		}
		if name == operators.OptIndex {
			w.consume(w.member(of, key))
			return nil
		}
		return w.member(of, key)
	case operators.Conditional:
		w.consume(w.walk(args[0], vars))
		return append(w.walk(args[1], vars), w.walk(args[2], vars)...)
	}
	if call.IsMemberFunction() {
		w.consume(w.walk(call.Target(), vars))
	}
	for _, arg := range args {
		w.consume(w.walk(arg, vars))
	}
	return nil
}

// writtenKey is the member that a literal key selects.
func writtenKey(key celast.Expr) (string, bool) {
	if key.Kind() != celast.LiteralKind {
		return "", false
	}
	switch value := key.AsLiteral().(type) {
	case types.String:
		return string(value), true
	case types.Int, types.Uint, types.Double:
		return EveryElement, true
	}
	return "", false
}

// comprehension walks a macro. The variables of the loop are elements of the range, or its keys.
func (w *readWalk) comprehension(loop celast.ComprehensionExpr, vars map[string][]readValue) {
	over := w.walk(loop.IterRange(), vars)
	// A range that is only counted or tested reads no element: what reads one reads its variable.
	elements := w.member(over, EveryElement)
	inner := maps.Clone(vars)
	if inner == nil {
		inner = map[string][]readValue{}
	}
	w.consume(w.walk(loop.AccuInit(), vars))
	inner[loop.AccuVar()] = nil
	inner[loop.IterVar()] = elements
	if loop.HasIterVar2() {
		inner[loop.IterVar2()] = elements
	}
	for _, part := range []celast.Expr{loop.LoopCondition(), loop.LoopStep(), loop.Result()} {
		w.consume(w.walk(part, inner))
	}
}

func (w *readWalk) reads() ParamReads {
	if w.unknown || len(w.body) > MaxReadPaths || len(w.facts) > MaxReadPaths || len(w.bound) > MaxReadPaths {
		return ParamReads{Known: false, Body: nil, Facts: nil, Bindings: nil}
	}
	out := ParamReads{Known: true, Body: nil, Facts: nil, Bindings: nil}
	for _, key := range slices.Sorted(maps.Keys(w.body)) {
		out.Body = append(out.Body, w.body[key])
	}
	if len(w.facts) > 0 {
		out.Facts = slices.Sorted(maps.Keys(w.facts))
	}
	if len(w.bound) > 0 {
		out.Bindings = slices.Sorted(maps.Keys(w.bound))
	}
	return out
}
