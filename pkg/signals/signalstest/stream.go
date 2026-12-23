package signalstest

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	signalsplugin "github.com/omniviewdev/plugin-sdk/pkg/signals/plugin"
)

// stopLimit is how long, on the clock of the bubble, the kit gives a session or a stream to stop.
const stopLimit = 5 * time.Second

// readAhead is how far, in bytes of its source, a provider may read while the host gives no credit: the credit of a
// session, the batch that waits to be sent and the batch that is being read.
const readAhead = signals.FlowBudgetBytes + 2*signals.MaxBatchBytes

// The lines that the checks write: the lines of a session that ends, and of a session that is still live.
const (
	deliveredLines = 8
	liveLines      = 3
)

// hostSink is the host's end of a session: the sink that the client hands the frames and the reports of the plugin. It
// records them, and it can be shut, so that the host takes nothing and gives no credit back.
type hostSink struct {
	mu     sync.Mutex
	gate   chan struct{}
	frames []signals.Frame
	events []signals.SessionEvent
	// ready is true once the session has said that it is ready, and framesBefore is how many frames the host had then.
	ready        bool
	framesBefore int
}

var _ signals.Sink = (*hostSink)(nil)

// Next is never called: the client numbers nothing on the host's side.
func (h *hostSink) Next() signals.Stream { return signals.Stream{} }

func (h *hostSink) shut() chan struct{} {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.gate = make(chan struct{})
	return h.gate
}

func (h *hostSink) Send(ctx context.Context, f signals.Frame) error {
	h.mu.Lock()
	gate := h.gate
	h.mu.Unlock()
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return context.Cause(ctx)
		}
	}
	h.mu.Lock()
	h.frames = append(h.frames, f)
	h.mu.Unlock()
	return nil
}

func (h *hostSink) Report(_ context.Context, e signals.SessionEvent) error {
	h.mu.Lock()
	h.events = append(h.events, e)
	if e.Kind == signals.SessionReady && !h.ready {
		h.ready, h.framesBefore = true, len(h.frames)
	}
	h.mu.Unlock()
	return nil
}

func (h *hostSink) snapshot() ([]signals.Frame, []signals.SessionEvent) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.frames), slices.Clone(h.events)
}

// watcher is the provider that the glue serves in a stream check: the provider under test, with a sink that watches
// what the provider sends and what the transport does with it. It checks what a provider alone can get wrong: the
// numbers of its frames and of its table entries, a frame that the transport refuses, a send from Open that has no
// credit, and a sender that is not alone.
type watcher struct {
	signals.Provider
	r *reporter
	// release is closed when the check is over, and lets go of a provider that the watcher held.
	release <-chan struct{}
}

func (w *watcher) Open(ctx context.Context, request signals.OpenRequest, sink signals.Sink) (signals.Session, error) {
	streamer, ok := w.Provider.(signals.Streamer)
	if !ok {
		return nil, signals.Unsupported(nil)
	}
	s := &watchSink{Sink: sink, r: w.r, release: w.release, seq: 1}
	session, err := streamer.Open(ctx, request, s)
	s.returned.Store(true)
	return session, err
}

type watchSink struct {
	signals.Sink
	r        *reporter
	release  <-chan struct{}
	returned atomic.Bool
	inSend   atomic.Int32

	mu      sync.Mutex
	seq     uint64
	subject uint32
	source  uint32
	// over is true once the provider has reported the end of its session, or has been told that the session is over.
	over bool
}

// afterTheEnd reports a call that the provider makes to a session that is over: a second report of the end, a frame
// after it, or a retry of a send that said that the session had ended. It holds the call until the check is over, so
// that a provider that retries does not spin, and says whether it did.
func (s *watchSink) afterTheEnd() bool {
	s.mu.Lock()
	over := s.over
	s.mu.Unlock()
	if over {
		s.r.add(RuleEnd, "the provider sent to its session after the end of the session")
		<-s.release
	}
	return over
}

func (s *watchSink) end() {
	s.mu.Lock()
	s.over = true
	s.mu.Unlock()
}

// Report gives the report to the transport, and notes the end of the session: the provider's own, or the transport's.
func (s *watchSink) Report(ctx context.Context, e signals.SessionEvent) error {
	if s.afterTheEnd() {
		return signals.ErrSessionEnded
	}
	// The transport refuses a summary that breaks its rules, such as a count over its cap, and the host never sees it.
	if e.Kind == signals.SessionSummary {
		if err := e.Validate(); err != nil {
			s.r.refused("a summary of the session", err, RuleFrame)
		}
	}
	err := s.Sink.Report(ctx, e)
	if (err == nil && e.Kind == signals.SessionEnded) || errors.Is(err, signals.ErrSessionEnded) {
		s.end()
	}
	return err
}

