package signalstest

import (
	"github.com/omniviewdev/plugin-sdk/pkg/signals"
)

// Fixtures says what the source of a provider holds, so that the kit can tell a right answer from a wrong one. The
// provider is wired to a source that holds what the fixtures say, and the kit asks for it and compares. Nothing in the
// fixtures reaches the provider but through its own calls, and the kit never reads the provider's source.
type Fixtures struct {
	// Connection is the connection that the provider is described and asked for. It is not empty.
	Connection string
	// Subjects are the subjects that every read asks about, at least one. A signal that applies to none of them is
	// not read.
	Subjects []signals.QuerySubject
	// At is the instant of the current reads, in microseconds. It is not the time of any value of the source: a
	// provider that stamps a value with the instant of the call stamps it with this one.
	At int64
	// Window is the window of the reads of series, with a step, and holds every point of Series.
	Window signals.Window
	// Numbers are the current values that the source holds. A pair of a signal and a subject that is not here is only
	// held to be answered.
	Numbers []Number
	// Series are the points that the source holds of a series. A series that is not here is only held to be answered.
	Series []SeriesPoints
	// Hold makes the source of the provider wait, and returns what lets it go: a call to the provider that reads the
	// source then does not return until the release, unless the call's context ends first. It is how the kit holds a
	// provider past a deadline, in a bubble of testing/synctest, with no sleep. It is required.
	Hold func() (release func())
	// Stream says how to drive a live session of logs. It is required for a provider that is a signals.Streamer, and
	// it is held to be set for one whose catalog says that a signal streams.
	Stream *Stream
	// Events says how to drive a live session of events. It is held to be set for a provider whose catalog says that an
	// events signal streams.
	Events *Events
	// Configure says what to save in the provider's settings. It is required for a provider that is a
	// signals.Configurer, and held to be nil for one that is not.
	Configure *Configuration
	// Evaluation says how to drive a provider that evaluates the recipes of others. It is required for one whose
	// catalog lists an evaluator, and held to be nil for one whose catalog lists none.
	Evaluation *Evaluation
}

// Evaluation drives the checks of an evaluator: the kit asks it for the recipe of the subjects of the fixtures, has its
// source hold series of them, and compares the query that the source was sent and the values that come back.
type Evaluation struct {
	// Recipe is a recipe that an evaluator of the catalog evaluates, with its unit. The subjects of the fixtures hold
	// what it takes of them.
	Recipe signals.Recipe
	// Give makes the source of the provider answer every query from now on with these series, and forget the queries
	// that it was sent.
	Give func(series []EvaluatedSeries)
	// Sent returns the queries that the source was sent since Give.
	Sent func() []string
}

// EvaluatedSeries is one series that the source of an evaluator answers with: its labels, sorted by key, and the value
// of its one sample. It is that of a vector for a current read, and of a matrix for a range, where At is on the grid.
type EvaluatedSeries struct {
	Labels []signals.Label
	Value  float64
	// At is when the sample is, in microseconds.
	At int64
}

// Configuration drives the checks of a provider's settings. The provider's source of settings starts with none of
// this datasource, and the kit saves it, reads it back and removes it.
type Configuration struct {
	// Datasource is a datasource that the provider's form accepts, with a name and no id: the kit makes the id. It
	// names the credential slot that it uses, when it uses one.
	Datasource signals.Datasource
	// CredentialSlots are the names of the slots that the plugin declares to the credential service.
	CredentialSlots []string
	// CredentialUses returns how many requests the source of the provider has received with a credential, of any slot.
	// It is required when the form has a slot.
	CredentialUses func() int
	// Discover is a discovery that the source answers, and Preview a preview. The kit names the saved datasource in
	// them. Either may be nil, and is then not checked.
	Discover *signals.DiscoverRequest
	Preview  *signals.PreviewRequest
}

// Number is the current value of one signal for one subject as the source holds it.
type Number struct {
	// Signal is the id of the signal, which the provider describes.
	Signal string
	// Subject is the index in Fixtures.Subjects.
	Subject int
	// Value is the value, when Gap is false.
	Value float64
	// Gap says that the source has no value for the subject: the answer is a status, and never a zero.
	Gap bool
	// ObservedAt is when the source measured the value, in microseconds. It is not Fixtures.At, and it is not zero
	// unless the source has no time.
	ObservedAt int64
}

// SeriesPoints is the points of one series that the source holds for one subject.
type SeriesPoints struct {
	// Signal is the id of the signal, which the provider describes.
	Signal string
	// Subject is the index in Fixtures.Subjects.
	Subject int
	// Points are the points of the window, which Fixtures.Window holds, in time order.
	Points []Point
	// ObservedAt is when the source measured the series, which is not Fixtures.At. Zero says that the series has none.
	ObservedAt int64
}

