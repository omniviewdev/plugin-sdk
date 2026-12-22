package signalsplugin

import (
	"context"
	"errors"
	"sync"

	"google.golang.org/grpc/codes"
	"google.golang.org/protobuf/proto"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	signalspb "github.com/omniviewdev/plugin-sdk/proto/v1/signals"
)

// errHostClosed is the cause that the context of a session is canceled with when the host closes the session. The
// context of a session is also canceled, without it, when the provider ends it and when the stream breaks.
var errHostClosed = errors.New("signals: the host closed the session")

// serverSession is a session on the plugin's side of the stream: the provider's session, the credit that the host has
// given it, and the sink that the provider sends through.
type serverSession struct {
	m      *serverMux
	id     uint64
	ctx    context.Context
	cancel context.CancelCauseFunc
	// callCtx is the context of the calls that the host makes, which ends with the session and also when the session is
	// ending, so that they are answered before the end.
	callCtx  context.Context
	callStop context.CancelFunc
	flow     *flow
	sink     *sessionSink
	// done is closed when the session has ended: nothing is sent for it after.
	done chan struct{}

	mu      sync.Mutex
	session signals.Session
	// ending is true from the first moment of the end: a call that arrives is refused, and those in flight are
	// canceled and waited for, so that every answer goes ahead of the end report.
	ending bool
	calls  map[uint64]struct{}
	callWG sync.WaitGroup
}

func newServerSession(m *serverMux, id uint64) *serverSession {
	s := &serverSession{
		m: m, id: id, flow: newFlow(signals.FlowBudgetBytes), done: make(chan struct{}), calls: map[uint64]struct{}{},
	}
	s.ctx, s.cancel = context.WithCancelCause(m.ctx)
	s.callCtx, s.callStop = context.WithCancel(s.ctx)
	s.sink = &sessionSink{s: s}
	return s
}

// run opens the provider's session and holds it until it ends, and then closes it.
func (s *serverSession) run(request signals.OpenRequest) {
	defer s.m.wg.Done()
	session, err := s.m.streamer.Open(s.ctx, request, s.sink)
	if err != nil || session == nil {
		s.refuse(err)
		return
	}
	s.mu.Lock()
	s.session = session
	s.mu.Unlock()
	if s.ctx.Err() == nil {
		s.m.emit(&signalspb.OpenOutput{Session: s.id, Output: &signalspb.OpenOutput_Opened{Opened: &signalspb.Opened{}}})
	}
	select {
	case <-s.ctx.Done():
	case <-s.done:
	}
	s.teardown(session)
}

// refuse ends a session that did not open: the provider said no, or the host or the stream ended it first. No other
// session is touched.
func (s *serverSession) refuse(err error) {
	answer := failureOf(err)
	if err == nil {
		answer = failureOf(signals.Unavailable(nil))
	}
	if errors.Is(context.Cause(s.ctx), errHostClosed) {
		answer = failure(codes.Canceled)
	}
	s.sink.closeSilently()
	s.cancel(errSessionOver)
	s.endCalls()
	s.m.remove(s.id)
	if s.m.ctx.Err() == nil {
		s.m.emit(&signalspb.OpenOutput{Session: s.id, Output: &signalspb.OpenOutput_Refused{Refused: answer}})
	}
}

var errSessionOver = errors.New("signals: the session is over")

// teardown ends a session that opened, by the way it ended: the host closed it, the provider ended it, or the stream
// broke. The provider's Close runs first, so that nothing is sent after it has returned, and then the end report of a
// close is sent, after the answers to the calls that were in flight.
func (s *serverSession) teardown(session signals.Session) {
	hostClosed := errors.Is(context.Cause(s.ctx), errHostClosed)
	s.cancel(errSessionOver)
	// The stream's context: a close that the host asked for waits for the provider, and a stream that has ended does
	// not wait for anything.
	_ = session.Close(s.m.ctx) // Nothing of what a provider says of its own close is sent.
	s.endCalls()
	switch {
	case hostClosed:
		s.sink.endWith(signals.EndClosed)
	default:
		s.sink.closeSilently()
	}
	s.m.remove(s.id)
}

// endCalls refuses the calls that come from now on, cancels those in flight and waits for them, and for the answers
// to be sent.
func (s *serverSession) endCalls() {
	s.mu.Lock()
	s.ending = true
	s.mu.Unlock()
	s.callStop()
	s.callWG.Wait()
}

// call runs a call of the host on the provider's session, in a goroutine of its own, and sends its answer. A call that
// the session cannot take is answered with a failure, and the provider does not hear of it.
func (s *serverSession) call(call callIn, run callFn) {
	number := call.number
	s.mu.Lock()
	session := s.session
	refused := codes.OK
	switch {
	case s.ending:
		refused = codes.NotFound
	case session == nil:
		refused = codes.FailedPrecondition
	case len(s.calls) >= maxSessionCalls:
		refused = codes.ResourceExhausted
	default:
		if _, again := s.calls[number]; again {
			refused = codes.InvalidArgument
		}
	}
	if refused != codes.OK {
		s.mu.Unlock()
		s.m.emit(callFailure(call, failure(refused)))
		return
	}
	s.calls[number] = struct{}{}
	s.callWG.Add(1)
	s.m.wg.Add(1)
	s.mu.Unlock()
	go func() {
		defer s.m.wg.Done()
		defer s.callWG.Done()
		reply := run(s.callCtx, session)
		s.m.emit(reply)
		s.mu.Lock()
		delete(s.calls, number)
		s.mu.Unlock()
	}()
}

