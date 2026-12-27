package eval

import (
	"context"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/omniviewdev/plugin-sdk/pkg/celprofile"
	"github.com/omniviewdev/plugin-sdk/pkg/check"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

// The most that a history binding and an events binding give. A related binding gives at most its Max, which is
// check.MaxRelatedNodes when it is zero.
const (
	// MaxHistoryItems is the most changes or versions of a history binding.
	MaxHistoryItems = 1000
	// MaxEvents is the most events of an events binding.
	MaxEvents = 256
)

// BindingRequest is one binding that a check declares, as a BindingReader is asked for it.
type BindingRequest struct {
	// Check is the id of the check.
	Check string
	// Name is the name of the binding.
	Name string
	// Binding is the declaration. It is the check's own: a reader does not change it.
	Binding check.Binding
	// Window is the window of a history, metric or events binding, with a param read for its value. It is zero
	// for a binding with no window.
	Window time.Duration
	// Now is Request.Now.
	Now time.Time
}

// BindingValue is what a BindingReader gives for a binding: a Reason that it cannot be read, or the value in the
// one member of its kind. A list that is nil is empty.
type BindingValue struct {
	// Reason says why the binding cannot be read. The evaluation is then unknown for it.
	Reason check.Reason
	// Related is the value of a related binding.
	Related []check.RelatedNode
	// Changes, Count and Versions are the value of a history binding, by its kind.
	Changes  []check.HistoryChange
	Count    int
	Versions []check.HistoryVersion
	// Metric is the value of a metric binding. A nil Metric with no Reason is missing.
	Metric *check.MetricValue
	// Events is the value of an events binding.
	Events []check.EventValue
	// Findings is the value of a findings binding.
	Findings []check.FindingValue
	// Detector is the value of a detector binding: a bool, a number, a string or a map of these. A nil Detector
	// with no Reason is missing.
	Detector *resourcev2.Value
}

// BindingReader computes the bindings of one subject. An error says that the binding cannot be read now. A reader
// is called by one evaluation at a time, at most once for each binding that the check declares and that is not
// Read.LinkOnly, only where the verdict needs the bindings, and the value that it gives is not changed until
// Evaluate returns.
type BindingReader interface {
	Binding(ctx context.Context, subject *Subject, request BindingRequest) (BindingValue, error)
}

// declaredBinding is one binding of a compiled check.
type declaredBinding struct {
	name        string
	declaration check.Binding
	// window is the window as the pack writes it, empty for a binding that has none, and longest the most it
	// may be, or zero for no limit.
	window  string
	longest time.Duration
	// named says that an expression that judges a subject names the binding, and hidden that no expression can.
	named, hidden bool
	// linkOnly says that explains names the binding and nothing else uses it: see Read.LinkOnly.
	linkOnly bool
}

// declaredBindings returns the bindings of a check in the order of their names, which is the order in which
// they are read.
func declaredBindings(bind map[string]check.Binding) []declaredBinding {
	out := make([]declaredBinding, 0, len(bind))
	for _, name := range slices.Sorted(maps.Keys(bind)) {
		declared := declaredBinding{
			name: name, declaration: bind[name], window: "", longest: 0, named: false, hidden: false, linkOnly: false,
		}
		switch d := bind[name]; {
		case d.History != nil:
			declared.window = d.History.Window
		case d.Metric != nil:
			declared.window, declared.longest = d.Metric.Window, check.MaxWindow
		case d.Events != nil:
			declared.window, declared.longest = d.Events.Window, check.MaxWindow
		}
		out = append(out, declared)
	}
	return out
}

// windowOf reads the window of a binding. A window that a param holds is checked as Validate checks a default.
func windowOf(declared *declaredBinding, params map[string]any) (time.Duration, failure) {
	text := declared.window
	if text == "" {
		return 0, noFailure()
	}
	if name, isParam := strings.CutPrefix(text, "params."); isParam {
		value, ok := params[name]
		if !ok {
			return 0, missingBinding()
		}
		if text, ok = value.(string); !ok {
			return 0, invalidBinding()
		}
	}
	window, err := time.ParseDuration(text)
	switch {
	case err != nil || window <= 0:
		return 0, invalidBinding()
	case declared.longest > 0 && window > declared.longest:
		return 0, overBudget()
	}
	return window, noFailure()
}

// ofAnotherKind reports whether a value fills a member that is not the one of the kind of its binding, so that
// the value that was asked for would read as empty.
func ofAnotherKind(declaration check.Binding, given *BindingValue) bool {
	var history check.HistoryKind
	if declaration.History != nil {
		history = declaration.History.Kind
	}
	// An empty list of another kind is still the answer to another question.
	return (declaration.Related == nil && given.Related != nil) ||
		(history != check.HistoryChanges && given.Changes != nil) ||
		(history != check.HistoryCount && given.Count != 0) ||
		(history != check.HistoryVersions && given.Versions != nil) ||
		(declaration.Metric == nil && given.Metric != nil) ||
		(declaration.Events == nil && given.Events != nil) ||
		(declaration.Findings == nil && given.Findings != nil) ||
		(declaration.Detector == nil && given.Detector != nil)
}

// readBinding asks the reader of the subject for one binding and makes it available to CEL. The failure has no
// detail: the caller names the binding.
func (b *binding) readBinding(ctx context.Context, p *Program, declared *declaredBinding) failure {
	history := declared.declaration.History
	// The history of a field of the subject is a part of its body.
	if b.subject.Sensitive && history != nil && history.Of == selfVar {
		return failure{reason: check.ReasonForbidden, detail: ""}
	}
	params, _ := b.act.params.(map[string]any)
	window, fail := windowOf(declared, params)
	if fail.failed() {
		return fail
	}
	if b.subject.Bindings == nil {
		return failure{reason: check.ReasonUnavailable, detail: ""}
	}
	given, err := b.subject.Bindings.Binding(ctx, &b.subject, BindingRequest{
		Check: p.check.data.ID, Name: declared.name, Binding: declared.declaration, Window: window, Now: b.now,
	})
	switch {
	// What a reader gave as the context ended is dropped before it is converted.
	case ctx.Err() != nil, err != nil:
		return failure{reason: check.ReasonUnavailable, detail: ""}
	case given.Reason.Valid():
		return failure{reason: given.Reason, detail: ""}
	case given.Reason != "", ofAnotherKind(declared.declaration, &given):
		return invalidBinding()
	}
	value, fail := convertBinding(declared.declaration, &given)
	if fail.failed() {
		return fail
	}
	if err = resourcev2.ValidateValue(value); err != nil {
		return refusedValue(err)
	}
	converted, err := celprofile.AdaptCEL(orderedAdapter{memo: b.evalMemo}, value)
	if err != nil {
		return invalidBinding()
	}
	if !declared.hidden {
		b.act.bound[declared.name] = converted
	}
	return noFailure()
}
