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

// candidate is a series of the answer that maps to a subject and that the decoder keeps, with its samples. The decoder
// keeps a series only while it is among those that can become a frame.
type candidate struct {
	labels []signals.Label
	// times and values are the samples of the series. A sample of a grid holds its slot, and another holds its time in
	// microseconds. A gap holds NaN, which a value never is.
	times  []int64
	values []float64
	// rows is what the frame of the series holds.
	rows int
	// causes are what was cut or changed in the series: a text that was repaired, and samples over the cap of a frame.
	causes causeSet
}

// matrixState is what the decoder holds of a matrix while it reads it. It never holds more than a response may: at most
// signals.MaxSeriesPerSubject series for a subject, at most signals.MaxPoints rows between all of them, and the labels
// and samples of one series that is read. A series that would pass either is not kept, or it takes the place of one
// that sorts after it, so the series that are kept are always the first by subject and sorted labels.
type matrixState struct {
	// seen says which subjects have a series in the answer, whether it was kept or not.
	seen []bool
	// cands are the series that are kept, for each subject in the order of their labels.
	cands [][]candidate
	// overflow says for each subject that the cap on its series left one out.
	overflow []bool
	// rows is the rows of the series that are kept.
	rows int
	// cut is the first series that the cap on rows left out, as its subject and labels. A series that sorts at or after
	// it is left out, whatever room there is, because the frames are a prefix.
	cut        bool
	cutSubject int
	cutLabels  []signals.Label

	// times and values are the samples of the series that is read, at most signals.MaxPoints of them. last is the slot
	// or the time of the last, and capped is whether it has more than a frame holds.
	times  []int64
	values []float64
	last   int64
	capped bool

	// retained, peakSeries and peakRows count the series and the rows that are held, and the most that were, as a series
	// is added and before the one that it displaces is let go. The bound is tested with them.
	retained   int
	peakSeries int
	peakRows   int
}

func (m *matrixState) init(d *decoder) {
	subjects := len(d.request.Subjects)
	m.seen = make([]bool, subjects)
	m.cands = make([][]candidate, subjects)
	m.overflow = make([]bool, subjects)
	room := min(len(d.scan.b)/bytesPerSample, signals.MaxPoints)
	m.times = make([]int64, 0, room)
	m.values = make([]float64, 0, room)
	m.last = math.MinInt64
}

// reset makes room for the next series.
func (m *matrixState) reset() {
	m.times, m.values = m.times[:0], m.values[:0]
	m.last, m.capped = math.MinInt64, false
}

