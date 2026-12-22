package signalsplugin

import (
	"context"
	"errors"
	"strings"
	"sync"

	"google.golang.org/grpc/codes"
	"google.golang.org/protobuf/proto"

	logging "github.com/omniviewdev/plugin-sdk/log"
	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	"github.com/omniviewdev/plugin-sdk/pkg/telemetry"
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
	// canceled. The close that the host asks for waits for them, so that their answers go ahead of its end report; the
	// provider's own end does not, because it may come from inside a call, and the host takes an answer that comes
	// after the end of its session.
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

// errProviderPanicked is what a session or a call whose provider code panicked fails with: the kind is Internal, and
// nothing of the panic is in it.
var errProviderPanicked = errors.New("signals: the provider panicked")

// logPanic logs a panic of provider code by the type of its value and the frames of its stack, as the SDK's
// interceptors do. The value is not logged: it can hold the provider's data.
func logPanic(ctx context.Context, msg string, recovered any) {
	summary := telemetry.SummarizePanic(recovered)
	logging.Default().Errorw(ctx, msg,
		"panic_type", summary.Type,
		"panic_frames", strings.Join(summary.Frames, " < "),
		"panic_fingerprint", summary.Fingerprint,
	)
}

// run opens the provider's session and holds it until it ends, and then closes it.
func (s *serverSession) run(request signals.OpenRequest) {
	defer s.m.wg.Done()
	session, err := s.openProvider(request)
	if err != nil || session == nil {
		s.refuse(err)
		return
	}
	s.mu.Lock()
	s.session = session
	s.mu.Unlock()
	s.sink.open(s.ctx.Err() == nil)
	select {
	case <-s.ctx.Done():
	case <-s.done:
	}
	s.teardown(session)
}

// openProvider runs the provider's Open. A panic in it fails the session with Internal, and nothing else.
func (s *serverSession) openProvider(
	request signals.OpenRequest,
) (session signals.Session, err error) { //nolint:nonamedreturns // The recovery replaces both.
	defer func() {
		if p := recover(); p != nil {
			logPanic(s.ctx, "signals: the provider's Open of a live session panicked", p)
			session, err = nil, errProviderPanicked
		}
	}()
	return s.m.streamer.Open(s.ctx, request, s.sink)
}

// closeProvider runs the provider's Close. A panic in it is logged, and the session ends as if Close had returned.
func (s *serverSession) closeProvider(session signals.Session) {
	defer func() {
		if p := recover(); p != nil {
			logPanic(s.m.ctx, "signals: the provider's Close of a live session panicked", p)
		}
	}()
	// The stream's context: a close that the host asked for waits for the provider, and a stream that has ended does
	// not wait for anything. Nothing of what a provider says of its own close is sent.
	_ = session.Close(s.m.ctx)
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
	s.closeProvider(session)
	s.endCalls()
	switch {
	case hostClosed:
		s.sink.endWith(signals.EndClosed)
	default:
		s.sink.closeSilently()
	}
	s.m.remove(s.id)
}

// stopCalls refuses the calls that come from now on, and cancels those in flight.
func (s *serverSession) stopCalls() {
	s.mu.Lock()
	s.ending = true
	s.mu.Unlock()
	s.callStop()
}

// endCalls stops the calls, and waits for those in flight and for their answers to be sent. It is never called from
// inside a call: run, which calls it, is no call.
func (s *serverSession) endCalls() {
	s.stopCalls()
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
		s.m.emit(s.runCall(call, run, session))
		s.mu.Lock()
		delete(s.calls, number)
		s.mu.Unlock()
	}()
}

// runCall runs a call on the provider's session. A panic in it fails the call with Internal, and nothing else.
func (s *serverSession) runCall(
	call callIn, run callFn, session signals.Session,
) (reply *signalspb.OpenOutput) { //nolint:nonamedreturns // The recovery replaces the answer.
	defer func() {
		if p := recover(); p != nil {
			logPanic(s.callCtx, "signals: a call of the provider's live session panicked", p)
			reply = callFailure(call, failure(codes.Internal))
		}
	}()
	return run(s.callCtx, session)
}

// sessionSink is the sink that a provider sends a session through. It keeps the numbers of the session, the tables of
// its frames and its credit, and it checks every frame and every report before it puts it on the stream, so that what
// the plugin sends is what Validate accepts and follows what the plugin sent before.
type sessionSink struct {
	s *serverSession

	// mu guards ended, opened and early, and the order in which messages are put on the stream. The tables and the
	// numbers are the sender's own: a session has one sender.
	mu    sync.Mutex
	ended bool
	// opened is true once the plugin has said that the session is open, or that it will not say it. Before, the
	// provider's end of the session is held in early, and sent after Opened: a session never ends ahead of its open.
	opened bool
	early  *signalspb.OpenOutput
	// returned is true once the provider's Open has returned. Before, the host takes nothing of the session, so a
	// frame that does not fit in the first credit is refused at once: it would wait for ever.
	returned bool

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
	k.mu.Lock()
	returned := k.returned
	k.mu.Unlock()
	if !returned && !s.flow.fits(credit) {
		return streamRefusal("the frame does not fit in the first credit of a session whose Open has not returned")
	}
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
	message := &signalspb.OpenOutput{Session: s.id, Output: &signalspb.OpenOutput_Event{Event: event.ToProto()}}
	if event.Kind == signals.SessionEnded {
		return k.end(ctx, message)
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
	s.m.push(message)
	return nil
}

// end is the provider's end of its session. Before the plugin has said that the session is open, the end is held and
// sent after Opened (open); after, it is put on the stream. The calls in flight are canceled and not waited for: the
// provider may end its session from inside one of them.
func (k *sessionSink) end(ctx context.Context, message *signalspb.OpenOutput) error {
	s := k.s
	k.mu.Lock()
	switch {
	case k.ended:
		k.mu.Unlock()
		return signals.ErrSessionEnded
	case !k.opened:
		k.ended, k.early = true, message
		close(s.done)
		k.mu.Unlock()
		s.stopCalls()
		return nil
	}
	k.mu.Unlock()
	if err := s.m.reserve(ctx, s.done, nil); err != nil {
		return err
	}
	k.mu.Lock()
	if k.ended {
		k.mu.Unlock()
		s.m.unreserve()
		return signals.ErrSessionEnded
	}
	s.m.push(message)
	k.ended = true
	close(s.done)
	k.mu.Unlock()
	s.stopCalls()
	return nil
}

// open says that the session is open, unless the host or the stream has ended it first (opened is false), and then
// sends the end that the provider reported before that, if it did: the end of a session never goes ahead of its
// Opened, and the host has it either way.
func (k *sessionSink) open(opened bool) {
	s := k.s
	k.mu.Lock()
	k.returned = true
	k.mu.Unlock()
	if s.m.reserve(s.m.ctx, nil, nil) != nil {
		return // the stream has ended
	}
	k.mu.Lock()
	k.opened = true
	early := k.early
	k.early = nil
	if opened {
		s.m.push(&signalspb.OpenOutput{Session: s.id, Output: &signalspb.OpenOutput_Opened{Opened: &signalspb.Opened{}}})
	} else {
		s.m.unreserve()
	}
	k.mu.Unlock()
	if early != nil {
		s.m.emit(early)
	}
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
