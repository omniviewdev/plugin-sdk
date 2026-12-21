package promql

import (
	"cmp"
	"math"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
)

// maxArena bounds the samples that the decoder makes room for before it reads them, which is a guess from the size of
// the body, so that a body that is large does not make a large guess.
const maxArena = 1 << 16

// bytesPerSample is about what a sample takes in a body, and the guess of its room.
const bytesPerSample = 20

// seriesRec is a series of the answer that maps to a subject, and where its samples are in the arena.
type seriesRec struct {
	subject int
	labels  []signals.Label
	// first and end are the samples of the series in the arena.
	first, end int
	// capped is true when the series had more samples than a frame holds, and the rest were not kept.
	capped bool
}

// matrixState is what the decoder holds of a matrix while it reads it.
type matrixState struct {
	// seen says which subjects have a series.
	seen   []bool
	series []seriesRec
	// times and values are the samples of every series, one after the other. A sample of a grid holds its slot, and
	// another holds its time in microseconds. A gap holds NaN, which a value never is.
	times  []int64
	values []float64
	// first is where the samples of the series that is read start, last is the slot or the time of the last of them,
	// and capped is whether it has more than a frame holds.
	first  int
	last   int64
	capped bool
}

func (m *matrixState) init(d *decoder) {
	m.seen = make([]bool, len(d.request.Subjects))
	room := min(len(d.scan.b)/bytesPerSample, maxArena)
	m.times = make([]int64, 0, room)
	m.values = make([]float64, 0, room)
}

