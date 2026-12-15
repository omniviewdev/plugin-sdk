package signals

import (
	"math"

	"github.com/omniviewdev/plugin-sdk/pkg/signals/unit"
)

// SeriesSpec describes a series frame: the one signal of the series, and what the frame says about itself. A series
// frame holds one subject, and the caller adds it with AddSubject before Frame.
type SeriesSpec struct {
	// Source says where the data came from.
	Source Source
	// Stream makes the frame a stream frame. Nil makes it a query frame.
	Stream *Stream
	// Rows is the number of points that the caller expects, which is optional. With it a builder makes its columns
	// once, and adding a point allocates nothing. Without it the columns grow as points come. It is at most the cap on
	// the rows of a series.
	Rows int
	// Signal is the id of the signal, which is the name of the value field. It is not empty and at most MaxNameBytes.
	Signal string
	// Display is the name of the signal for people. It is optional.
	Display string
	// Unit is the unit of the values. The zero value is unit.None.
	Unit unit.ID
	// Labels describe the series, at most MaxLabels of them, and are kept as they are given.
	Labels []Label
	// IdentityScope says what the source matched the subject by. It is optional.
	IdentityScope IdentityScope
	// ObservedAt is when the source measured the series, in microseconds, and never when the host received it. Zero
	// says that there is no time.
	ObservedAt int64
}

// seriesBase is what the two builders of a series share: the value field.
type seriesBase struct {
	base
	head   fieldHead
	values column[float64]
}

func (s *seriesBase) init(spec SeriesSpec) {
	s.base.init(KindSeries, spec.Source, spec.Stream)
	s.meta.IdentityScope = s.scope(spec.IdentityScope)
	s.head = s.describe(spec.Signal, spec.Display, spec.Unit, spec.Labels)
	s.values.size(s.presize(spec.Rows))
	if spec.ObservedAt != 0 {
		if !safeInt(spec.ObservedAt) {
			s.fail(RuleObservedAt, "", NoRow, "the observed time is beyond the range that a window holds")
		}
		observed := spec.ObservedAt
		s.meta.ObservedAt = &observed
	}
}

// point adds a point, or a gap when has is false, to the value column. It refuses a value that is not finite.
func (s *seriesBase) point(v float64, has bool) bool {
	if has && (math.IsNaN(v) || math.IsInf(v, 0)) {
		s.fail(RuleNumber, roleValue, s.rows, "a number is NaN or infinite, and a gap is a null")
		return false
	}
	if !s.admit(0) {
		return false
	}
	if has {
		s.values.push(v)
	} else {
		s.values.pushNull()
	}
	return true
}

// frame makes the frame of the series with the time field that the builder holds.
func (s *seriesBase) frame(times Field) (Frame, error) {
	if n := len(s.subjects); n > 1 || (n == 0 && s.meta.Seq == nil) {
		s.fail(RuleSubjectTable, "", NoRow, "a series does not have exactly one subject")
	}
	value := Field{
		Name: s.head.name, Display: s.head.display, Type: TypeNumber, Unit: s.head.unit, Labels: s.head.labels,
		Valid: s.values.valid.bytes(), Numbers: s.values.vals,
	}
	return s.finish([]Field{times, value})
}

// GridSeriesBuilder builds a series on a grid: the points are a step apart, a slot after a slot, and the frame holds
// no time for a point. A gap is a null, never a dropped point and never zero.
type GridSeriesBuilder struct {
	seriesBase
	grid Grid
}

// NewGridSeries starts a series whose slot i is at grid.From + i*grid.Step, in microseconds. The step is above zero.
// The frame's window is the grid and ends at the last slot, so a provider that wants the window to reach the end of
// its query adds a Gap for each slot that the source has nothing for.
func NewGridSeries(spec SeriesSpec, grid Grid) *GridSeriesBuilder {
	b := &GridSeriesBuilder{grid: grid}
	b.init(spec)
	// A grid holds no time for a point, and the grid itself.
	b.rowWidth -= timeWidth
	b.size += gridWidth
	reach := int64(b.limit - 1)
	if grid.Step <= 0 || !safeInt(grid.From) || grid.Step > (MaxSafeInt-grid.From)/reach {
		b.fail(RuleGrid, roleTime, NoRow, "a grid has no step above zero, or a slot outside the range that a window holds")
	}
	return b
}

// Point adds the value of the next slot. It refuses a value that is NaN or infinite, and the caller says Gap.
func (b *GridSeriesBuilder) Point(v float64) { b.point(v, true) }

// Gap adds a slot that has no value.
func (b *GridSeriesBuilder) Gap() { b.point(0, false) }

// Frame makes the frame, or returns the first refusal. The builder cannot be used after it.
func (b *GridSeriesBuilder) Frame() (Frame, error) {
	last := b.grid.From
	if b.rows > 0 {
		last += int64(b.rows-1) * b.grid.Step
	}
	b.meta.Window = &Window{From: b.grid.From, To: last, Step: b.grid.Step}
	return b.frame(Field{Name: roleTime, Type: TypeTime, Grid: b.grid})
}

// SeriesBuilder builds a series that is not on a grid: the times are the source's own, and nothing is resampled.
type SeriesBuilder struct {
	seriesBase
	times []int64
	// last is the time of the last point.
	last int64
}

// NewSeries starts a series that is not on a grid.
func NewSeries(spec SeriesSpec) *SeriesBuilder {
	b := &SeriesBuilder{}
	b.init(spec)
	if rows := b.presize(spec.Rows); rows > 0 {
		b.times = make([]int64, 0, rows)
	}
	return b
}

// Point adds a point at time t, in microseconds. The times strictly ascend, so a point at or before the last is
// refused, and so is a value that is NaN or infinite: the caller says Gap.
func (b *SeriesBuilder) Point(t int64, v float64) { b.add(t, v, true) }

// Gap adds a time that has no value.
func (b *SeriesBuilder) Gap(t int64) { b.add(t, 0, false) }

func (b *SeriesBuilder) add(t int64, v float64, has bool) {
	if !safeInt(t) {
		b.fail(RuleSafeInt, roleTime, b.rows, "a time is beyond the range that a window holds")
		return
	}
	if b.rows > 0 && t <= b.last {
		b.fail(RuleTimeOrder, roleTime, b.rows, "the times of a series do not strictly ascend")
		return
	}
	if b.point(v, has) {
		b.times = append(b.times, t)
		b.last = t
	}
}

// Window says the range that the query asked for, in microseconds. It is optional, and the points are inside it.
func (b *SeriesBuilder) Window(from, to int64) {
	if !safeInt(from) || !safeInt(to) || from > to {
		b.fail(RuleWindow, "", NoRow, "the window is not a range that goes forward in the range that a window holds")
		return
	}
	b.meta.Window = &Window{From: from, To: to}
}

// Frame makes the frame, or returns the first refusal. The builder cannot be used after it.
func (b *SeriesBuilder) Frame() (Frame, error) {
	if w := b.meta.Window; w != nil && len(b.times) > 0 && (b.times[0] < w.From || b.last > w.To) {
		b.fail(RuleWindow, roleTime, NoRow, "the times of the series are not inside its window")
	}
	return b.frame(Field{Name: roleTime, Type: TypeTime, Times: b.times})
}
