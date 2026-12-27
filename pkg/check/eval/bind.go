package eval

import (
	"context"
	"slices"
	"time"

	"cel.dev/cel-go/cel"
	"cel.dev/cel-go/common/types"
	"cel.dev/cel-go/common/types/ref"

	"github.com/omniviewdev/plugin-sdk/pkg/celprofile"
	"github.com/omniviewdev/plugin-sdk/pkg/check"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

// selfFields is the count of members of self: facts and the body.
const selfFields = 2

const (
	detailSensitive = "the body of this type is sensitive and no check may read it"
	detailBindings  = "the bindings cannot be left unread"
	// detailSensitiveKey refuses a part whose name would be data of a sensitive subject.
	detailSensitiveKey = "the key of each reads data of a sensitive subject"
	detailNoBody       = "the subject has no body"
	detailBodyRead     = "the body could not be read"
	detailBodyValue    = "the body holds a value that CEL cannot read"
	detailBodySize     = "the body is larger than an evaluation reads"
)

// admitBody says why a body is not converted: it is held to the rule of the protocol for a value
// (resourcev2.ValidateValue), so no body a plugin can send is refused. The rule bounds its own work, for a value
// that holds itself too, and its refusals hold no text of the value.
func admitBody(value resourcev2.Value) failure {
	err := resourcev2.ValidateValue(value)
	switch {
	case err == nil:
		return noFailure()
	case resourcev2.ErrorCode(err) == "RESOURCE_LIMIT":
		return failure{reason: check.ReasonOverBudget, detail: detailBodySize}
	}
	return failure{reason: check.ReasonInvalid, detail: detailBodyValue}
}

// binding is what a subject offers to the checks that are evaluated on it. It
// converts each fact and the body to CEL values at most once for all of them, and
// it holds the buffers of an evaluation, so that an evaluation allocates little
// of its own. A binding is for one goroutine, and one subject at a time: reset
// gives it the next subject.
type binding struct {
	redactor Redactor
	subject  Subject
	// facts holds the CEL value of every fact that a check has asked for and the
	// subject has, by name. absent holds the names that it does not have. self is
	// the value of the variable self: facts, and the body once it is read.
	facts  map[string]any
	absent map[string]struct{}
	self   map[string]any
	body   bodyState
	// act is the activation of the evaluation in progress, and now is its Request.Now. act.bound holds the
	// bindings that the evaluation read.
	now   time.Time
	act   activation
	meter meter
	// unread are the bindings of the check in evaluation that decide something and are not read yet, and blocked is why
	// one that was needed cannot be.
	unread  []*cel.AttributePatternType
	blocked failure
	// reasonMeter is the meter of the sentences of explains, which are no part of the cost of a verdict.
	reasonMeter meter
	// json and keys are scratch for the evidence and for the keys of an Each list.
	json []byte
	keys map[string]struct{}
	// factsValue is self.facts as an expression reads it, built when the subject held factsHeld facts.
	factsValue ref.Val
	factsHeld  int
	// memo holds the ordered maps of the body of the subject that have been read.
	memo mapMemo
	// evalMemo holds those of the bindings of the evaluation in progress: see orderedAdapter.
	evalMemo mapMemo
	// capture, when set, takes what the fixes of one part read.
	capture *capture
	// prefiltered counts the evaluations that an anchor decided, since it was last taken.
	prefiltered uint64
}

// excluded reports whether an anchor of the check is already failed by the subject: the predicate cannot be
// true, and is false for every other fact the subject has. Only a fact that is a text is compared, and an
// absent fact fails a test of presence and nothing else; every other case is left to CEL.
func (b *binding) excluded(anchors []Anchor) bool {
	for i := range anchors {
		a := &anchors[i]
		value, present := b.facts[a.Fact]
		switch {
		case len(a.Values) == 0:
			if !present {
				return true
			}
		case present:
			if text, isText := value.(types.String); isText &&
				!slices.Contains(a.Values, string(text)) {
				return true
			}
		}
	}
	return false
}

// takePrefiltered returns the count of the evaluations that an anchor decided, and starts it over.
func (b *binding) takePrefiltered() uint64 {
	n := b.prefiltered
	b.prefiltered = 0
	return n
}

// bodyState is the outcome of reading the body of the subject for the first
// check that needed it.
type bodyState struct {
	done bool
	fail failure
}

func newBinding(redactor Redactor) *binding {
	b := new(binding)
	b.redactor = redactor
	b.facts = make(map[string]any)
	b.absent = make(map[string]struct{})
	b.self = make(map[string]any, selfFields)
	b.keys = make(map[string]struct{})
	b.self[factsField] = b.facts
	b.act.bound = make(map[string]any)
	b.memo, b.evalMemo = make(mapMemo), make(mapMemo)
	return b
}

// reset gives the binding its next subject, and forgets everything it read of
// the last one.
func (b *binding) reset(subject Subject) {
	b.release()
	b.subject = subject
}

// release lets go of the subject, its facts and its body. The engine never keeps
// what the adapter lent it after the call returns, so whoever holds a binding
// releases it when it is done with a subject.
func (b *binding) release() {
	var none Subject
	b.subject = none
	clear(b.facts)
	clear(b.absent)
	clear(b.self)
	b.self[factsField] = b.facts
	// The scratch holds text of the subject.
	clear(b.keys)
	clear(b.json[:cap(b.json)])
	b.json = b.json[:0]
	clear(b.act.bound)
	b.act.element, b.act.evidence = nil, nil
	b.factsValue = nil
	clear(b.memo)
	clear(b.evalMemo)
	b.body = bodyState{done: false, fail: noFailure()}
}

// fact makes the fact name available to CEL if the subject has it, and reports
// whether it does. The subject is asked once for a name, however many checks read
// it.
func (b *binding) fact(ctx context.Context, name string) bool {
	if _, ok := b.facts[name]; ok {
		return true
	}
	if _, gone := b.absent[name]; gone {
		return false
	}
	if b.subject.Facts != nil {
		raw, ok := b.subject.Facts.Lookup(name)
		// What a reader gave as the context ended is dropped, and is not remembered as absent.
		if ctx.Err() != nil {
			return false
		}
		if value := factValue(raw); ok && value != nil {
			b.facts[name] = value
			return true
		}
	}
	b.absent[name] = struct{}{}
	return false
}

// factValue converts a fact to its CEL value. A value that has no kind is not a
// fact. The value shares the storage of the fact, which the engine only reads.
func factValue(raw resourcev2.FactValue) ref.Val {
	switch raw.Kind() {
	case resourcev2.FactKindString:
		return types.String(*raw.String)
	case resourcev2.FactKindStrings:
		return types.NewStringList(types.DefaultTypeAdapter, raw.Strings)
	case resourcev2.FactKindStringMap:
		return orderedAdapter{memo: nil}.NativeToValue(raw.StringMap)
	case resourcev2.FactKindBool:
		return types.Bool(*raw.Bool)
	case resourcev2.FactKindNumber:
		return types.Double(*raw.Number)
	}
	return nil
}

// readBody reads the body of the subject, once, for the checks that need it. A
// failure says why it cannot be read: the type is sensitive (forbidden), the
// subject has no body (missing), the port that gives it failed (unavailable) or
// it holds a value that CEL cannot read (invalid).
func (b *binding) readBody(ctx context.Context) failure {
	if b.body.done {
		return b.body.fail
	}
	b.body.done = true
	switch {
	case b.subject.Sensitive:
		b.body.fail = failure{reason: check.ReasonForbidden, detail: detailSensitive}
	case b.subject.Body == nil:
		b.body.fail = failure{reason: check.ReasonMissing, detail: detailNoBody}
	default:
		value, err := b.subject.Body(ctx)
		if err != nil {
			fail := failure{reason: check.ReasonUnavailable, detail: detailBodyRead}
			// A read that the context stopped says nothing about the body: it is read again.
			if ctx.Err() != nil {
				b.body.done = false
				return fail
			}
			b.body.fail = fail
			return fail
		}
		if ctx.Err() != nil {
			b.body.done = false
			return noFailure()
		}
		if refused := admitBody(value); refused.failed() {
			b.body.fail = refused
			return refused
		}
		converted, err := celprofile.AdaptCEL(orderedAdapter{memo: b.memo}, value)
		if err != nil {
			b.body.fail = failure{reason: check.ReasonInvalid, detail: detailBodyValue}
			return b.body.fail
		}
		b.self[bodyField] = converted
	}
	return b.body.fail
}

// prepare makes what a check reads available to CEL, and says why it cannot run
// when something it needs is not there: the body first, then the facts that it
// reads without testing for presence, in name order.
func (b *binding) prepare(ctx context.Context, p *Program) failure {
	if p.check.needsBody {
		// The read may have outlived the context: nothing else is asked then.
		if fail := b.readBody(ctx); fail.failed() || ctx.Err() != nil {
			return fail
		}
	}
	for _, read := range p.check.facts {
		present := b.fact(ctx, read.Name)
		if ctx.Err() != nil {
			return noFailure()
		}
		if !present && read.Required {
			// The name is the pack's text.
			return unknownBecause(
				check.ReasonMissing,
				"the fact "+printable(read.Name)+" is absent",
			)
		}
	}
	// No binding is read yet: decide reads them when the verdict needs them. One that only explains names decides
	// nothing and is never read here.
	for i := range p.check.bindings {
		if declared := &p.check.bindings[i]; !declared.linkOnly {
			b.unread = append(b.unread, cel.AttributePattern(declared.name))
		}
	}
	return noFailure()
}

// decide runs a program that judges the subject. While the bindings are not read it is run with them unknown: what it
// answers whatever they hold stands, and nothing is read for it. Else they are read and it is run again. For the
// predicate only false stands, since a check that fires says what its bindings hold, and a failure never does.
func (b *binding) decide(ctx context.Context, p *Program, prog cel.Program, predicate bool) (ref.Val, failure) {
	if len(b.unread) == 0 {
		return b.run(prog)
	}
	partial, err := cel.PartialVars(&b.act, b.unread...)
	if err != nil {
		return nil, failure{reason: check.ReasonInvalid, detail: detailBindings}
	}
	before := b.meter
	value, fail := b.runWith(prog, partial)
	if !fail.failed() && !types.IsUnknown(value) && (!predicate || value == types.False) {
		return value, fail
	}
	// The run that decides is the one that is charged.
	b.meter = before
	if b.blocked = b.load(ctx, p); b.blocked.failed() {
		return nil, b.blocked
	}
	return b.run(prog)
}

// load reads every binding of the check that decides something, so that one that cannot be read is never a clear. A
// subject with no reader at all is one whose host serves no bindings: one that no expression names is left out rather
// than unknown.
func (b *binding) load(ctx context.Context, p *Program) failure {
	b.unread = b.unread[:0]
	for i := range p.check.bindings {
		declared := &p.check.bindings[i]
		if declared.linkOnly || (b.subject.Bindings == nil && !declared.named) {
			continue
		}
		fail := b.readBinding(ctx, p, declared)
		// The read may have outlived the context: evaluate then gives no verdict, and nothing else is asked.
		if ctx.Err() != nil {
			return failure{reason: check.ReasonUnavailable, detail: ""}
		}
		if fail.failed() {
			return unknownBecause(fail.reason, "the binding "+declared.name+" cannot be read")
		}
	}
	return noFailure()
}

// activation resolves the variables of one CEL run. It is a value that a binding
// reuses, so that a run allocates no activation of its own.
type activation struct {
	self    any
	params  any
	now     any
	element any
	as      string
	// evidence is set while the params of a fix are bound.
	evidence map[string]any
	bound    map[string]any
}

// ResolveName implements cel.Activation.
func (a *activation) ResolveName(name string) (any, bool) {
	switch name {
	case selfVar:
		return a.self, true
	case paramsVar:
		return a.params, true
	case nowVar:
		return a.now, a.now != nil
	case evidenceVar:
		// Only the expressions of a fix are checked against an environment that has it.
		if a.evidence != nil {
			return a.evidence, true
		}
	}
	if a.as != "" && name == a.as {
		return a.element, true
	}
	value, ok := a.bound[name]
	return value, ok
}

// Parent implements cel.Activation.
func (*activation) Parent() cel.Activation { return nil }

// run evaluates one program with the activation as it stands, and charges its
// cost to the evaluation. The failure says why the result is unknown when the
// program fails, or when the cost of the evaluation as a whole has passed the
// limit.
func (b *binding) run(prog cel.Program) (ref.Val, failure) {
	return b.runWith(prog, &b.act)
}

// runWith is run with the activation act, which wraps that of the binding.
func (b *binding) runWith(prog cel.Program, act cel.Activation) (ref.Val, failure) {
	value, details, err := prog.Eval(act)
	over := b.meter.charge(details, err)
	switch {
	case over:
		return nil, failure{reason: check.ReasonOverBudget, detail: detailCost}
	case err != nil:
		return nil, classify(err)
	}
	return value, noFailure()
}
