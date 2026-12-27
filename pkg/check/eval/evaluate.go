package eval

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"cel.dev/cel-go/common/types"
	"cel.dev/cel-go/common/types/traits"

	"github.com/omniviewdev/plugin-sdk/pkg/celprofile"
	"github.com/omniviewdev/plugin-sdk/pkg/check"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

// Evaluation is the result of one check on one subject, or on one part of it.
//
// What an Evaluation holds belongs to the receiver. The evidence of a result that fired is allocated for that result
// alone and no buffer of the binding refers to it, so a receiver may keep it as it is: the findings store does, without
// a copy, and nothing changes it afterwards. Part points into the storage of the parts of one evaluate call, which
// would stay in memory for as long as the pointer does, so a receiver that keeps a part copies it.
//
// Part.Name is data of the subject, part of the identity of a finding. It never passes the Redactor and it is
// not escaped: whoever shows it escapes it. On a sensitive subject a check whose key reads data of the subject
// judges no part: it is unknown as forbidden.
type Evaluation struct {
	// Check is the id of the check.
	Check string
	// Part is the element of the list of Each that the result is about. It is nil
	// for a check that judges the subject whole. An unknown result with no part,
	// from a check that has parts, says the whole list could not be judged, and it
	// holds for every part the check had on the subject.
	Part *resourcev2.Part
	// Result is what the evaluation decided.
	Result check.Result
}

// request is what an evaluation reads besides the program and the subject.
type request struct {
	// params are the values of the parameters of the check for the connection of
	// the subject, from Check.BindParams.
	params map[string]any
	// now is the time of the evaluation. A check that sets Clock reads it rounded
	// down to its step.
	now time.Time
	// fired are the parts of an Each check that have an open finding on the
	// subject. A part that the list no longer has clears. A check that judges the
	// subject whole ignores it.
	fired []resourcev2.Part
}

// evaluate judges a subject with the programs of one check, appends what it finds
// to dst and returns it with the CEL cost units the evaluation spent, those of the
// sentences of explains included, which no Result.Cost holds. A check that
// judges the subject whole gives one evaluation. A check with Each gives one for
// every element of the list, and one clear for every part of fired that the list
// no longer has. It gives one unknown with no part when the whole list cannot be
// judged: a list that does not evaluate, one that is too long, elements that have
// no key or the same key, or work that passes the cost limit. No element of such a
// list is judged, because the elements not reached would be taken for gone.
//
// An evaluation is a pure function of its arguments: it reads no clock, and the
// same arguments give the same results, with the same costs. The only error is
// the cancellation of ctx.
func (b *binding) evaluate(
	ctx context.Context,
	p *Program,
	r request,
	dst []Evaluation,
) ([]Evaluation, uint64, error) {
	if err := ctx.Err(); err != nil {
		return dst, 0, err
	}
	start, prefiltered := len(dst), b.prefiltered
	out, spent, err := b.verdicts(ctx, p, r, dst)
	// The one way out with a verdict: whatever decided it, a context that has ended gives none.
	if err == nil {
		err = ctx.Err()
	}
	if err != nil {
		b.prefiltered = prefiltered
		return out[:start], 0, err
	}
	return out, spent + b.reasonMeter.spent, nil
}

