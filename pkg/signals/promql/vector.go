package promql

import (
	"github.com/omniviewdev/plugin-sdk/pkg/signals"
)

const histogramSentence = "the answer holds a native histogram, which is not a number"

// vectorRow is what the answer says of one subject: how many series map to it, and the sample of the first.
type vectorRow struct {
	count  int
	sample sample
}

// vectorSeries reads a series of a vector, and counts it for its subject.
func (d *decoder) vectorSeries() bool {
	d.labels = d.labels[:0]
	d.refused, d.repaired = false, false
	var found sample
	var metric, value bool
	ok := d.scan.members(func(key []byte, escaped bool) bool {
		if escaped {
			return d.scan.skip(0)
		}
		switch string(key) {
		case "metric":
			return d.once(&metric) && d.metric()
		case "value":
			if !d.once(&value) {
				return false
			}
			var ok bool
			found, ok = d.scan.sample()
			return ok
		case "histogram":
			return d.refuse(InvalidResult, histogramSentence)
		default:
			return d.scan.skip(0)
		}
	})
	if !ok || !value {
		return false
	}
	if d.refused {
		d.cuts.add(signals.CauseBytes)
		return true
	}
	subject, ours, ok := d.subjectOf()
	if !ok {
		return false
	}
	if ours {
		if d.repaired {
			d.cuts.add(signals.CauseUTF8)
		}
		row := &d.vector[subject]
		if row.count == 0 {
			row.sample = found
		}
		row.count++
	}
	return true
}

// assembleVector makes the numeric frame of a vector: a row for each subject of the request, in its order.
func (d *decoder) assembleVector() ([]signals.Frame, *Error) {
	r := d.request
	b := signals.NewNumeric(signals.NumericSpec{
		Source: r.Source, Stream: nil, Rows: len(r.Subjects), Signal: r.Signal, Display: r.Display, Unit: r.Unit,
		IdentityScope: r.IdentityScope,
	})
	oldest := d.read.at - d.read.maxAge
	for i := range r.Subjects {
		n, err := b.AddSubject(r.Subjects[i].PluginID, r.Subjects[i].Subject)
		if err != nil {
			return nil, builderRefusal(err)
		}
		row := &d.vector[i]
		switch s := row.sample; {
		case row.count == 0:
			b.NoValue(n, signals.StatusMissing, 0)
		case row.count > 1:
			b.NoValue(n, signals.StatusAmbiguous, 0)
		case s.gap || (d.read.maxAge > 0 && s.t < oldest):
			b.NoValue(n, signals.StatusMissing, s.t)
		default:
			b.Value(n, s.v, s.t)
		}
	}
	frame, err := b.Frame()
	if err != nil {
		return nil, builderRefusal(err)
	}
	addCauses(&frame, d.cuts.list()...)
	return []signals.Frame{frame}, nil
}

// builderRefusal is the refusal of a builder. Everything that the answer holds is made fit before a builder sees it, so
// what a builder refuses is what the request names: a signal, a unit or a subject that a frame cannot hold.
func builderRefusal(err error) *Error {
	return &Error{Kind: InvalidRequest, Detail: "a frame cannot be made of what the request names", Err: err}
}
