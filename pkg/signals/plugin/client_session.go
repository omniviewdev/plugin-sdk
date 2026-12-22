package signalsplugin

import (
	"context"
	"sync"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	signalspb "github.com/omniviewdev/plugin-sdk/proto/v1/signals"
)

// item is what a session holds for its consumer: a frame, with what it costs in credit, or a report.
type item struct {
	frame  *signals.Frame
	weight int
	seq    uint64
	event  *signals.SessionEvent
	// final is the end report, which is the last item of a session. stop is the last item of a session that was refused,
	// which has no report.
	final bool
	stop  bool
}

// pendingCall is a call that waits for its answer. Its place is held until the answer comes, even when its caller has
// gone or the session has ended, because an answer to it is not a break of the protocol.
type pendingCall struct {
	kind  callKind
	reply chan callReply
	// released is true once the caller has been answered with the end of the session: the answer that comes is dropped.
	released bool
}

type callReply struct {
	out *signalspb.OpenOutput
	err error
}

// clientSession is a session on the host's side of the stream. What the plugin sends for it is checked as it comes
// in, in the one goroutine that reads the stream, and is queued for the consumer, in the order in which it came, within
// the credit of the session. A goroutine of its own hands the queue to the consumer and acknowledges the frames that
// the consumer has taken.
type clientSession struct {
	m    *clientMux
	id   uint64
	sink signals.Sink

	// ctx is the context of everything that is delivered, and ends with the delivery. data is the context of frames and
	// reports before the last, and ends when the session is closed, so that a consumer that is in a call returns
	// at once and the end report is still delivered.
	ctx      context.Context
	stop     context.CancelFunc
	data     context.Context
	dataStop context.CancelFunc

	wake   chan struct{}
	opened chan struct{}
	done   chan struct{}

	// What the reading goroutine alone touches: the checks of what comes in.
	lastSeq     uint64
	tables      signals.SessionTables
	nextSubject uint32
	nextSource  uint32
	kind        signals.Kind
	dropped     int

	mu       sync.Mutex
	state    sessionState
	openErr  error
	queue    []item
	reports  int
	inflight int
	closing  bool
	final    bool
	needsEnd bool // the plugin is to be told to close
	calls    map[uint64]*pendingCall
	callNo   uint64
	// over is true once the plugin has ended the session: only the answers to the calls that are still on the list
	// can come for it, and it leaves the stream when none is.
	over bool
	// routed is true while the session is on its stream, and delivering while its delivery runs. Its place is free
	// when both are false.
	routed     bool
	delivering bool
}

type sessionState int

const (
	// stateOpening is a session that the plugin has not answered.
	stateOpening sessionState = iota
	// stateOpen is a session that the plugin said is open: Open returned it, and its sink is called.
	stateOpen
	// stateFailed is a session whose open failed: Open returned an error, and its sink is never called.
	stateFailed
)

func newClientSession(m *clientMux, id uint64, sink signals.Sink) *clientSession {
	s := &clientSession{
		m: m, id: id, sink: sink,
		wake: make(chan struct{}, 1), opened: make(chan struct{}), done: make(chan struct{}),
		calls: map[uint64]*pendingCall{}, routed: true, delivering: true,
	}
	s.ctx, s.stop = context.WithCancel(context.WithoutCancel(m.ctx))
	s.data, s.dataStop = context.WithCancel(s.ctx)
	return s
}

func (s *clientSession) signal() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// settleLocked answers the open of the session, once: it opened (stateOpen), or it did not (stateFailed) and Open fails
// with err.
func (s *clientSession) settleLocked(state sessionState, err error) {
	if s.state != stateOpening {
		return
	}
	s.state, s.openErr = state, err
	close(s.opened)
	s.signal()
}

// result is what Open returns once the open is answered.
func (s *clientSession) result() (signals.Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state == stateOpen {
		return s, nil
	}
	return nil, s.openErr
}

// giveUp ends the wait of an open whose caller has gone: an open that the plugin has not answered fails, and the
// plugin is told to close it. One that the plugin has answered is what it was.
func (s *clientSession) giveUp(cause error) {
	s.mu.Lock()
	opening := s.state == stateOpening
	s.settleLocked(stateFailed, cause)
	s.mu.Unlock()
	if opening {
		s.beginClose()
	}
}

