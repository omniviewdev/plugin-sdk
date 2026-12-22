package eval

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

// FactReader gives the facts of one subject by name: the host facts (name, type, labels and one fact for each
// scope dimension) and then the plugin's own facts. It reports false for a fact the subject does not have. A
// reader is called by one evaluation at a time and only while the evaluation runs.
//
// A name is looked up at most once between one Reset and the next. A value with no kind, or with two, is absent.
// The values do not change until Release or the next Reset: the evaluator reads them in place.
type FactReader interface {
	Lookup(name string) (resourcev2.FactValue, bool)
}

// Subject is one object as the checks read it. The facts and the body belong to the caller. The evaluator only
// reads them, and keeps neither after Release or the next Reset. Their values do not change until then.
type Subject struct {
	// Source is what the caller knows the subject by. The evaluator never reads it: a Redactor does.
	Source any
	// Sensitive says that the type of the object may hold secrets, such as credentials. A check cannot read the
	// body of such a subject: self.body is forbidden. The Redactor answers for its evidence.
	Sensitive bool
	// Facts reads the facts of the object. A nil Facts is a subject without any.
	Facts FactReader
	// Body reads the body of the object. It is called only for a check that needs the body, and at most once for
	// each subject. A nil Body is a subject whose body is not there.
	Body func(context.Context) (resourcev2.Value, error)
	// Bindings computes the bindings of the object. It is asked only for a check that declares some. A nil
	// Bindings cannot read any.
	Bindings BindingReader
}

// ErrWithheld is what a Redactor returns for a value that may not be kept at all.
var ErrWithheld = errors.New("the value may not be kept")

// Redactor is the caller's answer about what of a value of the subject may be stored and shown. Every evidence
// value, and every value that the message of a finding quotes from the subject, passes through Redact before it
// is kept. A Redactor that several Evaluators share is safe for concurrent use, and keeps neither subject nor
// value after Redact returns.
type Redactor interface {
	// Redact returns the value to keep: value itself, or a copy of it with what must not be kept taken out. name
	// is the name of the evidence value, or the placeholder that a message quotes. The result is one JSON value
	// no larger than MaxEvidenceBytes. Redact returns ErrWithheld for a value that must not be kept, and any
	// other error when it cannot answer. The evaluator owns value and copies the result, so a Redactor may return
	// a slice of its own buffer.
	Redact(
		ctx context.Context,
		subject *Subject,
		name string,
		value json.RawMessage,
	) (json.RawMessage, error)
}

// Params are the values of the params of one check, from Check.BindParams. The zero value is the defaults. No
// evaluation changes them, so one value may serve every evaluation.
type Params struct {
	// check is the check the values were bound for, and nil for the zero value.
	check  *Check
	values map[string]any
}

// errParamsOfAnotherCheck is the refusal of Params that another compiled check bound.
var errParamsOfAnotherCheck = errors.New("the params were bound for another check")

// Request is what an evaluation reads besides the program and the subject.
type Request struct {
	// Params are the values of the params of the check.
	Params Params
	// Now is the time of the evaluation. It is required for a check whose ClockStep is more than zero, which
	// reads it rounded down to that step.
	Now time.Time
	// Fired are the parts of an Each check that have an open finding on the subject. A part that the list no
	// longer has clears. A check that judges the subject whole ignores it. It is not capped: it is what the
	// caller has open, and a part that was left out would never clear.
	Fired []resourcev2.Part
}

// Evaluator judges subjects, one at a time, with the programs of checks. It converts each fact and the body of
// its subject once for all of them and reuses its buffers. It is for one goroutine.
type Evaluator struct {
	binding *binding
}

// NewEvaluator returns an Evaluator whose findings keep what the redactor allows. A nil redactor allows
// nothing: every value of a subject is withheld.
func NewEvaluator(redactor Redactor) *Evaluator {
	if redactor == nil {
		redactor = withholdAll{}
	}
	return &Evaluator{binding: newBinding(redactor)}
}

// withholdAll is the Redactor of an Evaluator that was given none.
type withholdAll struct{}

func (withholdAll) Redact(context.Context, *Subject, string, json.RawMessage) (json.RawMessage, error) {
	return nil, ErrWithheld
}

// Reset gives the evaluator its next subject, and forgets everything it read of the last one.
func (e *Evaluator) Reset(subject Subject) { e.binding.reset(subject) }

// Release lets go of the subject, its facts and its body.
func (e *Evaluator) Release() { e.binding.release() }

// Evaluate judges the subject with the programs of one check, appends what it finds to dst and returns it with
// the CEL cost units that the evaluation spent. A check that judges the subject whole gives one evaluation. A
// check with Each gives one for every element of the list, and one clear for every part of r.Fired that the list
// no longer has. It gives one unknown with no part when the whole list cannot be judged.
//
// An evaluation is a pure function of its arguments: it reads no clock. It gives an error and no result when ctx
// is done, or when r.Params were bound by another compiled check than that of p.
func (e *Evaluator) Evaluate(
	ctx context.Context, p *Program, r Request, dst []Evaluation,
) ([]Evaluation, uint64, error) {
	params := r.Params.values
	switch r.Params.check {
	case nil:
		params = p.check.params.defaults
	case p.check:
	default:
		return dst, 0, errParamsOfAnotherCheck
	}
	return e.binding.evaluate(ctx, p, request{params: params, now: r.Now, fired: r.Fired}, dst)
}

// TakePrefiltered returns how many evaluations an Anchor decided since it was last called, and starts over.
func (e *Evaluator) TakePrefiltered() uint64 { return e.binding.takePrefiltered() }

// BindParams returns the values of the params of the check: the defaults, and then the overrides, by name, each
// one JSON value checked against the schema of its param. A param without a default and without an override has
// no value, and reading it makes an evaluation unknown. An override, wrapped as the member of an object, is at
// most 1 MiB. The errors name no override and hold no value.
func (c *Check) BindParams(overrides map[string]json.RawMessage) (Params, error) {
	if len(overrides) > len(c.params.decls) {
		return Params{}, errUnknownParam
	}
	values, err := c.params.bind(overrides)
	if err != nil {
		return Params{}, err
	}
	return Params{check: c, values: values}, nil
}
