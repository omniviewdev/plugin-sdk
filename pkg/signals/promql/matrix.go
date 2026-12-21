package promql

import (
	"cmp"
	"math"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
)

// bytesPerSample is about what a sample takes in a body, and the guess of the room of the scratch that reads it.
const bytesPerSample = 20

// causeSet is a set of the causes of a truncation.
type causeSet uint8

func (s *causeSet) add(c signals.Cause) { *s |= 1 << (c.Code() - 1) }

// list returns the causes of the set, in code order.
func (s causeSet) list() []signals.Cause {
	var out []signals.Cause
	for _, c := range signals.Causes() {
		if s&(1<<(c.Code()-1)) != 0 {
			out = append(out, c)
		}
	}
	return out
}

// record is a series of the answer that maps to a subject and is among its first by sorted labels: what the series is,
// and where it is in the body. It holds no sample. The samples of the series that become a frame are read again from
// the body, one series at a time, when the frames are made.
type record struct {
	labels []signals.Label
	// start is where the series is in the body.
	start int
	// rows is what the frame of the series holds, and capped is whether the series has more samples than a frame holds.
	rows   int
	capped bool
	// repaired is whether a text of its labels was not UTF-8.
	repaired bool
}

// matrixState is what the decoder holds of a matrix while it reads it. It is read in two passes. The first holds, for
// each subject, the records of its first signals.MaxSeriesPerSubject series by sorted labels, and counts the series
// that match the subject, and it holds no sample: a series is read once, to see its labels and its samples, and let
// go. What is kept then does not depend on the order that the series come in. The second pass gives out the budget on
// rows, in the order of the subjects and labels, and reads the samples of the series that fit it, one series at a time.
type matrixState struct {
	// matched is the number of series that match each subject, whether they are kept or not.
	matched []int
	// recs are the records of each subject in the order of their labels.
	recs [][]record

	// times and values are the samples of the series that is read, at most signals.MaxPoints of them, and the first
	// pass holds none. count is the samples that the series has, last is the slot or the time of the last, and capped
	// is whether it has more than a frame holds. collect is whether the samples are kept.
	times   []int64
	values  []float64
	count   int
	last    int64
	capped  bool
	collect bool

	// retained and peakSeries count the records that are held, and the most that were, as one is added and before the
	// one that it displaces is let go. The bound is tested with them.
	retained   int
	peakSeries int
}

func (m *matrixState) init(d *decoder) {
	subjects := len(d.request.Subjects)
	m.matched = make([]int, subjects)
	m.recs = make([][]record, subjects)
	room := min(len(d.scan.b)/bytesPerSample, signals.MaxPoints)
	m.times = make([]int64, 0, room)
	m.values = make([]float64, 0, room)
	m.reset()
}

// reset makes room for the next series.
func (m *matrixState) reset() {
	m.times, m.values = m.times[:0], m.values[:0]
	m.count, m.last, m.capped = 0, math.MinInt64, false
}

// once marks a member of a series as read, and refuses the answer when it was read already.
func (d *decoder) once(read *bool) bool {
	if *read {
		return d.repeat("a series of the answer repeats a member")
	}
	*read = true
	return true
}

// matrixSeries reads a series of a matrix in the first pass, and keeps its record when it maps to a subject and is
// among the first of it.
func (d *decoder) matrixSeries() bool {
	m := &d.matrix
	start := d.scan.pos
	d.labels = d.labels[:0]
	d.refused, d.repaired = false, false
	m.reset()
	var metric, values bool
	ok := d.scan.members(func(key []byte, escaped bool) bool {
		if escaped {
			return d.scan.skip(0)
		}
		switch string(key) {
		case "metric":
			return d.once(&metric) && d.metric()
		case "values":
			return d.once(&values) && d.scan.elements(d.point)
		case "histograms":
			return d.refuse(InvalidResult, histogramSentence)
		default:
			return d.scan.skip(0)
		}
	})
	if !ok {
		return false
	}
	switch {
	case d.refused:
		d.cuts.add(signals.CauseBytes)
		return true
	case m.count == 0:
		// A series with no sample says nothing, and is no series.
		return true
	}
	subject, ours, ok := d.subjectOf()
	if !ok {
		return false
	}
	if ours {
		m.matched[subject]++
		m.offer(d, subject, start)
	}
	return true
}

