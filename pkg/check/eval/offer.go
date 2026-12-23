package eval

import (
	"context"
	"encoding/json"
	"errors"

	"cel.dev/cel-go/common/types"
	"cel.dev/cel-go/common/types/ref"

	"github.com/omniviewdev/plugin-sdk/pkg/check"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

// The bounds of what is bound for a fix.
const (
	// MaxFixValueBytes is the most bytes of the JSON of one param of an action.
	MaxFixValueBytes = 4096
	// MaxFixCallBytes is the most bytes of the JSON object of the params of one call of an action.
	MaxFixCallBytes = 16 << 10
)

// FixCall is what an action fix would call, bound from one evaluation of one part.
type FixCall struct {
	// ID is the id of the fix in its check.
	ID string
	// Params is the JSON object of the params of the action. It is nil when Reason is set.
	Params json.RawMessage
	// Rollback is the JSON object of the params of the action that undoes the fix, bound from the same evaluation. It
	// is nil when the fix has no rollback action, and when Reason is set.
	Rollback json.RawMessage
	// Reason says why the fix cannot be bound, or is empty.
	Reason check.Reason
	// Reads is what the params and the rollback params read of the object. It is the program's: a caller does not
	// change it.
	Reads ParamReads
}

// Offer is one part of one subject judged, and what its fixes would call.
type Offer struct {
	// Evaluation is what Evaluate gives for the part.
	Evaluation Evaluation
	// Calls are those of the action fixes of the check that the program does not disable, in the order of the check.
	// There are none unless the part fires.
	Calls []FixCall
}

var (
	errNoSuchPart = errors.New("the check does not judge such a part of the subject")
	errPartOfNone = errors.New("a check with each judges a part, and a check without each has none")
)

// capture takes, from an evaluation, the values that the fixes of one part read.
type capture struct {
	// name is that of the part wanted; it is empty for a check without each. active is set while that part is judged.
	name     string
	active   bool
	evidence map[string]any
	element  any
}

// Offer judges one part of the subject as Evaluate does and, when it fires, binds the params of the action fixes from
// that evaluation: the expressions read what the predicate reads, and evidence, whose values are the ones computed,
// before redaction. The part is nil for a check without each. A part that has gone is answered as Evaluate answers it,
// when the request names it as fired. A fix that cannot be bound says why, and alone does.
//
// The params hold what the subject holds: a caller redacts or refuses them before they are kept or shown.
func (e *Evaluator) Offer(
	ctx context.Context, p *Program, r Request, part *resourcev2.Part,
) (Offer, error) {
	if (p.check.data.Each == nil) != (part == nil) {
		return Offer{}, errPartOfNone
	}
	taken := &capture{active: part == nil, evidence: map[string]any{}}
	if part != nil {
		taken.name = part.Name
	}
	b := e.binding
	b.capture = taken
	defer func() { b.capture, b.act.evidence = nil, nil }()
	evaluations, _, err := e.Evaluate(ctx, p, r, nil)
	if err != nil {
		return Offer{}, err
	}
	for i := range evaluations {
		// An evaluation with no part, of a check with each, is of the whole check: it is every part's.
		if got := evaluations[i].Part; got != nil && *got != *part {
			continue
		}
		offer := Offer{Evaluation: evaluations[i], Calls: nil}
		if evaluations[i].Result.Outcome == check.OutcomeFire {
			offer.Calls, err = b.bindFixes(ctx, p, taken)
		}
		return offer, err
	}
	return Offer{}, errNoSuchPart
}

func (b *binding) bindFixes(ctx context.Context, p *Program, taken *capture) ([]FixCall, error) {
	b.act.evidence, b.act.element = taken.evidence, taken.element
	calls := make([]FixCall, 0, len(p.fixes))
	for i := range p.fixes {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		fix := &p.fixes[i]
		// Each fix has a budget of its own, which its params and those of its rollback share.
		b.meter = meter{spent: 0}
		call := FixCall{ID: fix.id, Params: nil, Rollback: nil, Reason: "", Reads: fix.reads}
		params, reason := b.bindParams(fix.params)
		var rollback json.RawMessage
		if reason == "" && fix.undone {
			rollback, reason = b.bindParams(fix.rollback)
		}
		if reason == "" {
			call.Params, call.Rollback = params, rollback
		} else {
			call.Reason = reason
		}
		calls = append(calls, call)
	}
	return calls, nil
}

// bindParams is the JSON object of the params, which are in the order of their names.
func (b *binding) bindParams(params []fixParam) (json.RawMessage, check.Reason) {
	object := []byte{'{'}
	for i := range params {
		value, fail := b.run(params[i].prog)
		if fail.failed() {
			return nil, fail.reason
		}
		if i > 0 {
			object = append(object, ',')
		}
		var reason check.Reason
		if object, reason = appendMember(object, params[i].name, value); reason != "" {
			return nil, reason
		}
	}
	return append(object, '}'), ""
}

func appendMember(object []byte, name string, value ref.Val) ([]byte, check.Reason) {
	for i, part := range [...]ref.Val{types.String(name), value} {
		encoded, err := encodeJSON(nil, part, MaxFixValueBytes)
		switch {
		case errors.Is(err, errTooLarge):
			return nil, check.ReasonOverBudget
		case err != nil:
			return nil, check.ReasonInvalid
		}
		object = append(object, encoded...)
		if i == 0 {
			object = append(object, ':')
		}
	}
	// The closing brace counts.
	if len(object) >= MaxFixCallBytes {
		return nil, check.ReasonOverBudget
	}
	return object, ""
}
