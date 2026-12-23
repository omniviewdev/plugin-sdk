package signalsplugin

import (
	"context"
	"errors"
	"sync"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	signalspb "github.com/omniviewdev/plugin-sdk/proto/v1/signals"
)

var _ signals.Streamer = (*Client)(nil)

var (
	errClientClosed = errors.New("signals: the client was closed")
	errSinksHeld    = errors.New("signals: a sink did not return when its context ended")
)

// Open opens a session of live logs or events on the plugin's stream, and returns it once the plugin has said that it
// is open. The stream is one for every session of the plugin: it is opened with the first session, and opened again,
// on the next, when it has ended.
//
// On the host's side the sink is the consumer: it is the host's own, and the client calls it. Send takes each frame of
// the session in order, and the client acknowledges the frame when Send has returned, which releases the plugin's
// credit for it, so a consumer that is slow makes the plugin wait and never makes the host hold more than the credit.
// Report takes the reports, and the last report that it takes is always the end of the session: the plugin's own, or
// one of the SDK's when the stream breaks or the plugin breaks the protocol. Next is never called. The sink is called
// once the plugin has said that the session is open, which may be before Open returns, and never for a session whose
// open failed: such a sink hears nothing. Send and Report honour their context, which ends when the session has been
// delivered to its end, and when the client is closed, and a sink that does not return when it ends holds the session.
//
// ctx bounds the wait for the plugin's answer and no more: a session that is open does not end with it, it ends with
// Close.
//
// A message of the plugin that breaks the protocol ends the session that it is for, or the stream, with a sentence of
// this SDK that holds nothing the plugin sent: the session ends with the cause EndFailed, and a stream that ended with
// the cause EndConnectionLost for every session on it. The error of an open that failed is the code that the plugin
// said, with the sentence of the code. A session holds one of the client's places until its sink has had the last of
// it: past maxStreamSessions places, Open fails with ResourceExhausted.
func (c *Client) Open(ctx context.Context, request signals.OpenRequest, sink signals.Sink) (signals.Session, error) {
	if sink == nil {
		return nil, status.Error(codes.InvalidArgument, signals.FailInvalid.Sentence())
	}
	if err := request.Validate(); err != nil {
		return nil, requestRefused(err)
	}
	m, err := c.stream()
	if err != nil {
		return nil, err
	}
	if c.hookStream != nil {
		c.hookStream()
	}
	return m.open(ctx, request, sink)
}

// Close ends the stream, and every session on it with the cause EndConnectionLost. The client opens another stream for
// a session that is opened after it, unless it is closed: then Open fails.
//
// Close cancels what every sink is in, but its last report, drops what is queued for it, and waits for every goroutine
// of the client to return, until ctx ends: each sink has then been given the last report of its session, with a context
// that is live. When ctx ends first, the context of the last reports is canceled too, and Close returns when every
// goroutine of the client has returned or is in a call of a sink's, without waiting for a sink. A goroutine that is
// still in a sink then is held by the host's own code, which has not returned since its context ended, and nothing of
// the client holds it: it returns when the sink does, and Close returns an error that says that one is left.
func (c *Client) Close(ctx context.Context) error {
	c.stop(errClientClosed)
	// The watcher of the connection runs no code of the host's, so it ends with the root context.
	<-c.peer.watched
	c.mu.Lock()
	m := c.mux
	held := make([]*clientSession, 0, len(c.held))
	for s := range c.held {
		held = append(held, s)
	}
	c.mu.Unlock()
	if m != nil {
		m.fail(signals.EndConnectionLost, sentenceLost, nil)
	}
	for _, s := range held {
		s.shutdown()
	}
	stopWaking := context.AfterFunc(ctx, c.wake)
	defer stopWaking()
	defer c.endSinks()
	c.life.Lock()
	defer c.life.Unlock()
	for c.running > 0 && ctx.Err() == nil {
		c.cond.Wait()
	}
	if c.running == 0 {
		return nil
	}
	// The goroutines that are left are in the sinks, or will be or return: nothing else that they wait for is live.
	c.endSinks()
	for c.running > c.sinking {
		c.cond.Wait()
	}
	if c.sinking > 0 {
		return errSinksHeld
	}
	return nil
}

