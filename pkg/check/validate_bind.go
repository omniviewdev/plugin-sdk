package check

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/omniviewdev/plugin-sdk/pkg/action"
	"github.com/omniviewdev/plugin-sdk/pkg/severity"
)

// params checks the params of the check, by name.
func (x *checker) params() {
	for _, name := range slices.Sorted(maps.Keys(x.c.Params)) {
		switch {
		case !isIdentifier(name):
			x.fail("params.*", "a param is read as params.name, so its name is "+sentenceIdentifier)
			continue
		case len(name) > MaxNameBytes:
			x.advise("params.*", fmt.Sprintf("the name of a param is at most %d bytes", MaxNameBytes))
		}
		x.param(name, x.c.Params[name])
	}
}

// param checks the schema of a param and its default, as one reader of the schema dialect reads them.
func (x *checker) param(name string, p Param) {
	if p.Schema.Type == "" {
		x.fail("params.*.schema", "a param has a schema with a type")
		return
	}
	closed := false
	validator, err := action.CompileSchema(action.Schema{
		Properties:           map[string]action.SchemaProperty{name: p.Schema},
		Required:             nil,
		Description:          "",
		AdditionalProperties: &closed,
	})
	if err != nil {
		x.fail("params.*.schema", "the schema of a param is not valid in the schema dialect of actions")
		return
	}
	// Only after the schema compiled: one that holds itself has no end to walk.
	if p.Schema.HasFormHints() || p.Schema.HasFormPaths() {
		x.fail("params.*.schema",
			"the schema of a param has no title or default, and no path: the default of the param is the one")
		return
	}
	if len(p.Default) == 0 {
		return
	}
	if len(p.Default) > MaxParamDefaultBytes {
		x.advise("params.*.default", fmt.Sprintf("the default of a param is at most %d bytes", MaxParamDefaultBytes))
	}
	if len(p.Default) > MaxPackBytes {
		// No pack file holds a default of this size: DecodePack refuses the file first. The size is not copied.
		return
	}
	wrapped := make([]byte, 0, len(p.Default)+len(name)+len(`{"":}`))
	wrapped = append(wrapped, `{"`...)
	wrapped = append(wrapped, name...)
	wrapped = append(wrapped, `":`...)
	wrapped = append(wrapped, p.Default...)
	wrapped = append(wrapped, '}')
	if !json.Valid(p.Default) || validator.ValidateJSON(wrapped) != nil {
		x.fail("params.*.default", "the default of a param must satisfy its schema")
	}
}

// reservedBinding reports whether name is a name that no binding may have: a variable that every expression of the
// check has, or the variable of each.
func (x *checker) reservedBinding(name string) bool {
	return reservedVariable(name) || (x.c.Each != nil && name == x.c.Each.As)
}

// bindings checks the bindings of the check, by name.
func (x *checker) bindings() {
	if len(x.c.Bind) > MaxBindings {
		x.fail("bind", fmt.Sprintf("a check has at most %d bindings", MaxBindings))
	}
	histories := 0
	for _, name := range slices.Sorted(maps.Keys(x.c.Bind)) {
		x.bindingName(name)
		binding := x.c.Bind[name]
		kind, ok := binding.Kind()
		if !ok {
			x.fail("bind.*", errBindingKind.Error())
			continue
		}
		if kind == KindHistory {
			if histories++; histories > 1 {
				x.fail("bind.*.history", "a check has one history binding: the engine reads history once for a check")
			}
		}
		x.declaration(name, kind, binding)
	}
}

// bindingName checks the name of a binding, which an expression reads as a variable.
func (x *checker) bindingName(name string) {
	switch {
	case !isIdentifier(name):
		x.fail("bind.*", "the name of a binding is "+sentenceIdentifier)
	case len(name) > MaxNameBytes:
		x.fail("bind.*", fmt.Sprintf("the name of a binding is at most %d bytes", MaxNameBytes))
	case x.reservedBinding(name):
		x.fail("bind.*",
			"the name of a binding is a plain name other than self, params, now, evidence and the variable of each")
	case celWord(name):
		x.fail("bind.*", "the name of a binding is not a word that CEL keeps")
	}
}

