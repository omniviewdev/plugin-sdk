package signalsplugin

import (
	"context"
	"errors"
	"io"
	"sync"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	signalspb "github.com/omniviewdev/plugin-sdk/proto/v1/signals"
)

// Open serves the live sessions of a plugin on one stream. The host opens sessions on it, drives them with calls, and
// releases their credit with acknowledgements; the plugin sends their frames and reports. A provider that is not a
// signals.Streamer is answered Unimplemented, which the host reads as unsupported.
//
// What the host sends is admitted before it is decoded (signals.AdmitWire, strictly), and a message that is refused
// ends the stream with a sentence that holds nothing of it: the host is broken, and every session on the stream ends
// with it. A request that opens a session, or a call, that does not pass its own checks is refused for that session or
// call, and no provider code runs.
//
// A server serves at most maxServerStreams streams at once, and answers another with ResourceExhausted: the sessions of
// a stream are bounded, and so a broken host that opens streams does not multiply them.
func (s *Server) Open(stream signalspb.SignalsPlugin_OpenServer) error {
	streamer, ok := s.impl.(signals.Streamer)
	if !ok {
		return status.Error(codes.Unimplemented, signals.FailUnsupported.Sentence())
	}
	if s.streams.Add(1) > maxServerStreams {
		s.streams.Add(-1)
		return status.Error(codes.ResourceExhausted, signals.FailTooLarge.Sentence())
	}
	defer s.streams.Add(-1)
	m := newServerMux(stream, streamer)
	err := m.serve()
	m.cancel(err)
	m.wg.Wait()
	return err
}

// serverMux is the plugin's end of one stream: the one reader of what the host sends, the one writer of what the plugin
// sends, and the sessions between them.
type serverMux struct {
	stream   signalspb.SignalsPlugin_OpenServer
	streamer signals.Streamer
	ctx      context.Context
	cancel   context.CancelCauseFunc

	// out holds the messages that wait for the writer, and room the places that are free in it. Every sender takes a
	// place first, so that what it puts in out never waits: the output of all the sessions of a plugin is this small
	// channel, as logs v2's was.
	out  chan *signalspb.OpenOutput
	room chan struct{}

	// wg holds the writer and every goroutine of the sessions, so that the stream does not end before they have. The
	// reader is not in it: a read returns when gRPC ends the call, which it does after the handler returns.
	wg sync.WaitGroup

	mu       sync.Mutex
	sessions map[uint64]*serverSession
	highest  uint64
}

func newServerMux(stream signalspb.SignalsPlugin_OpenServer, streamer signals.Streamer) *serverMux {
	m := &serverMux{
		stream: stream, streamer: streamer,
		out:      make(chan *signalspb.OpenOutput, signals.OutputBuffer),
		room:     make(chan struct{}, signals.OutputBuffer),
		sessions: map[uint64]*serverSession{},
	}
	m.ctx, m.cancel = context.WithCancelCause(stream.Context())
	for range signals.OutputBuffer {
		m.room <- struct{}{}
	}
	return m
}

// reserve takes a place in the output, and waits for one until ctx ends, or the session does (done and stopped), or the
// stream does.
func (m *serverMux) reserve(ctx context.Context, done, stopped <-chan struct{}) error {
	select {
	case <-m.room:
		return nil
	case <-ctx.Done():
		return context.Cause(ctx)
	case <-done:
		return signals.ErrSessionEnded
	case <-stopped:
		return signals.ErrSessionEnded
	case <-m.ctx.Done():
		return signals.ErrSessionEnded
	}
}

func (m *serverMux) unreserve() { m.room <- struct{}{} }

// push puts a message in the place that reserve took.
func (m *serverMux) push(msg *signalspb.OpenOutput) { m.out <- msg }

// emit sends a message that no provider holds back, such as the answer to a call: it waits for a place, and gives up
// only when the stream ends.
func (m *serverMux) emit(msg *signalspb.OpenOutput) {
	if m.reserve(m.ctx, nil, nil) == nil {
		m.push(msg)
	}
}

func (m *serverMux) remove(id uint64) {
	m.mu.Lock()
	delete(m.sessions, id)
	m.mu.Unlock()
}

// write sends what the plugin puts in out, one message at a time. A write that fails ends the stream.
func (m *serverMux) write() {
	defer m.wg.Done()
	for {
		select {
		case msg := <-m.out:
			err := m.stream.SendMsg(msg)
			m.room <- struct{}{}
			if err != nil {
				m.cancel(err)
				return
			}
		case <-m.ctx.Done():
			return
		}
	}
}

// streamInput is what the reader has: a message of the host, or the end of what it reads.
type streamInput struct {
	in  *signalspb.OpenInput
	err error
}