// point reads a sample of the series. It checks it against the grid or the range of the read, counts it, and keeps it
// in the second pass if a frame holds it.
func (d *decoder) point() bool {
	s, ok := d.scan.sample()
	if !ok {
		return false
	}
	m := &d.matrix
	at := s.t
	if d.read.step > 0 {
		offset := s.t - d.read.from
		if offset < 0 || offset%d.read.step != 0 || offset/d.read.step >= int64(d.read.slots) {
			return d.refuse(InvalidResult, "a sample of the answer is not on the grid of the read")
		}
		at = offset / d.read.step
	} else if s.t < d.read.from || s.t > d.read.to {
		return d.refuse(InvalidResult, "a sample of the answer is outside the range of the read")
	}
	if at <= m.last {
		return d.refuse(InvalidResult, "the times of a series of the answer do not strictly ascend")
	}
	m.last = at
	m.count++
	if m.count > signals.MaxPoints {
		m.capped = true
		return true
	}
	if m.collect {
		value := s.v
		if s.gap {
			value = math.NaN()
		}
		m.times = append(m.times, at)
		m.values = append(m.values, value)
	}
	return true
}

// compareLabels orders two sets of labels, which are sorted by key, one label after the other.
func compareLabels(a, b []signals.Label) int {
	for i := 0; i < len(a) && i < len(b); i++ {
		if c := strings.Compare(a[i].Key, b[i].Key); c != 0 {
			return c
		}
		if c := strings.Compare(a[i].Value, b[i].Value); c != 0 {
			return c
		}
	}
	return cmp.Compare(len(a), len(b))
}

// offer keeps the record of the series that was read if it is among the first of its subject, and lets go of the one
// that it displaces.
func (m *matrixState) offer(d *decoder, subject, start int) {
	list := m.recs[subject]
	at := 0
	for at < len(list) && compareLabels(list[at].labels, d.labels) <= 0 {
		at++
	}
	if at >= signals.MaxSeriesPerSubject {
		return
	}
	rows := d.read.slots
	if d.read.step == 0 {
		rows = min(m.count, signals.MaxPoints)
	}
	m.recs[subject] = slices.Insert(list, at, record{
		labels: slices.Clone(d.labels), start: start, rows: rows, capped: m.capped, repaired: d.repaired,
	})
	m.retained++
	m.peakSeries = max(m.peakSeries, m.retained)
	if len(m.recs[subject]) > signals.MaxSeriesPerSubject {
		last := m.recs[subject]
		last[len(last)-1] = record{}
		m.recs[subject] = last[:len(last)-1]
		m.retained--
	}
}

// assembleMatrix makes the frames of a matrix in its second pass: a series frame for each series that is kept and that
// the budget on rows reaches, and a frame of the status missing when a subject has no series in the answer. The budget
// is given out in the order of the subjects and labels and stops at the first series that does not fit, so the frames
// are the first of them, whatever the order that the series came in. They hold at most signals.MaxResponseBytes between
// them, with the frame of the status, whose room is kept before the series are given theirs.
func (d *decoder) assembleMatrix() ([]signals.Frame, *Error) {
	m := &d.matrix
	m.collect = true
	var gone signals.Frame
	missing := slices.Contains(m.matched, 0)
	size, rows := 0, 0
	if missing {
		gone = signals.NoData(signals.KindSeries, signals.StatusMissing, missingSentence)
		size = gone.Size()
	}
	frames := make([]signals.Frame, 0, m.retained+1)
build:
	for subject := range m.recs {
		for i := range m.recs[subject] {
			rec := &m.recs[subject][i]
			if rows+rec.rows > signals.MaxPoints {
				d.cuts.add(signals.CauseRows)
				break build
			}
			if !d.reread(rec) {
				return nil, d.rereadRefusal()
			}
			frame, refused := d.seriesFrame(rec, subject)
			if refused != nil {
				return nil, refused
			}
			if size+frame.Size() > signals.MaxResponseBytes {
				d.cuts.add(signals.CauseBytes)
				break build
			}
			rows, size = rows+rec.rows, size+frame.Size()
			frames = append(frames, frame)
		}
	}
	if missing {
		frames = append(frames, gone)
	}
	// A cause is a word of the frame's truncation and is not counted by its size, so adding the causes of the whole
	// answer after the frames are measured keeps them within their budget.
	for i := range frames {
		addCauses(&frames[i], d.cuts.list()...)
	}
	return frames, nil
}

// reread reads the samples of a series that is kept, from where it is in the body.
func (d *decoder) reread(rec *record) bool {
	d.matrix.reset()
	d.scan.pos = rec.start
	return d.scan.members(func(key []byte, escaped bool) bool {
		if !escaped && string(key) == "values" {
			return d.scan.elements(d.point)
		}
		return d.scan.skip(0)
	})
}