// Point is one point of a series: a value, or a gap that the source has at the instant.
type Point struct {
	// At is the instant, in microseconds.
	At int64
	// Value is the value, when Gap is false.
	Value float64
	// Gap says that the source has no value at At. The answer has no point there, or a null, and never a zero.
	Gap bool
}

// Stream says how to drive a provider's live session of logs.
type Stream struct {
	// Request opens the session. It is valid, and it names the signal that the provider streams.
	Request signals.OpenRequest
	// Source is the source that the provider's session reads.
	Source LogSource
}

// Events says how to drive a provider's live session of events.
type Events struct {
	// Request opens the session. It is valid, names the events signal that the provider streams, and has a Since.
	Request signals.OpenRequest
	// Source is the source that the provider's session reads.
	Source EventSource
}

// EventSource is the in-memory source of a provider's live session of events, which the kit writes to.
type EventSource interface {
	// Reset makes the source hold no event. The kit calls it before its check.
	Reset()
	// Add writes an event with the message that happened at the instant, in microseconds.
	Add(message string, at int64)
}

// problems returns what is wrong with the fixtures, in the words of the kit, or nothing. The kit checks nothing of a
// provider against fixtures that it cannot use.
func (f *Fixtures) problems() []string {
	var out []string
	add := func(problem string) { out = append(out, problem) }
	if f.Connection == "" {
		add("the connection is empty")
	}
	if len(f.Subjects) == 0 {
		add("there is no subject")
	}
	if f.Hold == nil {
		add("Hold is not set, so the kit cannot hold the source past a deadline")
	}
	if w := f.Window; len(f.Series) > 0 || w != (signals.Window{}) {
		if w.Step <= 0 || w.From > w.To {
			add("the window of the series has no step above zero, or ends before it starts")
		} else if err := f.request([]string{"signalstest.fixtures"}, signals.ReadWindow{Range: &w}).Validate(); err != nil {
			add("a read of the window is not a valid request: " + err.Error())
		}
	}
	return append(out, f.sourceProblems()...)
}

// sourceProblems returns what is wrong with what the fixtures say that the source holds.
func (f *Fixtures) sourceProblems() []string {
	var out []string
	if c := f.Configure; c != nil {
		saved := f.kitDatasource()
		save := f.configureRequest(func(r *signals.ConfigureRequest) { r.Save = &saved })
		if err := save.Validate(); err != nil || c.Datasource.ID != "" {
			out = append(out, "the datasource of Configure is not one that can be saved: it has a name and no id")
		}
	}
	for _, n := range f.Numbers {
		switch {
		case n.Subject < 0 || n.Subject >= len(f.Subjects):
			out = append(out, "a number is for a subject that is not in Subjects")
		case n.ObservedAt == f.At && !n.Gap:
			out = append(out, "a number is observed at the instant of the call, which is At: the kit could not tell them apart")
		}
	}
	for _, s := range f.Series {
		switch {
		case s.Subject < 0 || s.Subject >= len(f.Subjects):
			out = append(out, "a series is for a subject that is not in Subjects")
		case s.ObservedAt == f.At:
			out = append(out, "a series is observed at the instant of the call, which is At: the kit could not tell them apart")
		}
	}
	if f.Stream != nil {
		if f.Stream.Source == nil {
			out = append(out, "the stream has no Source")
		}
		if err := f.Stream.Request.Validate(); err != nil {
			out = append(out, "the request that opens the session is not valid: "+err.Error())
		}
	}
	if f.Events != nil {
		if f.Events.Source == nil {
			out = append(out, "the events have no Source")
		}
		if err := f.Events.Request.Validate(); err != nil {
			out = append(out, "the request that opens the session of events is not valid: "+err.Error())
		}
		if f.Events.Request.Since == 0 {
			out = append(out, "the request that opens the session of events has no Since")
		}
	}
	return out
}

// LogSource is the in-memory source of a provider's live session of logs, which the kit writes to. A session reads it
// from its start, and at its end a session of the provider ends.
type LogSource interface {
	// Reset makes the source empty and not ended. The kit calls it before each of its checks.
	Reset()
	// Feed writes a line to the source. It is a text of one line, with no line break.
	Feed(line string)
	// End ends the source, as the end of a log's stream does.
	End()
	// Consumed returns the bytes of the fed lines that the provider has read since Reset.
	Consumed() int
	// Readers returns how many reads of the source the provider has open: a reader that it has not closed.
	Readers() int
}
