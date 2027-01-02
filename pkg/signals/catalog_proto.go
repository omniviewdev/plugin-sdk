package signals

import (
	"math"
	"time"

	"github.com/omniviewdev/plugin-sdk/pkg/signals/unit"
	signalspb "github.com/omniviewdev/plugin-sdk/proto/v1/signals"
)

// The conversions of the provider types between Go and the messages of signals.proto. A ToProto makes the message of
// any value, valid or not, and shares the slices and the strings of the value with it where it can, so the value must
// not change while the message is in use. A From reads a message that came from another process: it checks every
// count against its cap before it allocates for the list, and refuses with RuleWire a message that holds none of the
// type or a list that is over its cap. It does not run Validate, which is the host's and the provider's own call, and
// it keeps a word that it does not know as no word, so that Validate refuses it and nothing reads it as a word that it
// is not. The raw wire is admitted first (AdmitWire), which is what keeps a decoder of the runtime from allocating
// for a list that these checks would refuse.

// lift returns the value of a decoder and its refusal as an error, so that a nil *Error is a nil error.
func lift[T any](value T, err *Error) (T, error) {
	if err != nil {
		var zero T
		return zero, err
	}
	return value, nil
}

// refuseCount makes the refusal of a list that is over its cap.
func refuseCount(what string) *Error {
	return refuseWire("", NoRow, "the message holds more "+what+" than the cap allows")
}

// holdsNil reports whether a list of messages holds one that is nil. A decoder of the runtime never makes such a
// list, and a conversion that read through it would read a message that is not there, or take it for an empty one.
func holdsNil[T any](list []*T) bool {
	for _, m := range list {
		if m == nil {
			return true
		}
	}
	return false
}

func refuseNilElement() *Error {
	return refuseWire("", NoRow, "a list of the message holds an element that is not a message")
}

func refuseNoMessage(what string) *Error {
	return refuseWire("", NoRow, "the message holds no "+what)
}

// intOf returns a count of the wire as an int, and the end of the range of an int for one that is beyond it.
func intOf(x int64) int { return int(max(math.MinInt, min(x, math.MaxInt))) }

func optionalToProto(p *int) *int64 {
	if p == nil {
		return nil
	}
	v := int64(*p)
	return &v
}

func optionalFromProto(p *int64) *int {
	if p == nil {
		return nil
	}
	v := intOf(*p)
	return &v
}

// ToProto returns the message of the request.
func (r DescribeRequest) ToProto() *signalspb.DescribeRequest {
	return &signalspb.DescribeRequest{Connection: r.Connection}
}

// DescribeRequestFromProto returns the request that a message holds.
func DescribeRequestFromProto(m *signalspb.DescribeRequest) (DescribeRequest, error) {
	if m == nil {
		return lift(DescribeRequest{}, refuseNoMessage("request"))
	}
	return DescribeRequest{Connection: m.GetConnection()}, nil
}

// ToProto returns the message of the catalog. Its descriptors are made once, and the targets and the params of a
// descriptor are made with it.
func (c Catalog) ToProto() *signalspb.Catalog {
	out := &signalspb.Catalog{Epoch: c.Epoch, Configure: c.Configure}
	if len(c.Descriptors) > 0 {
		out.Descriptors = make([]*signalspb.SignalDescriptor, len(c.Descriptors))
		for i := range c.Descriptors {
			out.Descriptors[i] = descriptorToProto(&c.Descriptors[i])
		}
	}
	if len(c.Evaluators) > 0 {
		out.Evaluators = make([]*signalspb.Evaluator, len(c.Evaluators))
		for i := range c.Evaluators {
			e := &c.Evaluators[i]
			out.Evaluators[i] = &signalspb.Evaluator{
				Name: e.Name, Source: sourceToProto(&e.Source), RangeReuse: e.RangeReuse, RangeToCurrent: e.RangeToCurrent,
			}
		}
	}
	return out
}

