package promql

import (
	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	"github.com/omniviewdev/plugin-sdk/pkg/signals/unit"
)

// Request says what the answer that Decode reads was asked for. The decoder never builds a query and never sees a
// URL, so nothing of a request is formatted into a command: it takes the answer's body, and what the provider needs to
// turn it into frames.
type Request struct {
	// Source says where the data came from. It is the source of every frame.
	Source signals.Source
	// Signal is the id of the signal, which is the name of the value field of its frames.
	Signal string
	// Display is the name of the signal for people. It is optional.
	Display string
	// Unit is the unit of the values. The zero value is unit.None.
	Unit unit.ID
	// IdentityScope says what the source matched the subjects by. It is optional.
	IdentityScope signals.IdentityScope
	// Window says what was read. It holds exactly one of Current and Range, which is how the provider's
	// QueryRequest holds it. A current read is answered by a vector, and a range by a matrix. A read of rows is not
	// a read of this package.
	Window signals.ReadWindow
	// Subjects are the subjects of the query, from one to signals.MaxSubjects. A frame names them by what is here, so
	// the answer is matched to what the query asked and to nothing else.
	Subjects []signals.QuerySubject
	// Match maps the labels of a series to the index of its subject in Subjects, or says that the series is not
	// any of the query's, and it is left out. The labels are sorted by key, and Match must not keep or change them.
	Match func(labels []signals.Label) (subject int, ok bool)
}

// read is what a Request's window comes to.
type read struct {
	// vector is true for a current read.
	vector bool
	// at and maxAge are the instant of a current read, and how far before it a sample may be, in microseconds.
	at     int64
	maxAge int64
	// from, to and step are a range read. A step of zero reads the source's own points, and a step above zero is a grid
	// of slots points.
	from, to, step int64
	slots          int
}

// plan checks the request and says what its window comes to.
func (r *Request) plan() (read, *Error) {
	var p read
	switch {
	case r.Match == nil:
		return p, refuse(InvalidRequest, "the request has no function that maps a series to a subject")
	case len(r.Subjects) == 0 || len(r.Subjects) > signals.MaxSubjects:
		return p, refuse(InvalidRequest, "the request has no subject or more than the cap allows")
	}
	current, window := r.Window.Current, r.Window.Range
	switch {
	case r.Window.Rows != nil || (current == nil) == (window == nil):
		return p, refuse(InvalidRequest, "the window of the request is not exactly one current read or one range")
	case current != nil:
		p.vector, p.at, p.maxAge = true, current.At, current.MaxSampleAge.Microseconds()
		return p, nil
	case window.From > window.To || window.Step < 0:
		return p, refuse(InvalidRequest, "the range of the request does not go forward")
	}
	p.from, p.to, p.step = window.From, window.To, window.Step
	if p.step > 0 {
		span := (p.to-p.from)/p.step + 1
		if span > signals.MaxPoints {
			return p, refuse(InvalidRequest, "the grid of the request holds more points than a series holds")
		}
		p.slots = int(span)
	}
	return p, nil
}
