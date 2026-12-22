package signals

import "strconv"

// Rule names a rule of the frame contract, which Validate and the builder refuse a frame for breaking. A rule is one
// short word, so that a caller sorts a refusal by it, and the Error that carries it has a sentence for people.
type Rule string

// The rules are in the order that Validate checks them in: the frame's meta, its caps, its fields, its tables and then
// the rules of its kind.
const (
	// RuleVersion is a type version that this package does not read.
	RuleVersion Rule = "version"
	// RuleKind is a kind that is not one of the four.
	RuleKind Rule = "kind"
	// RuleStatus is a status that is not one of the eight.
	RuleStatus Rule = "status"
	// RuleMessage is a message on a frame whose status is ok, or one that is too long or not UTF-8. It is also the rule
	// of a text of a report of a live session, such as why a source failed or why a session ended.
	RuleMessage Rule = "message"
	// RuleIdentityScope is an identity scope that is unknown, or on a frame that has none.
	RuleIdentityScope Rule = "identityScope"
	// RuleSource is a source whose text is too long or not UTF-8, or a native source that names a datasource.
	RuleSource Rule = "source"
	// RuleWindow is a window that a frame may not have, or one that is not a range or is out of bounds.
	RuleWindow Rule = "window"
	// RuleObservedAt is an observed time that a frame may not have, or one out of bounds.
	RuleObservedAt Rule = "observedAt"
	// RuleTruncated is a truncation whose flag and causes disagree, or whose causes are unknown or out of order.
	RuleTruncated Rule = "truncated"
	// RuleStream is a stream frame that is checked without the tables of its session.
	RuleStream Rule = "stream"

	// RuleRows is more rows than a cap allows, or a count of rows that is below zero. It is also the rule of a page of a
	// live session that holds more sources or values than the largest page, and of a count or a limit of a report of a
	// session that is out of its range.
	RuleRows Rule = "rows"
	// RuleTableSize is a table with more entries than MaxTableEntries. It is also the rule of a retirement that names
	// more entries than that, and of a stream frame that would take a session's table past MaxSessionTableEntries.
	RuleTableSize Rule = "tableSize"
	// RuleSize is a frame that holds more bytes than MaxResponseBytes.
	RuleSize Rule = "size"
	// RuleNoData is a frame whose status is not ok that holds rows or fields.
	RuleNoData Rule = "noData"

	// RuleFieldName is a field name that is empty, too long, not UTF-8 or not unique.
	RuleFieldName Rule = "fieldName"
	// RuleDisplay is a display name that is too long or not UTF-8.
	RuleDisplay Rule = "display"
	// RuleFieldType is a field type that is not one of the eight.
	RuleFieldType Rule = "fieldType"
	// RuleColumn is a column that holds values of another type, or has another number of values than the frame has
	// rows, or has stray bits.
	RuleColumn Rule = "column"
	// RuleValidity is a validity bit set of the wrong length, or one with stray bits.
	RuleValidity Rule = "validity"
	// RuleOffsets is the offsets of a string column that do not start at zero, ascend and end at the end of its blob.
	RuleOffsets Rule = "offsets"
	// RuleFields is a set of fields, or an order of them, or a type of one, that is not the one that the kind has.
	RuleFields Rule = "fields"
	// RuleUnit is a unit that is not in the registry, or a unit on a field that has none.
	RuleUnit Rule = "unit"
	// RuleLabels is labels that break a cap, repeat a key, use a key that is refused, or are not on a value field of a
	// series. It is also the rule of a facet of a page of sources, whose keys and values are those of labels.
	RuleLabels Rule = "labels"
	// RuleNull is a null in a field that has none, or a null that holds more than the zero value in its place.
	RuleNull Rule = "null"
	// RuleNumber is a number that is NaN or infinite.
	RuleNumber Rule = "number"
	// RuleSafeInt is an int or a time beyond MaxSafeInt.
	RuleSafeInt Rule = "safeInt"
	// RuleEnum is an enum code that no word has. It is also the rule of a word of a live session that is not in its
	// vocabulary: a source state, a waiting reason, a kind of report or the cause of an end.
	RuleEnum Rule = "enum"
	// RuleStringBytes is a string value longer than its cap.
	RuleStringBytes Rule = "stringBytes"
	// RuleLogBody is the body of a log line that breaks the log body rule: it is not UTF-8, or it holds a control or a
	// format character, or an escape sequence that is not a colour of the list (see MaxLogSGRBytes and LogBodyChange).
	RuleLogBody Rule = "logBody"
	// RuleSubjectRef is a row that names a subject that no table holds.
	RuleSubjectRef Rule = "subjectRef"
	// RuleSourceRef is a row that names a log source that no table holds.
	RuleSourceRef Rule = "sourceRef"

	// RuleSubjectTable is a subject table whose numbers or whose length are wrong.
	RuleSubjectTable Rule = "subjectTable"
	// RuleSubjectEntry is an entry of the subject table that is not a valid subject or has a plugin id that is not.
	RuleSubjectEntry Rule = "subjectEntry"
	// RuleAddressKey is an entry of the subject table whose address key is not the one that its address has.
	RuleAddressKey Rule = "addressKey"
	// RuleSourceTable is a log source table whose numbers are wrong, or one that a frame may not have.
	RuleSourceTable Rule = "sourceTable"
	// RuleSourceEntry is an entry of the log source table that breaks a cap by itself, or names a subject that no table
	// holds. It is also the rule of a source that a session reports, whose id, texts and labels have the caps of an
	// entry's.
	RuleSourceEntry Rule = "sourceEntry"

	// RuleGrid is a time field and a window that disagree about the grid.
	RuleGrid Rule = "grid"
	// RuleTimeOrder is a series whose times do not strictly ascend.
	RuleTimeOrder Rule = "timeOrder"
	// RuleSubjectDuplicate is a subject that two rows of a numeric frame name.
	RuleSubjectDuplicate Rule = "subjectDuplicate"
	// RuleStatusValue is a numeric row whose value is null although its status is ok, or the other way round.
	RuleStatusValue Rule = "statusValue"
	// RuleEventOrder is events that are not newest first.
	RuleEventOrder Rule = "eventOrder"
	// RuleEventID is an event id that is empty or that two rows share.
	RuleEventID Rule = "eventID"
	// RuleEventCount is an event count that is below 1.
	RuleEventCount Rule = "eventCount"

	// RuleApplies is a descriptor that applies to nothing, or a target that is not a provider and a type of the grammar
	// of targets, or is repeated, or too many targets.
	RuleApplies Rule = "applies"
	// RuleDuration is a duration that is out of bounds: the minimum interval of a descriptor, the sample age of a current
	// read or the deadline of a query.
	RuleDuration Rule = "duration"
	// RuleRecipe is a recipe, or the recipes of a query, that break their caps, or one whose text is empty or not UTF-8.
	RuleRecipe Rule = "recipe"
	// RuleCatalog is a catalog that has too many descriptors or bytes, an epoch that is too long, or two descriptors
	// that share an id and a source.
	RuleCatalog Rule = "catalog"
	// RuleRequest is a request that has no connection, or no subject or signal, or more of them than a cap allows, or
	// one that repeats a subject or a signal. It is also the rule of the requests of a live session: an opening, a
	// selection, a request for a page of sources and one for a page of the values of a facet, when a count, a text or a
	// limit of it breaks a cap.
	RuleRequest Rule = "request"
	// RuleCursor is a cursor of a provider that is longer than its cap or is not UTF-8.
	RuleCursor Rule = "cursor"

	// RuleWire is a message or a document that is not the wire form of a frame: a message that holds no frame, or
	// window JSON that is malformed, that has a member a frame does not have or that has a member twice. Only the
	// decoders of the wire refuse a frame by it, and Validate never does.
	RuleWire Rule = "wire"

	// RuleSetting is a form of the settings of a datasource, a datasource or a value of a setting that breaks a cap or
	// the declaration of the form. A secret has no place in a form, so a field that is named as one is refused by it.
	RuleSetting Rule = "setting"
)

