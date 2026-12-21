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
// chunk. Credit is what the lines cost against the flow budget, which the receiver releases when the lines have gone.
type Chunk struct {
	Slab   []byte
	Rows   []Row
	Credit int64
}

// Body returns the body of row i, as a slice of the slab that cannot be appended to.
func (c *Chunk) Body(i int) []byte {
	r := &c.Rows[i]
	return c.Slab[r.Off : r.Off+r.Len : r.Off+r.Len]
}

// Line is a row that is ready to be put in a frame. Its body is not copied until the frame is made.
type Line struct {
	// Source is the source of the line.
	Source SourceRef
	// Time is in microseconds, and zero for none.
	Time int64
	// Body is the text of the line, which the body rule has been applied to.
	Body []byte
	// Severity is the line's level, or the zero value.
	Severity severity.Severity
	// Origin is where the line came from. The zero value is signals.OriginCurrent.
	Origin signals.LogOrigin
	// Replay is true for a line that the source already held when its stream opened.
	Replay bool
	// Repaired is true when the body rule changed the body.
	Repaired bool
}

// Line returns row i of the chunk as a line of the source.
func (c *Chunk) Line(i int, source SourceRef, origin signals.LogOrigin) Line {
	r := &c.Rows[i]
	return Line{
		Source: source, Time: r.Time, Body: c.Body(i), Severity: r.Severity, Origin: origin, Replay: r.Replay,
		Repaired: r.Repaired,
	}
}

// Lifecycle makes a line that the SDK writes itself, such as "resumed" or "restarted": it has the level that it states
// and the origin system, and the severity of a line that a source wrote is never read from it. The text goes through
// the body rule, as every body does, so a reason that a plugin gave cannot carry what a source's line may not.
func Lifecycle(source SourceRef, level severity.Severity, text string, at int64, replay bool) Line {
	body, repaired := appendBody(nil, []byte(text))
	return Line{
		Source: source, Time: at, Body: body, Severity: level, Origin: signals.OriginSystem, Replay: replay,
		Repaired: repaired,
	}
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
	// Repaired is true when the body rule changed a line of the batch, which the frame says with CauseUTF8.
	Repaired bool

	bodyBytes int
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