// spawnLocked starts a goroutine of the client, which Close waits for. c.mu is held.
func (c *Client) spawnLocked(f func()) {
	c.life.Lock()
	c.running++
	c.life.Unlock()
	go func() {
		defer c.counted(&c.running)
		f()
	}()
}

// sink runs a call of a sink, counted, so that Close tells a goroutine that is in the host's code from one in the
// client's.
func (c *Client) sink(call func() error) error {
	c.life.Lock()
	c.sinking++
	c.life.Unlock()
	defer c.counted(&c.sinking)
	return call()
}

// counted takes one off a count of the goroutines of the client, and wakes Close.
func (c *Client) counted(n *int) {
	c.life.Lock()
	*n--
	c.cond.Broadcast()
	c.life.Unlock()
}

// wake wakes Close when its context ends.
func (c *Client) wake() {
	c.life.Lock()
	c.cond.Broadcast()
	c.life.Unlock()
}

// stream returns the stream of the client, and opens it when there is none.
func (c *Client) stream() (*clientMux, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.root.Err() != nil {
		return nil, status.Error(codes.Unavailable, signals.FailUnavailable.Sentence())
	}
	if c.mux != nil {
		return c.mux, nil
	}
	ctx, cancel := context.WithCancelCause(c.root)
	stream, err := c.client.Open(ctx, callOptions()...)
	if err != nil {
		cancel(err)
		return nil, callStatus(err)
	}
	m := &clientMux{
		c: c, stream: stream, ctx: ctx, cancel: cancel,
		out:      make(chan *signalspb.OpenInput, signals.OutputBuffer),
		order:    make(chan struct{}, 1),
		sessions: map[uint64]*clientSession{},
		late:     map[lateCall]callKind{},
	}
	c.mux = m
	c.spawnLocked(m.write)
	c.spawnLocked(m.read)
	return m, nil
}

// forget drops a stream that has ended, so that the next session opens another.
func (c *Client) forget(m *clientMux) {
	c.mu.Lock()
	if c.mux == m {
		c.mux = nil
	}
	c.mu.Unlock()
}

// hold gives a session a place, and starts its delivery. There is no place after Close, nor past maxStreamSessions.
func (c *Client) hold(s *clientSession) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case c.root.Err() != nil:
		return status.Error(codes.Unavailable, signals.FailUnavailable.Sentence())
	case len(c.held) >= maxStreamSessions:
		return status.Error(codes.ResourceExhausted, signals.FailTooLarge.Sentence())
	}
	c.held[s] = struct{}{}
	c.spawnLocked(s.deliver)
	return nil
}

// release frees the place of a session that has left its stream and whose sink has had the last of it.
func (c *Client) release(s *clientSession) {
	c.mu.Lock()
	delete(c.held, s)
	c.mu.Unlock()
}

// clientMux is the host's end of one stream: the one reader of what the plugin sends, the one writer of what the host
// sends, and the sessions between them. Nothing it holds grows with what the plugin sends: a session holds at most its
// credit in frames and a bounded number of reports, and what is not for a session that is live is not held.
type clientMux struct {
	c      *Client
	stream signalspb.SignalsPlugin_OpenClient
	ctx    context.Context
	cancel context.CancelCauseFunc
	// out is what the writer sends. A sender waits for room in it, and there is no other queue of what the host sends.
	out chan *signalspb.OpenInput
	// order is held by the open that is numbered and sent, so that the numbers reach the plugin in the order in which
	// they were given: the plugin ends the stream for a number that is not above every number before it. It is a
	// channel, so that an open that waits for it gives up with its context.
	order chan struct{}

	mu       sync.Mutex
	sessions map[uint64]*clientSession
	issued   uint64
	// committed is the number of the last session whose open the writer has taken to send. A message of the plugin for
	// a session above it is for an open that the plugin cannot have had: it guessed the number.
	committed uint64
	failed    bool
	// endErr is what an open fails with once the stream has ended: the code that the plugin ended it with, cleaned.
	endErr error
	// late is the calls of the sessions that the plugin has ended whose answers have not come: a call that crossed the
	// end of its session is answered after it, which is no break of the protocol. It holds at most maxLateAnswers.
	late map[lateCall]callKind
}

