package eval

import (
	"cmp"
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"

	"cel.dev/cel-go/cel"
	celast "cel.dev/cel-go/common/ast"
	"cel.dev/cel-go/common/operators"
	"cel.dev/cel-go/common/types"

	"github.com/omniviewdev/plugin-sdk/pkg/celprofile"
	"github.com/omniviewdev/plugin-sdk/pkg/check"
)

var (
	errEnvironment     = errors.New("the environment of the check cannot be built")
	errBodyEnvironment = errors.New("the environment of the body cannot be built")
)

// Fact is a fact that a check reads. It is required when the predicate reads it and does not test it for presence.
type Fact struct {
	Name     string
	Required bool
}

// readSet finds the facts the check reads, from the syntax of its expressions and before any of them is type-checked: a
// fact that is read by a name that is not a literal is refused, and the body is read only by a check that needs it. The
// facts that the predicate reads, and does not test for presence, are required: a subject that lacks one
// makes the check unknown without running CEL.
func (c *Check) readSet(errs *problems) {
	parser, err := celprofile.Parser()
	if err != nil {
		c.failf(errs, "env", "%s", err)
		return
	}
	plain, optional, explained := make(
		map[string]bool,
	), make(
		map[string]bool,
	), make(
		map[string]bool,
	)
	// names holds the names that each field reads.
	names := make(map[string][]string)
	read := func(field, source string, decides bool) {
		ast, problem := c.parse(parser, source)
		if problem != "" {
			c.failf(errs, field, "%s", problem)
			return
		}
		names[field] = append(names[field], globalNames(ast)...)
		if field == "when" {
			c.admitAnchors(ast)
		}
		found, problem := analyze(ast)
		switch {
		case problem != "":
			c.failf(errs, field, "%s", problem)
		case found.usesBody && !c.needsBody:
			c.failf(
				errs,
				field,
				"the expression reads self.body, so the check must list %q in needs",
				check.NeedBody,
			)
		}
		c.factReads.add(field, found.reads)
		for _, fact := range found.reads {
			explained[fact.name] = true
			switch {
			case !decides:
			case fact.optional:
				optional[fact.name] = true
			default:
				plain[fact.name] = true
			}
		}
	}
	if each := c.data.Each; each != nil {
		read("each.in", each.In, true)
		read("each.key", each.KeyExpression(), true)
	}
	read("when", c.data.When, true)
	for _, source := range c.evidence {
		read("evidence.*", source.expression, false)
	}
	for _, path := range messagePaths(c.template) {
		read("message", path, false)
	}
	c.factReads.seen = nil
	c.admitNames(names)
	c.readExplains(parser, explained)
	c.markLinkOnly(c.readFixes(parser, explained))
	for _, name := range slices.Sorted(maps.Keys(explained)) {
		c.facts = append(c.facts, Fact{Name: name, Required: plain[name] && !optional[name]})
	}
}

// fieldFact is a fact that a field of a check reads.
type fieldFact struct{ field, name string }

// readList is the reads of facts by the fields of a check, in the order in which they were found.
type readList struct {
	reads []fieldFact
	seen  map[fieldFact]bool
}

// add records the facts that an expression of a field reads, each once for the field.
func (l *readList) add(field string, reads []factRead) {
	for _, fact := range reads {
		if read := (fieldFact{field: field, name: fact.name}); !l.seen[read] {
			if l.seen == nil {
				l.seen = make(map[fieldFact]bool)
			}
			l.seen[read] = true
			l.reads = append(l.reads, read)
		}
	}
}

// factRead is one read of self.facts by a literal name. It is optional when the expression tests the fact for presence,
// with has() or with the in operator: that is how a check says it handles a fact that is absent.
type factRead struct {
	name     string
	optional bool
}

// analysis is what an expression reads of self.
type analysis struct {
	reads    []factRead
	usesBody bool
}

// binaryOperands is the count of operands of the operators that read self.facts: the index and the in operator.
const binaryOperands = 2

const (
	problemComputed = "self.facts is read by a name that is not a literal: " +
		"name the fact in the expression, as self.facts.name or self.facts[\"name\"]"
	problemBare = "self.facts may only be read by name, as self.facts.name or self.facts[\"name\"], " +
		"so that the facts the check reads are known before it runs"
	problemSelf = "self is read only as self.facts or self.body"
)

