package eval

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"cel.dev/cel-go/cel"
	"cel.dev/cel-go/common/types"
	"cel.dev/cel-go/common/types/ref"

	"github.com/omniviewdev/plugin-sdk/pkg/celprofile"
	"github.com/omniviewdev/plugin-sdk/pkg/check"
)

// The names of the variables of the check predicate profile, and of the two object types that the checker
// knows them by.
const (
	selfVar      = "self"
	paramsVar    = "params"
	nowVar       = "now"
	factsField   = "facts"
	bodyField    = "body"
	selfType     = "omniview.check.Self"
	paramsType   = "omniview.check.Params"
	evidenceVar  = "evidence" // the variable of the expressions of a fix
	evidenceType = "omniview.check.Evidence"
	resourceVar  = "resource" // the variable of the body environment that holds the body
)

// compileCheck turns one check that check.Validate does not refuse into a compiled check, or says what is
// wrong with its expressions.
func compileCheck(label string, data *check.Check) (*Check, problems, problems) {
	c := &Check{
		data: clone(
			*data,
		),
		label:        label,
		owner:        "",
		major:        0,
		step:         0,
		needsBody:    false,
		params:       nil,
		evidence:     nil,
		template:     nil,
		facts:        nil,
		anchors:      nil,
		bindings:     nil,
		factReads:    readList{reads: nil, seen: nil},
		explainReads: readList{reads: nil, seen: nil},

		keyOfSubject: false,
		programs:     programCache{mu: sync.Mutex{}, entries: nil},
	}
	var errs problems
	c.owner, _, _ = strings.Cut(c.data.ID, "/")
	// The version, the clock and the params passed check.Validate, so none of them fails here.
	var err error
	if c.major, err = c.data.Major(); err != nil {
		c.failf(&errs, "version", "%v", err)
	}
	c.needsBody = slices.Contains(c.data.Needs, check.NeedBody)
	if c.data.Clock != "" {
		if c.step, err = time.ParseDuration(c.data.Clock); err != nil {
			c.failf(&errs, "clock", "a clock is a duration, such as 1m")
		}
	}
	if c.params, err = newParamSet(c.data.Params); err != nil {
		c.failf(&errs, "params.*", "a param has a plain name, a schema and a default that satisfies it")
	}
	for name, expression := range c.data.Evidence {
		c.evidence = append(c.evidence, evidenceSource{name: name, expression: expression})
	}
	slices.SortFunc(c.evidence, func(a, b evidenceSource) int { return strings.Compare(a.name, b.name) })
	c.template = parseTemplate(c.data.Message)
	var advice problems
	c.bindings = declaredBindings(c.data.Bind)
	c.hideTypeNames(&advice)
	if len(errs.kept) == 0 {
		c.readSet(&errs)
	}
	if len(errs.kept) == 0 {
		entry := c.entry(Env{})
		errs = entry.found
		for _, problem := range entry.advice.kept {
			advice.add(problem)
		}
		advice.left += entry.advice.left
	}
	if len(errs.kept) > 0 {
		return nil, errs, advice
	}
	return c, errs, advice
}

// hideTypeNames leaves a binding that has the name of a CEL type undeclared, so that the name keeps the meaning
// that an expression gave it before bindings were declared.
func (c *Check) hideTypeNames(advice *problems) {
	parser, err := celprofile.Parser()
	if err != nil {
		return
	}
	for i := range c.bindings {
		if _, isType := parser.CELTypeProvider().FindIdent(c.bindings[i].name); isType {
			c.bindings[i].hidden = true
			c.failf(advice, "bind.*", "a binding has the name of a CEL type, so no expression can read it")
		}
	}
}

// problems collects the problems of a check: the first check.MaxIssues, and the number of the others, so that
// a long message cannot make a list as long as itself.
type problems struct {
	kept []check.Issue
	left int
}

// failf adds a problem of one field of the check. The arguments hold no text of the pack.
func (c *Check) failf(errs *problems, field, format string, args ...any) {
	errs.add(check.Issue{Check: c.label, Field: field, Message: fmt.Sprintf(format, args...), AuthorOnly: false})
}

func (p *problems) add(issue check.Issue) {
	if len(p.kept) == check.MaxIssues {
		p.left++
		return
	}
	p.kept = append(p.kept, issue)
}

