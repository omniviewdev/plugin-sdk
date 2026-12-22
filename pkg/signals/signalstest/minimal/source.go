package minimal

import (
	"io"
	"sync"
)

// LineSource is the memory of the live logs signal: the lines that were written, and whether the log has ended. It is
// what signalstest writes to (a signalstest.LogSource). A session reads it from its start, and follows it.
type LineSource struct {
	mu       sync.Mutex
	cond     *sync.Cond
	data     []byte
	ended    bool
	consumed int // the bytes that the readers have read
	readers  int // the readers that are open
}

// NewLineSource returns an empty source.
func NewLineSource() *LineSource {
	s := &LineSource{}
	s.cond = sync.NewCond(&s.mu)
	return s
}

// Reset empties the source, which is no longer ended. It gives the source a new condition, so that a source that was
// waited on in one bubble of testing/synctest is not in the next.
func (s *LineSource) Reset() {
	s.mu.Lock()
	s.data, s.ended, s.consumed = nil, false, 0
	s.cond.Broadcast()
	s.cond = sync.NewCond(&s.mu)
	s.mu.Unlock()
}

// Feed writes a line.
func (s *LineSource) Feed(line string) {
	s.mu.Lock()
	s.data = append(append(s.data, line...), '\n')
	s.cond.Broadcast()
	s.mu.Unlock()
}

// End ends the log: its readers read what is left, and then io.EOF.
func (s *LineSource) End() {
	s.mu.Lock()
	s.ended = true
	s.cond.Broadcast()
	s.mu.Unlock()
}

// Consumed returns how many bytes the readers have read since the last Reset. signalstest reads it to see how far
// ahead of the host a provider reads.
func (s *LineSource) Consumed() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.consumed
}

// Readers returns how many readers of the source are open. signalstest reads it to see that a provider has let the
// source go when its session is over.
func (s *LineSource) Readers() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.readers
}

// Reader returns a stream of the source from its start. Closing it ends a read that waits.
func (s *LineSource) Reader() io.ReadCloser {
	s.mu.Lock()
	s.readers++
	s.mu.Unlock()
	return &reader{src: s}
}

type reader struct {
	src    *LineSource
	off    int
	closed bool
}

func (r *reader) Read(p []byte) (int, error) {
	s := r.src
	s.mu.Lock()
	defer s.mu.Unlock()
	for r.off >= len(s.data) && !s.ended && !r.closed {
		s.cond.Wait()
	}
	switch {
	case r.closed:
		return 0, io.ErrClosedPipe
	case r.off < len(s.data):
		n := copy(p, s.data[r.off:])
		r.off += n
		s.consumed += n
		return n, nil
	}
	return 0, io.EOF
}

func (r *reader) Close() error {
	r.src.mu.Lock()
	if !r.closed {
		r.src.readers--
	}
	r.closed = true
	r.src.cond.Broadcast()
	r.src.mu.Unlock()
	return nil
}
