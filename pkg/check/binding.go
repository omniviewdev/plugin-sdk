package check

import (
	"bytes"
	"encoding/json"
	"errors"

	"gopkg.in/yaml.v3"

	"github.com/omniviewdev/plugin-sdk/pkg/severity"
)

// Kind names a kind of binding. The set is closed, and a binding has exactly one kind.
type Kind string

const (
	// KindRelated reads the neighbours of the subject along named relationships.
	KindRelated Kind = "related"
	// KindHistory reads the changes, the count or the versions of one field of an object over a window.
	KindHistory Kind = "history"
	// KindMetric reads one signal of the subject: its current value, or an aggregate of it over a window.
	KindMetric Kind = "metric"
	// KindEvents reads the events about the subject over a window.
	KindEvents Kind = "events"
	// KindFindings reads the open findings on the subject or on the objects of a related binding.
	KindFindings Kind = "findings"
	// KindDetector reads the value that a plugin's detector gives for the subject.
	KindDetector Kind = "detector"
)

// Kinds returns the six kinds of binding in a stable order, the order they are declared in. Every call returns a new
// slice, which the caller may change.
func Kinds() []Kind {
	return []Kind{KindRelated, KindHistory, KindMetric, KindEvents, KindFindings, KindDetector}
}

// Valid reports whether k is one of the six kinds. The zero value is not.
func (k Kind) Valid() bool {
	switch k {
	case KindRelated, KindHistory, KindMetric, KindEvents, KindFindings, KindDetector:
		return true
	default:
		return false
	}
}

// Binding is one named input of a check beyond the facts and the body of its subject. Each binding is declarative: the
// engine that runs the check computes the value, within the limits of its kind, before any expression runs, and the
// expressions of the check read the value as a variable that has the name of the binding.
//
// A binding holds exactly one of its six declarations, and a pack that gives none, or two, is refused when it decodes.
// The shape of the value that each kind gives is in values.go.
type Binding struct {
	// Related reads neighbours of the subject.
	Related *Related `json:"related,omitempty" yaml:"related,omitempty"`
	// History reads the changes of a field.
	History *History `json:"history,omitempty" yaml:"history,omitempty"`
	// Metric reads one signal of the subject.
	Metric *Metric `json:"metric,omitempty" yaml:"metric,omitempty"`
	// Events reads the events about the subject.
	Events *Events `json:"events,omitempty" yaml:"events,omitempty"`
	// Findings reads open findings.
	Findings *FindingsBinding `json:"findings,omitempty" yaml:"findings,omitempty"`
	// Detector reads the value of a plugin's detector.
	Detector *Detector `json:"detector,omitempty" yaml:"detector,omitempty"`
}

// Kind returns the kind of b, and false when b declares none or more than one.
func (b Binding) Kind() (Kind, bool) {
	var kind Kind
	declared := 0
	for _, d := range []struct {
		kind Kind
		set  bool
	}{
		{KindRelated, b.Related != nil}, {KindHistory, b.History != nil}, {KindMetric, b.Metric != nil},
		{KindEvents, b.Events != nil}, {KindFindings, b.Findings != nil}, {KindDetector, b.Detector != nil},
	} {
		if d.set {
			kind = d.kind
			declared++
		}
	}
	return kind, declared == 1
}

// errBindingKind is the one refusal of a binding that is not of exactly one kind. It names no member of the file.
var errBindingKind = errors.New(
	"a binding declares exactly one of related, history, metric, events, findings, detector",
)

// UnmarshalYAML reads a binding from YAML and refuses one that writes no kind or more than one, and one whose only
// kind is null. It reads through the decoder that called it, so that a decoder that refuses unknown members refuses
// them inside a binding too.
func (b *Binding) UnmarshalYAML(unmarshal func(any) error) error {
	type plain Binding
	var shape nodeShape
	if err := unmarshal(&shape); err != nil {
		return err
	}
	var decoded plain
	if err := unmarshal(&decoded); err != nil {
		return err
	}
	if _, ok := Binding(decoded).Kind(); !ok || shape.members != 1 {
		return &decodeError{line: shape.line, message: errBindingKind.Error()}
	}
	*b = Binding(decoded)
	return nil
}

// nodeShape reads the line of the node that a decoder gives it and how many members it writes, and nothing else. A
// member that is written as null counts, though it declares nothing.
type nodeShape struct{ line, members int }

// UnmarshalYAML records the shape of node.
func (s *nodeShape) UnmarshalYAML(node *yaml.Node) error {
	s.line = node.Line
	if node.Kind == yaml.MappingNode {
		s.members = len(node.Content) / keyAndValue
	}
	return nil
}

// UnmarshalJSON reads a binding from JSON. Like UnmarshalYAML, it refuses a binding that writes no kind or more than
// one, one whose only kind is null, and a member that a binding does not have.
func (b *Binding) UnmarshalJSON(data []byte) error {
	type plain Binding
	var written map[string]json.RawMessage
	if err := json.Unmarshal(data, &written); err != nil {
		return err
	}
	var decoded plain
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&decoded); err != nil {
		return err
	}
	if _, ok := Binding(decoded).Kind(); !ok || len(written) != 1 {
		return errBindingKind
	}
	*b = Binding(decoded)
	return nil
}

// Direction is the side of an edge that a related binding follows.
type Direction string

const (
	// DirectionOut follows the edges that start at the subject, or at the object that the previous hop reached.
	DirectionOut Direction = "out"
	// DirectionIn follows the edges that end there.
	DirectionIn Direction = "in"
)

// Valid reports whether d is one of the two directions. The zero value is not.
func (d Direction) Valid() bool { return d == DirectionOut || d == DirectionIn }

