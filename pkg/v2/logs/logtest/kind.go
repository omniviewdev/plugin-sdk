package logtest

import (
	"io"
	"slices"
	"sync"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
	logsv2 "github.com/omniviewdev/plugin-sdk/pkg/v2/logs"
)

// Kind is a programmable logsv2.SourceKind. Each source it opens has a Script, found by the id of
// the source, that says what the stream of the source does. A source that nobody scripted opens a
// stream that gives no line and stays open.
//
// A Kind is safe for concurrent use.
type Kind struct {
	mu      sync.Mutex
	scripts map[string]*Script
	order   []string
}

// NewKind returns a kind with no script.
func NewKind() *Kind { return &Kind{scripts: map[string]*Script{}} }

// SourceKind returns the logsv2.SourceKind to register under the kind's key.
func (k *Kind) SourceKind() logsv2.SourceKind { return logsv2.SourceKind{Open: k.Open} }

// Script returns the script of the source with this id, made on first use.
func (k *Kind) Script(id string) *Script {
	k.mu.Lock()
	defer k.mu.Unlock()
	s := k.scripts[id]
	if s == nil {
		s = &Script{id: id}
		k.scripts[id] = s
	}
	return s
}

// OpenOrder lists the source of every opening, in the order the openings came.
func (k *Kind) OpenOrder() []string {
	k.mu.Lock()
	defer k.mu.Unlock()
	return slices.Clone(k.order)
}

// Open is the logsv2.OpenFunc of the kind.
func (k *Kind) Open(pctx *types.PluginContext, req logsv2.OpenRequest) (io.ReadCloser, error) {
	s := k.Script(req.Ref.ID)
	k.mu.Lock()
	k.order = append(k.order, req.Ref.ID)
	k.mu.Unlock()
	return s.open(pctx, req)
}

// Script is what the stream of one source does. Write, End, EndWith and EndWithError act on the
// stream that is open; when none is, they are kept for the next opening, which starts with the
// lines written and ends where it was told to. FailWith, Fail, NotReady and EndedOnOpen make every
// opening after them return an error, until Ready. Block holds every opening until Release.
//
// A Script is safe for concurrent use.
type Script struct {
	id string

	mu      sync.Mutex
	openErr error
	pending [][]byte
	end     *endSpec
	block   chan struct{}
	opens   []logsv2.OpenRequest
	streams []*stream
}

type endSpec struct{ err error }

// Write gives lines to the stream, each with its line break.
func (s *Script) Write(lines ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, l := range lines {
		s.writeLocked([]byte(l + "\n"))
	}
}

// WriteRaw gives bytes to the stream as they are: a line with no line break, say.
func (s *Script) WriteRaw(b []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.writeLocked(slices.Clone(b))
}

func (s *Script) writeLocked(b []byte) {
	if cur := s.liveLocked(); cur != nil {
		cur.write(b)
		return
	}
	s.pending = append(s.pending, b)
}

// liveLocked returns the stream that was opened last when it is neither ended nor closed.
func (s *Script) liveLocked() *stream {
	if len(s.streams) == 0 {
		return nil
	}
	if cur := s.streams[len(s.streams)-1]; cur.live() {
		return cur
	}
	return nil
}

// End ends the stream after the lines written: io.EOF.
func (s *Script) End() { s.EndWithError(nil) }

// EndWith ends the stream after the lines written with a logsv2.EndedError that carries reason:
// the source has no stream to give and will have none.
func (s *Script) EndWith(reason string) { s.EndWithError(logsv2.EndedError{Reason: reason}) }

// EndWithError ends the stream after the lines written: err is what its Read returns, and nil is
// io.EOF.
func (s *Script) EndWithError(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if cur := s.liveLocked(); cur != nil {
		cur.finish(err)
		return
	}
	s.end = &endSpec{err: err}
}

// FailWith makes every opening return err, whatever it is, until Ready.
func (s *Script) FailWith(err error) {
	s.mu.Lock()
	s.openErr = err
	s.mu.Unlock()
}

