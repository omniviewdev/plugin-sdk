package signals

import "github.com/omniviewdev/plugin-sdk/pkg/severity"

// The roles of the fields of the kinds. A field's role is the name that its kind gives it, which is the field's name
// except for a value field, which is named by its signal.
const (
	roleTime       = "time"
	roleValue      = "value"
	roleSubject    = "subject"
	roleStatus     = "status"
	roleObservedAt = "observedAt"
	roleBody       = "body"
	roleSeverity   = "severity"
	roleSource     = "source"
	roleOrigin     = "origin"
	roleReplay     = "replay"
	roleLast       = "last"
	roleReason     = "reason"
	roleMessage    = "message"
	roleCount      = "count"
	roleID         = "id"
)

// The places of the fields of each kind: the order that a frame of the kind holds its fields in.
const (
	seriesTime = iota
	seriesValue
)

const (
	numericSubject = iota
	numericValue
	numericStatus
	numericObservedAt
)

const (
	logsTime = iota
	logsBody
	logsSeverity
	logsSource
	logsOrigin
	logsReplay
)

const (
	eventsTime = iota
	eventsLast
	eventsSeverity
	eventsReason
	eventsMessage
	eventsSubject
	eventsCount
	eventsID
	eventsOrigin
)

// maxFields is the most fields that a kind has.
const maxFields = 9

// fieldSpec is one field that a kind has, and what the kind allows of it.
type fieldSpec struct {
	// role is the name of the field, or "value" for the field that its signal names.
	role string
	// signal is true for a field that is named by its signal, which has any name that a field may have.
	signal bool
	// typ is the type of the field.
	typ FieldType
	// null is true when the field may hold nulls.
	null bool
	// codes is the number of words in the vocabulary of an enum field.
	codes int
	// bytes is the most bytes that a value of a string field has.
	bytes uint32
	// unit is true for a field that has a unit: a number or an int.
	unit bool
	// labels is true for the field that may have labels.
	labels bool
	// body is true for the field that holds the bodies of log lines, whose values are held to the log body rule.
	body bool
}

// schema is what a kind is: its fields, in order, and the rules that its frames follow beyond those of every frame.
type schema struct {
	kind Kind
	// fields holds n fields, and the rest of the array is not used. An array and not a slice, so that a schema is
	// made without an allocation.
	fields [maxFields]fieldSpec
	n      int
	// maxRows is the most rows that a frame of the kind has.
	maxRows int
	// scoped is true when a frame of the kind may have an identity scope.
	scoped bool
	// series is true when a frame of the kind may have a window and an observed time.
	series bool
}

// newSchema returns the schema of a kind that has the fields, with the most rows that a frame of it has.
func newSchema(kind Kind, maxRows int, fields ...fieldSpec) schema {
	s := schema{kind: kind, n: len(fields), maxRows: maxRows}
	copy(s.fields[:], fields)
	return s
}

// schemaOf returns the schema of a kind, and false for text that is not a kind.
func schemaOf(kind Kind) (schema, bool) {
	switch kind {
	case KindSeries:
		return seriesSchema(), true
	case KindNumeric:
		return numericSchema(), true
	case KindLogs:
		return logsSchema(), true
	case KindEvents:
		return eventsSchema(), true
	default:
		return schema{}, false
	}
}

func seriesSchema() schema {
	s := newSchema(KindSeries, MaxPoints,
		fieldSpec{role: roleTime, typ: TypeTime},
		fieldSpec{role: roleValue, signal: true, typ: TypeNumber, null: true, unit: true, labels: true},
	)
	s.scoped, s.series = true, true
	return s
}

func numericSchema() schema {
	s := newSchema(KindNumeric, MaxSubjects,
		fieldSpec{role: roleSubject, typ: TypeSubject},
		fieldSpec{role: roleValue, signal: true, typ: TypeNumber, null: true, unit: true},
		fieldSpec{role: roleStatus, typ: TypeEnum, codes: len(Statuses())},
		fieldSpec{role: roleObservedAt, typ: TypeTime, null: true},
	)
	s.scoped = true
	return s
}

func logsSchema() schema {
	return newSchema(KindLogs, MaxRows,
		fieldSpec{role: roleTime, typ: TypeTime},
		fieldSpec{role: roleBody, typ: TypeString, bytes: MaxLogBodyBytes, body: true},
		fieldSpec{role: roleSeverity, typ: TypeEnum, null: true, codes: severity.Fatal.Rank()},
		fieldSpec{role: roleSource, typ: TypeSource},
		fieldSpec{role: roleOrigin, typ: TypeEnum, codes: len(LogOrigins())},
		fieldSpec{role: roleReplay, typ: TypeBool},
	)
}

func eventsSchema() schema {
	return newSchema(KindEvents, MaxRows,
		fieldSpec{role: roleTime, typ: TypeTime},
		fieldSpec{role: roleLast, typ: TypeTime, null: true},
		fieldSpec{role: roleSeverity, typ: TypeEnum, codes: severity.Fatal.Rank()},
		fieldSpec{role: roleReason, typ: TypeString, bytes: MaxStringBytes},
		fieldSpec{role: roleMessage, typ: TypeString, bytes: MaxStringBytes},
		fieldSpec{role: roleSubject, typ: TypeSubject},
		fieldSpec{role: roleCount, typ: TypeInt, null: true, unit: true},
		fieldSpec{role: roleID, typ: TypeString, bytes: MaxStringBytes},
		fieldSpec{role: roleOrigin, typ: TypeString, bytes: MaxStringBytes},
	)
}
