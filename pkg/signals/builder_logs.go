package signals

import "github.com/omniviewdev/plugin-sdk/pkg/severity"

// LogsSpec describes a logs frame. Its lines name log sources, which the caller adds with AddSource, and the subjects
// that the sources are about, which it adds with AddSubject, before it adds the lines.
type LogsSpec struct {
	// Source says where the data came from.
	Source Source
	// Stream makes the frame a stream frame. Nil makes it a query frame.
	Stream *Stream
	// Rows is the number of lines that the caller expects, which is optional, and at most MaxRows.
	Rows int
	// Bytes is the number of bytes of bodies that the caller expects, which is optional, and at most MaxResponseBytes.
	// The bodies are one blob, and with Bytes it is made once. Without it the blob grows as lines come, and growing
	// a blob of a megabyte copies about four times its size.
	Bytes int
}

// Line is one log line.
type Line struct {
	// Source is the number that AddSource gave to the line's source.
	Source uint32
	// Time is when the line was written, or when the provider read it, as its source's entry says, in microseconds. Zero
	// says that the line has none, which a continuation piece of a long line has.
	Time int64
	// Body is the bytes that the source wrote. It is copied, and it keeps its bytes: nothing checks that they are UTF-8.
	// A body over MaxLogBodyBytes is cut, and the SDK's log reader splits a long line before it gets here.
	Body []byte
	// Severity is the line's severity. The zero value says that it has none, which is a null in the frame.
	Severity severity.Severity
	// Origin says where the line came from. The zero value is OriginCurrent.
	Origin LogOrigin
	// Replay is true for a line that the source already held when its stream opened.
	Replay bool
}

// LogsBuilder builds a logs frame. The lines are in the order that they are added in, which is read order for each of
// their sources, and no order across sources is asked for.
type LogsBuilder struct {
	base
	times    []int64
	body     textColumn
	severity column[uint16]
	source   []uint32
	origin   []uint16
	replay   bitset
	// sourceIDs holds the id of each source that was added, and whether the text rule changed it, so that two ids that
	// the repair makes one are not both added.
	sourceIDs map[string]bool
}

// NewLogs starts a logs frame.
func NewLogs(spec LogsSpec) *LogsBuilder {
	b := &LogsBuilder{}
	b.init(KindLogs, spec.Source, spec.Stream)
	rows := b.presize(spec.Rows)
	b.body.size(rows)
	if bytes := min(max(spec.Bytes, 0), MaxResponseBytes); bytes > 0 {
		b.body.blob = make([]byte, 0, bytes)
	}
	b.severity.size(rows)
	b.replay.size(rows)
	if rows > 0 {
		b.times = make([]int64, 0, rows)
		b.source = make([]uint32, 0, rows)
		b.origin = make([]uint16, 0, rows)
	}
	return b
}

// AddSource adds a log source to the frame's table, and returns its number, which a line holds. The entry is about
// the subject with the number that AddSubject gave, and says whether the times of its lines are when the source wrote
// them. A source is refused, and nothing is added, when its id is empty or too long or a label breaks a cap of the
// labels of a source, or when its id, once the text rule has repaired it, is the id of a source that was added before
// (two ids that differ only by what a repair replaces would be one id to a host). The refusal is an *Error that the
// caller handles by dropping that source, and it is not a refusal of the frame. Text that is not UTF-8, or that holds
// a character that the text rule refuses, is repaired, as the builder does. Two ids that are equal and were not
// repaired are as they always were: nothing holds ids to be unique but this case.
func (b *LogsBuilder) AddSource(id string, subject uint32, timesAreSource bool, labels ...Label) (uint32, error) {
	if b.done {
		return 0, ErrBuilderUsed
	}
	id, idChanged := cleaned(id)
	if repaired, taken := b.sourceIDs[id]; taken && (repaired || idChanged) {
		return 0, refuseFrame(RuleSourceEntry, "the id of the log source is the id of another after the repair of text")
	}
	labels, labelsChanged := cleanedLabels(labels)
	entry := SourceEntry{ID: id, Subject: subject, Labels: labels, TimesAreSource: timesAreSource}
	if err := checkSourceEntry(&entry); err != nil {
		return 0, err
	}
	if len(b.sources) >= MaxTableEntries {
		return 0, refuseFrame(RuleTableSize, "the table of log sources has as many entries as the cap allows")
	}
	if b.size+sourceEntrySize(&entry) > MaxResponseBytes {
		b.cut(CauseBytes)
		return 0, refuseFrame(RuleSize, "the source would take the frame past the cap on its bytes")
	}
	if idChanged || labelsChanged {
		b.cut(CauseUTF8)
	}
	if b.sourceIDs == nil {
		b.sourceIDs = make(map[string]bool)
	}
	b.sourceIDs[id] = b.sourceIDs[id] || idChanged
	entry.N = b.nextSource
	b.nextSource++
	b.size += sourceEntrySize(&entry)
	b.sources = append(b.sources, entry)
	return entry.N, nil
}

