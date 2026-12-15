package signals

import "bytes"

// safeSpan is the largest distance between two integers that a window holds: from -MaxSafeInt to MaxSafeInt.
const safeSpan = 2 * MaxSafeInt

// checkKind checks the rules of the frame's kind that follow from its rows. A frame whose status is not ok has no
// rows, and no rule of its kind applies to it.
func (v *validator) checkKind() *Error {
	if v.f.Meta.Status != StatusOK {
		return nil
	}
	switch v.schema.kind {
	case KindSeries:
		return v.checkSeries()
	case KindNumeric:
		return v.checkNumeric()
	case KindEvents:
		return v.checkEvents()
	case KindLogs:
		// A log line has no rule that its neighbours decide: lines are in read order for each source, and nothing orders
		// the sources. Every rule of a line is one of every frame's.
		return nil
	}
	return nil
}

// checkSeries checks that a series has the one subject of its table, and that its times are the times of its window
// when it is on a grid, and strictly ascending when it is not.
func (v *validator) checkSeries() *Error {
	if n := len(v.f.Meta.Subjects); n > 1 || (n == 0 && !v.stream) {
		return refuseFrame(RuleSubjectTable,
			"a series has one subject: one entry in a query frame's table, and at most one new one in a stream frame's")
	}
	t := &v.f.Fields[seriesTime]
	w := v.f.Meta.Window
	if grid := w != nil && w.Step > 0; grid != t.OnGrid() {
		return refuse(RuleGrid, roleTime, NoRow, "a series is on a grid and its window has no step, or the other way round")
	}
	if t.OnGrid() {
		return v.checkGrid(t, w)
	}
	return v.checkTimeOrder(t, w)
}

// checkGrid checks that a time field on a grid is the grid of the window, with its last time inside the range that a
// window holds and inside the window.
func (v *validator) checkGrid(t *Field, w *Window) *Error {
	if t.Grid.From != w.From || t.Grid.Step != w.Step {
		return refuse(RuleGrid, roleTime, NoRow, "the grid of the time field is not the From and the Step of the window")
	}
	if v.f.Rows == 0 {
		return nil
	}
	span := int64(v.f.Rows - 1)
	if span > 0 && w.Step > safeSpan/span {
		return refuse(RuleSafeInt, roleTime, NoRow, "the times of the grid go beyond the range that a window holds")
	}
	last := w.From + span*w.Step
	if last > MaxSafeInt {
		return refuse(RuleSafeInt, roleTime, NoRow, "the times of the grid go beyond the range that a window holds")
	}
	if last > w.To {
		return refuse(RuleWindow, roleTime, NoRow, "the last time of the series is after the end of the window")
	}
	return nil
}

// checkTimeOrder checks that the times of a series that is not on a grid strictly ascend, and are inside the window
// when it has one.
func (v *validator) checkTimeOrder(t *Field, w *Window) *Error {
	times := t.Times
	for i := 1; i < len(times); i++ {
		if times[i] <= times[i-1] {
			return refuse(RuleTimeOrder, roleTime, i, "the times of a series do not strictly ascend")
		}
	}
	if w != nil && len(times) > 0 && (times[0] < w.From || times[len(times)-1] > w.To) {
		return refuse(RuleWindow, roleTime, NoRow, "the times of the series are not inside its window")
	}
	return nil
}

// checkNumeric checks that no subject has two rows, and that a row has a value exactly when its status is ok.
func (v *validator) checkNumeric() *Error {
	f := &v.f
	subjects, value, status := &f.Fields[numericSubject], &f.Fields[numericValue], &f.Fields[numericStatus]
	ok := StatusOK.Code()
	seen := newRowSet(f.Rows)
	for i, n := range subjects.Refs {
		same := func(earlier int) bool { return subjects.Refs[earlier] == n }
		if seen.add(seen.hashRef(n), i, same) {
			return refuse(RuleSubjectDuplicate, roleSubject, i, "a numeric frame has two rows for one subject")
		}
		switch hasValue := !value.IsNull(i); {
		case int(status.Codes[i]) == ok && !hasValue:
			return refuse(RuleStatusValue, roleValue, i, "a row whose status is ok has no value")
		case int(status.Codes[i]) != ok && hasValue:
			return refuse(RuleStatusValue, roleValue, i, "a row whose status is not ok has a value")
		}
	}
	return nil
}

// checkEvents checks the order of the events, their counts and their ids.
func (v *validator) checkEvents() *Error {
	f := &v.f
	if err := checkEventOrder(f); err != nil {
		return err
	}
	counts := &f.Fields[eventsCount]
	for i, n := range counts.Ints {
		if !counts.IsNull(i) && n < 1 {
			return refuse(RuleEventCount, roleCount, i, "the count of an event is below 1")
		}
	}
	return checkEventIDs(f)
}

// checkEventOrder checks that events are newest first: by the time of the last occurrence, or by the time of the first
// where there is no last. Events of one instant keep the order that they came in, which a frame cannot show.
func checkEventOrder(f *Frame) *Error {
	if f.Rows == 0 {
		return nil
	}
	previous := eventKey(f, 0)
	for i := 1; i < f.Rows; i++ {
		key := eventKey(f, i)
		if key > previous {
			return refuse(RuleEventOrder, roleTime, i, "an event is newer than the event before it")
		}
		previous = key
	}
	return nil
}

// eventKey returns the time that event i is ordered by.
func eventKey(f *Frame, i int) int64 {
	if last := &f.Fields[eventsLast]; !last.IsNull(i) {
		return last.Times[i]
	}
	return f.Fields[eventsTime].Times[i]
}

// checkEventIDs checks that the id of every event is not empty and that no two events share one. It holds the rows in
// one set, sized at the start, that compares the ids where they are in the column's blob.
func checkEventIDs(f *Frame) *Error {
	ids := &f.Fields[eventsID]
	seen := newRowSet(f.Rows)
	for i := range f.Rows {
		id := ids.Bytes(i)
		if len(id) == 0 {
			return refuse(RuleEventID, roleID, i, "the id of an event is empty")
		}
		same := func(earlier int) bool { return bytes.Equal(ids.Bytes(earlier), id) }
		if seen.add(seen.hashBytes(id), i, same) {
			return refuse(RuleEventID, roleID, i, "two events of the frame have one id")
		}
	}
	return nil
}