// Fail makes every opening return an error of the class code (NOT_FOUND, say, which fails the
// source for good; a class the SDK does not know as permanent is retried), until Ready.
func (s *Script) Fail(code, detail string) { s.FailWith(resourcev2.NewError(code, detail)) }

// NotReady makes every opening return logsv2.ErrSourceNotReady, until Ready.
func (s *Script) NotReady() { s.FailWith(logsv2.ErrSourceNotReady) }

// EndedOnOpen makes every opening return a logsv2.EndedError that carries reason, until Ready.
func (s *Script) EndedOnOpen(reason string) { s.FailWith(logsv2.EndedError{Reason: reason}) }

// Ready makes the openings succeed again.
func (s *Script) Ready() { s.FailWith(nil) }

// Block holds the openings that come after it, and the ones that are held already, until Release.
// An opening that is held returns the error of its context when the session ends.
func (s *Script) Block() {
	s.mu.Lock()
	if s.block == nil {
		s.block = make(chan struct{})
	}
	s.mu.Unlock()
}

// Release lets the held openings go on.
func (s *Script) Release() {
	s.mu.Lock()
	if s.block != nil {
		close(s.block)
		s.block = nil
	}
	s.mu.Unlock()
}

// Opens returns the requests of the openings, in order.
func (s *Script) Opens() []logsv2.OpenRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.opens)
}

// Streams counts the streams that were opened for the source.
func (s *Script) Streams() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.streams)
}

// Closed reports whether the SDK closed the stream that was opened last. It is false for a source
// that has no stream.
func (s *Script) Closed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.streams) > 0 && s.streams[len(s.streams)-1].isClosed()
}

func (s *Script) open(pctx *types.PluginContext, req logsv2.OpenRequest) (io.ReadCloser, error) {
	s.mu.Lock()
	s.opens = append(s.opens, req)
	block := s.block
	s.mu.Unlock()
	changed.broadcast()
	if block != nil {
		select {
		case <-block:
		case <-pctx.Context.Done():
			return nil, pctx.Context.Err()
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.openErr != nil {
		return nil, s.openErr
	}
	st := newStream()
	st.buf, s.pending = s.pending, nil
	if s.end != nil {
		st.finish(s.end.err)
		s.end = nil
	}
	s.streams = append(s.streams, st)
	changed.broadcast()
	return st, nil
}

// stream is the reader of one opening.
type stream struct {
	mu     sync.Mutex
	buf    [][]byte
	rest   []byte
	ended  bool
	endErr error
	closed bool
	wake   chan struct{} // capacity 1
	done   chan struct{} // closed by Close
}

func newStream() *stream {
	return &stream{wake: make(chan struct{}, 1), done: make(chan struct{})}
}

func (s *stream) kick() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *stream) write(b []byte) {
	s.mu.Lock()
	s.buf = append(s.buf, b)
	s.mu.Unlock()
	s.kick()
}

func (s *stream) finish(err error) {
	s.mu.Lock()
	s.ended, s.endErr = true, err
	s.mu.Unlock()
	s.kick()
}

func (s *stream) live() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.ended && !s.closed
}

func (s *stream) isClosed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed
}

// Read gives what was written, then the end that was set; it waits while there is neither.
func (s *stream) Read(p []byte) (int, error) {
	for {
		s.mu.Lock()
		if len(s.rest) == 0 && len(s.buf) > 0 {
			s.rest, s.buf = s.buf[0], s.buf[1:]
		}
		if len(s.rest) > 0 {
			n := copy(p, s.rest)
			s.rest = s.rest[n:]
			s.mu.Unlock()
			return n, nil
		}
		if s.ended {
			err := s.endErr
			s.mu.Unlock()
			if err == nil {
				err = io.EOF
			}
			return 0, err
		}
		s.mu.Unlock()
		select {
		case <-s.wake:
		case <-s.done:
			return 0, io.ErrClosedPipe
		}
	}
}

// Close ends the read that waits, as closing a real stream does.
func (s *stream) Close() error {
	s.mu.Lock()
	first := !s.closed
	s.closed = true
	s.mu.Unlock()
	if first {
		close(s.done)
		changed.broadcast()
	}
	return nil
}
