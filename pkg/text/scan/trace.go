package scan

import (
	"sync"
	"unsafe"

	"github.com/JohanLindvall/multiline/patterns"
)

// maxTraceLine is how much of a line is looked at. What makes it a part of a trace stands at its start.
const maxTraceLine = 4 << 10

// Traces finds the lines of one log that belong to one entry: the stack traces of Go, Java, .NET, Node.js, Python,
// Ruby, Rust, PHP and Elixir. It holds no line and holds none back, so a view shows each line when it comes and folds
// it later. It is not safe for concurrent use.
type Traces struct {
	// active is where the last line may stand in a trace, and nil when it stands in none.
	active []int
	// lines is how many lines the trace has so far.
	lines int
}

// traceShapes are the states of the traces of all languages. They never change, and every log shares them.
//
//nolint:gochecknoglobals // Built once, when the first log asks, since it holds some sixty regular expressions.
var traceShapes = sync.OnceValue(func() *patterns.StateMachine { return patterns.MustCompile(patterns.All...) })

// Add takes the next line of the log and what Scan found in it. It returns how many lines are one entry now, this one
// and those right before it: 1 is a line on its own. A line that may belong to a trace is on its own until a later
// line proves that it does, and the count of that one includes it.
func (t *Traces) Add(line []byte, r *Record) int {
	// A line of a trace may look like logfmt when it is a line of code, and no trace begins with one.
	if r.Format != Plain && (r.Format != Logfmt || t.active == nil) {
		t.active = nil
		return 1
	}
	text := r.Readable(line)
	text = text[:min(len(text), maxTraceLine)]
	shapes, accepted := traceShapes(), -1
	// A match reads the text and keeps nothing of it.
	s := unsafe.String(unsafe.SliceData(text), len(text))
	if t.active != nil {
		t.active, accepted = shapes.Step(s, t.active)
	}
	if t.active == nil {
		t.active, _ = shapes.Step(s, []int{0})
		t.lines = 1
		return 1
	}
	t.lines++
	if accepted < 0 {
		return 1
	}
	return t.lines
}