func descriptorToProto(d *Descriptor) *signalspb.SignalDescriptor {
	out := &signalspb.SignalDescriptor{
		Id:             d.ID,
		Kind:           wireEnum[signalspb.Kind](d.Kind.Code()),
		Unit:           string(d.Unit),
		Display:        d.Display,
		Applies:        appliesToProto(&d.Applies),
		Source:         sourceToProto(&d.Source),
		MinIntervalNs:  int64(d.MinInterval),
		RangeReuse:     d.RangeReuse,
		RangeToCurrent: d.RangeToCurrent,
		Stream:         d.Stream,
		SelectsRows:    d.SelectsRows,
	}
	if d.Recipe != nil {
		out.Recipe = recipeToProto(d.Recipe)
	}
	if len(d.Dimensions) > 0 {
		out.Dimensions = make([]*signalspb.SignalDimension, len(d.Dimensions))
		for i := range d.Dimensions {
			out.Dimensions[i] = &signalspb.SignalDimension{Key: d.Dimensions[i].Key, Label: d.Dimensions[i].Label}
		}
	}
	if len(d.Options) > 0 {
		out.Options = make([]*signalspb.SignalLogOption, len(d.Options))
		for i := range d.Options {
			out.Options[i] = &signalspb.SignalLogOption{
				Kind: wireEnum[signalspb.LogOptionKind](d.Options[i].Kind.Code()), Label: d.Options[i].Label,
			}
		}
	}
	return out
}

func appliesToProto(a *Applies) *signalspb.Applies {
	out := &signalspb.Applies{Connection: a.Connection}
	if len(a.Targets) > 0 {
		out.Targets = make([]*signalspb.Target, len(a.Targets))
		for i := range a.Targets {
			out.Targets[i] = &signalspb.Target{Provider: a.Targets[i].Provider, Type: a.Targets[i].Type}
		}
	}
	return out
}

func recipeToProto(r *Recipe) *signalspb.Recipe {
	out := &signalspb.Recipe{Id: r.ID, Evaluator: r.Evaluator, Expression: r.Expression, Unit: string(r.Unit)}
	if len(r.Params) > 0 {
		out.Params = make([]*signalspb.RecipeParam, len(r.Params))
		for i := range r.Params {
			out.Params[i] = &signalspb.RecipeParam{Name: r.Params[i].Name, Value: r.Params[i].Value}
		}
	}
	return out
}

// CatalogFromProto returns the catalog that a message holds. It is what a plugin sent, and the host validates it.
func CatalogFromProto(m *signalspb.Catalog) (Catalog, error) { return lift(catalogFromProto(m)) }

func catalogFromProto(m *signalspb.Catalog) (Catalog, *Error) {
	if m == nil {
		return Catalog{}, refuseNoMessage("catalog")
	}
	switch {
	case len(m.GetDescriptors()) > MaxDescriptors:
		return Catalog{}, refuseCount("descriptors")
	case len(m.GetEvaluators()) > MaxDatasources:
		return Catalog{}, refuseCount("evaluators")
	case holdsNil(m.GetDescriptors()), holdsNil(m.GetEvaluators()):
		return Catalog{}, refuseNilElement()
	}
	out := Catalog{Epoch: m.GetEpoch(), Configure: m.GetConfigure(), Evaluators: evaluatorsFromProto(m.GetEvaluators())}
	if len(m.GetDescriptors()) == 0 {
		return out, nil
	}
	out.Descriptors = make([]Descriptor, len(m.GetDescriptors()))
	for i, d := range m.GetDescriptors() {
		if err := descriptorFromProto(&out.Descriptors[i], d); err != nil {
			return Catalog{}, err
		}
	}
	return out, nil
}

// evaluatorsFromProto reads a list whose count the caller checked.
func evaluatorsFromProto(evaluators []*signalspb.Evaluator) []Evaluator {
	if len(evaluators) == 0 {
		return nil
	}
	out := make([]Evaluator, len(evaluators))
	for i, e := range evaluators {
		out[i] = Evaluator{
			Name: e.GetName(), Source: sourceFromProto(e.GetSource()), RangeReuse: e.GetRangeReuse(),
			RangeToCurrent: e.GetRangeToCurrent(),
		}
	}
	return out
}