// verdicts is evaluate without the last look at the context.
func (b *binding) verdicts(
	ctx context.Context,
	p *Program,
	r request,
	dst []Evaluation,
) ([]Evaluation, uint64, error) {
	b.meter, b.reasonMeter = meter{spent: 0}, meter{spent: 0}
	clear(b.act.bound)
	clear(b.evalMemo)
	b.unread, b.blocked = b.unread[:0], noFailure()
	b.now = r.now
	b.act = activation{self: b.self, params: r.params, now: nil, element: nil, as: "", bound: b.act.bound}
	if p.check.step > 0 {
		b.act.now = types.Timestamp{Time: r.now.Truncate(p.check.step).UTC()}
	}
	// The key of an element is the name of its part, which no Redactor sees and a findings store keeps.
	if b.subject.Sensitive && p.check.keyOfSubject {
		return append(dst, b.unknown(p, failure{reason: check.ReasonForbidden, detail: detailSensitiveKey})), 0, nil
	}
	// The facts of the last evaluation are not those of this one.
	b.self[factsField] = b.facts
	fail := b.prepare(ctx, p)
	// The facts are read: self.facts is one ordered map, however often it is selected, and it is that of the last
	// evaluation where no fact has been read since.
	if b.factsValue == nil || b.factsHeld != len(b.facts) {
		b.factsValue, b.factsHeld = orderedAdapter{memo: nil}.NativeToValue(b.facts), len(b.facts)
	}
	b.self[factsField] = b.factsValue
	// The ports ran: no program runs for a context that they outlived.
	if err := ctx.Err(); err != nil {
		return dst, 0, err
	}
	if fail.failed() {
		return append(dst, b.unknown(p, fail)), 0, nil
	}
	if p.check.data.Each == nil {
		if len(p.check.anchors) > 0 && b.excluded(p.check.anchors) {
			b.prefiltered++
			cleared := check.Result{
				Outcome:  check.OutcomeClear,
				Reason:   "",
				Detail:   "",
				Message:  "",
				Evidence: nil,
				Reasons:  nil,
				Cost:     0,
			}
			return append(
				dst,
				Evaluation{Check: p.check.data.ID, Part: nil, Result: cleared},
			), 0, nil
		}
		result := b.judge(ctx, p)
		if b.blocked.failed() {
			return append(dst, b.unknown(p, b.blocked)), b.meter.spent, nil
		}
		return append(dst, Evaluation{Check: p.check.data.ID, Part: nil, Result: result}), b.meter.spent, nil
	}
	return b.judgeEach(ctx, p, r.fired, dst)
}

// judge decides one thing, the subject or one element of its list, with the
// activation as it stands. It evaluates the predicate, and the evidence and the
// message of a check that fires. Its cost is what the evaluation spent in it.
func (b *binding) judge(ctx context.Context, p *Program) check.Result {
	before := b.meter.spent
	var result check.Result
	value, fail := b.decide(ctx, p, p.when, true)
	switch {
	case fail.failed():
		result = unknownResult(fail)
	case value == types.True:
		items := b.evidence(ctx, p)
		result = check.Result{
			Outcome:  check.OutcomeFire,
			Reason:   "",
			Detail:   "",
			Message:  b.message(ctx, p, items),
			Evidence: items,
			Reasons:  nil,
			Cost:     0,
		}
		// The cost of the verdict is taken before the sentences of explains, which are no part of it.
		result.Cost = b.meter.spent - before
		result.Reasons = b.reasons(ctx, p, items)
		return result
	case value == types.False:
		result = check.Result{
			Outcome:  check.OutcomeClear,
			Reason:   "",
			Detail:   "",
			Message:  "",
			Evidence: nil,
			Reasons:  nil,
			Cost:     0,
		}
	default:
		result = unknownResult(failure{reason: check.ReasonInvalid, detail: detailBoolean})
	}
	result.Cost = b.meter.spent - before
	return result
}

func unknownResult(fail failure) check.Result {
	return check.Result{
		Outcome:  check.OutcomeUnknown,
		Reason:   fail.reason,
		Detail:   fail.detail,
		Message:  "",
		Evidence: nil,
		Reasons:  nil,
		Cost:     0,
	}
}

// unknown is the evaluation of a check that could not be judged as a whole.
func (b *binding) unknown(p *Program, fail failure) Evaluation {
	result := unknownResult(fail)
	result.Cost = b.meter.spent
	return Evaluation{Check: p.check.data.ID, Part: nil, Result: result}
}

