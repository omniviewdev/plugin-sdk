package logs

import (
	"time"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/signals"
)

// Batcher groups the lines of a session into batches, one batch for each frame. A batch holds at most
// signals.MaxBatchRows lines and signals.MaxBatchBytes of body, and its frame holds at most maxBatchFrameBytes with the
// entries of the tables that it introduces, which is what keeps a frame, and the message that carries it, inside the
// budgets of the wire (budget_test.go). A line that alone reaches MaxBatchBytes travels alone. The zero value is
// ready, and a Batcher is owned by one goroutine.
//
// A batcher is data and arms nothing. A batch closes when it is full, when the caller takes it (Take, at an event, at a
// flush, at the end of the stream), and never by itself: signals.BatchDelay is how long a row may wait for company, and
// Deadline says the instant that it ends at, from the times that the caller gave. The caller, which owns the clock and
// the one-shot deadline that it arms for an open batch, takes the batch then. A batcher that holds nothing has no
// deadline, so an idle session holds no timer.
type Batcher struct {
	// Source is what the frames say of where their data came from. It is set before the first line.
	Source signals.Source

	cur     Batch
	bytes   int
	tables  int
	firstAt time.Time
	// rows is how many lines the last batch had, which is what the next reserves room for: a batch of one line does
	// not hold the room of a hundred while it waits in the output. The first batch reserves a full one.
	rows int
}

// Add appends a line, with the flow credit that its reader acquired for it (zero for a line that the SDK wrote itself),
// the introduction of its source when the line is the first to use it, and the time that it is added at, and
// returns the
// batches that this completes, in order. The line and the introduction are kept, and not copied, until the frame is
// made: the caller changes neither until then.
func (b *Batcher) Add(line Line, credit int64, in *Introduction, now time.Time) []Batch {
	var out []Batch
	size := len(line.body)
	cost := introductionBytes(in)
	if len(b.cur.Lines) > 0 &&
		(b.bytes+size > signals.MaxBatchBytes || b.bytes+size+b.tables+cost > maxBatchFrameBytes) {
		out = append(out, b.seal())
	}
	if len(b.cur.Lines) == 0 {
		b.firstAt = now
		b.cur.Source = b.Source
		b.cur.Lines = make([]Line, 0, b.reserve())
	}
	if in != nil {
		b.cur.Introductions = append(b.cur.Introductions, *in)
		b.tables += cost
	}
	b.cur.Lines = append(b.cur.Lines, line)
	b.bytes += size
	b.cur.bodyBytes += size
	b.cur.Credit += credit
	b.cur.addCredit(line.Source, credit)
	b.cur.Repaired = b.cur.Repaired || line.repaired
	b.cur.Cut = b.cur.Cut || line.cut
	if len(b.cur.Lines) >= signals.MaxBatchRows || b.bytes >= signals.MaxBatchBytes ||
		b.bytes+b.tables >= maxBatchFrameBytes {
		out = append(out, b.seal())
	}
	return out
}

// AddChunk appends the lines of a chunk as lines of the source, with the origin given, each at the credit that it cost,
// and the introduction with the first of them.
func (b *Batcher) AddChunk(
	c *Chunk, source SourceRef, origin signals.LogOrigin, in *Introduction, now time.Time,
) []Batch {
	var out []Batch
	for i := range c.rows {
		out = append(out, b.Add(c.Line(i, source, origin), LineCredit(c.rows[i].Len), in, now)...)
		in = nil
	}
	return out
}

// Deadline is the instant that the batch that is being made must go by, which is when its first line was added plus
// signals.BatchDelay, if there is such a batch.
func (b *Batcher) Deadline() (time.Time, bool) {
	if len(b.cur.Lines) == 0 {
		return time.Time{}, false
	}
	return deadlineOf(b.firstAt), true
}

// Take seals the batch that is being made, if there is one.
func (b *Batcher) Take() (Batch, bool) {
	if len(b.cur.Lines) == 0 {
		return Batch{}, false
	}
	return b.seal(), true
}

// reserve is how many lines a new batch reserves room for.
func (b *Batcher) reserve() int {
	if b.rows == 0 {
		return signals.MaxBatchRows
	}
	return b.rows
}

func (b *Batcher) seal() Batch {
	sealed := b.cur
	b.rows = len(sealed.Lines)
	b.cur, b.bytes, b.tables = Batch{}, 0, 0
	return sealed
}

// The bytes that an entry of a table costs a frame beyond its texts, which is a bound and not a count.
const entryOverhead = 32

// introductionBytes returns what the entries of an introduction cost the frame that carries them: the texts of the
// source and of the subject, and the address key of a subject, which is the one thing that is not a text of the
// introduction and which a frame holds. It is zero for no introduction.
func introductionBytes(in *Introduction) int {
	if in == nil {
		return 0
	}
	n := entryOverhead + len(in.ID)
	for i := range in.Labels {
		n += len(in.Labels[i].Key) + len(in.Labels[i].Value)
	}
	if s := in.NewSubject; s != nil {
		n += entryOverhead + len(s.PluginID) + subjectBytes(&s.Subject)
	}
	return n
}

// subjectBytes returns the bytes of the texts of a subject and of its address key.
func subjectBytes(s *resourcev2.Subject) int {
	n := len(s.Route.Connection)
	if p := s.Part; p != nil {
		n += len(p.Kind) + len(p.Name)
	}
	ref := s.Reference
	if ref == nil {
		return n
	}
	a := &ref.Address
	n += len(a.Provider) + len(a.Authority) + len(a.Type) + len(a.ID)
	for i := range a.Scope {
		n += len(a.Scope[i].Dimension) + len(a.Scope[i].Value)
	}
	if ref.Incarnation != nil {
		n += len(*ref.Incarnation)
	}
	if key, err := resourcev2.AddressKey(*a); err == nil {
		n += len(key)
	}
	return n
}