// sessionSink is the sink that a provider sends a session through. It keeps the numbers of the session, the tables of
// its frames and its credit, and it checks every frame and every report before it puts it on the stream, so that what
// the plugin sends is what Validate accepts and follows what the plugin sent before.
type sessionSink struct {
	s *serverSession

	// mu guards ended and the order in which messages are put on the stream. The tables and the numbers are the
	// sender's own: a session has one sender.
	mu    sync.Mutex
	ended bool

	tables      signals.SessionTables
	nextSubject uint32
	nextSource  uint32
	kind        signals.Kind
}

var _ signals.Sink = (*sessionSink)(nil)

func (k *sessionSink) isEnded() bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.ended
}

// Next returns the numbers of the next frame of the session.
func (k *sessionSink) Next() signals.Stream {
	return signals.Stream{Seq: k.s.flow.next(), FirstSubject: k.nextSubject, FirstSource: k.nextSource}
}

func streamRefusal(detail string) error {
	return &signals.Error{Rule: signals.RuleStream, Row: signals.NoRow, Detail: detail}
}

// check refuses a frame that is not the next of the session, or that is not valid with the session's tables.
func (k *sessionSink) check(f *signals.Frame) error {
	next := k.Next()
	switch {
	case f.Meta.Seq == nil || *f.Meta.Seq != next.Seq:
		return streamRefusal("the frame is not numbered as the next frame of its session")
	case len(f.Meta.Subjects) > 0 && f.Meta.Subjects[0].N != next.FirstSubject:
		return streamRefusal("the first subject of the frame is not numbered from the counter of the session")
	case len(f.Meta.Sources) > 0 && f.Meta.Sources[0].N != next.FirstSource:
		return streamRefusal("the first log source of the frame is not numbered from the counter of the session")
	case k.kind != "" && f.Meta.Kind != k.kind:
		return streamRefusal("the frame is not of the kind that the session has sent")
	}
	return f.Validate(&k.tables)
}

// Send checks the frame, waits for the credit that it costs and for room in the output, and puts it on the stream.
func (k *sessionSink) Send(ctx context.Context, frame signals.Frame) error {
	s := k.s
	if k.isEnded() {
		return signals.ErrSessionEnded
	}
	if err := k.check(&frame); err != nil {
		return err
	}
	message := &signalspb.OpenOutput{Session: s.id, Output: &signalspb.OpenOutput_Frame{Frame: frame.ToProto()}}
	credit := frameCredit(proto.Size(message))
	if err := s.flow.wait(ctx, credit, s.done, s.ctx.Done()); err != nil {
		return err
	}
	if err := s.m.reserve(ctx, s.done, s.ctx.Done()); err != nil {
		return err
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.ended {
		s.m.unreserve()
		return signals.ErrSessionEnded
	}
	if err := k.tables.Add(&frame); err != nil {
		s.m.unreserve()
		return err
	}
	s.flow.commit(credit)
	if n := len(frame.Meta.Subjects); n > 0 {
		k.nextSubject = frame.Meta.Subjects[n-1].N + 1
	}
	if n := len(frame.Meta.Sources); n > 0 {
		k.nextSource = frame.Meta.Sources[n-1].N + 1
	}
	k.kind = frame.Meta.Kind
	s.m.push(message)
	return nil
}

// Report checks the report and puts it on the stream, waiting for room in the output and not for credit.
func (k *sessionSink) Report(ctx context.Context, event signals.SessionEvent) error {
	s := k.s
	if k.isEnded() {
		return signals.ErrSessionEnded
	}
	if err := event.Validate(); err != nil {
		return err
	}
	if event.Kind == signals.SessionEnded {
		s.endCalls() // every answer goes ahead of the end
	}
	if err := s.m.reserve(ctx, s.done, nil); err != nil {
		return err
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.ended {
		s.m.unreserve()
		return signals.ErrSessionEnded
	}
	if event.Kind == signals.SessionRetired {
		if err := k.tables.Retire(event.Retired); err != nil {
			s.m.unreserve()
			return err
		}
	}
	s.m.push(&signalspb.OpenOutput{Session: s.id, Output: &signalspb.OpenOutput_Event{Event: event.ToProto()}})
	if event.Kind == signals.SessionEnded {
		k.ended = true
		close(s.done)
	}
	return nil
}

// endWith ends the session with a report that the transport sends, for a cause that the host starts. A session that has
// ended is not ended again.
func (k *sessionSink) endWith(cause signals.EndCause) {
	s := k.s
	if s.m.reserve(s.m.ctx, s.done, nil) != nil {
		k.closeSilently()
		return
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.ended {
		s.m.unreserve()
		return
	}
	s.m.push(&signalspb.OpenOutput{Session: s.id, Output: &signalspb.OpenOutput_Event{
		Event: signals.SessionEvent{Kind: signals.SessionEnded, Cause: cause}.ToProto(),
	}})
	k.ended = true
	close(s.done)
}

// closeSilently marks the session ended and sends nothing: the host has gone, or the session never opened.
func (k *sessionSink) closeSilently() {
	k.mu.Lock()
	defer k.mu.Unlock()
	if !k.ended {
		k.ended = true
		close(k.s.done)
	}
}
