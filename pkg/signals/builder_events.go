package signals

import (
	"cmp"
	"slices"

	"github.com/omniviewdev/plugin-sdk/pkg/severity"
	"github.com/omniviewdev/plugin-sdk/pkg/signals/unit"
)

// EventsSpec describes an events frame. Its events name subjects, which the caller adds with AddSubject before it
// adds the events.
type EventsSpec struct {
	// Source says where the data came from.
	Source Source
	// Stream makes the frame a stream frame. Nil makes it a query frame.
	Stream *Stream
	// Rows is the number of events that the caller expects, which is optional, and at most MaxRows.
	Rows int
}

// Event is one event.
type Event struct {
	// Time is when the event first happened, in microseconds.
	Time int64
	// Last is when it last happened, in microseconds. Zero says that there is none, which is an event that happened once.
	Last int64
	// Severity is the severity of the event. It is one of the six: an event has one.
	Severity severity.Severity
	// Reason is a short word of the reporting component, such as BackOff.
	Reason string
	// Message is what the component said.
	Message string
	// Subject is the number that AddSubject gave to the subject that the event is about.
	Subject uint32
	// Count is how many times it happened. Zero says that there is no count, and an event that has one has at least 1.
	Count int64
	// ID is the provider's id of the event, which is not empty. An id is unique in its frame, and a stream upserts by it,
	// so an id is never cut: one that is longer than MaxStringBytes is refused.
	ID string
	// Origin is the component that reported the event.
	Origin string
}

// EventsBuilder builds an events frame. Frame sorts the events newest first once, by the time that they last
// happened, or by the time that they first did where there is no last, and events of one instant keep the order that
// they were added in. It is the only code of the SDK that sorts a frame.
type EventsBuilder struct {
	base
	times    []int64
	last     column[int64]
	severity []uint16
	reason   textColumn
	message  textColumn
	subject  []uint32
	count    column[int64]
	id       textColumn
	origin   textColumn
}

// NewEvents starts an events frame.
func NewEvents(spec EventsSpec) *EventsBuilder {
	b := &EventsBuilder{}
	b.init(KindEvents, spec.Source, spec.Stream)
	rows := b.presize(spec.Rows)
	b.last.size(rows)
	b.count.size(rows)
	for _, text := range []*textColumn{&b.reason, &b.message, &b.id, &b.origin} {
		text.size(rows)
	}
	if rows > 0 {
		b.times = make([]int64, 0, rows)
		b.severity = make([]uint16, 0, rows)
		b.subject = make([]uint32, 0, rows)
	}
	return b
}

// Event adds an event. It refuses a time beyond MaxSafeInt, a severity that is not one of the six, a count below zero,
// an id that is empty or too long, and it cuts the other text that is over its cap.
func (b *EventsBuilder) Event(e Event) {
	if b.refused(&e) {
		return
	}
	reason, message := capValue(e.Reason, MaxStringBytes), capValue(e.Message, MaxStringBytes)
	origin := capValue(e.Origin, MaxStringBytes)
	id := capped[string]{text: e.ID}
	if !b.admit(reason.width() + message.width() + origin.width() + id.width()) {
		return
	}
	for _, value := range []bool{reason.marker, message.marker, origin.marker} {
		if value {
			b.cut(CauseBytes)
		}
	}
	b.times = append(b.times, e.Time)
	b.severity = append(b.severity, code16(e.Severity.Rank()))
	pushText(&b.reason, reason)
	pushText(&b.message, message)
	b.subject = append(b.subject, e.Subject)
	pushText(&b.id, id)
	pushText(&b.origin, origin)
	if e.Last != 0 {
		b.last.push(e.Last)
	} else {
		b.last.pushNull()
	}
	if e.Count != 0 {
		b.count.push(e.Count)
	} else {
		b.count.pushNull()
	}
}

// refused remembers why an event is refused, and reports whether it is.
func (b *EventsBuilder) refused(e *Event) bool {
	switch {
	case !safeInt(e.Time) || !safeInt(e.Last) || !safeInt(e.Count):
		b.fail(RuleSafeInt, roleTime, b.rows, "a time or a count is beyond the range that a window holds")
	case !e.Severity.Valid():
		b.fail(RuleEnum, roleSeverity, b.rows, "the severity of the event is not a severity")
	case e.Count < 0:
		b.fail(RuleEventCount, roleCount, b.rows, "the count of an event is below 1")
	case e.ID == "":
		b.fail(RuleEventID, roleID, b.rows, "the id of an event is empty")
	case len(e.ID) > MaxStringBytes:
		b.fail(RuleStringBytes, roleID, b.rows, "the id of an event is longer than its cap, and an id is never cut")
	default:
		return false
	}
	return true
}