// read admits and decodes what the host sends. It is the only reader of the stream. It ends when the stream does, and
// the handler does not wait for it: a read returns when gRPC ends the call, which it does after the handler returns.
func (m *serverMux) read(inputs chan<- streamInput) {
	for {
		in := &signalspb.OpenInput{}
		admitted := newAdmission(in)
		err := m.stream.RecvMsg(admitted)
		msg := streamInput{in: in, err: err}
		if err == nil && admitted.err != nil {
			msg = streamInput{err: violation(sentenceHost)}
		}
		select {
		case inputs <- msg:
		case <-m.ctx.Done():
			return
		}
		if msg.err != nil {
			return
		}
	}
}

// serve reads what the host sends until the stream ends, and returns what the handler returns.
func (m *serverMux) serve() error {
	m.wg.Add(1) // the writer is waited for: a stream is not written to after its handler has returned
	go m.write()
	inputs := make(chan streamInput)
	go m.read(inputs)
	for {
		select {
		case msg := <-inputs:
			if msg.err != nil {
				return endOf(msg.err)
			}
			if err := m.handle(msg.in); err != nil {
				return endOf(err)
			}
		case <-m.ctx.Done():
			return endOf(context.Cause(m.ctx))
		}
	}
}

// endOf returns the status that a stream ends with: nil when the host has finished sending, a sentence of the SDK for
// a host that broke the protocol, and for any other end the code that it came with and the sentence of the code.
func endOf(err error) error {
	var broke violation
	switch {
	case errors.Is(err, io.EOF):
		return nil
	case errors.As(err, &broke):
		return status.Error(codes.InvalidArgument, string(broke))
	}
	code := status.Code(err)
	if code == codes.OK || code == codes.Unknown {
		code = codes.Canceled
		if !errors.Is(err, context.Canceled) {
			code = codes.Internal
		}
	}
	return status.Error(code, kindOf(code).Sentence())
}

// handle acts on one message of the host. It returns an error for a message that breaks the protocol, which ends the
// stream.
func (m *serverMux) handle(in *signalspb.OpenInput) error {
	id := in.GetSession()
	if id == 0 {
		return violation(sentenceHost)
	}
	switch input := in.GetInput().(type) {
	case *signalspb.OpenInput_Open:
		return m.open(id, input.Open)
	case nil:
		return violation(sentenceHost)
	}
	m.mu.Lock()
	s, held := m.sessions[id], id <= m.highest
	m.mu.Unlock()
	if !held {
		return violation(sentenceHost) // a session that was never opened
	}
	return m.input(s, id, in)
}

// input acts on an ack, a close or a call for a session: s is nil for one that has ended, which a host that has not yet
// heard of the end may still send to, and which is not a break of the protocol.
func (m *serverMux) input(s *serverSession, id uint64, in *signalspb.OpenInput) error {
	switch input := in.GetInput().(type) {
	case *signalspb.OpenInput_Ack:
		if s != nil {
			s.flow.ack(input.Ack.GetSeq())
		}
	case *signalspb.OpenInput_Close:
		if s != nil {
			s.cancel(errHostClosed)
		}
	case *signalspb.OpenInput_Update:
		return m.update(s, id, input.Update)
	case *signalspb.OpenInput_ListSources:
		return m.listSources(s, id, input.ListSources)
	case *signalspb.OpenInput_ListFacetValues:
		return m.listFacetValues(s, id, input.ListFacetValues)
	}
	return nil
}

// open starts a session, or refuses it. The numbers of sessions only go up, which is how a message for a session that
// has ended is told from one for a session that was never opened without a list of the sessions that have ended.
func (m *serverMux) open(id uint64, message *signalspb.OpenRequest) error {
	m.mu.Lock()
	if id <= m.highest {
		m.mu.Unlock()
		return violation(sentenceHost)
	}
	m.highest = id
	full := len(m.sessions) >= maxStreamSessions
	m.mu.Unlock()
	request, refused := signals.OpenRequest{}, codes.OK
	if full {
		refused = codes.ResourceExhausted
	} else if decoded, err := signals.OpenRequestFromProto(message); err != nil || decoded.Validate() != nil {
		refused = codes.InvalidArgument
	} else {
		request = decoded
	}
	if refused != codes.OK {
		m.emit(&signalspb.OpenOutput{Session: id, Output: &signalspb.OpenOutput_Refused{Refused: failure(refused)}})
		return nil
	}
	s := newServerSession(m, id)
	m.mu.Lock()
	m.sessions[id] = s
	m.mu.Unlock()
	m.wg.Add(1)
	go s.run(request)
	return nil
}