// list returns the problems as check.Validate lists issues: a last one counts those that were left out.
func (p problems) list() []check.Issue {
	if p.left == 0 {
		return p.kept
	}
	return append(p.kept, check.Issue{
		Check: "", Field: "", Message: fmt.Sprintf("and %d more", p.left), AuthorOnly: false,
	})
}

// programCache holds the programs that a check has compiled, by the content key of the body.
type programCache struct {
	mu      sync.Mutex
	entries map[programKey]programEntry
}

// programEntry is the result of compiling a check for one Env, kept so that a check that does not compile is
// not compiled again for every subject.
type programEntry struct {
	program *Program
	found   problems
	// advice holds the problems of the fixes, which do not refuse the check.
	advice problems
	// issues is found.list().
	issues []check.Issue
}

// Program is the compiled form of a check for one Env: the CEL programs of its expressions.
type Program struct {
	check *Check
	// in and key are the programs of Each.In and of the key of an element, and nil for a check that judges the subject
	// whole.
	in  cel.Program
	key cel.Program
	// when is the predicate.
	when     cel.Program
	evidence []evidenceProgram
	segments []segment
	// static says the message has no placeholder, and segments holds the one text.
	static bool
	// reasons are the sentences of explains, in the order of the check.
	reasons []sentence
	// disabled holds the ids of the fixes of which an expression does not compile.
	disabled []string
	// fixes binds the action fixes that are not disabled, in the order of the check.
	fixes []fixProgram
}

// fixProgram is what binds one action fix: the programs of the params of its call and of its rollback, in the order
// of their names. undone is set for a fix whose rollback calls an action.
type fixProgram struct {
	id               string
	reads            ParamReads
	params, rollback []fixParam
	undone           bool
}

type fixParam struct {
	name string
	prog cel.Program
}

type evidenceProgram struct {
	name string
	prog cel.Program
}

// sentence is a compiled text with placeholders: a message, or a reason of explains.
type sentence struct {
	segments []segment
	// static says the text has no placeholder, and segments holds the one text.
	static bool
}

// segment is a piece of a sentence: literal text, the value of one evidence item, or the value of a path that
// a program reads.
type segment struct {
	// text is the literal text, or the source of the path of a quoted program.
	text string
	// evidence is the index of the evidence item that fills the placeholder, or -1.
	evidence int
	prog     cel.Program
}

// programKey names the programs that a check compiles for an Env: by the declarations of the facts and of the
// body, each empty for a check that does not read them.
type programKey struct{ facts, body string }

func (c *Check) programKey(env Env) programKey {
	var key programKey
	if len(c.facts) > 0 {
		key.facts = env.Facts.ContentKey()
	}
	if c.needsBody && env.Body != nil {
		key.body = env.Body.ContentKey
	}
	return key
}

// Program returns the programs of the check for the resource type of its subject, compiling them the first time, or the
// problems of its expressions for that type: a fact that it reads and the type does not declare is one. The
// program is nil when the check is refused for the type. With a program, every issue is AuthorOnly: a fact
// that is used as something its kind is not, or a fix that Program.DisabledFixes names. Programs are
// cached by the content keys of the facts and of the body, so one program serves every subject of a type and
// schema revision. The result is shared between calls.
func (c *Check) Program(env Env) (*Program, []check.Issue) {
	entry := c.entry(env)
	return entry.program, entry.issues
}

// entry returns the cached result of compiling the check for env, compiling it the first time.
func (c *Check) entry(env Env) programEntry {
	key := c.programKey(env)
	cache := &c.programs
	cache.mu.Lock()
	defer cache.mu.Unlock()
	if entry, ok := cache.entries[key]; ok {
		return entry
	}
	entry := c.compile(env)
	entry.issues = entry.found.list()
	if entry.program != nil {
		for _, issue := range entry.advice.list() {
			issue.AuthorOnly = true
			entry.issues = append(entry.issues, issue)
		}
	}
	if cache.entries == nil {
		cache.entries = make(map[programKey]programEntry, 1)
	}
	cache.entries[key] = entry
	return entry
}

// Release forgets the programs of one content key, of a body or of facts, so that a revision that was retired does
// not stay in memory. The empty key names the program that depends on neither.
func (c *Check) Release(contentKey string) {
	c.programs.mu.Lock()
	defer c.programs.mu.Unlock()
	maps.DeleteFunc(c.programs.entries, func(key programKey, _ programEntry) bool {
		if contentKey == "" {
			return key == programKey{}
		}
		return key.facts == contentKey || key.body == contentKey
	})
}