// unsent drops a session whose open was never sent: the plugin knows nothing of it, so it is told nothing. It returns
// what Open fails with: the end of the stream, when the stream ended first, or err.
func (s *clientSession) unsent(err error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.settleLocked(stateFailed, err)
	s.stopLocked()
	return s.openErr
}

// stopLocked ends a session whose open failed: nothing is queued for its sink but the stop, and nothing of it is
// delivered.
func (s *clientSession) stopLocked() {
	if s.final {
		return
	}
	s.closing, s.final, s.needsEnd = true, true, false
	s.queue = []item{{stop: true}}
	s.reports, s.inflight = 0, 0
	s.failCallsLocked()
	s.dataStop()
	s.signal()
}

// leave marks that the session is off its stream, and frees its place if its delivery is done too.
func (s *clientSession) leave() {
	s.mu.Lock()
	s.routed = false
	free := !s.delivering
	s.mu.Unlock()
	if free {
		s.m.c.release(s)
	}
}

// shutdown is the client's Close of a session that it holds: what is queued for the sink is dropped, but for the last
// item, and what the sink is in is canceled. The last item is still delivered.
func (s *clientSession) shutdown() {
	s.mu.Lock()
	s.closing = true
	s.queue = filterFinal(s.queue)
	s.reports, s.inflight = 0, 0
	s.mu.Unlock()
	s.dataStop()
	s.signal()
}

// ---- what the consumer is handed ----

// deliver hands the queue to the consumer, and tells the plugin what the host has taken and what it must close. It
// ends when the last item of the session has been delivered, and frees the place of the session if it is off its
// stream.
func (s *clientSession) deliver() {
	defer func() {
		s.stop()
		close(s.done)
		s.mu.Lock()
		s.delivering = false
		free := !s.routed
		s.mu.Unlock()
		if free {
			s.m.c.release(s)
		}
	}()
	for {
		it, closeNow := s.next()
		if closeNow {
			// The plugin is told to close. A send that fails is the stream's end, which ends the session as well.
			closeMsg := &signalspb.OpenInput_Close{Close: &signalspb.Close{}}
			_ = s.m.send(s.ctx, &signalspb.OpenInput{Session: s.id, Input: closeMsg})
			continue
		}
		switch {
		case it.stop:
			return
		case it.final:
			_ = s.sink.Report(s.ctx, *it.event)
			return
		case it.frame != nil:
			if s.sink.Send(s.data, *it.frame) != nil {
				s.consumerQuit()
				continue
			}
			s.acknowledge(it)
		case it.event != nil:
			if s.sink.Report(s.data, *it.event) != nil {
				s.consumerQuit()
			}
		}
	}
}

// next returns the next thing to do: an item to hand over, or that the plugin is to be told to close. It waits for one.
// Nothing is handed over before the plugin has said that the session is open, and nothing at all of a session whose
// open failed: its last item is the stop.
func (s *clientSession) next() (item, bool) {
	for {
		s.mu.Lock()
		if s.needsEnd {
			s.needsEnd = false
			s.mu.Unlock()
			return item{}, true
		}
		if len(s.queue) > 0 && s.state != stateOpening {
			it := s.queue[0]
			s.queue[0] = item{}
			s.queue = s.queue[1:]
			if it.event != nil && !it.final {
				s.reports--
			}
			last, opened, closing := it.final || it.stop, s.state == stateOpen, s.closing
			s.mu.Unlock()
			switch {
			case !opened && last:
				return item{stop: true}, false
			case !last && (closing || !opened):
				continue // the consumer asked to stop, or the session never opened: what is queued is dropped
			}
			return it, false
		}
		s.mu.Unlock()
		<-s.wake
	}
}

// acknowledge releases the credit of a frame that the consumer has taken. The credit counts as released from here, and
// the plugin counts it when it has the ack, so the host never counts more than the plugin does.
func (s *clientSession) acknowledge(it item) {
	s.mu.Lock()
	if s.closing {
		s.mu.Unlock()
		return // the plugin has been told to close, and its credit no longer matters
	}
	s.inflight -= it.weight
	s.mu.Unlock()
	ack := &signalspb.OpenInput_Ack{Ack: &signalspb.Ack{Seq: it.seq}}
	_ = s.m.send(s.data, &signalspb.OpenInput{Session: s.id, Input: ack})
}

