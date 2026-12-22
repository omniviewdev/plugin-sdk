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

// pendingCall is a call that waits for its answer. Its place is held until the answer comes or the session ends, even
// when its caller has gone, because an answer to it is not a break of the protocol.
type pendingCall struct {
	kind  callKind
	reply chan callReply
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
}

type sessionState int

const (
	stateOpening sessionState = iota
	stateOpen
)

func newClientSession(m *clientMux, id uint64, sink signals.Sink) *clientSession {
	s := &clientSession{
		m: m, id: id, sink: sink,
		wake: make(chan struct{}, 1), opened: make(chan struct{}), done: make(chan struct{}),
		calls: map[uint64]*pendingCall{},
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

func (s *clientSession) openError() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.openErr
}

// ---- what the consumer is handed ----

// deliver hands the queue to the consumer, and tells the plugin what the host has taken and what it must close. It
// ends when the last item of the session has been delivered.
func (s *clientSession) deliver() {
	defer func() {
		s.stop()
		close(s.done)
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
func (s *clientSession) next() (item, bool) {
	for {
		s.mu.Lock()
		if s.needsEnd {
			s.needsEnd = false
			s.mu.Unlock()
			return item{}, true
		}
		if len(s.queue) > 0 {
			it := s.queue[0]
			s.queue[0] = item{}
			s.queue = s.queue[1:]
			if it.event != nil && !it.final {
				s.reports--
			}
			closing := s.closing && !it.final && !it.stop
			s.mu.Unlock()
			if closing {
				continue // the consumer asked to stop: what is queued is dropped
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
// until the plugin's own end report, which is not delivered a second time.
func (s *clientSession) endLocked(cause signals.EndCause, sentence string, tell bool, openErr error) {
	if s.final {
		return
	}
	s.closing = true
	s.final = true
	s.needsEnd = tell
	ended := signals.SessionEvent{Kind: signals.SessionEnded, Cause: cause, Message: sentence}
	s.queue = []item{{final: true, event: &ended}}
	s.reports, s.inflight = 0, 0
	s.failCallsLocked()
	if s.state == stateOpening && s.openErr == nil {
		if openErr == nil {
			openErr = status.Error(codes.Unavailable, signals.FailUnavailable.Sentence())
		}
		s.openErr = openErr
		close(s.opened)
	}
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

// failCallsLocked answers the calls that wait with the end of the session.
func (s *clientSession) failCallsLocked() {
	for n, c := range s.calls {
		c.reply <- callReply{err: signals.ErrSessionEnded}
		delete(s.calls, n)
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

func (s *clientSession) onOpened() {
	if s.dropping() {
		return
	}
	s.mu.Lock()
	if s.state != stateOpening {
		s.endLocked(signals.EndFailed, sentenceProtocol, true, nil)
		s.mu.Unlock()
		return
	}
	s.state = stateOpen
	close(s.opened)
	s.mu.Unlock()
}

// onRefused is the plugin's no to an open, or the end of one that the host gave up. It is the last message for the
// session, and it has no end report.
func (s *clientSession) onRefused(f *signalspb.Failure) {
	s.mu.Lock()
	if s.final {
		s.mu.Unlock()
		s.m.remove(s.id)
		return
	}
	if s.state != stateOpening {
		if !s.final {
			s.endLocked(signals.EndFailed, sentenceProtocol, true, nil)
		}
		s.mu.Unlock()
		s.m.remove(s.id)
		return
	}
	s.state = stateOpen
	s.openErr = statusOf(f)
	close(s.opened)
	s.closing, s.final, s.needsEnd = true, true, false
	s.queue = []item{{stop: true}}
	s.reports, s.inflight = 0, 0
	s.failCallsLocked()
	s.mu.Unlock()
	s.m.remove(s.id)
	s.dataStop()
	s.signal()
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
		if !s.final {
			// The plugin's own end: what is queued before it is still delivered, and the end is the last.
			s.final = true
			s.queue = append(s.queue, item{final: true, event: &event})
			s.failCallsLocked()
			if s.state == stateOpening {
				s.openErr = status.Error(codes.Unavailable, signals.FailUnavailable.Sentence())
				close(s.opened)
			}
		}
		s.mu.Unlock()
		s.m.remove(s.id)
		s.signal()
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
		s.mu.Unlock()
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
// of call, is the plugin's break of the protocol.
func (s *clientSession) answer(kind callKind, number uint64, out *signalspb.OpenOutput, err error) {
	if s.dropping() {
		return
	}
	s.mu.Lock()
	pending, ok := s.calls[number]
	if !ok || pending.kind != kind {
		s.endLocked(signals.EndFailed, sentenceReply, true, nil)
		s.mu.Unlock()
		return
	}
	delete(s.calls, number)
	pending.reply <- callReply{out: out, err: err}
	s.mu.Unlock()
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