// undeclaredFacts reports each read of a fact that the type of env does not declare.
func (c *Check) undeclaredFacts(env Env, errs *problems) {
	if env.Facts == nil {
		return
	}
	for _, read := range c.factReads.reads {
		if _, ok := env.Facts.fields[read.name]; !ok {
			c.failf(errs, read.field, "%s", undeclared(read.name))
		}
	}
}

// compile builds the programs of the check against one Env, and reports every expression that does not compile.
func (c *Check) compile(env Env) programEntry {
	var errs problems
	p := &Program{
		check:    c,
		in:       nil,
		key:      nil,
		when:     nil,
		evidence: nil,
		segments: nil,
		static:   false,
		reasons:  nil,
		disabled: nil,
		fixes:    nil,
	}
	// An undeclared fact is named before CEL sees the expression, which would not name it.
	if c.undeclaredFacts(env, &errs); len(errs.kept) > 0 {
		return programEntry{program: nil, found: errs, advice: problems{}, issues: nil}
	}
	checking, structs, err := c.environment(env)
	if err != nil {
		c.failf(&errs, "env", "%s", err)
		return programEntry{program: nil, found: errs, advice: problems{}, issues: nil}
	}
	var advice problems
	kinds := kindCheck{facts: env.Facts, advice: &advice}
	if each := c.data.Each; each != nil {
		checking = c.compileEach(p, checking, kinds, each, &errs)
		if checking == nil {
			return programEntry{program: nil, found: errs, advice: problems{}, issues: nil}
		}
	}
	var whenType *types.Type
	p.when, whenType = c.expression(checking, kinds, "when", c.data.When, &errs)
	if whenType != nil && whenType.Kind() != types.BoolKind && whenType.Kind() != types.DynKind {
		c.failf(
			&errs,
			"when",
			"the predicate must give true or false, and gives %s",
			typeName(whenType),
		)
	}
	p.evidence = make([]evidenceProgram, 0, len(c.evidence))
	evidence := make(map[string]*types.Type, len(c.evidence))
	for _, source := range c.evidence {
		prog, valueType := c.expression(checking, kinds, "evidence.*", source.expression, &errs)
		p.evidence = append(p.evidence, evidenceProgram{name: source.name, prog: prog})
		if valueType != nil {
			evidence[source.name] = valueType
		}
	}
	message := c.compileSentence(checking, kinds, "message", c.template, &errs)
	p.segments, p.static = message.segments, message.static
	c.compileReasons(p, checking, kinds)
	// An evidence expression that does not compile would be reported again by every fix that reads it.
	if len(evidence) == len(c.evidence) {
		c.compileFixes(p, kinds, checking, structs, evidence)
	}
	if len(errs.kept) > 0 {
		return programEntry{program: nil, found: errs, advice: advice, issues: nil}
	}
	return programEntry{program: p, found: errs, advice: advice, issues: nil}
}

// DisabledFixes returns the ids of the fixes of which an expression does not compile for the type of the
// program, in the order of the check. Such a fix is not to be offered. The slice is the program's.
func (p *Program) DisabledFixes() []string { return p.disabled }

// fixExpression is one expression of a fix, the field that holds it, the position of the fix, the param that it gives
// and whether that is a param of the rollback.
type fixExpression struct {
	field, source, name string
	fix                 int
	rollback            bool
}

// fixExpressions returns the expressions that give the params of the actions of the fixes and their rollbacks,
// in the order of the fixes and then of the names of the params.
func (c *Check) fixExpressions() []fixExpression {
	var out []fixExpression
	add := func(fix int, field string, params map[string]string, rollback bool) {
		for _, name := range slices.Sorted(maps.Keys(params)) {
			out = append(out, fixExpression{field: field, source: params[name], name: name, fix: fix, rollback: rollback})
		}
	}
	for i := range c.data.Fixes {
		fix := &c.data.Fixes[i]
		at := "fixes[" + strconv.Itoa(i) + "]"
		add(i, at+".params.*", fix.Params, false)
		if fix.Rollback != nil {
			add(i, at+".rollback.params.*", fix.Rollback.Params, true)
		}
	}
	return out
}