// logBodyOf makes the body of a line: the bytes of the line when the log body rule keeps them, which are not copied,
// and otherwise a copy with the rule applied. A body over its cap is cut between characters and sequences, with the
// marker. What the rule makes of a body that is far over the cap is bounded by the cap, and not by the body.
func logBodyOf(text []byte) (capped[[]byte], bool) {
	if from := LogBodyChange(text); from == len(text) && len(text) <= MaxLogBodyBytes {
		return capped[[]byte]{text: text}, false
	}
	body, repaired, cut := CapLogBody(text, MaxLogBodyBytes)
	if room := MaxLogBodyBytes - len(ellipsis); cut && len(body) > room {
		body = body[:LogBodySplit(body, room)]
	}
	return capped[[]byte]{text: body, marker: cut}, repaired
}

// Line adds a log line. It refuses a time beyond MaxSafeInt, a severity that is not one of the six and an origin that
// is not one of the three, and it cuts a body that is over its cap.
func (b *LogsBuilder) Line(l Line) {
	if !safeInt(l.Time) {
		b.fail(RuleSafeInt, roleTime, b.rows, "a time is beyond the range that a window holds")
		return
	}
	if l.Severity != "" && !l.Severity.Valid() {
		b.fail(RuleEnum, roleSeverity, b.rows, "the severity of the line is not a severity")
		return
	}
	origin := l.Origin
	if origin == "" {
		origin = OriginCurrent
	}
	originCode := origin.Code()
	if originCode == 0 {
		b.fail(RuleEnum, roleOrigin, b.rows, "the origin of the line is not an origin")
		return
	}
	body, repaired := logBodyOf(l.Body)
	if !b.admit(body.width()) {
		return
	}
	if repaired {
		b.cut(CauseUTF8)
	}
	if body.marker {
		b.cut(CauseBytes)
	}
	b.times = append(b.times, l.Time)
	pushText(&b.body, body)
	if l.Severity == "" {
		b.severity.pushNull()
	} else {
		b.severity.push(code16(l.Severity.Rank()))
	}
	b.source = append(b.source, l.Source)
	b.origin = append(b.origin, code16(originCode))
	b.replay.push(l.Replay)
}

// Frame makes the frame, or returns the first refusal. The builder cannot be used after it.
func (b *LogsBuilder) Frame() (Frame, error) {
	fields := make([]Field, b.schema.n)
	fields[logsTime] = Field{Name: roleTime, Type: TypeTime, Times: b.times}
	fields[logsBody] = Field{Name: roleBody, Type: TypeString, Blob: b.body.blob, Offsets: b.body.offs}
	fields[logsSeverity] = Field{
		Name: roleSeverity, Type: TypeEnum, Valid: b.severity.valid.bytes(), Codes: b.severity.vals,
	}
	fields[logsSource] = Field{Name: roleSource, Type: TypeSource, Refs: b.source}
	fields[logsOrigin] = Field{Name: roleOrigin, Type: TypeEnum, Codes: b.origin}
	fields[logsReplay] = Field{Name: roleReplay, Type: TypeBool, Bits: b.replay.bits}
	return b.finish(fields)
}
