package signals

// The vocabularies of a frame are fixed lists of words. A word's code on the wire is its 1-based position in its list,
// and zero is unknown, so a code that no word has is kept as it came and is never read as a known one. A list is only
// appended to, which keeps every code of an earlier version. Each list comes from a function that returns a new slice
// each time, because the SDK has no package variables, and the host's generator of the kit's vocabulary file reads
// them.
//
// The severity of a log line or an event is the one scale of package severity, and its code is severity.Rank.

// Kind is what a frame holds: the shape of its fields and the rules it is checked by.
type Kind string

const (
	// KindSeries is the values of one signal for one subject over time.
	KindSeries Kind = "series"
	// KindNumeric is the current value of one signal for each of many subjects, one row for each.
	KindNumeric Kind = "numeric"
	// KindLogs is log lines.
	KindLogs Kind = "logs"
	// KindEvents is events.
	KindEvents Kind = "events"
)

// Kinds returns the kinds in code order.
func Kinds() []Kind { return []Kind{KindSeries, KindNumeric, KindLogs, KindEvents} }

// Code returns the wire code of k, and 0 when k is not a kind.
func (k Kind) Code() int { return codeOf(k, Kinds()) }

// KindFromCode returns the kind with the wire code, and the empty text for a code that no kind has.
func KindFromCode(code int) Kind { return wordOf(code, Kinds()) }

// FieldType is the type of the values of a field.
type FieldType string

const (
	// TypeTime is an instant: int64 microseconds since the Unix epoch, UTC.
	TypeTime FieldType = "time"
	// TypeNumber is a float64 that is finite.
	TypeNumber FieldType = "number"
	// TypeInt is an int64.
	TypeInt FieldType = "int"
	// TypeString is bytes, UTF-8 where the field is read as text.
	TypeString FieldType = "string"
	// TypeBool is a bool.
	TypeBool FieldType = "bool"
	// TypeEnum is a code in a vocabulary that the field's place in its kind names.
	TypeEnum FieldType = "enum"
	// TypeSubject is the number of an entry of the subject table.
	TypeSubject FieldType = "subject"
	// TypeSource is the number of an entry of the log source table.
	TypeSource FieldType = "source"
)

// FieldTypes returns the field types in code order.
func FieldTypes() []FieldType {
	return []FieldType{TypeTime, TypeNumber, TypeInt, TypeString, TypeBool, TypeEnum, TypeSubject, TypeSource}
}

// Code returns the wire code of t, and 0 when t is not a field type.
func (t FieldType) Code() int { return codeOf(t, FieldTypes()) }

// FieldTypeFromCode returns the field type with the wire code, and the empty text for a code that none has.
func FieldTypeFromCode(code int) FieldType { return wordOf(code, FieldTypes()) }

// Status is what a source says of a read: the finite statuses. A frame has one, and a row of a numeric frame has
// one too. A status that is not ok says that there is no value.
type Status string

const (
	// StatusOK means the value is there.
	StatusOK Status = "ok"
	// StatusMissing means the source has no value for the subject.
	StatusMissing Status = "missing"
	// StatusUnsupported means the source cannot answer for the subject or the signal.
	StatusUnsupported Status = "unsupported"
	// StatusDenied means the caller may not read it.
	StatusDenied Status = "denied"
	// StatusInvalidContext means the request's context does not fit the source.
	StatusInvalidContext Status = "invalid_context"
	// StatusInvalidMapping means the mapping from the subject to the source's own terms is wrong.
	StatusInvalidMapping Status = "invalid_mapping"
	// StatusAmbiguous means more than one thing in the source matches the subject.
	StatusAmbiguous Status = "ambiguous"
	// StatusFailed means the read failed.
	StatusFailed Status = "failed"
)

// Statuses returns the statuses in code order, with StatusOK first.
func Statuses() []Status {
	return []Status{
		StatusOK, StatusMissing, StatusUnsupported, StatusDenied, StatusInvalidContext, StatusInvalidMapping,
		StatusAmbiguous, StatusFailed,
	}
}

// Code returns the wire code of s, and 0 when s is not a status.
func (s Status) Code() int { return codeOf(s, Statuses()) }

// StatusFromCode returns the status with the wire code, and the empty text for a code that none has.
func StatusFromCode(code int) Status { return wordOf(code, Statuses()) }

// IdentityScope says what a source matched a resource by.
type IdentityScope string

const (
	// ScopeIncarnation means the source matched the resource's uid, so a recreated object is another one.
	ScopeIncarnation IdentityScope = "incarnation"
	// ScopeName means the source matched the resource's name, so a recreated object is the same one.
	ScopeName IdentityScope = "name"
)

// IdentityScopes returns the identity scopes in code order.
func IdentityScopes() []IdentityScope { return []IdentityScope{ScopeIncarnation, ScopeName} }

// Code returns the wire code of s, and 0 when s is not an identity scope.
func (s IdentityScope) Code() int { return codeOf(s, IdentityScopes()) }

// IdentityScopeFromCode returns the identity scope with the wire code, and the empty text for a code that none has.
func IdentityScopeFromCode(code int) IdentityScope { return wordOf(code, IdentityScopes()) }

// Cause is a bound that cut or changed what a frame holds. It has the shape of the cause of a truncated graph read.
type Cause string

const (
	// CauseRows means the cap on rows left a row out.
	CauseRows Cause = "rows"
	// CauseBytes means a cap on bytes cut a text or left a row out.
	CauseBytes Cause = "bytes"
	// CauseBudget means a flow budget of a stream left something out.
	CauseBudget Cause = "budget"
	// CauseUTF8 means bytes that were not UTF-8, or control or format characters, were replaced by U+FFFD.
	CauseUTF8 Cause = "utf8"
	// CauseClockSkew means a source time ahead of the host's clock was clamped to it.
	CauseClockSkew Cause = "clockSkew"
)

// Causes returns the causes in code order.
func Causes() []Cause {
	return []Cause{CauseRows, CauseBytes, CauseBudget, CauseUTF8, CauseClockSkew}
}

// Code returns the wire code of c, and 0 when c is not a cause.
func (c Cause) Code() int { return codeOf(c, Causes()) }

// CauseFromCode returns the cause with the wire code, and the empty text for a code that none has.
func CauseFromCode(code int) Cause { return wordOf(code, Causes()) }

// LogOrigin says where a log line came from.
type LogOrigin string

const (
	// OriginCurrent is a line of the source's current instance.
	OriginCurrent LogOrigin = "current"
	// OriginPrevious is a line of the instance before the current one.
	OriginPrevious LogOrigin = "previous"
	// OriginSystem is a line that the SDK wrote itself, such as a lifecycle marker.
	OriginSystem LogOrigin = "system"
)

// LogOrigins returns the log origins in code order.
func LogOrigins() []LogOrigin { return []LogOrigin{OriginCurrent, OriginPrevious, OriginSystem} }

// Code returns the wire code of o, and 0 when o is not a log origin.
func (o LogOrigin) Code() int { return codeOf(o, LogOrigins()) }

// LogOriginFromCode returns the log origin with the wire code, and the empty text for a code that none has.
func LogOriginFromCode(code int) LogOrigin { return wordOf(code, LogOrigins()) }

// codeOf returns the 1-based position of word in list, and 0 when it is not in it.
func codeOf[W comparable](word W, list []W) int {
	for i, item := range list {
		if item == word {
			return i + 1
		}
	}
	return 0
}

// wordOf returns the word at the 1-based position code in list, and the zero word when there is none.
func wordOf[W any](code int, list []W) W {
	if code < 1 || code > len(list) {
		var none W
		return none
	}
	return list[code-1]
}