// key returns the time that event i is ordered by.
func (b *EventsBuilder) key(i int) int64 {
	if b.last.valid.at(i) {
		return b.last.vals[i]
	}
	return b.times[i]
}

// order returns the order of the events, newest first, as the rows to take: nil when they already are in it.
func (b *EventsBuilder) order() []uint32 {
	sorted := true
	for i := 1; i < b.rows && sorted; i++ {
		sorted = b.key(i) <= b.key(i-1)
	}
	if sorted {
		return nil
	}
	rows := make([]uint32, b.rows)
	for i := range rows {
		rows[i] = u32(i)
	}
	slices.SortStableFunc(rows, func(x, y uint32) int { return cmp.Compare(b.key(int(y)), b.key(int(x))) })
	return rows
}

// Frame makes the frame, with the events sorted, or returns the first refusal. The builder cannot be used after it.
func (b *EventsBuilder) Frame() (Frame, error) {
	if rows := b.order(); rows != nil {
		b.reorder(rows)
	}
	fields := make([]Field, b.schema.n)
	fields[eventsTime] = Field{Name: roleTime, Type: TypeTime, Times: b.times}
	fields[eventsLast] = Field{Name: roleLast, Type: TypeTime, Valid: b.last.valid.bytes(), Times: b.last.vals}
	fields[eventsSeverity] = Field{Name: roleSeverity, Type: TypeEnum, Codes: b.severity}
	fields[eventsReason] = Field{Name: roleReason, Type: TypeString, Blob: b.reason.blob, Offsets: b.reason.offs}
	fields[eventsMessage] = Field{Name: roleMessage, Type: TypeString, Blob: b.message.blob, Offsets: b.message.offs}
	fields[eventsSubject] = Field{Name: roleSubject, Type: TypeSubject, Refs: b.subject}
	fields[eventsCount] = Field{
		Name: roleCount, Type: TypeInt, Unit: unit.Count, Valid: b.count.valid.bytes(), Ints: b.count.vals,
	}
	fields[eventsID] = Field{Name: roleID, Type: TypeString, Blob: b.id.blob, Offsets: b.id.offs}
	fields[eventsOrigin] = Field{Name: roleOrigin, Type: TypeString, Blob: b.origin.blob, Offsets: b.origin.offs}
	return b.finish(fields)
}

// reorder puts every column in the order of rows, which lists the rows to take. It makes a new column for each, because
// the old ones are the order that the events came in.
func (b *EventsBuilder) reorder(rows []uint32) {
	b.times = take(b.times, rows)
	b.severity = take(b.severity, rows)
	b.subject = take(b.subject, rows)
	b.last = takeColumn(b.last, rows)
	b.count = takeColumn(b.count, rows)
	for _, text := range []*textColumn{&b.reason, &b.message, &b.id, &b.origin} {
		*text = takeText(text, rows)
	}
}

// take returns the values of the rows, in the order given.
func take[T any](values []T, rows []uint32) []T {
	out := make([]T, len(rows))
	for i, row := range rows {
		out[i] = values[row]
	}
	return out
}

// takeColumn returns the column of the rows, with their nulls, in the order given.
func takeColumn[T any](c column[T], rows []uint32) column[T] {
	out := column[T]{vals: take(c.vals, rows)}
	out.valid.hint = len(rows)
	for _, row := range rows {
		out.valid.push(c.valid.at(int(row)))
	}
	return out
}

// takeText returns the string column of the rows, in the order given.
func takeText(t *textColumn, rows []uint32) textColumn {
	out := textColumn{blob: make([]byte, 0, len(t.blob)), offs: make([]uint32, 1, len(rows)+1)}
	for _, row := range rows {
		out.blob = append(out.blob, t.blob[t.offs[row]:t.offs[row+1]]...)
		out.offs = append(out.offs, u32(len(out.blob)))
	}
	return out
}
