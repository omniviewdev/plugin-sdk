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
//
// What a path tells is the values under it. How many elements or members something has is not told: a param that only
// counts them, as data.map(k, 1) does, reads none of them.
type ParamReads struct {
	// Known says the rest is all that is read. It is false for a name or a key that the walk cannot follow, and for
	// more reads than the bounds admit: a host then holds the fix to read anything.
	Known bool
	// Body holds the paths read of self.body, sorted. A path means the value it names and everything under it; the
	// empty path is the whole body. A segment is a member name, or EveryElement.
	//
	// EveryElement stands for the names of the members too: self.body.data.map(k, k) reads names, and a host checks
	// them as it checks the names it finds under a path. In a list of name and value pairs, the name that tells what
	// a value is lies beside it (env.*.value beside env.*.name), so a host looks at the siblings of such a path.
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
	// function says whether a name is that of a function, such as base64.encode, whose first part is no variable.
	function func(string) bool
	// items and elements hold what an evidence value and the element of each were found to give, so that each
	// expression is walked once however often it is named.
	items    map[string][]readValue
	elements []readValue
	walkedIn bool
}

// union holds each value of both once. More values than are told of are not known.
func (w *readWalk) union(a, b []readValue) []readValue {
	out := slices.Clone(a)
	for _, v := range b {
		same := func(have readValue) bool { return have.root == v.root && slices.Equal(have.path, v.path) }
		if slices.ContainsFunc(out, same) {
			continue
		}
		if len(out) == MaxReadPaths {
			w.unknown = true
			return nil
		}
		out = append(out, v)
	}
	return out
}

// fixReads is what the params of one fix and of its rollback read. Each expression parsed when the check was compiled.
func (c *Check) fixReads(env *cel.Env, fix int, expressions []fixExpression) ParamReads {
	w := &readWalk{
		evidence: make(map[string]celast.Expr, len(c.evidence)), element: "", in: nil, bindings: map[string]bool{},
		body: map[string][]string{}, facts: map[string]bool{}, bound: map[string]bool{}, unknown: false,
		function: env.HasFunction, items: map[string][]readValue{}, elements: nil, walkedIn: false,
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
	if values, walked := w.items[name]; walked {
		return values
	}
	expr, declared := w.evidence[name]
	if !declared {
		w.unknown = true
		return nil
	}
	values := w.walk(expr, nil)
	w.items[name] = values
	return values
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
			out = w.union(out, w.item(name))
		case v.root == rootBody:
			// The path is bounded before it is copied, and its segments are what the paths are told apart by.
			if len(v.path) > MaxReadDepth || name == "" || strings.ContainsRune(name, 0) {
				w.unknown = true
				continue
			}
			out = w.union(out, []readValue{{root: rootBody, path: append(slices.Clip(v.path), name)}})
		}
	}
	return out
}

// walk records what the expression reads and returns the values it gives that a member can still be selected from.
// vars are the variables of the comprehensions around it.
func (w *readWalk) walk(expr celast.Expr, vars map[string][]readValue) []readValue {
	// Nothing that is found after this can make the reads known again.
	if w.unknown {
		return nil
	}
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

// ident is what a name gives. A name that the walk does not know makes the reads not known: what it could reach is not
// told.
func (w *readWalk) ident(name string, vars map[string][]readValue) []readValue {
	// A leading dot names the variable of the check, past every variable of a loop.
	name, global := strings.CutPrefix(name, ".")
	if values, scoped := vars[name]; scoped && !global {
		return values
	}
	switch {
	case name == selfVar:
		return []readValue{{root: rootSelf, path: nil}}
	case name == evidenceVar:
		return []readValue{{root: rootEvidence, path: nil}}
	case name == w.element && w.in != nil:
		if !w.walkedIn {
			w.elements, w.walkedIn = w.member(w.walk(w.in, nil), EveryElement), true
		}
		return w.elements
	case w.bindings[name]:
		w.bound[name] = true
	case name != paramsVar && name != nowVar:
		w.unknown = true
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
			// A computed key into the body reads any member of what it indexes. What holds no body field, such as a
			// literal, was read whole when it was walked.
			w.consume(w.walk(args[1], vars))
			if slices.ContainsFunc(of, func(v readValue) bool { return v.root != rootBody }) {
				w.unknown = true
				return nil
			}
			key = EveryElement
		}
		if name == operators.OptIndex {
			w.consume(w.member(of, key))
			return nil
		}
		return w.member(of, key)
	case operators.Conditional:
		w.consume(w.walk(args[0], vars))
		return w.union(w.walk(args[1], vars), w.walk(args[2], vars))
	}
	if call.IsMemberFunction() && !w.namespaced(call) {
		w.consume(w.walk(call.Target(), vars))
	}
	for _, arg := range args {
		w.consume(w.walk(arg, vars))
	}
	return nil
}

// namespaced says the call is of a function whose name has parts, which parses as a call on a variable.
func (w *readWalk) namespaced(call celast.CallExpr) bool {
	target := call.Target()
	return target.Kind() == celast.IdentKind && w.function(target.AsIdent()+"."+call.FunctionName())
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