// declaration checks the declaration of one binding, whose kind has been read.
func (x *checker) declaration(name string, kind Kind, b Binding) {
	where := "bind.*." + string(kind)
	switch kind {
	case KindRelated:
		x.related(where, b.Related)
	case KindHistory:
		x.history(where, b.History)
	case KindMetric:
		x.metric(where, b.Metric)
	case KindEvents:
		x.events(where, b.Events)
	case KindFindings:
		x.findings(name, where, b.Findings)
	case KindDetector:
		if len(b.Detector.Name) > MaxNameBytes || !isName(b.Detector.Name) {
			x.fail(where+".name", "the name of a detector is "+sentenceNameForm+", at most 64 bytes")
		}
	}
}

func (x *checker) related(where string, r *Related) {
	if len(r.Follow) < 1 || len(r.Follow) > MaxRelatedHops {
		x.fail(where+".follow", fmt.Sprintf("a related binding follows 1 to %d hops", MaxRelatedHops))
	}
	for i, hop := range r.Follow[:min(len(r.Follow), MaxRelatedHops)] {
		at := fmt.Sprintf("%s.follow[%d]", where, i)
		if problem := textProblem("a relationship type", hop.Rel, 1, MaxNameBytes, textToken); problem != "" {
			x.fail(at+".rel", problem)
		}
		if !hop.Dir.Valid() {
			x.fail(at+".dir", "the direction of a hop is in or out")
		}
		if hop.Type != "" {
			if problem := textProblem("the type of a hop", hop.Type, 1, MaxTypeBytes, textToken); problem != "" {
				x.fail(at+".type", problem)
			}
		}
	}
	if r.Max < 0 || r.Max > MaxRelatedNodes {
		x.fail(where+".max", fmt.Sprintf("a related binding asks for at most %d nodes", MaxRelatedNodes))
	}
}

// reference checks that of is self, or the name of a related binding of the check.
func (x *checker) reference(field, of string) {
	if of != selfName && x.kinds[of] != KindRelated {
		x.fail(field, "a binding reads self or a related binding of the check")
	}
}

func (x *checker) history(where string, h *History) {
	x.reference(where+".of", h.Of)
	if problem := textProblem("the field of a history binding", h.Field, 1, MaxPathBytes, textLine); problem != "" {
		x.fail(where+".field", "the field of a history binding is a path of the body of the object, of 1 to 256 bytes")
	}
	x.window(where+".window", h.Window, "24h", 0)
	if !h.Kind.Valid() {
		x.fail(where+".kind", "the kind of a history binding is changes, count or versions")
	}
}

func (x *checker) metric(where string, m *Metric) {
	if len(m.Signal) > MaxPathBytes || !isSignal(m.Signal) {
		x.fail(where+".signal",
			"the name of a signal is words of lower case letters, digits, underscores and hyphens that dots separate")
	}
	if m.Aggregate != "" && !m.Aggregate.Valid() {
		x.fail(where+".aggregate", "an aggregate is current, last, min, max, avg or rate")
		return
	}
	switch {
	case m.Aggregate == "" || m.Aggregate == AggregateCurrent:
		if m.Window != "" {
			x.fail(where+".window", "the current value has no window")
		}
	case m.Window == "":
		x.fail(where+".window", "an aggregate over time needs a window")
	default:
		x.window(where+".window", m.Window, "15m", MaxWindow)
	}
}

func (x *checker) events(where string, e *Events) {
	x.filter(where+".reasons", "a reason", e.Reasons)
	x.severities(where+".severities", e.Severities)
	x.window(where+".window", e.Window, "15m", MaxWindow)
}