// kindCheck is what an expression is judged by for the kinds of the facts it uses: the declarations of the
// type, nil where none are known, and where the advice goes.
type kindCheck struct {
	facts  *Facts
	advice *problems
}

// compileFixes checks the expressions of the fixes, which read what the predicate reads and also evidence. A
// fix with an expression that does not compile is disabled, and the problem is advice to the author: a host
// loads the check whatever its fixes say. The programs of the action fixes are kept for Offer.
func (c *Check) compileFixes(
	p *Program, kinds kindCheck, env *cel.Env, structs map[string]map[string]*types.Type,
	evidence map[string]*types.Type,
) {
	advice := kinds.advice
	expressions := c.fixExpressions()
	if len(expressions) == 0 {
		c.keepFixes(p, nil, nil)
		c.tellReads(p, env, nil, advice)
		return
	}
	structs[evidenceType] = evidence
	extended, err := env.Extend(cel.Variable(evidenceVar, cel.ObjectType(evidenceType)))
	if err != nil {
		extended = nil
	}
	disabled := make(map[int]bool)
	programs := make([]cel.Program, len(expressions))
	for i, e := range expressions {
		var found problems
		switch _, problem := c.fixSyntax(env, e.source, kinds.facts); {
		case extended == nil:
			c.failf(&found, "fixes", "%s", errEnvironment)
		case problem != "":
			c.failf(&found, e.field, "%s", problem)
		default:
			programs[i], _ = c.expression(extended, kinds, e.field, e.source, &found)
		}
		if len(found.kept) > 0 {
			disabled[e.fix] = true
			advice.add(found.kept[0])
		}
	}
	for i := range c.data.Fixes {
		if disabled[i] {
			p.disabled = append(p.disabled, c.data.Fixes[i].ID)
		}
	}
	c.keepFixes(p, expressions, programs)
	c.tellReads(p, env, expressions, advice)
}

// tellReads gives each fix of the program what its params read, and says to the author of one whose reads are not
// known that no host will offer it.
func (c *Check) tellReads(p *Program, env *cel.Env, expressions []fixExpression, advice *problems) {
	for i := range p.fixes {
		at := slices.IndexFunc(c.data.Fixes, func(fix check.Fix) bool { return fix.ID == p.fixes[i].id })
		p.fixes[i].reads = c.fixReads(env, at, expressions)
		if !p.fixes[i].reads.Known {
			var found problems
			c.failf(&found, "fixes["+strconv.Itoa(at)+"]",
				"what the params read cannot be told, so a host will not offer the fix: "+
					"name what is read in the expression, and no more than %d paths", MaxReadPaths)
			advice.add(found.kept[0])
		}
	}
}

// FixReads returns what the params of an action fix read, and reads that are not known for a fix that the program does
// not bind. What it holds is the program's.
func (p *Program) FixReads(id string) ParamReads {
	for i := range p.fixes {
		if p.fixes[i].id == id {
			return p.fixes[i].reads
		}
	}
	return ParamReads{Known: false, Body: nil, Facts: nil, Bindings: nil}
}

// keepFixes gives the program what binds each action fix that it does not disable.
func (c *Check) keepFixes(p *Program, expressions []fixExpression, programs []cel.Program) {
	for i := range c.data.Fixes {
		fix := &c.data.Fixes[i]
		if fix.Action == nil || slices.Contains(p.disabled, fix.ID) {
			continue
		}
		kept := fixProgram{
			id: fix.ID, params: nil, rollback: nil, undone: fix.Rollback != nil && fix.Rollback.Action != nil,
			reads: ParamReads{Known: false, Body: nil, Facts: nil, Bindings: nil},
		}
		for j, e := range expressions {
			switch {
			case e.fix != i:
			case e.rollback:
				kept.rollback = append(kept.rollback, fixParam{name: e.name, prog: programs[j]})
			default:
				kept.params = append(kept.params, fixParam{name: e.name, prog: programs[j]})
			}
		}
		p.fixes = append(p.fixes, kept)
	}
}

// fixSyntax parses an expression of a fix and applies the rules that need no types: those of the gates, of the
// reads of self and, for a type whose facts are declared, of the names of the facts.
func (c *Check) fixSyntax(env *cel.Env, source string, facts *Facts) (*cel.Ast, string) {
	ast, problem := c.parse(env, source)
	if problem != "" {
		return nil, problem
	}
	found, problem := analyze(ast)
	if problem == "" && found.usesBody && !c.needsBody {
		problem = "the expression reads self.body, so the check must list \"body\" in needs"
	}
	for _, read := range found.reads {
		if facts != nil && problem == "" && facts.fields[read.name] == nil {
			problem = undeclared(read.name)
		}
	}
	return ast, problem
}