func descriptorFromProto(out *Descriptor, m *signalspb.SignalDescriptor) *Error {
	applies, err := appliesFromProto(m.GetApplies())
	if err != nil {
		return err
	}
	recipe, err := recipeFromProto(m.GetRecipe())
	if err != nil {
		return err
	}
	dimensions, options, err := logControlsFromProto(m)
	if err != nil {
		return err
	}
	*out = Descriptor{
		ID:             m.GetId(),
		Kind:           KindFromCode(int(m.GetKind())),
		Unit:           unit.ID(m.GetUnit()),
		Display:        m.GetDisplay(),
		Applies:        applies,
		Source:         sourceFromProto(m.GetSource()),
		MinInterval:    time.Duration(m.GetMinIntervalNs()),
		RangeReuse:     m.GetRangeReuse(),
		RangeToCurrent: m.GetRangeToCurrent(),
		Stream:         m.GetStream(),
		Recipe:         recipe,
		Dimensions:     dimensions,
		Options:        options,
		SelectsRows:    m.GetSelectsRows(),
	}
	return nil
}

func logControlsFromProto(m *signalspb.SignalDescriptor) ([]Dimension, []LogOption, *Error) {
	switch {
	case len(m.GetDimensions()) > MaxFacets:
		return nil, nil, refuseCount("dimensions")
	case len(m.GetOptions()) > len(LogOptionKinds()):
		return nil, nil, refuseCount("options")
	case holdsNil(m.GetDimensions()), holdsNil(m.GetOptions()):
		return nil, nil, refuseNilElement()
	}
	var dimensions []Dimension
	if len(m.GetDimensions()) > 0 {
		dimensions = make([]Dimension, len(m.GetDimensions()))
		for i, d := range m.GetDimensions() {
			dimensions[i] = Dimension{Key: d.GetKey(), Label: d.GetLabel()}
		}
	}
	var options []LogOption
	if len(m.GetOptions()) > 0 {
		options = make([]LogOption, len(m.GetOptions()))
		for i, o := range m.GetOptions() {
			options[i] = LogOption{Kind: LogOptionKindFromCode(int(o.GetKind())), Label: o.GetLabel()}
		}
	}
	return dimensions, options, nil
}

func appliesFromProto(m *signalspb.Applies) (Applies, *Error) {
	if len(m.GetTargets()) > MaxTargets {
		return Applies{}, refuseCount("targets")
	}
	if holdsNil(m.GetTargets()) {
		return Applies{}, refuseNilElement()
	}
	out := Applies{Connection: m.GetConnection()}
	if len(m.GetTargets()) > 0 {
		out.Targets = make([]Target, len(m.GetTargets()))
		for i, t := range m.GetTargets() {
			out.Targets[i] = Target{Provider: t.GetProvider(), Type: t.GetType()}
		}
	}
	return out, nil
}

// recipeFromProto returns the recipe of a message, and nil for a descriptor that has none.
func recipeFromProto(m *signalspb.Recipe) (*Recipe, *Error) {
	if m == nil {
		return nil, nil
	}
	if len(m.GetParams()) > MaxRecipeParams {
		return nil, refuseCount("params")
	}
	if holdsNil(m.GetParams()) {
		return nil, refuseNilElement()
	}
	out := &Recipe{ID: m.GetId(), Evaluator: m.GetEvaluator(), Expression: m.GetExpression(), Unit: unit.ID(m.GetUnit())}
	if len(m.GetParams()) > 0 {
		out.Params = make([]RecipeParam, len(m.GetParams()))
		for i, p := range m.GetParams() {
			out.Params[i] = RecipeParam{Name: p.GetName(), Value: p.GetValue()}
		}
	}
	return out, nil
}
