package logsv2

import "time"

// lineOverhead is what a line costs against the flow budget beyond its content.
const lineOverhead = 64

// lineCredit is what a line costs against the flow budget of its session.
func lineCredit(contentLen int) int64 { return int64(contentLen) + lineOverhead }

// sealed is a batch that is ready to go, with the flow credit its lines hold.
type sealed struct {
	batch  LogLineBatch
	credit int64
}

// batcher groups the lines of a session into batches. A batch holds at most MaxBatchLines
// lines and MaxBatchBytes of content, and waits at most BatchDelay for company. A line
// that alone reaches MaxBatchBytes travels alone. It is owned by one goroutine.
type batcher struct {
	cur     LogLineBatch
	bytes   int
	credit  int64
	firstAt time.Time
}

// add appends a line, with the entry of its n when the line is the first to use it, and
// returns the batches that this completes, in order.
func (b *batcher) add(line LogLine, entry *SourceEntry, now time.Time) []sealed { return nil }

// deadline is when the batch that is being built must go, if there is one.
func (b *batcher) deadline() (time.Time, bool) { return time.Time{}, false }

// take seals the batch that is being built, if there is one.
func (b *batcher) take() (sealed, bool) { return sealed{}, false }