// compileEach compiles the list and the key of Each, and returns the environment in which the other expressions
// run: the one that also declares the variable of the element. It returns nil when the list does not compile,
// because then the type of the element is not known and the rest would only repeat the error.
func (c *Check) compileEach(p *Program, env *cel.Env, kinds kindCheck, each *check.Each, errs *problems) *cel.Env {
	in, listType := c.expression(env, kinds, "each.in", each.In, errs)
	if listType == nil {
		return nil
	}
	element := types.DynType
	switch {
	case listType.Kind() == types.ListKind && len(listType.Parameters()) == 1:
		element = listType.Parameters()[0]
	case listType.Kind() != types.DynKind:
		c.failf(
			errs,
			"each.in",
			"the list of each must give a list, and gives %s",
			typeName(listType),
		)
		return nil
	}
	p.in = in
	inner, err := env.Extend(cel.Variable(each.As, element))
	if err != nil {
		c.failf(errs, "each.as", "the variable of each cannot be declared")
		return nil
	}
	var keyType *types.Type
	p.key, keyType = c.expression(inner, kinds, "each.key", each.KeyExpression(), errs)
	if keyType != nil && keyType.Kind() != types.StringKind && keyType.Kind() != types.DynKind {
		c.failf(
			errs,
			"each.key",
			"the key of an element must give text, and gives %s",
			typeName(keyType),
		)
	}
	return inner
}

// typeName names the kind of a type. It leaves out the names of object types and parameters, which come from a schema.
func typeName(t *types.Type) string {
	switch t.Kind() { //nolint:exhaustive // Every other kind is named by its type name, which no schema chose.
	case types.StructKind:
		return "object"
	case types.ListKind:
		return kindList
	case types.MapKind:
		return kindMap
	default:
		return t.TypeName()
	}
}

// compileReasons compiles the sentences of explains. A placeholder reads what one of a message may read. They
// are no part of the verdict, so what is refused is advice to the author and reads as a value that is not
// available.
func (c *Check) compileReasons(p *Program, env *cel.Env, kinds kindCheck) {
	if len(c.data.Explains) == 0 {
		return
	}
	if kinds.facts != nil {
		for _, read := range c.explainReads.reads {
			if _, ok := kinds.facts.fields[read.name]; !ok {
				c.failf(kinds.advice, read.field, "%s", undeclared(read.name))
			}
		}
	}
	p.reasons = make([]sentence, len(c.data.Explains))
	for i := range c.data.Explains {
		var found problems
		field, template := reasonField(i), parseTemplate(c.data.Explains[i].Reason)
		for j := range template {
			if problem := c.refusedPath(env, template[j].path); problem != "" {
				c.failf(&found, field, "%s", problem)
				template[j] = templatePart{literal: unavailableText, evidence: "", path: ""}
			}
		}
		p.reasons[i] = c.compileSentence(env, kinds, field, template, &found)
		for _, problem := range found.kept {
			kinds.advice.add(problem)
		}
	}
}

// refusedPath says why a placeholder may not read what its path reads, by the rules of every expression on self,
// or nothing.
func (c *Check) refusedPath(env *cel.Env, path string) string {
	if path == "" {
		return ""
	}
	ast, problem := c.parse(env, path)
	if problem != "" {
		return problem
	}
	found, problem := analyze(ast)
	if problem == "" && found.usesBody && !c.needsBody {
		problem = fmt.Sprintf("the expression reads self.body, so the check must list %q in needs", check.NeedBody)
	}
	return problem
}