// Send checks the numbering of the frame as the provider's own, and then gives it to the transport, whose refusal is
// reported by the rule that it is, unless the numbering has said it already.
func (s *watchSink) Send(ctx context.Context, f signals.Frame) error {
	if s.afterTheEnd() {
		return signals.ErrSessionEnded
	}
	if s.inSend.Add(1) > 1 {
		s.r.add(RuleCredit, "the provider sent from more than one goroutine at once, where a session has one sender")
	}
	defer s.inSend.Add(-1)
	explained := s.numbered(&f)
	err := s.Sink.Send(ctx, f)
	switch {
	case err == nil:
		s.mu.Lock()
		s.seq++
		s.subject += uint32(len(f.Meta.Subjects)) //nolint:gosec // A frame holds at most MaxTableEntries entries.
		s.source += uint32(len(f.Meta.Sources))   //nolint:gosec // The same.
		s.mu.Unlock()
	case errors.Is(err, signals.ErrSessionEnded):
		s.end()
	case explained || isEnd(err):
	case !s.returned.Load() && streamRule(err):
		s.r.add(RulePreOpen, "the provider sent from Open, before it returned, more than a session's first credit")
	default:
		s.r.refused("a frame of the session", err, RuleFrame)
	}
	return err
}

// numbered reports a frame that is not numbered as the next of the session, and says whether it did.
func (s *watchSink) numbered(f *signals.Frame) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	explained := false
	if f.Meta.Seq == nil || *f.Meta.Seq != s.seq {
		s.r.add(RuleSequence, "a frame is not numbered as the next frame of its session, %d", s.seq)
		explained = true
	}
	for i := range f.Meta.Subjects {
		if f.Meta.Subjects[i].N != s.subject+uint32(i) {
			s.r.add(RuleTables, "a subject entry is not numbered as the next of the session: it is sent twice or skipped")
			explained = true
			break
		}
	}
	for i := range f.Meta.Sources {
		if f.Meta.Sources[i].N != s.source+uint32(i) {
			s.r.add(RuleTables, "a log source entry is not numbered as the next of the session: it is sent twice or skipped")
			explained = true
			break
		}
	}
	return explained
}

// The kit's lines: what the source holds, in order, each as long as size, which is at least what the text needs.
func kitLines(n, size int) []string {
	lines := make([]string, n)
	for i := range lines {
		lines[i] = fmt.Sprintf("kit line %05d ", i)
		if pad := size - len(lines[i]); pad > 0 {
			lines[i] += strings.Repeat("x", pad)
		}
	}
	return lines
}

// bed is what a stream check runs in: the plugin glue over an in-memory connection, with the watcher in front of the
// provider and a host's sink behind the client.
type bed struct {
	r       *reporter
	fx      *Fixtures
	conn    *memConn
	client  *signalsplugin.Client
	host    *hostSink
	session signals.Session
	// release lets go of a provider that the watcher held because it sent to a session that was over.
	release chan struct{}
}

// configuringWatcher is the watcher of a provider that has settings, which the watcher leaves to the provider.
type configuringWatcher struct {
	*watcher
	signals.Configurer
}

func newBed(r *reporter, p signals.Provider, fx *Fixtures) *bed {
	if fx.Stream != nil {
		fx.Stream.Source.Reset()
	}
	release := make(chan struct{})
	w := &watcher{Provider: p, r: r, release: release}
	var served signals.Provider = w
	if configurer, ok := p.(signals.Configurer); ok {
		served = configuringWatcher{w, configurer}
	}
	conn, client := newMemConn(served, fx.glue()...)
	return &bed{r: r, fx: fx, conn: conn, client: client, host: &hostSink{}, release: release}
}

func limit() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), stopLimit)
}

// open opens the session of the fixtures, and reports whether it opened.
func (b *bed) open() bool {
	session, err := b.client.Open(context.Background(), b.fx.Stream.Request, b.host)
	if err != nil {
		b.r.add(RuleOpen, "Open failed, and the host would read it as %s", kindOf(err))
		return false
	}
	b.session = session
	return true
}

// feed writes the lines to the source, and waits for the provider and the host to be done with them.
func (b *bed) feed(lines []string) {
	for _, line := range lines {
		b.fx.Stream.Source.Feed(line)
	}
	synctest.Wait()
}

// teardown ends the source, so that a provider that waits on it goes on, and ends the stream.
func (b *bed) teardown() {
	if b.fx.Stream != nil {
		b.fx.Stream.Source.End()
	}
	close(b.release)
	ctx, cancel := limit()
	defer cancel()
	_ = b.client.Close(ctx)
	b.conn.stopped(ctx)
}