// consumerQuit ends a session whose consumer has returned an error from a call: the consumer will take nothing more, so
// the plugin is told to close, and the end report is the one that says why.
func (s *clientSession) consumerQuit() {
	s.mu.Lock()
	if !s.closing { // a session that is closing has its end report coming already
		s.endLocked(signals.EndClosed, sentenceConsumer, true, nil)
	}
	s.mu.Unlock()
}

// beginClose is the host's close of the session, or the give-up of an open that was not answered: what is queued is
// dropped, the plugin is told to close, and the end report, which the plugin sends, is the last item.
func (s *clientSession) beginClose() {
	s.mu.Lock()
	if !s.closing {
		s.closing = true
		s.queue = filterFinal(s.queue)
		s.reports, s.inflight = 0, 0
		s.needsEnd = !s.final
		s.failCallsLocked()
	}
	s.mu.Unlock()
	s.dataStop()
	s.signal()
}

// filterFinal keeps the final item of a queue, if it has one.
func filterFinal(queue []item) []item {
	for _, it := range queue {
		if it.final || it.stop {
			return []item{it}
		}
	}
	return nil
}

// endLocked ends the session with a report of the SDK's, for a break of the protocol (tell is true: the plugin is told
// to close) or for a stream that is gone (tell is false). What is queued is dropped. The session stays on the stream
// until the plugin's own end report, which is not delivered a second time. A session that was not open fails to open,
// with openErr, and its sink is given nothing.
func (s *clientSession) endLocked(cause signals.EndCause, sentence string, tell bool, openErr error) {
	if s.final {
		return
	}
	if openErr == nil {
		openErr = status.Error(codes.Unavailable, signals.FailUnavailable.Sentence())
	}
	s.settleLocked(stateFailed, openErr)
	s.closing = true
	s.final = true
	s.needsEnd = tell
	s.queue = []item{{stop: true}}
	if s.state == stateOpen {
		ended := signals.SessionEvent{Kind: signals.SessionEnded, Cause: cause, Message: sentence}
		s.queue = []item{{final: true, event: &ended}}
	}
	s.reports, s.inflight = 0, 0
	s.failCallsLocked()
	s.dataStop()
	s.signal()
}

// abort ends the session because the stream has ended: there is no one to tell.
func (s *clientSession) abort(cause signals.EndCause, sentence string, openErr error) {
	s.mu.Lock()
	s.endLocked(cause, sentence, false, openErr)
	s.mu.Unlock()
}

// violate ends the session because the plugin broke the protocol in what it sent for it, and tells the plugin to close.
func (s *clientSession) violate(sentence string) {
	s.mu.Lock()
	s.endLocked(signals.EndFailed, sentence, true, nil)
	s.mu.Unlock()
}

// failCallsLocked answers the callers of the calls that wait with the end of the session. The calls stay on the list
// until their answers come, so that an answer that crosses the end is not taken for a break of the protocol.
func (s *clientSession) failCallsLocked() {
	for _, c := range s.calls {
		if !c.released {
			c.released = true
			c.reply <- callReply{err: signals.ErrSessionEnded}
		}
	}
}

// ---- what the plugin sends, checked ----

// dropping reports whether what comes in for the session is only to be dropped: the host has closed it or ended it,
// and the plugin has not heard yet.
func (s *clientSession) dropping() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closing || s.final
}

// onOpened is the plugin's yes to an open. The check and the answer are one step, under the lock, so that the open is
// answered once whatever else ends the session.
func (s *clientSession) onOpened() {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.closing || s.final:
		// The host has closed or ended the session, and the plugin had not heard yet.
	case s.state != stateOpening:
		s.endLocked(signals.EndFailed, sentenceProtocol, true, nil)
	default:
		s.settleLocked(stateOpen, nil)
	}
}

// onRefused is the plugin's no to an open, or the end of one that the host gave up. It is the last message for the
// session, and it has no end report.
func (s *clientSession) onRefused(f *signalspb.Failure) {
	s.mu.Lock()
	if s.state == stateOpen {
		s.endLocked(signals.EndFailed, sentenceProtocol, true, nil) // a session that opened is not refused
	} else {
		s.settleLocked(stateFailed, statusOf(f))
		s.stopLocked()
	}
	s.mu.Unlock()
	s.m.remove(s)
}