// compileSentence compiles the placeholders of a sentence that read the subject or the element of Each.
func (c *Check) compileSentence(
	env *cel.Env, kinds kindCheck, field string, template []templatePart, errs *problems,
) sentence {
	if len(template) == 1 && template[0].path == "" && template[0].evidence == "" {
		return sentence{segments: []segment{{text: template[0].literal, evidence: -1, prog: nil}}, static: true}
	}
	segments := make([]segment, 0, len(template))
	// A path that the sentence repeats is compiled, and refused, once.
	paths := make(map[string]cel.Program)
	for _, part := range template {
		switch {
		case part.path != "":
			prog, done := paths[part.path]
			if !done {
				prog, _ = c.expression(env, kinds, field, part.path, errs)
				paths[part.path] = prog
			}
			if prog == nil {
				segments = append(segments, segment{text: unavailableText, evidence: -1, prog: nil})
				continue
			}
			segments = append(segments, segment{text: part.path, evidence: -1, prog: prog})
		case part.evidence != "":
			index := slices.IndexFunc(
				c.evidence,
				func(e evidenceSource) bool { return e.name == part.evidence },
			)
			segments = append(segments, segment{text: "", evidence: index, prog: nil})
		default:
			segments = append(segments, segment{text: part.literal, evidence: -1, prog: nil})
		}
	}
	return sentence{segments: segments, static: false}
}

// expression compiles one expression: it parses it, applies the gates of the profile, type-checks it against env and
// builds its program. It returns the program and the type of the result, or records the first problem under field and
// returns nils.
func (c *Check) expression(
	env *cel.Env, kinds kindCheck,
	field, source string,
	errs *problems,
) (cel.Program, *types.Type) {
	ast, problem := c.parse(env, source)
	if problem != "" {
		c.failf(errs, field, "%s", problem)
		return nil, nil
	}
	checked, issues := env.Check(ast)
	if issues.Err() != nil {
		c.failf(errs, field, "%s", firstIssue(issues))
		return nil, nil
	}
	// The facts are dynamic to CEL, so that typing them changes no verdict: what their declarations say of each
	// use is asked here. A walk cannot prove every guard of an expression, so what it finds is advice.
	if kinds.facts != nil {
		if name, wrong := kinds.facts.misused(checked); wrong {
			c.failf(kinds.advice, field, "%s", misuse(name))
		}
	}
	if err := celprofile.AdmitRegex(checked); err != nil {
		c.failf(errs, field, "%s", err)
		return nil, nil
	}
	options, err := celprofile.ProgramOptions()
	if err != nil {
		c.failf(errs, field, "%s", err)
		return nil, nil
	}
	options = append(slices.Clone(options), orderLiterals())
	// What judges a subject is run once with the bindings unknown, before any of them is read (binding.decide).
	if len(c.bindings) > 0 {
		options = append(options, cel.EvalOptions(cel.OptPartialEval))
	}
	prog, err := env.Program(checked, options...)
	if err != nil {
		c.failf(errs, field, "the expression cannot be run")
		return nil, nil
	}
	return prog, checked.OutputType()
}

// parse reads an expression and applies the profile's gates that come before the type check. It returns the text of the
// first problem, or an empty one.
func (c *Check) parse(env *cel.Env, source string) (*cel.Ast, string) {
	if source == "" {
		return nil, "the expression is empty"
	}
	if len(source) > celprofile.MaxSourceBytes {
		return nil, fmt.Sprintf("the expression is longer than %d bytes", celprofile.MaxSourceBytes)
	}
	ast, issues := env.Parse(source)
	if issues.Err() != nil {
		return nil, firstIssue(issues)
	}
	if err := celprofile.Admit(ast, c.reserved); err != nil {
		return nil, err.Error()
	}
	return ast, ""
}

// reserved says which names a macro variable of an expression may not take: the variables of the profile, and the
// variable of the element of Each.
func (c *Check) reserved(name string) bool {
	return name == selfVar || name == paramsVar || name == nowVar ||
		(c.data.Each != nil && name == c.data.Each.As)
}

// firstIssue says what the first problem that parsing or checking found is, and where. The text of cel-go quotes the
// names and the tokens of the expression, so only its kind and its position are kept.
func firstIssue(issues *cel.Issues) string {
	errs := issues.Errors()
	if len(errs) == 0 {
		return "the expression is not valid"
	}
	sentence := "the expression is not valid"
	for _, known := range [...]struct{ prefix, sentence string }{
		{"Syntax error", "the expression has a syntax error"},
		{"undeclared reference", "undeclared reference"},
		{"undefined field", "undefined field"},
		{"found no matching overload", "found no matching overload"},
	} {
		if strings.HasPrefix(errs[0].Message, known.prefix) {
			sentence = known.sentence
			break
		}
	}
	// cel-go counts columns from zero.
	return fmt.Sprintf(
		"%s at line %d, column %d",
		sentence,
		errs[0].Location.Line(),
		errs[0].Location.Column()+1,
	)
}