// Related declares the neighbours of the subject that a check reads, from the graph's neighbourhood read: the hops to
// follow and the most nodes to take.
type Related struct {
	// Follow lists the hops, in order. A hop starts at the objects that the one before it reached, and the first starts at
	// the subject.
	Follow []Hop `json:"follow" yaml:"follow"`
	// Max is the most nodes the binding gives. It is the engine's cap when zero.
	Max int `json:"max,omitempty" yaml:"max,omitempty"`
}

// Hop is one step along one kind of relationship.
type Hop struct {
	// Rel is the relationship type, such as owns or runs_on.
	Rel string `json:"rel" yaml:"rel"`
	// Dir is the side of the edge to follow.
	Dir Direction `json:"dir" yaml:"dir"`
	// Type is the type of the objects that the hop reaches, such as apps::v1::Deployment. It is any type when empty.
	Type string `json:"type,omitempty" yaml:"type,omitempty"`
}

// HistoryKind says what a history binding gives about the changes of a field.
type HistoryKind string

const (
	// HistoryChanges gives each change of the field: when, the value before and the value after.
	HistoryChanges HistoryKind = "changes"
	// HistoryCount gives how many times the field changed.
	HistoryCount HistoryKind = "count"
	// HistoryVersions gives each value the field had: when it took the value, and the value.
	HistoryVersions HistoryKind = "versions"
)

// Valid reports whether k is one of the three kinds of history. The zero value is not.
func (k HistoryKind) Valid() bool {
	return k == HistoryChanges || k == HistoryCount || k == HistoryVersions
}

// History declares the changes of one field of one object over a window, from the graph's history. A check has at most
// one history binding, which Validate holds it to. Validate puts no cap on Window: the engine's budget of 1,000
// versions is enforced when the history is read, and a read that passes it is unknown with a reason.
type History struct {
	// Of is the object whose field is read: self, or the name of a related binding of the same check.
	Of string `json:"of" yaml:"of"`
	// Field is the path of the field in the body of the object, such as spec.replicas.
	Field string `json:"field" yaml:"field"`
	// Window is how far back to look: a duration such as 24h, or params.<name> for a param of the check.
	Window string `json:"window" yaml:"window"`
	// Kind says what the binding gives about the changes.
	Kind HistoryKind `json:"kind" yaml:"kind"`
}

// Aggregate says how a metric binding reduces a signal.
type Aggregate string

const (
	// AggregateCurrent is the value of the signal now, the one that no window applies to.
	AggregateCurrent Aggregate = "current"
	// AggregateLast is the last value in the window.
	AggregateLast Aggregate = "last"
	// AggregateMin is the smallest value in the window.
	AggregateMin Aggregate = "min"
	// AggregateMax is the largest value in the window.
	AggregateMax Aggregate = "max"
	// AggregateAvg is the mean of the values in the window.
	AggregateAvg Aggregate = "avg"
	// AggregateRate is the rate of change of the signal in the window.
	AggregateRate Aggregate = "rate"
)

// Aggregates returns the six aggregates in a stable order, the order they are declared in. Every call returns a new
// slice, which the caller may change.
func Aggregates() []Aggregate {
	return []Aggregate{
		AggregateCurrent, AggregateLast, AggregateMin, AggregateMax, AggregateAvg, AggregateRate,
	}
}

// Valid reports whether a is one of the six aggregates. The zero value is not.
func (a Aggregate) Valid() bool {
	switch a {
	case AggregateCurrent, AggregateLast, AggregateMin, AggregateMax, AggregateAvg, AggregateRate:
		return true
	default:
		return false
	}
}

// Metric declares one signal of the subject, from the signals hub.
type Metric struct {
	// Signal is the name of the signal.
	Signal string `json:"signal" yaml:"signal"`
	// Aggregate says how the signal is reduced. It is current when empty.
	Aggregate Aggregate `json:"aggregate,omitempty" yaml:"aggregate,omitempty"`
	// Window is how far back to look: a duration such as 15m, or params.<name> for a param of the check. It is empty for
	// the current value.
	Window string `json:"window,omitempty" yaml:"window,omitempty"`
}

// Events declares the events about the subject over a window, from the signals hub.
type Events struct {
	// Reasons keeps the events with one of these reasons. Every reason when empty.
	Reasons []string `json:"reasons,omitempty" yaml:"reasons,omitempty"`
	// Severities keeps the events with one of these severities. Every severity when empty.
	Severities []severity.Severity `json:"severities,omitempty" yaml:"severities,omitempty"`
	// Window is how far back to look: a duration such as 15m, or params.<name> for a param of the check.
	Window string `json:"window" yaml:"window"`
}

// FindingsBinding declares the open findings that a check reads, to state a combined risk or a cause in its own words.
type FindingsBinding struct {
	// Of is where the findings are: self, or the name of a related binding of the same check.
	Of string `json:"of" yaml:"of"`
	// Classes keeps the findings of these classes. A class ending in .* is a prefix. Every class when empty.
	Classes []string `json:"classes,omitempty" yaml:"classes,omitempty"`
	// Checks keeps the findings of these checks. Every check when empty.
	Checks []string `json:"checks,omitempty" yaml:"checks,omitempty"`
	// Severities keeps the findings with one of these severities. Every severity when empty.
	Severities []severity.Severity `json:"severities,omitempty" yaml:"severities,omitempty"`
}

// Detector declares the value that a detector of the plugin gives for the subject, for logic that CEL cannot express.
type Detector struct {
	// Name is the name of the detector.
	Name string `json:"name" yaml:"name"`
}