func (x *checker) findings(name, where string, f *FindingsBinding) {
	x.reference(where+".of", f.Of)
	if len(f.Classes) > MaxFilterItems {
		x.fail(where+".classes", fmt.Sprintf("a binding filters by at most %d classes", MaxFilterItems))
	}
	for _, class := range f.Classes[:min(len(f.Classes), MaxFilterItems)] {
		if len(class) > MaxClassBytes || !isClassPattern(class) {
			x.fail(where+".classes", "a class of a filter is a class, or a prefix that ends in .*")
			break
		}
	}
	if len(f.Checks) > MaxFilterItems {
		x.fail(where+".checks", fmt.Sprintf("a binding filters by at most %d checks", MaxFilterItems))
	}
	for _, id := range f.Checks[:min(len(f.Checks), MaxFilterItems)] {
		if !wellFormedID(id) {
			x.fail(where+".checks", "a check of a filter is the id of a check, <owner>/<name>")
			break
		}
	}
	x.severities(where+".severities", f.Severities)
	if x.v.set.leveled[levelKey{at: x.at, binding: name}] {
		x.fail(where,
			"a findings binding reads the findings of a check that reads findings, and findings are read one level deep")
	}
}

// filter checks a list of words that a binding filters by.
func (x *checker) filter(field, noun string, words []string) {
	if len(words) > MaxFilterItems {
		x.fail(field, fmt.Sprintf("a binding filters by at most %d words", MaxFilterItems))
	}
	for _, word := range words[:min(len(words), MaxFilterItems)] {
		if problem := textProblem(noun, word, 1, MaxNameBytes, textToken); problem != "" {
			x.fail(field, problem)
			return
		}
	}
}

// severities checks a list of severities that a binding filters by.
func (x *checker) severities(field string, steps []severity.Severity) {
	if len(steps) > MaxFilterItems {
		x.fail(field, fmt.Sprintf("a binding filters by at most %d severities", MaxFilterItems))
	}
	for _, step := range steps[:min(len(steps), MaxFilterItems)] {
		if !slices.Contains(severity.All(), step) {
			x.fail(field, "a severity of a filter is a step of the severity scale")
			return
		}
	}
}

// windowParamPrefix starts the window of a binding that a param of the check holds.
const windowParamPrefix = "params."

// window checks the window of a binding: a positive duration, or params.<name> for a param of the check that is a
// string whose default is one. limit is the longest window, or zero for no limit.
func (x *checker) window(field, text, example string, limit time.Duration) {
	if name, isParam := strings.CutPrefix(text, windowParamPrefix); isParam {
		p, found := x.c.Params[name]
		if !found || p.Schema.Type != action.SchemaString {
			x.fail(field, "a window that is params.<name> names a param of the check that is a string")
			return
		}
		d, ok := paramDuration(p)
		x.windowLength(field, d, ok, "the param of a window has a default that is a duration", limit)
		return
	}
	d, err := time.ParseDuration(text)
	x.windowLength(field, d, err == nil,
		"a window is a duration such as "+example+", or params.<name> for a param of the check", limit)
}

// windowLength checks the length of a window that has been read, and reports problem when it has not been read or is
// not positive.
func (x *checker) windowLength(field string, d time.Duration, read bool, problem string, limit time.Duration) {
	switch {
	case !read || d <= 0:
		x.fail(field, problem)
	case limit > 0 && d > limit:
		x.fail(field, "a window is at most "+limit.String())
	}
}

// paramDurationBytes is the most bytes that the default of a param that holds a window has.
const paramDurationBytes = 64

// paramDuration reads the default of a param as a duration. It reports false when the param has no default, or when
// the default is not a string that holds a duration.
func paramDuration(p Param) (time.Duration, bool) {
	if len(p.Default) == 0 || len(p.Default) > paramDurationBytes {
		return 0, false
	}
	var text string
	if err := json.Unmarshal(p.Default, &text); err != nil {
		return 0, false
	}
	d, err := time.ParseDuration(text)
	return d, err == nil
}
