package logs

import (
	"time"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/severity"
	"github.com/omniviewdev/plugin-sdk/pkg/signals"
)

// SourceRef names a log source in a session: a number that the caller gives and never reuses, which the batcher maps to
// the number that the session's table gives the source's entry.
type SourceRef uint32

// SubjectRef names a subject in a session in the same way.
type SubjectRef uint32

// Row is one line that a reader read, as a chunk holds it: its body is Len bytes of the chunk's slab from Off.
type Row struct {
	// Time is the timestamp that began the line, in microseconds, and zero for a line that has none and for a
	// continuation piece of a long line.
	Time int64
	// Off and Len are where the body is in the slab.
	Off, Len int
	// Severity is what severity.Detect read of the line, and the zero value for a continuation piece and for a line that
	// states none. A line that the SDK writes itself has the level that it states (see Lifecycle).
	Severity severity.Severity
	// Replay is true for a line that the source already held when its stream opened, and Last for the last of them.
	Replay, Last bool
	// Gap is true for the first line that a resumed stream delivered after its point, when the stream started after it.
	Gap bool
	// Repaired is true when the body rule changed the line: a byte that was not UTF-8, a control character or a format
	// character was replaced.
	Repaired bool
}

// Chunk is the lines that a reader hands over at once, at most a hundred, or the lines that reach 256 KiB. Their
// bodies are in one slab, which the chunk owns: nothing else holds it, and the reader makes a new one for the next
// chunk. Only a reader makes a chunk, and it has applied the body rule to every body in it. Credit is what the lines
// cost against the flow budget, which the receiver releases when the lines have gone.
type Chunk struct {
	slab   []byte
	rows   []Row
	credit int64
}

// Len is the number of rows of the chunk.
func (c *Chunk) Len() int { return len(c.rows) }

// Credit is what the lines of the chunk cost against the flow budget.
func (c *Chunk) Credit() int64 { return c.credit }

// Row returns row i of the chunk.
func (c *Chunk) Row(i int) Row { return c.rows[i] }

// Body returns the body of row i as a string, which is a copy: a body is read, and what a frame is made of is not a
// slice that a caller holds.
func (c *Chunk) Body(i int) string { return string(c.bodyBytes(i)) }

// bodyBytes returns the body of row i as a slice of the slab, without a copy, which a frame is made from. Nothing
// outside the package holds it.
func (c *Chunk) bodyBytes(i int) []byte {
	r := &c.rows[i]
	return c.slab[r.Off : r.Off+r.Len : r.Off+r.Len]
}

// Line is a row that is ready to be put in a frame. Its body is not copied until the frame is made. A line is made
// by NewLine, by Lifecycle or by a chunk of a reader, and by nothing else: its body is not a field that a caller sets,
// so that no text reaches a frame without the body rule and the cap of a body. The zero Line is an empty body.
type Line struct {
	// Source is the source of the line.
	Source SourceRef
	// Time is in microseconds, and zero for none.
	Time int64
	// Severity is the line's level, or the zero value.
	Severity severity.Severity
	// Origin is where the line came from. The zero value is signals.OriginCurrent.
	Origin signals.LogOrigin
	// Replay is true for a line that the source already held when its stream opened.
	Replay bool

	// body is the text of the line, which the body rule has been applied to and which is at most MaxLineBytes.
	body []byte
	// repaired is true when the body rule changed the body, and cut when the body was cut to the cap of a body.
	repaired, cut bool
}

// Body is the text of the line, as a string, which is a copy: UTF-8 without the characters that the body rule refuses,
// at most MaxLineBytes. The line keeps the bytes that a frame is made from, and no caller can write to them.
func (l Line) Body() string { return string(l.body) }

// Repaired is true when the body rule changed the body.
func (l Line) Repaired() bool { return l.repaired }

// Line returns row i of the chunk as a line of the source.
func (c *Chunk) Line(i int, source SourceRef, origin signals.LogOrigin) Line {
	r := &c.rows[i]
	return Line{
		Source: source, Time: r.Time, Severity: r.Severity, Origin: origin, Replay: r.Replay,
		body: c.bodyBytes(i), repaired: r.Repaired,
	}
}

// NewLine makes a line of the source from text that the SDK has not read as a source's stream: the body is copied, held
// to the body rule and cut to the cap of a body, between characters and never inside a colour sequence. A body that the
// rule changed is flagged as repaired, and one that was cut as cut, and the frame says so.
func NewLine(
	source SourceRef, at int64, text []byte, level severity.Severity, origin signals.LogOrigin, replay bool,
) Line {
	body, repaired, cut := signals.CapLogBody(text, MaxLineBytes)
	return Line{
		Source: source, Time: at, Severity: level, Origin: origin, Replay: replay,
		body: body, repaired: repaired, cut: cut,
	}
}