// readExplains adds the facts that the sentences of explains read. They are facts of the check, and none is
// required: a sentence is no part of the verdict.
func (c *Check) readExplains(parser *cel.Env, facts map[string]bool) {
	for i := range c.data.Explains {
		for _, path := range messagePaths(parseTemplate(c.data.Explains[i].Reason)) {
			ast, problem := c.parse(parser, path)
			if problem != "" {
				continue
			}
			found, _ := analyze(ast)
			for _, fact := range found.reads {
				facts[fact.name] = true
				c.explainReads = append(c.explainReads, fieldFact{field: reasonField(i), name: fact.name})
			}
		}
	}
}

// reasonField names the sentence of the link of cause at a position.
func reasonField(i int) string { return "explains[" + strconv.Itoa(i) + "].reason" }

// readFixes adds the facts that the expressions of the fixes read, and returns the names they read from their
// environment and those that a fix or its rollback runs on. One that does not compile reads nothing: compileFixes
// reports it.
func (c *Check) readFixes(parser *cel.Env, facts map[string]bool) []string {
	var names []string
	for i := range c.data.Fixes {
		fix := &c.data.Fixes[i]
		names = append(names, fix.Target)
		if fix.Rollback != nil {
			names = append(names, fix.Rollback.Target)
		}
	}
	for _, e := range c.fixExpressions() {
		if ast, problem := c.fixSyntax(parser, e.source, nil); problem == "" {
			found, _ := analyze(ast)
			for _, fact := range found.reads {
				facts[fact.name] = true
			}
			if len(c.data.Explains) > 0 {
				names = append(names, globalNames(ast)...)
			}
		}
	}
	return names
}

// markLinkOnly marks the bindings that explains names and that no expression reads, no fix uses and no other
// binding is of.
func (c *Check) markLinkOnly(fixNames []string) {
	used := fixNames
	for _, binding := range c.data.Bind {
		if binding.History != nil {
			used = append(used, binding.History.Of)
		}
		if binding.Findings != nil {
			used = append(used, binding.Findings.Of)
		}
	}
	for i := range c.bindings {
		declared := &c.bindings[i]
		declared.linkOnly = !declared.named && declared.declaration.Related != nil &&
			!slices.Contains(used, declared.name) &&
			slices.ContainsFunc(c.data.Explains, func(e check.Explain) bool { return e.Via == declared.name })
	}
}

// admitNames records which bindings the verdict of a check names, in an expression that decides or describes it,
// and whether the key of an element is read from data of the subject: self, or a binding, in the key itself or
// in the list whose element the key reads. A fix is not run with the verdict and explains only links findings,
// so neither names a binding here: without a reader the verdict stands and the link is left out.
func (c *Check) admitNames(names map[string][]string) {
	for i := range c.bindings {
		declared := &c.bindings[i]
		for _, read := range names {
			declared.named = declared.named || (!declared.hidden && slices.Contains(read, declared.name))
		}
	}
	each := c.data.Each
	if each == nil {
		return
	}
	ofSubject := func(name string) bool {
		return name == selfVar || slices.ContainsFunc(c.bindings, func(b declaredBinding) bool {
			return !b.hidden && b.name == name
		})
	}
	key := names["each.key"]
	c.keyOfSubject = slices.ContainsFunc(key, ofSubject) ||
		(slices.Contains(key, each.As) && slices.ContainsFunc(names["each.in"], ofSubject))
}

// globalNames returns the names of the variables that an expression reads from its environment: an identifier
// that no macro around it declares, or one that a leading dot takes past them.
func globalNames(ast *cel.Ast) []string {
	var w nameWalker
	w.walk(ast.NativeRep().Expr(), nil)
	return w.names
}

// nameWalker collects the names that globalNames returns. locals are the variables of the macros around an
// expression.
type nameWalker struct{ names []string }

func (w *nameWalker) walk(expr celast.Expr, locals []string) {
	if expr.Kind() == celast.IdentKind {
		name, global := strings.CutPrefix(expr.AsIdent(), ".")
		if global || !slices.Contains(locals, name) {
			w.names = append(w.names, name)
		}
		return
	}
	if expr.Kind() != celast.ComprehensionKind {
		for _, child := range children(expr) {
			w.walk(child, locals)
		}
		return
	}
	loop := expr.AsComprehension()
	w.walk(loop.IterRange(), locals)
	w.walk(loop.AccuInit(), locals)
	inner := append(slices.Clip(locals), loop.AccuVar())
	w.walk(loop.Result(), inner)
	inner = append(inner, loop.IterVar(), loop.IterVar2())
	w.walk(loop.LoopCondition(), inner)
	w.walk(loop.LoopStep(), inner)
}