// frames checks the frames that the host took: they are numbered 1, 2, 3, introduce each entry once and name only
// entries that they hold, and their lines are those of the source, in order. A line that is missing is the rule that
// the check is of.
func (b *bed) frames(want []string, lost Rule) {
	frames, _ := b.host.snapshot()
	subjects, sources := map[uint32]bool{}, map[uint32]bool{}
	var got []string
	for i := range frames {
		f := &frames[i]
		if f.Meta.Seq == nil || *f.Meta.Seq != uint64(i+1) {
			b.r.add(RuleSequence, "frame %d of the session is not numbered %d", i+1, i+1)
		}
		b.introduced(f, subjects, sources)
		if f.Meta.Kind != signals.KindLogs || f.Meta.Status != signals.StatusOK {
			continue
		}
		for row := range f.Rows {
			if !sources[f.Fields[sourceField].Refs[row]] {
				b.r.add(RuleTables, "a line names a log source that the session does not hold")
			}
			got = append(got, string(f.Fields[bodyField].Bytes(row)))
		}
	}
	if !slices.Equal(got, want) {
		b.r.add(lost, "the host took %d of the %d lines that the source holds, or took them out of order",
			len(got), len(want))
	}
}

// introduced notes the entries that a frame introduces, and reports one that the session already holds.
func (b *bed) introduced(f *signals.Frame, subjects, sources map[uint32]bool) {
	for _, e := range f.Meta.Subjects {
		if subjects[e.N] {
			b.r.add(RuleTables, "a subject entry of the session is sent twice")
		}
		subjects[e.N] = true
	}
	for _, e := range f.Meta.Sources {
		if sources[e.N] {
			b.r.add(RuleTables, "a log source entry of the session is sent twice")
		}
		sources[e.N] = true
	}
}

// endedEarly reports whether the session has ended while its source has not, which is a provider that ends a session
// that is still live.
func (b *bed) endedEarly() bool {
	_, events := b.host.snapshot()
	if !slices.ContainsFunc(events, func(e signals.SessionEvent) bool { return e.Kind == signals.SessionEnded }) {
		return false
	}
	b.r.add(RuleEnd, "the session ended while its source had not, before the host closed it")
	return true
}

// released checks that the provider has let go of its source: every worker that read it has stopped, and has closed
// what it read with. The source is not ended first, which would let a worker that never stops go.
func (b *bed) released() {
	synctest.Wait()
	if n := b.fx.Stream.Source.Readers(); n > 0 {
		b.r.add(RuleCancel, "the provider still reads its source, with %d reads open, after its session was stopped", n)
	}
}

// ended checks that the session ended in one report, which is the last thing that the host was given, with the cause.
func (b *bed) ended(cause signals.EndCause) {
	_, events := b.host.snapshot()
	var ends []int
	for i, e := range events {
		if e.Kind == signals.SessionEnded {
			ends = append(ends, i)
		}
	}
	switch {
	case len(ends) == 0:
		b.r.add(RuleEnd, "the session did not end, where it was due to end with %s", cause)
	case len(ends) > 1 || ends[0] != len(events)-1:
		b.r.add(RuleEnd, "the session ended more than once, or reported after it ended")
	case events[ends[0]].Cause != cause:
		b.r.add(RuleEnd, "the session ended with %s, where it was due to end with %s",
			causeWord(events[ends[0]].Cause), cause)
	}
}

// The backlog of the events that the check of ready writes: events of backlogMessage bytes, more of them than a
// session's first credit holds.
const (
	backlogMessage = 32 << 10
	backlogEvents  = 3 * signals.FlowBudgetBytes / backlogMessage
)

// backlog: the source holds events since the start of the request before the session opens, more than its credit, the
// host takes nothing at first, and one more event comes while the session waits for it. When the session says that it
// is ready, the host has every one of them.
func backlog(b *bed) {
	source, request := b.fx.Events.Source, b.fx.Events.Request
	source.Reset()
	messages := kitLines(backlogEvents+1, backlogMessage)
	add := func(i int) { source.Add(messages[i], request.Since+int64(i)+1) }
	for i := range backlogEvents {
		add(i)
	}
	gate := b.host.shut()
	session, err := b.client.Open(context.Background(), request, b.host)
	if err != nil {
		close(gate)
		b.r.add(RuleOpen, "Open of a session of events failed, and the host would read it as %s", kindOf(err))
		return
	}
	synctest.Wait()
	add(backlogEvents)
	synctest.Wait()
	close(gate)
	synctest.Wait()
	// A provider may say that it is ready a while after its last frame: it has as long as a session has to stop, on the
	// clock of the bubble.
	if _, ready := b.host.atReady(); !ready {
		time.Sleep(stopLimit)
		synctest.Wait()
	}

	frames, ready := b.host.atReady()
	if !ready {
		b.r.add(RuleReady, "a session of events did not say that it was ready, with its backlog read")
	} else {
		sent := map[string]bool{}
		for i := range frames {
			for row := range messagesOf(&frames[i]) {
				sent[row] = true
			}
		}
		if missing := slices.IndexFunc(messages, func(m string) bool { return !sent[m] }); missing >= 0 {
			b.r.add(RuleReady, "a session of events said that it was ready before it had sent event %d of the %d that "+
				"its source held since the start", missing+1, len(messages))
		}
	}
	ctx, cancel := limit()
	defer cancel()
	if closed := session.Close(ctx); closed != nil {
		b.r.add(RuleCancel, "a session of events did not stop in the time that a host gives it when it closes it")
	}
}