// matrixSeries reads a series of a matrix, and keeps it when it maps to a subject.
func (d *decoder) matrixSeries() bool {
	m := &d.matrix
	d.labels = d.labels[:0]
	m.first, m.last, m.capped = len(m.times), math.MinInt64, false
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
	if len(m.times) == m.first {
		// A series with no sample says nothing, and is no series.
		return true
	}
	subject, ours, ok := d.subjectOf()
	if !ok {
		return false
	}
	if !ours {
		m.times, m.values = m.times[:m.first], m.values[:m.first]
		return true
	}
	m.seen[subject] = true
	m.series = append(m.series, seriesRec{
		subject: subject, labels: slices.Clone(d.labels), first: m.first, end: len(m.times), capped: m.capped,
	})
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
	if len(m.times)-m.first >= signals.MaxPoints {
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

// compareText orders two texts by their bytes.
func compareText(a, b string) int { return strings.Compare(a, b) }

// compareLabels orders two sets of labels, which are sorted by key, one label after the other.
func compareLabels(a, b []signals.Label) int {
	for i := 0; i < len(a) && i < len(b); i++ {
		if c := compareText(a[i].Key, b[i].Key); c != 0 {
			return c
		}
		if c := compareText(a[i].Value, b[i].Value); c != 0 {
			return c
		}
	}
	return cmp.Compare(len(a), len(b))
}

// keep returns the series that become frames, in order of their subject and then their labels, and says for each
// subject whether the cap on its series left one out.
func (m *matrixState) keep() ([]int, []bool) {
	order := make([]int, len(m.series))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int {
		x, y := &m.series[a], &m.series[b]
		if c := cmp.Compare(x.subject, y.subject); c != 0 {
			return c
		}
		return compareLabels(x.labels, y.labels)
	})
	overflow := make([]bool, len(m.seen))
	kept, count, previous := order[:0], 0, -1
	for _, i := range order {
		subject := m.series[i].subject
		if subject != previous {
			previous, count = subject, 0
		}
		count++
		if count > signals.MaxSeriesPerSubject {
			overflow[subject] = true
			continue
		}
		kept = append(kept, i)
	}
	return kept, overflow
}

// assembleMatrix makes the frames of a matrix: a series frame for each series that maps to a subject, and a frame of
// the status missing when a subject has none.
func (d *decoder) assembleMatrix() ([]signals.Frame, *Error) {
	m := &d.matrix
	kept, overflow := m.keep()
	frames := make([]signals.Frame, 0, len(kept)+1)
	subjects := make([]int, 0, len(kept))
	rows, size := 0, 0
	var cut []signals.Cause
	for _, i := range kept {
		rec := &m.series[i]
		if (d.read.step > 0 && d.read.slots > signals.MaxPoints-rows) || rows == signals.MaxPoints {
			cut = append(cut, signals.CauseRows)
			break
		}
		frame, refused := d.seriesFrame(rec, signals.MaxPoints-rows)
		if refused != nil {
			return nil, refused
		}
		if size+frame.Size() > signals.MaxResponseBytes {
			cut = append(cut, signals.CauseBytes)
			break
		}
		rows, size = rows+frame.Rows, size+frame.Size()
		frames = append(frames, frame)
		subjects = append(subjects, rec.subject)
	}
	for i := range frames {
		extra := cut
		if overflow[subjects[i]] {
			extra = append(slices.Clone(cut), signals.CauseBudget)
		}
		addCauses(&frames[i], extra...)
	}
	if slices.Contains(m.seen, false) {
		frames = append(frames, signals.NoData(signals.KindSeries, signals.StatusMissing,
			"the answer holds no series for a subject of the read"))
	}
	return frames, nil
}

// addCauses adds causes to the truncation of a frame.
func addCauses(f *signals.Frame, causes ...signals.Cause) {
	if len(causes) > 0 {
		f.Meta.Truncated = signals.Cut(slices.Concat(f.Meta.Truncated.Causes, causes)...)
	}
}

// seriesFrame makes the frame of a series, of at most room rows.
func (d *decoder) seriesFrame(rec *seriesRec, room int) (signals.Frame, *Error) {
	r := d.request
	m := &d.matrix
	labels, causes := frameLabels(rec.labels)
	rows := d.read.slots
	if d.read.step == 0 {
		rows = min(rec.end-rec.first, room)
	}
	spec := signals.SeriesSpec{
		Source: r.Source, Stream: nil, Rows: rows, Signal: r.Signal, Display: r.Display, Unit: r.Unit, Labels: labels,
		IdentityScope: r.IdentityScope, ObservedAt: d.observedAt(rec),
	}
	var frame signals.Frame
	var err error
	if d.read.step > 0 {
		b := signals.NewGridSeries(spec, signals.Grid{From: d.read.from, Step: d.read.step})
		if _, err = b.AddSubject(r.Subjects[rec.subject].PluginID, r.Subjects[rec.subject].Subject); err == nil {
			d.fillGrid(b, m.times[rec.first:rec.end], m.values[rec.first:rec.end])
			frame, err = b.Frame()
		}
	} else {
		b := signals.NewSeries(spec)
		if _, err = b.AddSubject(r.Subjects[rec.subject].PluginID, r.Subjects[rec.subject].Subject); err == nil {
			b.Window(d.read.from, d.read.to)
			fillOwn(b, m.times[rec.first:rec.end][:rows], m.values[rec.first:rec.end][:rows])
			frame, err = b.Frame()
		}
		if rec.capped || rec.end-rec.first > rows {
			causes = append(causes, signals.CauseRows)
		}
	}
	if err != nil {
		return frame, builderRefusal(err)
	}
	addCauses(&frame, causes...)
	return frame, nil
}

// observedAt is the time of the last sample of the series, which is when the source last measured it.
func (d *decoder) observedAt(rec *seriesRec) int64 {
	last := d.matrix.times[rec.end-1]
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

// frameLabels returns the labels that a frame may hold, and the causes of what it had to leave out or change. A label
// that a frame may not hold is left out, and a label past the cap, so a series keeps its first sixteen by key. A text
// that is not UTF-8 is repaired.
func frameLabels(labels []signals.Label) ([]signals.Label, []signals.Cause) {
	if len(labels) <= signals.MaxLabels && !slices.ContainsFunc(labels, unfit) {
		return labels, nil
	}
	var causes []signals.Cause
	kept := make([]signals.Label, 0, min(len(labels), signals.MaxLabels))
	repaired := false
	for _, label := range labels {
		key, keyRepaired := repair(label.Key)
		value, valueRepaired := repair(label.Value)
		repaired = repaired || keyRepaired || valueRepaired
		if refusedKey(key) || len(key) > signals.MaxLabelKeyBytes || len(value) > signals.MaxLabelValueBytes ||
			len(kept) == signals.MaxLabels || slices.ContainsFunc(kept, func(l signals.Label) bool { return l.Key == key }) {
			causes = append(causes, signals.CauseBytes)
			continue
		}
		kept = append(kept, signals.Label{Key: key, Value: value})
	}
	if repaired {
		causes = append(causes, signals.CauseUTF8)
	}
	return kept, causes
}

// unfit reports whether a label is one that a frame may not hold as it is.
func unfit(l signals.Label) bool {
	return refusedKey(l.Key) || len(l.Key) > signals.MaxLabelKeyBytes || len(l.Value) > signals.MaxLabelValueBytes ||
		!utf8.ValidString(l.Key) || !utf8.ValidString(l.Value)
}

// refusedKey reports whether a key is empty or one that a window refuses, because an object that held it as a member
// would change its own prototype.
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