// Rules returns every rule, in the order that they are declared in.
func Rules() []Rule {
	return []Rule{
		RuleVersion, RuleKind, RuleStatus, RuleMessage, RuleIdentityScope, RuleSource, RuleWindow, RuleObservedAt,
		RuleTruncated, RuleStream,
		RuleRows, RuleTableSize, RuleSize, RuleNoData,
		RuleFieldName, RuleDisplay, RuleFieldType, RuleColumn, RuleValidity, RuleOffsets, RuleFields, RuleUnit,
		RuleLabels, RuleNull, RuleNumber, RuleSafeInt, RuleEnum, RuleStringBytes, RuleLogBody, RuleSubjectRef, RuleSourceRef,
		RuleSubjectTable, RuleSubjectEntry, RuleAddressKey, RuleSourceTable, RuleSourceEntry,
		RuleGrid, RuleTimeOrder, RuleSubjectDuplicate, RuleStatusValue, RuleEventOrder, RuleEventID, RuleEventCount,
		RuleApplies, RuleDuration, RuleRecipe, RuleCatalog, RuleRequest, RuleCursor,
		RuleWire, RuleSetting,
	}
}

// The names that an Error gives to a table when a rule is broken by one of its entries.
const (
	// TableSubjects is the Field of an Error about an entry of the subject table.
	TableSubjects = "subjects"
	// TableSources is the Field of an Error about an entry of the log source table.
	TableSources = "sources"
)

// NoRow is the Row of an Error that is about no row and no entry.
const NoRow = -1

// Error is a refusal of a frame, or of a part of one, by Validate or by the builder. Every word of it is the host's:
// the sentence is written in this package, and neither it nor Field holds a byte of text that a plugin sent, so an
// Error may go into a log, to a window and to an agent as it is.
type Error struct {
	// Rule is the rule that was broken.
	Rule Rule
	// Field is the role of the field that the rule was broken in: the name that its kind gives it, such as time or
	// value, which is not the name that a plugin gave it. It is TableSubjects or TableSources for a broken entry of a
	// table, and it is empty when the rule is about the frame as a whole.
	Field string
	// Row is the row of the field that the rule was broken in, or the position of the entry in its table. It is NoRow
	// when the rule is about no row.
	Row int
	// Detail says in a sentence what was found wrong, such as "a row whose status is ok has no value", and not the
	// rule that it breaks, which Rule names.
	Detail string
}

// Error returns the sentence, with the rule and where it was broken.
func (e *Error) Error() string {
	text := "signals: " + e.Detail + " (rule " + string(e.Rule)
	if e.Field != "" {
		text += ", field " + e.Field
	}
	if e.Row != NoRow {
		text += ", row " + strconv.Itoa(e.Row)
	}
	return text + ")"
}

// refuse makes an Error. The detail is a sentence of this package, and never holds text of a plugin.
func refuse(rule Rule, field string, row int, detail string) *Error {
	return &Error{Rule: rule, Field: field, Row: row, Detail: detail}
}

// refuseFrame makes an Error about the frame as a whole.
func refuseFrame(rule Rule, detail string) *Error { return refuse(rule, "", NoRow, detail) }