// rereadRefusal is what a second read of a series that the first read says is whole refuses with. It cannot be, and is
// a body that changed under the decoder, which a slice of bytes does not.
func (d *decoder) rereadRefusal() *Error {
	if d.err != nil {
		return d.err
	}
	return malformed()
}

// missingSentence is what the frame of the status missing says.
const missingSentence = "the answer holds no series for a subject of the read"

// addCauses adds causes to the truncation of a frame.
func addCauses(f *signals.Frame, causes ...signals.Cause) {
	if len(causes) > 0 {
		f.Meta.Truncated = signals.Cut(slices.Concat(f.Meta.Truncated.Causes, causes)...)
	}
}

// seriesFrame makes the frame of a series that is kept from the samples that were read, with the causes that are its
// own. The cause budget is on the frames of a subject that more than signals.MaxSeriesPerSubject series match, whether
// the series that were left out are the ones that sort last or not.
func (d *decoder) seriesFrame(rec *record, subject int) (signals.Frame, *Error) {
	r := d.request
	m := &d.matrix
	labels, causes := frameLabels(rec.labels)
	if rec.repaired {
		causes.add(signals.CauseUTF8)
	}
	if rec.capped {
		causes.add(signals.CauseRows)
	}
	if m.matched[subject] > signals.MaxSeriesPerSubject {
		causes.add(signals.CauseBudget)
	}
	spec := signals.SeriesSpec{
		Source: r.Source, Stream: nil, Rows: rec.rows, Signal: r.Signal, Display: r.Display, Unit: r.Unit, Labels: labels,
		IdentityScope: r.IdentityScope, ObservedAt: d.observedAt(),
	}
	var frame signals.Frame
	var err error
	if d.read.step > 0 {
		b := signals.NewGridSeries(spec, signals.Grid{From: d.read.from, Step: d.read.step})
		if _, err = b.AddSubject(r.Subjects[subject].PluginID, r.Subjects[subject].Subject); err == nil {
			d.fillGrid(b, m.times, m.values)
			frame, err = b.Frame()
		}
	} else {
		b := signals.NewSeries(spec)
		if _, err = b.AddSubject(r.Subjects[subject].PluginID, r.Subjects[subject].Subject); err == nil {
			b.Window(d.read.from, d.read.to)
			fillOwn(b, m.times, m.values)
			frame, err = b.Frame()
		}
	}
	if err != nil {
		return frame, builderRefusal(err)
	}
	addCauses(&frame, causes.list()...)
	return frame, nil
}

// observedAt is the time of the last sample of the series that was read, which is when the source last measured it.
func (d *decoder) observedAt() int64 {
	last := d.matrix.times[len(d.matrix.times)-1]
	if d.read.step > 0 {
		return d.read.from + last*d.read.step
	}
	return last
}

// fillGrid adds a point for each slot of the grid, and a gap for each that no sample is in.
func (d *decoder) fillGrid(b *signals.GridSeriesBuilder, slots []int64, values []float64) {
	next := int64(0)
	for i, slot := range slots {
		for ; next < slot; next++ {
			b.Gap()
		}
		if math.IsNaN(values[i]) {
			b.Gap()
		} else {
			b.Point(values[i])
		}
		next++
	}
	for ; next < int64(d.read.slots); next++ {
		b.Gap()
	}
}

// fillOwn adds a point for each sample, at its own time.
func fillOwn(b *signals.SeriesBuilder, times []int64, values []float64) {
	for i, t := range times {
		if math.IsNaN(values[i]) {
			b.Gap(t)
		} else {
			b.Point(t, values[i])
		}
	}
}

// frameLabels returns the labels that a frame may hold, and the cause of what it had to leave out. The labels of a
// series are within their caps already, or the series was not kept, so what a frame leaves out is a key that a window
// refuses, because an object that held it as a member would change its own prototype.
func frameLabels(labels []signals.Label) ([]signals.Label, causeSet) {
	if !slices.ContainsFunc(labels, func(l signals.Label) bool { return refusedKey(l.Key) }) {
		return labels, 0
	}
	kept := make([]signals.Label, 0, len(labels))
	for _, label := range labels {
		if !refusedKey(label.Key) {
			kept = append(kept, label)
		}
	}
	var causes causeSet
	causes.add(signals.CauseBytes)
	return kept, causes
}

// refusedKey reports whether a key is empty or one that a window refuses.
func refusedKey(key string) bool {
	return key == "" || key == "__proto__" || key == "constructor" || key == "prototype"
}

// repair returns the text as UTF-8, and whether it had to change.
func repair(s string) (string, bool) {
	if utf8.ValidString(s) {
		return s, false
	}
	return strings.ToValidUTF8(s, string(utf8.RuneError)), true
}