// lateCall is a call of a session that has ended, whose answer may still come.
type lateCall struct{ session, call uint64 }

// endError returns what an open fails with on a stream that has ended.
func (m *clientMux) endError() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.endErr != nil {
		return m.endErr
	}
	return status.Error(codes.Unavailable, signals.FailUnavailable.Sentence())
}

// send puts a message of the host in the output, and waits for room until ctx ends or the stream does.
func (m *clientMux) send(ctx context.Context, msg *signalspb.OpenInput) error {
	select {
	case m.out <- msg:
		return nil
	case <-ctx.Done():
		return context.Cause(ctx)
	case <-m.ctx.Done():
		return m.endError()
	}
}

// write sends the host's messages, one at a time. A write that fails ends the stream.
func (m *clientMux) write() {
	for {
		select {
		case msg := <-m.out:
			if msg.GetOpen() != nil {
				// From here the plugin may answer the session. Opens are put in out in the order of their numbers.
				m.mu.Lock()
				m.committed = msg.GetSession()
				m.mu.Unlock()
			}
			if err := m.stream.SendMsg(msg); err != nil {
				// A send that fails is a stream that has ended, and the read says how: with the plugin's status, which
				// is the code that the host acts on. The sends that wait for room are released when the read has failed.
				return
			}
		case <-m.ctx.Done():
			return
		}
	}
}

// read admits and decodes what the plugin sends, leniently, and acts on each message. It is the only reader, and it
// never waits for a consumer, so that one slow session does not hold up the others.
func (m *clientMux) read() {
	for {
		out := &signalspb.OpenOutput{}
		admitted := newAdmission(out)
		err := m.stream.RecvMsg(admitted)
		switch {
		case err != nil:
			// The code of the plugin's status is kept, for the session that was waiting to open, and its text is not.
			code := status.Code(err)
			if code == codes.OK || code == codes.Unknown {
				code = codes.Unavailable
			}
			m.fail(signals.EndConnectionLost, sentenceLost, status.Error(code, kindOf(code).Sentence()))
			return
		case admitted.err != nil:
			m.fail(signals.EndFailed, sentenceProtocol, nil)
			return
		}
		if err = m.receive(out, admitted.size); err != nil {
			m.fail(signals.EndFailed, err.Error(), nil)
			return
		}
	}
}

// fail ends the stream, and every session on it. It is the one end of a stream, whatever ends it. openErr is what a
// session that was waiting to open fails with, and so does every open after, and nil says that the plugin is
// unavailable.
func (m *clientMux) fail(cause signals.EndCause, sentence string, openErr error) {
	if openErr == nil {
		openErr = status.Error(codes.Unavailable, signals.FailUnavailable.Sentence())
	}
	m.mu.Lock()
	if m.failed {
		m.mu.Unlock()
		return
	}
	m.failed = true
	m.endErr = openErr
	sessions := m.sessions
	m.sessions = map[uint64]*clientSession{}
	m.mu.Unlock()
	m.c.forget(m)
	// The sessions are told first, so that a call that is released by the end of the stream finds why.
	for _, s := range sessions {
		s.abort(cause, sentence, openErr)
		s.leave()
	}
	m.cancel(violation(sentence))
}