// environment builds the checking environment of the check against one Env: the profile's parser plus the
// variables self, params, the bindings and, for a check that sets Clock, now. It also returns the object types
// that the environment's provider knows, to which a caller may add. Its errors are fixed sentences or those of
// package celprofile.
func (c *Check) environment(env Env) (*cel.Env, map[string]map[string]*types.Type, error) {
	parser, err := celprofile.Parser()
	if err != nil {
		return nil, nil, err
	}
	inner := parser.CELTypeProvider()
	body := types.DynType
	if c.needsBody && env.Body != nil {
		probe, probeErr := parser.Extend(env.Body.Options...)
		if probeErr != nil {
			return nil, nil, errBodyEnvironment
		}
		inner = probe.CELTypeProvider()
		body = variableType(probe, resourceVar)
	}
	self := map[string]*types.Type{factsField: types.NewMapType(types.StringType, types.DynType)}
	if c.needsBody {
		self[bodyField] = body
	}
	structs := bindingStructs()
	structs[selfType], structs[paramsType] = self, c.params.fields
	options := []cel.EnvOption{
		cel.CustomTypeAdapter(orderedAdapter{memo: nil}),
		cel.CustomTypeProvider(&shapes{inner: inner, structs: structs}),
		cel.Variable(selfVar, cel.ObjectType(selfType)),
		cel.Variable(paramsVar, cel.ObjectType(paramsType)),
	}
	if c.step > 0 {
		options = append(options, cel.Variable(nowVar, cel.TimestampType))
	}
	for _, declared := range c.bindings {
		if !declared.hidden {
			options = append(options, cel.Variable(declared.name, bindingType(declared.declaration)))
		}
	}
	extended, err := parser.Extend(options...)
	if err != nil {
		return nil, nil, errEnvironment
	}
	return extended, structs, nil
}

// variableType is the type that env declares for a variable.
func variableType(env *cel.Env, name string) *types.Type {
	for _, declared := range env.Variables() {
		if declared.Name() == name {
			return declared.Type()
		}
	}
	return types.DynType
}

// shapes is the type provider of a check's environment. It adds the object types of self and params, which only
// the checker knows, to the provider of the body environment, which it asks for every other type. At run time
// self and params are plain maps, as the values of a schema are, so no accessor is declared.
type shapes struct {
	inner   types.Provider
	structs map[string]map[string]*types.Type
}

var _ types.Provider = (*shapes)(nil)

// EnumValue implements types.Provider.
func (s *shapes) EnumValue(enumName string) ref.Val { return s.inner.EnumValue(enumName) }

// FindIdent implements types.Provider.
func (s *shapes) FindIdent(identName string) (ref.Val, bool) { return s.inner.FindIdent(identName) }

// FindStructType implements types.Provider.
func (s *shapes) FindStructType(structType string) (*types.Type, bool) {
	if _, ok := s.structs[structType]; ok {
		return types.NewTypeTypeWithParam(types.NewObjectType(structType)), true
	}
	return s.inner.FindStructType(structType)
}

// FindStructFieldNames implements types.Provider.
func (s *shapes) FindStructFieldNames(structType string) ([]string, bool) {
	fields, ok := s.structs[structType]
	if !ok {
		return s.inner.FindStructFieldNames(structType)
	}
	names := make([]string, 0, len(fields))
	for name := range fields {
		names = append(names, name)
	}
	slices.Sort(names)
	return names, true
}

// FindStructFieldType implements types.Provider.
func (s *shapes) FindStructFieldType(structType, fieldName string) (*types.FieldType, bool) {
	fields, ok := s.structs[structType]
	if !ok {
		return s.inner.FindStructFieldType(structType, fieldName)
	}
	fieldType, found := fields[fieldName]
	if !found {
		return nil, false
	}
	return &types.FieldType{Type: fieldType, IsSet: nil, GetFrom: nil, IsJSONField: false}, true
}

// NewValue implements types.Provider. The object types of self and params are for checking only and cannot be
// built in an expression.
func (s *shapes) NewValue(structType string, fields map[string]ref.Val) ref.Val {
	if _, ok := s.structs[structType]; ok {
		return types.NewErr("%s cannot be constructed", structType)
	}
	return s.inner.NewValue(structType, fields)
}