// matrixSeries reads a series of a matrix, and keeps it when it maps to a subject and is among the first.
func (d *decoder) matrixSeries() bool {
	m := &d.matrix
	d.labels = d.labels[:0]
	d.refused, d.repaired = false, false
	m.reset()
	ok := d.scan.members(func(key []byte, escaped bool) bool {
		if escaped {
			return d.scan.skip(0)
		}
		switch string(key) {
		case "metric":
			return d.metric()
		case "values":
			return d.scan.elements(d.point)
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
	case len(m.times) == 0:
		// A series with no sample says nothing, and is no series.
		return true
	}
	subject, ours, ok := d.subjectOf()
	if !ok {
		return false
	}
	if ours {
		m.seen[subject] = true
		m.offer(d, subject)
	}
	return true
}

// point reads a sample of the series, and keeps it if it is on the grid or in the range of the read.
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
	if len(m.times) >= signals.MaxPoints {
		m.capped = true
		return true
	}
	value := s.v
	if s.gap {
		value = math.NaN()
	}
	m.times = append(m.times, at)
	m.values = append(m.values, value)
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

// beyondCut reports whether a series sorts at or after the first that the cap on rows left out.
func (m *matrixState) beyondCut(subject int, labels []signals.Label) bool {
	return m.cut && (subject > m.cutSubject || (subject == m.cutSubject && compareLabels(labels, m.cutLabels) >= 0))
}

// offer keeps the series that was read, if it is among the first, and lets go of what it displaces.
func (m *matrixState) offer(d *decoder, subject int) {
	rows := d.read.slots
	if d.read.step == 0 {
		rows = len(m.times)
	}
	if m.beyondCut(subject, d.labels) {
		d.cuts.add(signals.CauseRows)
		return
	}
	list := m.cands[subject]
	at := 0
	for at < len(list) && compareLabels(list[at].labels, d.labels) <= 0 {
		at++
	}
	if at >= signals.MaxSeriesPerSubject {
		m.overflow[subject] = true
		return
	}
	kept := candidate{
		labels: slices.Clone(d.labels), times: slices.Clone(m.times), values: slices.Clone(m.values), rows: rows,
	}
	if d.repaired {
		kept.causes.add(signals.CauseUTF8)
	}
	if m.capped {
		kept.causes.add(signals.CauseRows)
	}
	m.cands[subject] = slices.Insert(list, at, kept)
	m.rows += rows
	m.retained++
	m.peakSeries, m.peakRows = max(m.peakSeries, m.retained), max(m.peakRows, m.rows)
	if len(m.cands[subject]) > signals.MaxSeriesPerSubject {
		m.drop(subject)
		m.overflow[subject] = true
	}
	for m.rows > signals.MaxPoints {
		last := m.highest()
		m.cut, m.cutSubject, m.cutLabels = true, last, m.drop(last)
		d.cuts.add(signals.CauseRows)
	}
}

// highest returns the last subject that has a series that is kept.
func (m *matrixState) highest() int {
	for subject := len(m.cands) - 1; subject > 0; subject-- {
		if len(m.cands[subject]) > 0 {
			return subject
		}
	}
	return 0
}

// drop lets go of the last series of a subject, which sorts after the others, and returns its labels.
func (m *matrixState) drop(subject int) []signals.Label {
	list := m.cands[subject]
	gone := list[len(list)-1]
	list[len(list)-1] = candidate{}
	m.cands[subject] = list[:len(list)-1]
	m.rows -= gone.rows
	m.retained--
	return gone.labels
}

// assembleMatrix makes the frames of a matrix: a series frame for each series that is kept, and a frame of the status
// missing when a subject has none in the answer. The frames hold at most signals.MaxResponseBytes between them, with
// the frame of the status, whose room is kept before the series are given theirs.
func (d *decoder) assembleMatrix() ([]signals.Frame, *Error) {
	m := &d.matrix
	var gone signals.Frame
	missing := slices.Contains(m.seen, false)
	size := 0
	if missing {
		gone = signals.NoData(signals.KindSeries, signals.StatusMissing, missingSentence)
		size = gone.Size()
	}
	frames := make([]signals.Frame, 0, m.retained+1)
build:
	for subject := range m.cands {
		for i := range m.cands[subject] {
			frame, refused := d.seriesFrame(&m.cands[subject][i], subject)
			if refused != nil {
				return nil, refused
			}
			if size+frame.Size() > signals.MaxResponseBytes {
				d.cuts.add(signals.CauseBytes)
				break build
			}
			size += frame.Size()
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

// missingSentence is what the frame of the status missing says.
const missingSentence = "the answer holds no series for a subject of the read"

// addCauses adds causes to the truncation of a frame.
func addCauses(f *signals.Frame, causes ...signals.Cause) {
	if len(causes) > 0 {
		f.Meta.Truncated = signals.Cut(slices.Concat(f.Meta.Truncated.Causes, causes)...)
	}
}

// seriesFrame makes the frame of a series that is kept, with the causes that are its own.
func (d *decoder) seriesFrame(c *candidate, subject int) (signals.Frame, *Error) {
	r := d.request
	labels, causes := frameLabels(c.labels)
	causes |= c.causes
	if d.matrix.overflow[subject] {
		causes.add(signals.CauseBudget)
	}
	spec := signals.SeriesSpec{
		Source: r.Source, Stream: nil, Rows: c.rows, Signal: r.Signal, Display: r.Display, Unit: r.Unit, Labels: labels,
		IdentityScope: r.IdentityScope, ObservedAt: d.observedAt(c),
	}
	var frame signals.Frame
	var err error
	if d.read.step > 0 {
		b := signals.NewGridSeries(spec, signals.Grid{From: d.read.from, Step: d.read.step})
		if _, err = b.AddSubject(r.Subjects[subject].PluginID, r.Subjects[subject].Subject); err == nil {
			d.fillGrid(b, c.times, c.values)
			frame, err = b.Frame()
		}
	} else {
		b := signals.NewSeries(spec)
		if _, err = b.AddSubject(r.Subjects[subject].PluginID, r.Subjects[subject].Subject); err == nil {
			b.Window(d.read.from, d.read.to)
			fillOwn(b, c.times, c.values)
			frame, err = b.Frame()
		}
	}
	if err != nil {
		return frame, builderRefusal(err)
	}
	addCauses(&frame, causes.list()...)
	return frame, nil
}

// observedAt is the time of the last sample of the series, which is when the source last measured it.
func (d *decoder) observedAt(c *candidate) int64 {
	last := c.times[len(c.times)-1]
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