// open registers a session, asks the plugin to open it, and waits for the answer.
func (m *clientMux) open(ctx context.Context, request signals.OpenRequest, sink signals.Sink) (signals.Session, error) {
	select {
	case m.order <- struct{}{}:
	case <-ctx.Done():
		return nil, context.Cause(ctx)
	case <-m.ctx.Done():
		return nil, m.endError()
	}
	s, err := m.register(sink)
	if err != nil {
		<-m.order
		return nil, err
	}
	if m.c.hookIssued != nil {
		m.c.hookIssued(s.id)
	}
	err = m.send(ctx, &signalspb.OpenInput{Session: s.id, Input: &signalspb.OpenInput_Open{Open: request.ToProto()}})
	<-m.order
	if err != nil {
		// The plugin never heard of the session: it is dropped here, and the plugin is told nothing of it.
		m.remove(s)
		return nil, s.unsent(err)
	}
	select {
	case <-s.opened:
	case <-ctx.Done():
		s.giveUp(context.Cause(ctx))
	}
	return s.result()
}

// register numbers a session, gives it a place and puts it on the stream.
func (m *clientMux) register(sink signals.Sink) (*clientSession, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failed {
		return nil, m.endErr
	}
	s := newClientSession(m, m.issued+1, sink)
	if err := m.c.hold(s); err != nil {
		return nil, err
	}
	m.issued = s.id
	m.sessions[s.id] = s
	return s, nil
}

// receive acts on one message of the plugin. It returns an error, which is a sentence of this package, for a message
// that breaks the protocol in a way that cannot be told to a session: it is for a session that is not live. Anything
// that a session can be told is told to it, and ends it alone.
func (m *clientMux) receive(out *signalspb.OpenOutput, size int) error {
	id := out.GetSession()
	m.mu.Lock()
	committed := m.committed
	s := m.sessions[id]
	m.mu.Unlock()
	switch {
	case id == 0 || id > committed:
		return violation(sentenceProtocol) // a session whose open the plugin has not had
	case s == nil:
		return m.lateAnswer(id, out) // a session that has ended takes only the answers to its calls
	}
	switch o := out.GetOutput().(type) {
	case nil:
		return nil // a message of a newer plugin that this reader has no use for
	case *signalspb.OpenOutput_Opened:
		s.onOpened()
	case *signalspb.OpenOutput_Refused:
		s.onRefused(o.Refused)
	case *signalspb.OpenOutput_Frame:
		return s.onFrame(o.Frame, size)
	case *signalspb.OpenOutput_Event:
		return s.onEvent(o.Event)
	case *signalspb.OpenOutput_Update:
		s.onUpdate(o.Update)
	case *signalspb.OpenOutput_ListSources:
		s.onListSources(o.ListSources)
	case *signalspb.OpenOutput_ListFacetValues:
		s.onListFacetValues(o.ListFacetValues)
	}
	return nil
}

// expectLate keeps the calls of a session that the plugin has ended, whose answers may still come. It returns the
// sentence that retires the stream when more answers are due than a stream waits for.
func (m *clientMux) expectLate(session uint64, calls map[uint64]*pendingCall) error {
	if len(calls) == 0 {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for number, c := range calls {
		m.late[lateCall{session, number}] = c.kind
	}
	if len(m.late) > maxLateAnswers {
		return violation(sentenceLate)
	}
	return nil
}

// lateAnswer takes the answer to a call of a session that has ended. Anything else for such a session, and an answer
// that no call waits for, is a break of the protocol.
func (m *clientMux) lateAnswer(session uint64, out *signalspb.OpenOutput) error {
	kind, number, isAnswer := answerOf(out)
	key := lateCall{session, number}
	m.mu.Lock()
	defer m.mu.Unlock()
	if want, due := m.late[key]; isAnswer && due && want == kind {
		delete(m.late, key)
		return nil
	}
	return violation(sentenceProtocol)
}

// forgetLate drops a call whose send failed: no answer to it is to come.
func (m *clientMux) forgetLate(session, call uint64) {
	m.mu.Lock()
	delete(m.late, lateCall{session, call})
	m.mu.Unlock()
}

// remove drops a session that has ended from the stream: a message for it from now on is a break of the protocol.
func (m *clientMux) remove(s *clientSession) {
	m.mu.Lock()
	if m.sessions[s.id] == s {
		delete(m.sessions, s.id)
	}
	m.mu.Unlock()
	s.leave()
}