// Lifecycle makes a line that the SDK writes itself, such as "resumed" or "restarted": it has the level that it states
// and the origin system, and the severity of a line that a source wrote is never read from it. The text is held to
// the same rule as every body (NewLine), so a reason that a plugin gave cannot carry what a source's line may not.
func Lifecycle(source SourceRef, level severity.Severity, text string, at int64, replay bool) Line {
	// Only what a body may hold, and the bytes that a cut looks ahead to, are copied of a text of any length.
	text = text[:min(len(text), MaxLineBytes+maxSGRBytes)]
	return NewLine(source, at, []byte(text), level, signals.OriginSystem, replay)
}

// NewSubject is a subject that is new to the session: the resource that a log source is about, and the plugin that owns
// it.
type NewSubject struct {
	PluginID string
	Subject  resourcev2.Subject
}

// Introduction is what a frame must carry of a source that is new to the session, which is sent once, in the frame of
// the first line that names the source. The caller validates it before the batcher takes it (ValidateIntroduction), so
// that a source with a bad label is dropped alone and never reaches a frame.
type Introduction struct {
	// Source is the handle of the source.
	Source SourceRef
	// ID is the id of the source in its plugin.
	ID string
	// Labels are the labels of the source.
	Labels []signals.Label
	// TimesAreSource says that the times of its lines are when the source wrote them.
	TimesAreSource bool
	// Subject is the handle of the subject that the source is about.
	Subject SubjectRef
	// NewSubject is set when the subject is new to the session, and is nil when the session already holds it.
	NewSubject *NewSubject
}

// Batch is lines that go in one frame, with the entries of the tables that the frame introduces and the flow credit
// that
// the lines hold. It is made by a Batcher and turned into a frame by Frame.
type Batch struct {
	// Source is what the frame says of where its data came from.
	Source signals.Source
	// Lines are at most signals.MaxBatchRows.
	Lines []Line
	// Introductions are the sources that the frame introduces, in the order of their first lines.
	Introductions []Introduction
	// Credit is the flow credit of the lines, which the sender releases once the frame has been taken.
	Credit int64
	// Credits is the same credit, by the source whose lines hold it: a source holds a share of the session's credit,
	// and what it gets back is what its lines held. A source that holds no credit (the SDK's own lines) has no entry.
	Credits []SourceCredit
	// Repaired is true when the body rule changed a line of the batch, which the frame says with CauseUTF8.
	Repaired bool
	// Cut is true when a line of the batch was cut to the cap of a body, which the frame says with CauseBytes.
	Cut bool

	bodyBytes int
}

// addCredit adds credit that the lines of a source hold. A line that holds none has no entry.
func (b *Batch) addCredit(source SourceRef, credit int64) {
	if credit == 0 {
		return
	}
	for i := range b.Credits {
		if b.Credits[i].Source == source {
			b.Credits[i].Credit += credit
			return
		}
	}
	b.Credits = append(b.Credits, SourceCredit{Source: source, Credit: credit})
}

// SourceCredit is the flow credit that the lines of one source hold in a batch.
type SourceCredit struct {
	Source SourceRef
	Credit int64
}

// Numbering is the numbers that a session has given its sources and its subjects, which a batcher's frames follow. A
// session has one, and a number is never reused.
type Numbering struct {
	sources  map[SourceRef]uint32
	subjects map[SubjectRef]uint32
}

// SourceNumber returns the number of the source's entry in the session's table.
func (n *Numbering) SourceNumber(ref SourceRef) (uint32, bool) {
	number, ok := n.sources[ref]
	return number, ok
}

// SubjectNumber returns the number of the subject's entry in the session's table.
func (n *Numbering) SubjectNumber(ref SubjectRef) (uint32, bool) {
	number, ok := n.subjects[ref]
	return number, ok
}

// Retire forgets the sources and the subjects that the session retired, so that the numbering does not grow with the
// churn of the session. A source that is introduced again after it is retired gets a new number.
func (n *Numbering) Retire(sources []SourceRef, subjects []SubjectRef) {
	for _, ref := range sources {
		delete(n.sources, ref)
	}
	for _, ref := range subjects {
		delete(n.subjects, ref)
	}
}

// Deadline is the instant that a batch that was opened at the given time must go by.
func deadlineOf(opened time.Time) time.Time { return opened.Add(signals.BatchDelay) }
