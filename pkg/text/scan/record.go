package scan

import "github.com/omniviewdev/plugin-sdk/pkg/severity"

// The limits of one line. Past one of them the line is not read further: what was found so far stays, FlagCut is set,
// and the rest is plain text.
const (
	// MaxLine is how many bytes of a line are read, color codes not counted.
	MaxLine = 64 << 10
	// MaxFields is the most fields of a line.
	MaxFields = 256
	// MaxDepth is how deep the objects and lists of a JSON line may nest.
	MaxDepth = 16
	// MaxKey is the longest name of a field, in bytes. The name of a nested field is its whole path.
	MaxKey = 256
	// maxSpans bounds a line that is all punctuation.
	maxSpans = 8192
)

// FormatID names a way of writing log lines.
type FormatID string

// The formats that are built in.
const (
	JSON   FormatID = "json"
	Logfmt FormatID = "logfmt"
	Klog   FormatID = "klog"
	Access FormatID = "access"
	Plain  FormatID = "plain"
)

// Kind is what a piece of text is. A theme gives it a color, and a search compares by it.
type Kind uint8

// The kinds of a piece of text. The first group is what the value of a field can be.
const (
	KindNone Kind = iota
	KindText
	KindNumber
	KindBool
	KindNull
	KindDuration
	KindSize
	KindTime
	KindAddress
	KindID
	KindURL
	KindPath
	KindMethod

	KindMessage
	KindLevel
	KindKey
	KindPunct
	// KindKeyword is a word of a search, such as OR.
	KindKeyword
	// KindEscape is a color code of the writer. It is not drawn.
	KindEscape
)

// String returns the name of the kind.
func (k Kind) String() string {
	names := [...]string{
		KindNone: "none", KindText: "text", KindNumber: "number", KindBool: "bool", KindNull: null,
		KindDuration: "duration", KindSize: "size", KindTime: "time", KindAddress: "address", KindID: "id",
		KindURL: "url", KindPath: "path", KindMethod: "method", KindMessage: "message", KindLevel: "level",
		KindKey: "key", KindPunct: "punct", KindKeyword: "keyword", KindEscape: "escape",
	}
	if int(k) >= len(names) {
		return "none"
	}
	return names[k]
}

// Range is a place in a line, from Start up to End, in bytes.
type Range struct{ Start, End uint32 }

// Text is a text that a line holds. It is a place in the line, or a place in Own when the line writes it in another
// way: with escapes, with color codes inside, or without its unit. Record.Bytes reads it.
type Text struct {
	Range

	Owned bool
}

// Span is the kind of a place in the line, and the style that the writer gave it. The writer's style wins over the
// color of the kind.
type Span struct {
	Range

	Kind Kind
	// Style is the number of an entry of Record.Styles, counted from 1. Zero is a span that the writer did not style.
	Style uint8
}

// Field is a key of a line and its value.
type Field struct {
	Key KeyID
	// At is where the value stands in the line, without its quotes.
	At    Range
	Value Text
	// Kind is one of the first group of kinds.
	Kind Kind
}

// Flags say what a reader of the record must know.
type Flags uint8

const (
	// FlagCut says that the line is over one of the limits, so that not all of it is in the record.
	FlagCut Flags = 1 << iota
	// FlagHidden says that the line holds characters that cannot be seen, such as a control character or one that
	// reverses text, or bytes that are not UTF-8. A view shows them as marks.
	FlagHidden
	// FlagColored says that the line holds color codes.
	FlagColored
	// FlagZoneAssumed says that the line's time names no zone and was read as UTC.
	FlagZoneAssumed
	// FlagLevelDerived says that the line states no level and that it was worked out, as from the status of a request.
	FlagLevelDerived
)

// Record is what one reading of a line finds. It holds places and no text, so it is of use only beside its line.
type Record struct {
	Format FormatID
	// Level is the step that the line says about itself, or the zero value when it says none.
	Level severity.Severity
	// Time is the line's own time in microseconds since the Unix epoch, or zero when it has none.
	Time int64
	// Message is what the line tells a person. It is the whole line when the format marks no part of it, and empty for
	// a JSON line without a message.
	Message Text
	Fields  []Field
	// Spans are in order and do not overlap. What lies between them is plain text.
	Spans  []Span
	Styles []Style
	Flags  Flags
	// Own holds the texts that differ from the line. When the line is colored it begins with the line as a person reads
	// it, up to MaxLine.
	Own []byte

	clean uint32 // how much of Own is the line without its color codes
}

// Bytes returns a text of the record. line is the line that was scanned.
func (r *Record) Bytes(line []byte, t Text) []byte {
	if t.Owned {
		line = r.Own
	}
	return line[t.Start:t.End]
}

// Readable returns the line as a person reads it: without its color codes, and as it is when it has none.
func (r *Record) Readable(line []byte) []byte {
	if r.Flags&FlagColored != 0 {
		return r.Own[:r.clean]
	}
	return line
}