// judgeEach judges every element of the list of Each.
func (b *binding) judgeEach(
	ctx context.Context,
	p *Program,
	fired []resourcev2.Part,
	dst []Evaluation,
) ([]Evaluation, uint64, error) {
	each := p.check.data.Each
	start := len(dst)
	value, fail := b.decide(ctx, p, p.in, false)
	if fail.failed() {
		return append(dst, b.unknown(p, fail)), b.meter.spent, nil
	}
	list, ok := value.(traits.Lister)
	if !ok {
		return append(
			dst,
			b.unknown(p, failure{reason: check.ReasonInvalid, detail: detailList}),
		), b.meter.spent, nil
	}
	size, ok := list.Size().(types.Int)
	if !ok || size > MaxEachElements {
		return append(
			dst,
			b.unknown(p, failure{reason: check.ReasonOverBudget, detail: detailEachSize}),
		), b.meter.spent, nil
	}
	kind := each.PartKind()
	// The parts are allocated together, and none is added beyond the size of the
	// list, so a pointer to one stays valid.
	parts := make([]resourcev2.Part, 0, size)
	clear(b.keys)
	b.act.as = each.As
	// What the list itself cost, and so the meter before any element of it is judged.
	listed := b.meter
	for i := types.Int(0); i < size; i++ {
		// Elements judged without the bindings run the rest of the predicate, which a binding read first may cut
		// short: once that has cost a tenth of the budget, they are read and the list is judged from its start.
		if len(b.unread) > 0 && b.meter.spent-listed.spent > celprofile.MaxCost/10 {
			if b.blocked = b.load(ctx, p); b.blocked.failed() {
				return append(dst[:start], b.unknown(p, b.blocked)), b.meter.spent, nil
			}
			dst, parts, b.meter, i = dst[:start], parts[:0], listed, 0
			clear(b.keys)
		}
		if err := ctx.Err(); err != nil {
			return dst[:start], 0, err
		}
		if b.meter.over() {
			return append(
				dst[:start],
				b.unknown(p, failure{reason: check.ReasonOverBudget, detail: detailCost}),
			), b.meter.spent, nil
		}
		spentBefore := b.meter.spent
		b.act.element = list.Get(i)
		name, keyFail := b.keyOf(ctx, p)
		if keyFail.failed() {
			return append(dst[:start], b.unknown(p, keyFail)), b.meter.spent, nil
		}
		parts = append(parts, resourcev2.Part{Kind: kind, Name: name})
		if taken := b.capture; taken != nil {
			// The element is taken here too: a check may fire with no evidence to take it with.
			if taken.active = taken.name == name; taken.active {
				taken.element = b.act.element
			}
		}
		result := b.judge(ctx, p)
		// A binding that cannot be read leaves no element judged, as a list that cannot be.
		if b.blocked.failed() {
			return append(dst[:start], b.unknown(p, b.blocked)), b.meter.spent, nil
		}
		// The cost of an element is its key and its judgment.
		result.Cost = b.meter.spent - spentBefore
		dst = append(
			dst,
			Evaluation{Check: p.check.data.ID, Part: &parts[len(parts)-1], Result: result},
		)
	}
	// The last element can pass the limit too, and then the list is no more judged than if an earlier one had.
	if b.meter.over() {
		return append(dst[:start], b.unknown(p, failure{reason: check.ReasonOverBudget, detail: detailCost})),
			b.meter.spent, nil
	}
	return b.clearGone(p, kind, fired, dst), b.meter.spent, nil
}

// comparePart orders parts by kind and then by name.
func comparePart(a, b resourcev2.Part) int {
	return cmp.Or(strings.Compare(a.Kind, b.Kind), strings.Compare(a.Name, b.Name))
}

// keyOf evaluates the key of the element in the activation: the name of its part.
// Two elements may not have the same key, because a finding is one per part.
func (b *binding) keyOf(ctx context.Context, p *Program) (string, failure) {
	value, fail := b.decide(ctx, p, p.key, false)
	if fail.failed() {
		return "", fail
	}
	name, ok := value.(types.String)
	if !ok || name == "" || len(name) > resourcev2.MaxPartTextBytes ||
		!utf8.ValidString(string(name)) {
		return "", failure{reason: check.ReasonInvalid, detail: detailKey}
	}
	if _, dup := b.keys[string(name)]; dup {
		return "", failure{reason: check.ReasonInvalid, detail: detailDuplicate}
	}
	b.keys[string(name)] = struct{}{}
	return string(name), noFailure()
}

// clearGone appends a clear for every part that fired before, and that the list no
// longer has, in the order of kind and name.
func (b *binding) clearGone(
	p *Program,
	kind string,
	fired []resourcev2.Part,
	dst []Evaluation,
) []Evaluation {
	var gone []resourcev2.Part
	for _, part := range fired {
		if _, still := b.keys[part.Name]; !still || part.Kind != kind {
			gone = append(gone, part)
		}
	}
	slices.SortFunc(gone, comparePart)
	for i := range gone {
		dst = append(dst, Evaluation{
			Check: p.check.data.ID,
			Part:  &gone[i],
			Result: check.Result{
				Outcome:  check.OutcomeClear,
				Reason:   "",
				Detail:   "",
				Message:  "",
				Evidence: nil,
				Reasons:  nil,
				Cost:     0,
			},
		})
	}
	return dst
}
