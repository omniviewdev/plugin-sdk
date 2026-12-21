package promql

import (
	"slices"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
)

// Decode reads the body of an answer of the Prometheus HTTP API, a vector or a matrix, into frames.
//
// A vector is the answer to a current read, and it becomes one numeric frame with a row for each subject of the
// request, in the order that the request has them. A row has a value when one series maps to its subject and its sample
// is a number that is not older than the read allows. A subject that no series maps to is missing. A subject that more
// than one series maps to is ambiguous, because a numeric frame holds one value for a subject, and nothing is summed or
// picked.
//
// A matrix is the answer to a range, and it becomes one series frame for each series that maps to a subject. A read
// with a step is a grid, and a slot of it that has no sample is a null. A read with no step keeps the source's own
// times. A subject that no series maps to is said once, by a frame of the status missing that follows the series.
//
// NaN, +Inf and -Inf, and the stale marker that the API writes as NaN, are never a value, and never zero: they are a
// null. A series is a frame of its own, with its labels on its value field, and two series of one subject stay two
// frames. Of the series of one subject at most signals.MaxSeriesPerSubject are kept, the first by sorted labels, and
// the frames that are kept say so with the cause signals.CauseBudget. The frames of an answer hold at most
// signals.MaxPoints rows and signals.MaxResponseBytes between them, as the host admits no more, and a series that
// would take them past it is left out, with the cause signals.CauseRows or signals.CauseBytes on the frames that are
// kept. A label that a frame may not hold is left out and said with signals.CauseBytes.
//
// An answer whose status is error, a body that is not an answer of the API, and a result that is not a signal's, are
// refused with an *Error that says what it means to the provider. Nothing of the body's text is in it. The refusal is
// whole: no frame comes with it. A frame that comes is made with the builder, so it passes signals.Frame.Validate.
//
// The body is read once. A point costs no allocation but the growth of a column.
func Decode(body []byte, request Request) ([]signals.Frame, error) {
	read, refused := request.plan()
	if refused != nil {
		return nil, refused
	}
	d := decoder{scan: scanner{b: body, pos: 0}, request: &request, read: read, resultAt: -1}
	frames, refused := d.run()
	if refused != nil {
		return nil, refused
	}
	return frames, nil
}

// answerStatus is the status of an answer of the API.
type answerStatus uint8

const (
	statusNone answerStatus = iota
	statusSuccess
	statusFailure
)

// resultType is the type of the result of an answer of the API.
type resultType uint8

const (
	typeNone resultType = iota
	typeVector
	typeMatrix
	typeOther
)

// decoder is the state of one Decode.
type decoder struct {
	scan    scanner
	request *Request
	read    read

	// status and failure are what the answer says of itself. failure is what the answer's type says the failure was.
	status  answerStatus
	failure ErrorKind
	// typ is the result type, and resultAt is where the result is in the body when it came before the type, and -1
	// when it did not. resultSeen is whether the answer had one.
	typ        resultType
	resultAt   int
	resultSeen bool
	// err is the first refusal that is not the body's shape.
	err *Error

	// labels is the labels of the series that is read.
	labels []signals.Label

	vector []vectorRow
	matrix matrixState
}

// refuse remembers the first refusal, and returns false, for a reader that cannot go on.
func (d *decoder) refuse(kind ErrorKind, detail string) bool {
	if d.err == nil {
		d.err = refuse(kind, detail)
	}
	return false
}

// run reads the answer.
func (d *decoder) run() ([]signals.Frame, *Error) {
	ok := d.scan.members(d.envelope) && d.scan.atEnd()
	if d.status == statusFailure {
		return nil, refuse(d.failure, "the source answered with an error")
	}
	switch {
	case d.err != nil:
		return nil, d.err
	case !ok || d.status != statusSuccess || !d.resultSeen:
		return nil, malformed()
	}
	if d.typ == typeVector {
		return d.assembleVector()
	}
	return d.assembleMatrix()
}

// envelope reads a member of the answer.
func (d *decoder) envelope(key []byte, escaped bool) bool {
	if escaped {
		return d.scan.skip(0)
	}
	switch string(key) {
	case "status":
		return d.readStatus()
	case "errorType":
		return d.readErrorType()
	case "data":
		return d.scan.members(d.data) && d.settleResult()
	default:
		return d.scan.skip(0)
	}
}