// atReady returns the frames that the host had when the session said that it was ready, and whether it did.
func (h *hostSink) atReady() ([]signals.Frame, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.frames[:h.framesBefore]), h.ready
}

// messagesOf are the messages of the rows of a frame of events.
func messagesOf(f *signals.Frame) iter.Seq[string] {
	return func(yield func(string) bool) {
		if f.Meta.Kind != signals.KindEvents || f.Meta.Status != signals.StatusOK {
			return
		}
		column := &f.Fields[eventMessageField]
		for i := range f.Rows {
			if !yield(string(column.Blob[column.Offsets[i]:column.Offsets[i+1]])) {
				return
			}
		}
	}
}

// eventMessageField is the column of an events frame that holds the messages.
const eventMessageField = 4

// eventSessions checks the live session of events.
func (c *checker) eventSessions(t *testing.T, p signals.Provider) {
	inBubble(t, func() {
		b := newBed(c.report.at(overWire), p, c.fx)
		defer b.teardown()
		backlog(b)
	})
}

// The checks of a live session. Each opens a session in a bed of its own, so that what one provider session left does
// not pass to the next.

// delivery: the source writes some lines and ends. The session sends them in frames that are numbered 1, 2, 3, with
// each table entry once, and ends with EndCompleted.
func delivery(b *bed) {
	lines := kitLines(deliveredLines, 0)
	if !b.open() {
		return
	}
	b.feed(lines)
	b.fx.Stream.Source.End()
	synctest.Wait()
	b.frames(lines, RuleSequence)
	b.ended(signals.EndCompleted)
}

// credit: the host takes nothing, and gives no credit back, while the source writes more than the credit of a session.
// The provider waits, and loses nothing: when the host takes the frames, every line is there, in order.
func credit(b *bed) {
	const lineSize = 32 << 10
	lines := kitLines(3*signals.FlowBudgetBytes/lineSize, lineSize)
	gate := b.host.shut()
	if !b.open() {
		return
	}
	b.feed(lines)
	b.fx.Stream.Source.End()
	synctest.Wait()
	if read := b.fx.Stream.Source.Consumed(); read > readAhead {
		b.r.add(RuleCredit, "the provider read %d bytes of its source while the host gave no credit, which is more "+
			"than the %d that a session's credit and the two batches that it holds come to", read, readAhead)
	}
	close(gate)
	synctest.Wait()
	b.frames(lines, RuleCredit)
	b.ended(signals.EndCompleted)
}

// closing: the host closes a session that is live. Close returns, and the session's one end report is EndClosed.
func closing(b *bed) {
	if !b.open() {
		return
	}
	b.feed(kitLines(liveLines, 0))
	if b.endedEarly() {
		return
	}
	ctx, cancel := limit()
	defer cancel()
	if err := b.session.Close(ctx); err != nil {
		b.r.add(RuleCancel, "the session did not stop in the time that a host gives it when it closes it")
		return
	}
	b.ended(signals.EndClosed)
	b.released()
}

// cancelling: the host cancels the stream, which ends every session on it. The provider stops, the glue returns, and
// the host is told, once, that the connection was lost.
func cancelling(b *bed) {
	if !b.open() {
		return
	}
	b.feed(kitLines(liveLines, 0))
	if b.endedEarly() {
		return
	}
	ctx, cancel := limit()
	defer cancel()
	if err := b.client.Close(ctx); err != nil {
		b.r.add(RuleCancel, "the host could not end the stream")
	}
	if !b.conn.stopped(ctx) {
		b.r.add(RuleCancel, "the provider's session did not stop when the host cancelled the stream")
	}
	b.ended(signals.EndConnectionLost)
	b.released()
}

// streams runs the checks of a live session on a provider that streams.
func (c *checker) streams(t *testing.T, p signals.Provider) {
	checks := []func(*bed){delivery, credit, closing, cancelling}
	if _, ok := p.(signals.Configurer); ok && c.fx.Configure != nil {
		checks = append(checks, reconfigure)
	}
	for _, check := range checks {
		inBubble(t, func() {
			b := newBed(c.report.at(overWire), p, c.fx)
			defer b.teardown()
			check(b)
		})
	}
}
