package promql

import (
	"slices"
	"strings"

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
// kept. A series whose labels a frame may not hold, which is more than signals.MaxLabels of them or a key or a value
// over its cap, is not matched at all and not kept, and every frame says so with signals.CauseBytes. A text that is
// not UTF-8 is repaired before Match sees it, and the frames say so with signals.CauseUTF8. A time that has a digit
// past the microsecond that is not zero is refused, and a sample is never put in a slot that is not its own.
//
// An answer whose status is error, a body that is not an answer of the API, and a result that is not a signal's, are
// refused with an *Error that says what it means to the provider. Nothing of the body's text is in it. The refusal is
// whole: no frame comes with it. A frame that comes is made with the builder, so it passes signals.Frame.Validate. A
// member that the answer repeats is refused, so that no member is read twice.
//
// The body is untrusted. A body longer than signals.MaxResponseBytes is refused before it is read, and a provider reads
// no more than that from the source, so that it never holds more. The decoder holds at most what a response may:
// signals.MaxSeriesPerSubject records of series for a subject, which hold no sample, and the labels and samples of the
// one series that it is reading. A matrix is read in two passes: the first chooses the first series of each subject by
// sorted labels, and the second gives out the budget of signals.MaxPoints rows to the chosen ones in the order of the
// subjects and labels, and reads their samples again from the body, so that what is kept does not depend on the order
// that the series come in. A series that would pass a bound is not kept, and the frames say so. Data that comes before
// its status and a result that comes before its type are passed over and read again, once. A point costs no
// allocation but the growth of a column.
func Decode(body []byte, request Request) ([]signals.Frame, error) {
	read, refused := request.plan()
	if refused != nil {
		return nil, refused
	}
	if len(body) > signals.MaxResponseBytes {
		return nil, refuse(InvalidResult, "the body is longer than a response may be")
	}
	d := decoder{scan: scanner{b: body, pos: 0, inexact: false}, request: &request, read: read, resultAt: -1, dataAt: -1}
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
	// when it did not. resultSeen is whether the answer had one. dataAt is where the data is in the body when it came
	// before the status, and -1 when it did not.
	typ        resultType
	resultAt   int
	resultSeen bool
	dataAt     int
	// members says which members of the answer were read, so that none is read twice, and duplicate is the refusal of
	// the first that was met again, which wins over what the answer says of itself.
	members   uint8
	duplicate *Error
	// err is the first refusal that is not the body's shape.
	err *Error

	// labels is the labels of the series that is read. refused is whether the series has an identity that a frame may
	// not hold, which is more labels than a frame has or a label over its cap, and repaired is whether a text of it
	// was not UTF-8.
	labels   []signals.Label
	refused  bool
	repaired bool
	// cuts are the causes of what the answer left out, which every frame says.
	cuts causeSet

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

// The members of an answer that are read once.
const (
	memberStatus uint8 = 1 << iota
	memberErrorType
	memberError
	memberData
	memberResultType
	memberResult
)

// repeat refuses the answer for a member that it has twice.
func (d *decoder) repeat(detail string) bool {
	if d.duplicate == nil {
		d.duplicate = refuse(InvalidResult, detail)
	}
	return d.refuse(InvalidResult, detail)
}

// first marks a member as read, and refuses the answer when it was read already.
func (d *decoder) first(member uint8) bool {
	if d.members&member != 0 {
		return d.repeat("the answer repeats a member")
	}
	d.members |= member
	return true
}

// run reads the answer.
func (d *decoder) run() ([]signals.Frame, *Error) {
	ok := d.scan.members(d.envelope) && d.scan.atEnd()
	if ok && d.status == statusSuccess && d.dataAt >= 0 {
		// The data came before the status, so it was passed over, and is read now that it is known to be wanted.
		d.scan.pos = d.dataAt
		ok = d.readData()
	}
	if d.duplicate != nil {
		// A member that is repeated is refused whatever the answer says, so a failed answer cannot hide it.
		return nil, d.duplicate
	}
	if d.status == statusFailure {
		return nil, refuse(d.failure, "the source answered with an error")
	}
	if d.scan.inexact && d.err == nil {
		d.err = refuse(InvalidResult, "a time of the answer has more places than a microsecond")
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
		return d.first(memberStatus) && d.readStatus()
	case "errorType":
		return d.first(memberErrorType) && d.readErrorType()
	case "error":
		return d.first(memberError) && d.scan.skip(0)
	case "data":
		if !d.first(memberData) {
			return false
		}
		switch d.status {
		case statusFailure:
			// An answer that failed has no data that is wanted, and what it holds is nobody's to read.
			return d.scan.skip(0)
		case statusNone:
			// The status is not known yet, so the data is passed over and read when it is.
			d.dataAt = d.scan.pos
			return d.scan.skip(0)
		case statusSuccess:
			return d.readData()
		}
		return false
	default:
		return d.scan.skip(0)
	}
}

// readData reads the data of an answer that succeeded.
func (d *decoder) readData() bool {
	if d.scan.peek() == 'n' {
		// No data is no result, and the answer is refused for it when it is all read.
		return d.scan.word()
	}
	return d.scan.members(d.data) && d.settleResult()
}

func (d *decoder) readStatus() bool {
	word, ok := d.scan.plain()
	if !ok {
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
		return d.first(memberResultType) && d.readType()
	case "result":
		if !d.first(memberResult) {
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
	if !ok {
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
	end, at := d.scan.pos, d.resultAt
	d.resultAt = -1
	d.scan.pos = at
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

// rawFactor is how many bytes of a body an escaped byte of a label may take: \u00e9 is six, and is two bytes.
const rawFactor = 6

// metric reads the labels of a series into d.labels, sorted by key, and sets d.refused when the series has an identity
// that a frame may not hold: more labels than the cap, a key or a value over its cap, or a key that two labels have.
// The count and the length of what is read are checked before a label is unquoted or copied, so that a series whose
// labels are large holds none of them. A text that is not UTF-8 is repaired, and d.repaired says so.
func (d *decoder) metric() bool {
	d.labels = d.labels[:0]
	d.refused, d.repaired = false, false
	count := 0
	ok := d.scan.members(func(key []byte, escaped bool) bool {
		count++
		return d.label(count, key, escaped)
	})
	if !ok {
		return false
	}
	slices.SortFunc(d.labels, func(a, b signals.Label) int { return strings.Compare(a.Key, b.Key) })
	for i := 1; i < len(d.labels); i++ {
		d.refused = d.refused || d.labels[i].Key == d.labels[i-1].Key
	}
	return true
}

// label reads the value of the label that has the key given, which is the count'th of its series, and adds it to
// d.labels unless the series is refused. It returns false only for a body that is not JSON.
func (d *decoder) label(count int, key []byte, escaped bool) bool {
	raw, escapedValue, ok := d.scan.text()
	switch {
	case !ok:
		return false
	case d.refused:
		return true
	case count > signals.MaxLabels || len(key) > rawFactor*signals.MaxLabelKeyBytes ||
		len(raw) > rawFactor*signals.MaxLabelValueBytes:
		d.refused = true
		return true
	}
	name, ok := unquote(key, escaped)
	if !ok {
		return false
	}
	value, ok := unquote(raw, escapedValue)
	if !ok {
		return false
	}
	if !fits(name, value) {
		d.refused = true
		return true
	}
	name, keyRepaired := repair(name)
	value, valueRepaired := repair(value)
	d.repaired = d.repaired || keyRepaired || valueRepaired
	// The text that a frame holds is the repaired one, which is longer, so it is held to its caps again.
	if !fits(name, value) {
		d.refused = true
		return true
	}
	d.labels = append(d.labels, signals.Label{Key: name, Value: value})
	return true
}

// fits reports whether a label is within the caps of the label of a frame.
func fits(key, value string) bool {
	return len(key) <= signals.MaxLabelKeyBytes && len(value) <= signals.MaxLabelValueBytes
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