func (d *decoder) readStatus() bool {
	word, ok := d.scan.plain()
	if !ok || d.status != statusNone {
		return false
	}
	switch string(word) {
	case "success":
		d.status = statusSuccess
	case "error":
		d.status = statusFailure
		if d.failure == "" {
			d.failure = Unavailable
		}
	default:
		return false
	}
	return true
}

// readErrorType reads what the source says that the failure was. Only a bad query is the caller's: the other types are
// the source's own trouble. The text itself is never kept.
func (d *decoder) readErrorType() bool {
	word, escaped, ok := d.scan.text()
	if !ok {
		return false
	}
	d.failure = Unavailable
	if !escaped && string(word) == "bad_data" {
		d.failure = InvalidQuery
	}
	return true
}

// data reads a member of the answer's data.
func (d *decoder) data(key []byte, escaped bool) bool {
	if escaped {
		return d.scan.skip(0)
	}
	switch string(key) {
	case "resultType":
		return d.readType()
	case "result":
		if d.resultSeen {
			return false
		}
		d.resultSeen = true
		if d.typ == typeNone {
			// The type comes later in the data, so the result is read when it has.
			d.resultAt = d.scan.pos
			return d.scan.skip(0)
		}
		return d.result()
	default:
		return d.scan.skip(0)
	}
}

// readType reads the result type, and refuses at once a type that is not a signal's, and one that the read does not ask
// for.
func (d *decoder) readType() bool {
	word, ok := d.scan.plain()
	if !ok || d.typ != typeNone {
		return false
	}
	switch string(word) {
	case "vector":
		d.typ = typeVector
	case "matrix":
		d.typ = typeMatrix
	default:
		d.typ = typeOther
		return d.refuse(InvalidResult, "the result of the answer is a scalar, a string or a type that is not a signal's")
	}
	if (d.typ == typeVector) != d.read.vector {
		return d.refuse(InvalidResult, "the type of the result is not the one that the read asks for")
	}
	return true
}

// settleResult reads a result that came before its type, now that the data is read.
func (d *decoder) settleResult() bool {
	if d.resultAt < 0 {
		return true
	}
	if d.typ == typeNone {
		return false
	}
	end := d.scan.pos
	d.scan.pos = d.resultAt
	ok := d.result()
	d.scan.pos = end
	return ok
}

// result reads the result.
func (d *decoder) result() bool {
	// A source that has no series may write null for none.
	none := d.scan.peek() == 'n'
	if d.typ == typeVector {
		d.vector = make([]vectorRow, len(d.request.Subjects))
		return (none && d.scan.word()) || d.scan.elements(d.vectorSeries)
	}
	d.matrix.init(d)
	return (none && d.scan.word()) || d.scan.elements(d.matrixSeries)
}

// metric reads the labels of a series into d.labels, sorted by key.
func (d *decoder) metric() bool {
	d.labels = d.labels[:0]
	ok := d.scan.members(func(key []byte, escaped bool) bool {
		name, ok := unquote(key, escaped)
		if !ok {
			return false
		}
		raw, escapedValue, ok := d.scan.text()
		if !ok {
			return false
		}
		value, ok := unquote(raw, escapedValue)
		d.labels = append(d.labels, signals.Label{Key: name, Value: value})
		return ok
	})
	if !ok {
		return false
	}
	slices.SortFunc(d.labels, func(a, b signals.Label) int { return compareText(a.Key, b.Key) })
	for i := 1; i < len(d.labels); i++ {
		if d.labels[i].Key == d.labels[i-1].Key {
			return false
		}
	}
	return true
}

// subjectOf maps the series that is read to its subject, and says whether it is one of the query's.
func (d *decoder) subjectOf() (int, bool, bool) {
	subject, ours := d.request.Match(d.labels)
	if !ours {
		return 0, false, true
	}
	if subject < 0 || subject >= len(d.request.Subjects) {
		return 0, false, d.refuse(InvalidRequest, "the request maps a series to a subject that it does not have")
	}
	return subject, true, true
}
