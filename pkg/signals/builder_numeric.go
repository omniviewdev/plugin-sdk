package signals

import (
	"math"

	"github.com/omniviewdev/plugin-sdk/pkg/signals/unit"
)

// NumericSpec describes a numeric frame: the one signal that its rows hold the current value of, and what the frame
// says about itself. A numeric frame has a row for each subject, and the caller adds the subjects with AddSubject
// before it adds their rows.
type NumericSpec struct {
	// Source says where the data came from.
	Source Source
	// Stream makes the frame a stream frame. Nil makes it a query frame.
	Stream *Stream
	// Rows is the number of rows that the caller expects, which is optional, and at most MaxSubjects.
	Rows int
	// Signal is the id of the signal, which is the name of the value field. It is not empty and at most MaxNameBytes.
	Signal string
	// Display is the name of the signal for people. It is optional.
	Display string
	// Unit is the unit of the values. The zero value is unit.None.
	Unit unit.ID
	// IdentityScope says what the source matched the subjects by. It is optional.
	IdentityScope IdentityScope
}

// NumericBuilder builds a numeric frame: the current value of one signal for each of many subjects, a row for each.
type NumericBuilder struct {
	base
	head     fieldHead
	subject  []uint32
	value    column[float64]
	status   []uint16
	observed column[int64]
}

// NewNumeric starts a numeric frame.
func NewNumeric(spec NumericSpec) *NumericBuilder {
	b := &NumericBuilder{}
	b.init(KindNumeric, spec.Source, spec.Stream)
	b.meta.IdentityScope = b.scope(spec.IdentityScope)
	b.head = b.describe(spec.Signal, spec.Display, spec.Unit, nil)
	rows := b.presize(spec.Rows)
	b.value.size(rows)
	b.observed.size(rows)
	if rows > 0 {
		b.subject = make([]uint32, 0, rows)
		b.status = make([]uint16, 0, rows)
	}
	return b
}

// Value adds the row of a subject that has a value, with the status ok. It refuses a value that is NaN or infinite,
// and a time that is beyond MaxSafeInt. The subject is the number that AddSubject gave. The time is when the source
// measured the value, in microseconds, and never when the host received it, and zero says that there is none.
func (b *NumericBuilder) Value(subject uint32, v float64, observedAt int64) {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		b.fail(RuleNumber, roleValue, b.rows, "a number is NaN or infinite, and a status says that there is no value")
		return
	}
	b.add(subject, v, StatusOK, observedAt)
}

// NoValue adds the row of a subject that has no value, with the status that says why. The status is not ok: a row whose
// status is ok has a value.
func (b *NumericBuilder) NoValue(subject uint32, status Status, observedAt int64) {
	if status == StatusOK {
		b.fail(RuleStatusValue, roleStatus, b.rows, "a row whose status is ok has no value")
		return
	}
	b.add(subject, 0, status, observedAt)
}

func (b *NumericBuilder) add(subject uint32, v float64, status Status, observedAt int64) {
	code := status.Code()
	if code == 0 {
		b.fail(RuleEnum, roleStatus, b.rows, "the status of the row is not a status")
		return
	}
	if !safeInt(observedAt) {
		b.fail(RuleSafeInt, roleObservedAt, b.rows, "a time is beyond the range that a window holds")
		return
	}
	if !b.admit(0) {
		return
	}
	b.subject = append(b.subject, subject)
	b.status = append(b.status, code16(code))
	if status == StatusOK {
		b.value.push(v)
	} else {
		b.value.pushNull()
	}
	if observedAt != 0 {
		b.observed.push(observedAt)
	} else {
		b.observed.pushNull()
	}
}

// Frame makes the frame, or returns the first refusal. The builder cannot be used after it.
func (b *NumericBuilder) Frame() (Frame, error) {
	fields := make([]Field, b.schema.n)
	fields[numericSubject] = Field{Name: roleSubject, Type: TypeSubject, Refs: b.subject}
	fields[numericValue] = Field{
		Name: b.head.name, Display: b.head.display, Type: TypeNumber, Unit: b.head.unit,
		Valid: b.value.valid.bytes(), Numbers: b.value.vals,
	}
	fields[numericStatus] = Field{Name: roleStatus, Type: TypeEnum, Codes: b.status}
	fields[numericObservedAt] = Field{
		Name: roleObservedAt, Type: TypeTime, Valid: b.observed.valid.bytes(), Times: b.observed.vals,
	}
	return b.finish(fields)
}