// onFrame checks a frame against the session before it is queued: its credit, its place in the order, its tables and
// its contract. A frame that fails ends the session, and one that is for a session that is closing is dropped, with a
// limit on how much is: a plugin that goes on sending after the host has closed the session is ending the stream.
func (s *clientSession) onFrame(message *signalspb.Frame, size int) error {
	if s.dropping() {
		s.dropped += size
		if s.dropped > signals.FlowBudgetBytes+signals.MaxWireMessageBytes {
			return violation(sentenceCredit)
		}
		return nil
	}
	weight := frameCredit(size)
	s.mu.Lock()
	over := s.inflight > 0 && s.inflight+weight > signals.FlowBudgetBytes
	s.mu.Unlock()
	if over {
		s.violate(sentenceCredit)
		return nil
	}
	frame, err := signals.FromProto(message)
	if err != nil {
		s.violate(ruleSentence(sentenceFrame, err))
		return nil
	}
	if sentence := s.follow(&frame); sentence != "" {
		s.violate(sentence)
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closing || s.final {
		return nil
	}
	s.inflight += weight
	s.queue = append(s.queue, item{frame: &frame, weight: weight, seq: s.lastSeq})
	s.signal()
	return nil
}

// follow checks that a frame is the next of its session and is valid with the session's tables, and takes its entries
// into them. It returns the sentence for a frame that is not, and nothing for one that is.
func (s *clientSession) follow(f *signals.Frame) string {
	switch {
	case f.Meta.Seq == nil || *f.Meta.Seq != s.lastSeq+1:
		return sentenceSequence
	case len(f.Meta.Subjects) > 0 && f.Meta.Subjects[0].N != s.nextSubject,
		len(f.Meta.Sources) > 0 && f.Meta.Sources[0].N != s.nextSource,
		s.kind != "" && f.Meta.Kind != s.kind:
		return sentenceFrame
	}
	if err := f.Validate(&s.tables); err != nil {
		return ruleSentence(sentenceFrame, err)
	}
	if err := s.tables.Add(f); err != nil {
		return ruleSentence(sentenceFrame, err)
	}
	s.lastSeq++
	s.kind = f.Meta.Kind
	if n := len(f.Meta.Subjects); n > 0 {
		s.nextSubject = f.Meta.Subjects[n-1].N + 1
	}
	if n := len(f.Meta.Sources); n > 0 {
		s.nextSource = f.Meta.Sources[n-1].N + 1
	}
	return ""
}

// onEvent checks a report and queues it. The plugin's end report is the last item of the session, and the session
// leaves the stream with it.
func (s *clientSession) onEvent(message *signalspb.SessionEvent) {
	event, err := signals.SessionEventFromProto(message)
	if err == nil {
		err = event.Validate()
	}
	s.mu.Lock()
	skip := s.closing || s.final
	ended := err == nil && event.Kind == signals.SessionEnded
	switch {
	case err != nil && skip:
		s.mu.Unlock()
		return
	case err != nil:
		s.endLocked(signals.EndFailed, ruleSentence(sentenceEvent, err), true, nil)
	case ended:
		switch {
		case s.final:
		case s.state == stateOpen:
			// The plugin's own end: what is queued before it is still delivered, and the end is the last.
			s.final = true
			s.queue = append(s.queue, item{final: true, event: &event})
			s.signal()
		default:
			// An open that the plugin ended before it said that it was open has failed.
			s.settleLocked(stateFailed, status.Error(codes.Unavailable, signals.FailUnavailable.Sentence()))
			s.stopLocked()
		}
		s.over = true
		s.failCallsLocked()
		idle := len(s.calls) == 0
		s.mu.Unlock()
		if idle {
			s.m.remove(s)
		}
		return
	case skip:
	case event.Kind == signals.SessionRetired:
		if err = s.tables.Retire(event.Retired); err != nil {
			s.endLocked(signals.EndFailed, ruleSentence(sentenceEvent, err), true, nil)
			break
		}
		fallthrough
	default:
		if s.reports >= maxQueuedReports {
			s.endLocked(signals.EndFailed, sentenceReport, true, nil)
			break
		}
		s.reports++
		s.queue = append(s.queue, item{event: &event})
		s.signal()
	}
	s.mu.Unlock()
}

// ---- calls ----

// call sends a call of the host and waits for its answer. At most maxSessionCalls are in flight, a number that includes
// those whose callers have gone and whose answers have not come.
func (s *clientSession) call(
	ctx context.Context, kind callKind, build func(number uint64) *signalspb.OpenInput,
) (*signalspb.OpenOutput, error) {
	s.mu.Lock()
	switch {
	case s.closing || s.final:
		s.mu.Unlock()
		return nil, signals.ErrSessionEnded
	case len(s.calls) >= maxSessionCalls:
		s.mu.Unlock()
		return nil, status.Error(codes.ResourceExhausted, signals.FailTooLarge.Sentence())
	}
	s.callNo++
	number := s.callNo
	pending := &pendingCall{kind: kind, reply: make(chan callReply, 1)}
	s.calls[number] = pending
	s.mu.Unlock()

	if err := s.m.send(ctx, build(number)); err != nil {
		s.mu.Lock()
		delete(s.calls, number) // nothing was sent, so no answer is to come
		idle := s.over && len(s.calls) == 0
		s.mu.Unlock()
		if idle {
			s.m.remove(s)
		}
		return nil, err
	}
	select {
	case r := <-pending.reply:
		return r.out, r.err
	case <-ctx.Done():
		return nil, context.Cause(ctx) // the place is held for the answer
	}
}

// answer takes the call that an answer is for off the list. An answer for a call that is not on it, or for another kind
// of call, is the plugin's break of the protocol, unless the host has closed or ended the session.
func (s *clientSession) answer(kind callKind, number uint64, out *signalspb.OpenOutput, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	pending, ok := s.calls[number]
	switch {
	case ok && pending.kind == kind:
		delete(s.calls, number)
		if !pending.released {
			pending.reply <- callReply{out: out, err: err}
		}
	case s.closing || s.final:
		// The host has closed or ended the session, and the plugin had not heard yet: what comes is dropped.
	default:
		s.endLocked(signals.EndFailed, sentenceReply, true, nil)
	}
}

// afterEnd takes what comes for a session after the plugin has ended it, and reports whether it has. What can come
// then is only an answer to a call that the host made before it heard of the end: the call and the end crossed, which
// is no break of the protocol, and its caller has had the end already. taken reports whether what came is such an
// answer. The session leaves the stream when no answer is still to come.
func (s *clientSession) afterEnd(out *signalspb.OpenOutput) (bool, bool) {
	kind, number, isAnswer := answerOf(out)
	s.mu.Lock()
	if !s.over {
		s.mu.Unlock()
		return false, false
	}
	pending, ok := s.calls[number]
	taken := isAnswer && ok && pending.kind == kind
	if taken {
		delete(s.calls, number)
	}
	idle := len(s.calls) == 0
	s.mu.Unlock()
	if taken && idle {
		s.m.remove(s)
	}
	return true, taken
}

// answerOf returns the kind and the number of the call that a message answers, and false for a message that answers
// none.
func answerOf(out *signalspb.OpenOutput) (callKind, uint64, bool) {
	switch o := out.GetOutput().(type) {
	case *signalspb.OpenOutput_Update:
		return callUpdate, o.Update.GetCall(), true
	case *signalspb.OpenOutput_ListSources:
		return callList, o.ListSources.GetCall(), true
	case *signalspb.OpenOutput_ListFacetValues:
		return callFacets, o.ListFacetValues.GetCall(), true
	}
	return 0, 0, false
}

func (s *clientSession) onUpdate(o *signalspb.UpdateOutput) {
	switch r := o.GetResult().(type) {
	case *signalspb.UpdateOutput_Applied:
		result, err := signals.SelectionResultFromProto(r.Applied)
		if err == nil {
			err = result.Validate()
		}
		if err != nil {
			s.violate(ruleSentence(sentenceReply, err))
			return
		}
		s.answer(callUpdate, o.GetCall(), &signalspb.OpenOutput{Output: &signalspb.OpenOutput_Update{Update: o}}, nil)
	case *signalspb.UpdateOutput_Failed:
		s.answer(callUpdate, o.GetCall(), nil, statusOf(r.Failed))
	default:
		s.violate(sentenceReply)
	}
}

func (s *clientSession) onListSources(o *signalspb.ListSourcesOutput) {
	switch r := o.GetResult().(type) {
	case *signalspb.ListSourcesOutput_Page:
		page, err := signals.SourcePageFromProto(r.Page)
		if err == nil {
			err = page.Validate()
		}
		if err != nil {
			s.violate(ruleSentence(sentenceReply, err))
			return
		}
		s.answer(callList, o.GetCall(), &signalspb.OpenOutput{Output: &signalspb.OpenOutput_ListSources{ListSources: o}}, nil)
	case *signalspb.ListSourcesOutput_Failed:
		s.answer(callList, o.GetCall(), nil, statusOf(r.Failed))
	default:
		s.violate(sentenceReply)
	}
}

func (s *clientSession) onListFacetValues(o *signalspb.ListFacetValuesOutput) {
	switch r := o.GetResult().(type) {
	case *signalspb.ListFacetValuesOutput_Page:
		page, err := signals.FacetValuePageFromProto(r.Page)
		if err == nil {
			err = page.Validate()
		}
		if err != nil {
			s.violate(ruleSentence(sentenceReply, err))
			return
		}
		out := &signalspb.OpenOutput{Output: &signalspb.OpenOutput_ListFacetValues{ListFacetValues: o}}
		s.answer(callFacets, o.GetCall(), out, nil)
	case *signalspb.ListFacetValuesOutput_Failed:
		s.answer(callFacets, o.GetCall(), nil, statusOf(r.Failed))
	default:
		s.violate(sentenceReply)
	}
}

// ---- signals.Session ----

var _ signals.Session = (*clientSession)(nil)

// Update replaces the selection of the session, and returns what the plugin applied.
func (s *clientSession) Update(ctx context.Context, selection signals.Selection) (signals.SelectionResult, error) {
	if err := selection.Validate(); err != nil {
		return signals.SelectionResult{}, requestRefused(err)
	}
	out, err := s.call(ctx, callUpdate, func(n uint64) *signalspb.OpenInput {
		return &signalspb.OpenInput{Session: s.id, Input: &signalspb.OpenInput_Update{
			Update: &signalspb.UpdateInput{Call: n, Selection: selection.ToProto()},
		}}
	})
	if err != nil {
		return signals.SelectionResult{}, err
	}
	result, err := signals.SelectionResultFromProto(out.GetUpdate().GetApplied())
	if err != nil {
		return signals.SelectionResult{}, answerRefused(err)
	}
	return result, nil
}

// ListSources returns a page of the session's catalog.
func (s *clientSession) ListSources(ctx context.Context, request signals.SourcesRequest) (signals.SourcePage, error) {
	if err := request.Validate(); err != nil {
		return signals.SourcePage{}, requestRefused(err)
	}
	out, err := s.call(ctx, callList, func(n uint64) *signalspb.OpenInput {
		return &signalspb.OpenInput{Session: s.id, Input: &signalspb.OpenInput_ListSources{
			ListSources: &signalspb.ListSourcesInput{Call: n, Request: request.ToProto()},
		}}
	})
	if err != nil {
		return signals.SourcePage{}, err
	}
	page, err := signals.SourcePageFromProto(out.GetListSources().GetPage())
	if err != nil {
		return signals.SourcePage{}, answerRefused(err)
	}
	return page, nil
}

// ListFacetValues returns a page of the values of one dimension of the session's catalog.
func (s *clientSession) ListFacetValues(
	ctx context.Context, request signals.FacetValuesRequest,
) (signals.FacetValuePage, error) {
	if err := request.Validate(); err != nil {
		return signals.FacetValuePage{}, requestRefused(err)
	}
	out, err := s.call(ctx, callFacets, func(n uint64) *signalspb.OpenInput {
		return &signalspb.OpenInput{Session: s.id, Input: &signalspb.OpenInput_ListFacetValues{
			ListFacetValues: &signalspb.ListFacetValuesInput{Call: n, Request: request.ToProto()},
		}}
	})
	if err != nil {
		return signals.FacetValuePage{}, err
	}
	page, err := signals.FacetValuePageFromProto(out.GetListFacetValues().GetPage())
	if err != nil {
		return signals.FacetValuePage{}, answerRefused(err)
	}
	return page, nil
}

// Close asks the plugin to close the session, and waits for the end report to be delivered, or for ctx to end.
func (s *clientSession) Close(ctx context.Context) error {
	s.beginClose()
	select {
	case <-s.done:
		return nil
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}