// children returns the expressions directly under one that declares no variable.
func children(expr celast.Expr) []celast.Expr {
	var out []celast.Expr
	switch expr.Kind() {
	case celast.SelectKind:
		out = append(out, expr.AsSelect().Operand())
	case celast.CallKind:
		call := expr.AsCall()
		if call.IsMemberFunction() {
			out = append(out, call.Target())
		}
		out = append(out, call.Args()...)
	case celast.ListKind:
		out = expr.AsList().Elements()
	case celast.MapKind:
		for _, entry := range expr.AsMap().Entries() {
			out = append(out, entry.AsMapEntry().Key(), entry.AsMapEntry().Value())
		}
	case celast.StructKind:
		for _, field := range expr.AsStruct().Fields() {
			out = append(out, field.AsStructField().Value())
		}
	case celast.IdentKind, celast.ComprehensionKind, celast.LiteralKind, celast.UnspecifiedExprKind:
	}
	return out
}

// messagePaths returns the paths of the placeholders of a message that read the subject or the element, each
// once, in the order in which the message first has them.
func messagePaths(template []templatePart) []string {
	var paths []string
	seen := make(map[string]bool)
	for _, part := range template {
		if part.path != "" && !seen[part.path] {
			seen[part.path] = true
			paths = append(paths, part.path)
		}
	}
	return paths
}

// admitAnchors finds the anchors of a check that judges the subject whole, from the predicate that the gates
// admitted.
func (c *Check) admitAnchors(when *cel.Ast) {
	if c.data.Each == nil {
		collectAnchors(when.NativeRep().Expr(), &c.anchors)
	}
}

// analyze finds what a parsed expression reads of self: the facts it reads by name, and whether it reads the body. It
// returns the text of the first problem: self used other than by selecting a member, which would hide what is
// read, or a read of self.facts that is not by a literal name.
func analyze(ast *cel.Ast) (analysis, string) {
	root := ast.NativeRep().Expr()
	var result analysis
	// The self.facts nodes of the expression, each marked when it has been read by name. One that is not marked at the end
	// is read some other way.
	facts, bare := selectSelf(root, &result)
	if bare {
		return result, problemSelf
	}
	if len(facts) == 0 {
		return result, ""
	}
	problem := ""
	celast.PreOrderVisit(root, celast.NewExprVisitor(func(expr celast.Expr) {
		if expr.Kind() == celast.SelectKind {
			selected := expr.AsSelect()
			if _, ok := facts[selected.Operand().ID()]; ok {
				facts[selected.Operand().ID()] = true
				result.reads = append(
					result.reads,
					factRead{name: selected.FieldName(), optional: selected.IsTestOnly()},
				)
			}
		}
		if expr.Kind() == celast.CallKind {
			problem = cmp.Or(problem, readByCall(expr.AsCall(), facts, &result))
		}
	}))
	for _, read := range facts {
		if !read {
			problem = cmp.Or(problem, problemBare)
		}
	}
	return result, problem
}

// selectSelf finds the members that an expression selects from self. It returns the self.facts nodes, none yet
// marked as read by name, notes a read of the body, and reports whether self is used in any other way.
func selectSelf(root celast.Expr, result *analysis) (map[int64]bool, bool) {
	facts := map[int64]bool{}
	// Every self of the expression, less those that a member is selected from.
	bare := 0
	celast.PreOrderVisit(root, celast.NewExprVisitor(func(expr celast.Expr) {
		if isSelf(expr) {
			bare++
		}
		if expr.Kind() != celast.SelectKind {
			return
		}
		selected := expr.AsSelect()
		if isSelf(selected.Operand()) {
			bare--
			switch selected.FieldName() {
			case factsField:
				facts[expr.ID()] = false
			case bodyField:
				result.usesBody = true
			}
		}
	}))
	return facts, bare != 0
}

// readByCall records a read of self.facts that is an index or a presence test with the in operator, and returns the
// problem that a name which is not literal makes.
func readByCall(call celast.CallExpr, facts map[int64]bool, result *analysis) string {
	args := call.Args()
	if len(args) != binaryOperands {
		return ""
	}
	var operand, key celast.Expr
	optional := false
	switch call.FunctionName() {
	case operators.Index:
		operand, key = args[0], args[1]
	case operators.In:
		operand, key, optional = args[1], args[0], true
	default:
		return ""
	}
	if _, ok := facts[operand.ID()]; !ok {
		return ""
	}
	facts[operand.ID()] = true
	if name, ok := textOf(key); ok {
		result.reads = append(result.reads, factRead{name: name, optional: optional})
		return ""
	}
	return problemComputed
}

// Anchor is a test of one fact that a predicate cannot pass without: one of the conjuncts of its top level. It is an
// equality with a text, a membership in a list of texts, or the presence of the fact. A subject that fails an anchor is
// clear, and an engine can say so without running CEL: the prefilter.
type Anchor struct {
	Fact string
	// Values are the texts the fact may have. They are empty for a test of presence.
	Values []string
}

// isSelf reports whether an expression is the variable self, which a leading dot may name too.
func isSelf(expr celast.Expr) bool {
	return expr.Kind() == celast.IdentKind && strings.TrimPrefix(expr.AsIdent(), ".") == selfVar
}

// collectAnchors adds the anchors of an expression to the list: the conjuncts of its top level that are tests
// of one fact. The tests are the ones that hold for every subject whose facts they could answer for: a fact
// that is a text is compared with the texts, and a fact of another kind, or one that is absent where a
// comparison reads it, is left to CEL, which gives the result (and, for the absent fact, may be unknown).
func collectAnchors(expr celast.Expr, anchors *[]Anchor) {
	if expr.Kind() == celast.SelectKind {
		if selected := expr.AsSelect(); selected.IsTestOnly() && isFacts(selected.Operand()) {
			*anchors = append(*anchors, Anchor{Fact: selected.FieldName(), Values: nil})
		}
		return
	}
	if expr.Kind() != celast.CallKind {
		return
	}
	call := expr.AsCall()
	args := call.Args()
	if call.FunctionName() == operators.LogicalAnd {
		for _, arg := range args {
			collectAnchors(arg, anchors)
		}
		return
	}
	if len(args) != binaryOperands {
		return
	}
	var found Anchor
	var ok bool
	switch call.FunctionName() {
	case operators.Equals:
		if found, ok = equalityAnchor(args[0], args[1]); !ok {
			found, ok = equalityAnchor(args[1], args[0])
		}
	case operators.In:
		found, ok = membershipAnchor(args[0], args[1])
	}
	if ok {
		*anchors = append(*anchors, found)
	}
}

// isFacts reports whether an expression is self.facts.
func isFacts(expr celast.Expr) bool {
	if expr.Kind() != celast.SelectKind {
		return false
	}
	selected := expr.AsSelect()
	return selected.FieldName() == factsField && isSelf(selected.Operand())
}

// factOf returns the name of the fact an expression reads by a literal name: self.facts.name or self.facts["name"].
func factOf(expr celast.Expr) (string, bool) {
	if expr.Kind() == celast.SelectKind {
		if selected := expr.AsSelect(); !selected.IsTestOnly() && isFacts(selected.Operand()) {
			return selected.FieldName(), true
		}
		return "", false
	}
	if expr.Kind() != celast.CallKind {
		return "", false
	}
	call := expr.AsCall()
	if args := call.Args(); call.FunctionName() == operators.Index && len(args) == binaryOperands &&
		isFacts(args[0]) {
		return textOf(args[1])
	}
	return "", false
}

// textOf returns the text of a literal that is a text.
func textOf(expr celast.Expr) (string, bool) {
	if expr.Kind() != celast.LiteralKind {
		return "", false
	}
	text, ok := expr.AsLiteral().(types.String)
	return string(text), ok
}

// equalityAnchor reads fact == "text".
func equalityAnchor(fact, literal celast.Expr) (Anchor, bool) {
	name, ok := factOf(fact)
	if !ok {
		return Anchor{Fact: "", Values: nil}, false
	}
	text, ok := textOf(literal)
	return Anchor{Fact: name, Values: []string{text}}, ok
}

// membershipAnchor reads fact in ["text", ...].
func membershipAnchor(fact, list celast.Expr) (Anchor, bool) {
	name, ok := factOf(fact)
	if !ok || list.Kind() != celast.ListKind {
		return Anchor{Fact: "", Values: nil}, false
	}
	var values []string
	for _, element := range list.AsList().Elements() {
		text, isText := textOf(element)
		if !isText {
			return Anchor{Fact: "", Values: nil}, false
		}
		values = append(values, text)
	}
	return Anchor{Fact: name, Values: values}, len(values) > 0
}
