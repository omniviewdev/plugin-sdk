package logs

import (
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
)

// errSessionClosed is the cause that Close gives the context of a session.
var errSessionClosed = errors.New("logs: the session was closed")

// errResolversBusy is what a call that would start a resolver gets when maxResolvers are running, and a stuck one holds
// a permit: it is answered at once.
var errResolversBusy = signals.Unavailable(errors.New("logs: too many resolvers are running"))

// errResolverPanicked is what a resolver that panicked is reported as, which says nothing of the panic.
var errResolverPanicked = signals.Unavailable(errors.New("logs: the resolver panicked"))

// subjectOfOrigin is the number that every source of a session gives its subject: the origin is the one subject of the
// session.
const subjectOfOrigin SubjectRef = 1

// session is a signals.Session that a Service opened: a catalog that a resolver fills, a selection that the host
// replaces, and a scheduler that streams what the selection covers. Everything that the host gives it is checked
// before it is used, and the session reads nothing but the sources that its resolver listed for its origin.
type session struct {
	svc     *Service
	res     Resource
	origin  signals.QuerySubject
	req     signals.OpenRequest
	subject *NewSubject
	sched   *Scheduler
	ctx     context.Context
	cancel  context.CancelCauseFunc
	ceiling int
	wg      sync.WaitGroup
	// ended is closed when the scheduler has returned, and done when every goroutine of the session has.
	ended chan struct{}
	done  chan struct{}

	// mu guards what follows. The calls that it makes to the scheduler are never waited for by the scheduler's loop.
	mu         sync.Mutex
	cat        *catalog
	sel        *matcher
	limit      int
	revision   uint64
	stopped    bool
	nextRef    SourceRef
	nLive      int
	removedSeq uint64
	removedN   int
	removedQ   []string
	// leftOut names the sources that the resolver named and the catalog does not hold because they were left out, at
	// most maxExamined of them, and unexamined is how many of the first listing were past what is looked at. Together
	// they are the dropped count of the summaries, until one source more than leftOut may name was left out: from then
	// on lostCount is true, leftOut is nil and the count is not known.
	leftOut    map[leftOutKey]struct{}
	unexamined int
	lostCount  bool
	// wants are the changes of selection that wait to go to the scheduler in one call.
	wants []SourceWant
	// cancelReport ends the report of the end of a session that failed, which waits for the sink.
	cancelReport context.CancelCauseFunc
}

var _ signals.Session = (*session)(nil)

// Open starts a session: it lists the sources of the origin with the resolver of its resource, gives the scheduler the
// ones that the selection covers, and returns. The resolver is called in a goroutine of its own so that a resolver that
// is slow, or that does not honour its context, does not hold the opening past the end of ctx.
func (l *Service) Open(ctx context.Context, req signals.OpenRequest, sink signals.Sink) (signals.Session, error) {
	if err := req.Validate(); err != nil {
		return nil, err
	}
	ref := req.Origin.Subject.Reference
	if ref == nil {
		return nil, signals.Invalid(nil)
	}
	res, ok := l.resources[ref.Address.Type]
	if !ok {
		return nil, signals.Unsupported(nil)
	}
	sel, err := compileSelection(req.Selection)
	if err != nil {
		return nil, err
	}
	ceiling := res.LimitCeiling
	if ceiling == 0 {
		ceiling = signals.SourceLimitCeiling
	}
	limit := max(req.Selection.AppliedLimit(signals.DefaultSourceLimit, ceiling), 1)
	sctx, cancel := context.WithCancelCause(ctx)
	listed, err := l.resolve(sctx, res, req.Origin, req.Follow)
	if err != nil {
		cancel(err)
		return nil, err
	}
	// Nothing is sent before Open has returned: the transport takes a frame before the session is open only as far as
	// the first credit goes, and a session that has begun to read would send more.
	gate := &gateSink{Sink: sink, open: make(chan struct{})}
	cfg := Config{
		Sink: gate, Source: signals.Source{PluginID: req.Origin.PluginID, ConnectionID: req.Connection, Native: true},
		Clock: l.clock, Follow: req.Follow, Previous: req.Previous, Limit: limit, Ceiling: ceiling, TailBudget: req.Tail,
	}
	if req.Since > 0 {
		since := time.UnixMicro(req.Since)
		cfg.SinceTime = &since
	}
	sched, err := New(cfg)
	if err != nil {
		cancel(err)
		return nil, signals.Invalid(err)
	}
	rctx, rcancel := context.WithCancelCause(ctx)
	s := &session{
		svc: l, res: res, origin: req.Origin, req: req, sched: sched, ctx: sctx, cancel: cancel, ceiling: ceiling,
		cancelReport: rcancel,
		subject:      &NewSubject{PluginID: req.Origin.PluginID, Subject: req.Origin.Subject},
		ended:        make(chan struct{}), done: make(chan struct{}), cat: newCatalog(res.Dimensions), sel: sel, limit: limit,
		revision: 1,
	}
	s.goroutine(func() { s.runScheduler(ctx, rctx, sink) })
	s.mu.Lock()
	s.populate(listed.Sources)
	s.flushWants()
	s.syncLocked()
	_ = sched.Begin(sctx)
	if !req.Follow {
		_ = sched.Finish(sctx)
	}
	s.mu.Unlock()
	if req.Follow && listed.Events != nil {
		events := listed.Events
		s.goroutine(func() { s.watch(events) })
	}
	go func() {
		s.wg.Wait()
		close(s.done)
	}()
	close(gate.open)
	return s, nil
}

// populate gives the sources of the first listing to the catalog, as many as are looked at, and counts the others.
func (s *session) populate(listed []LogSource) {
	if len(listed) > maxExamined {
		s.unexamined = len(listed) - maxExamined
		s.svc.dropped.Add(int64(s.unexamined))
	}
	for i := range min(len(listed), maxExamined) {
		s.upsert(listed[i], "")
	}
}

// runScheduler runs the scheduler until it stops. A session that stopped for a reason that is not the host's tells the
// host that it is over, or the host would keep a session that sends nothing.
func (s *session) runScheduler(ctx, reportCtx context.Context, sink signals.Sink) {
	defer close(s.ended)
	runErr := s.sched.Run(s.ctx)
	if ctx.Err() == nil && runErr != nil && !errors.Is(runErr, errSessionClosed) &&
		!errors.Is(runErr, signals.ErrSessionEnded) && !errors.Is(runErr, context.Canceled) {
		_ = sink.Report(reportCtx, signals.SessionEvent{
			Kind: signals.SessionEnded, Cause: signals.EndFailed, Message: endFailedMessage,
		})
	}
	s.cancel(context.Cause(s.ctx))
}

// endFailedMessage is what the host is told when a session ends for a reason of the provider's own.
const endFailedMessage = "the logs of the session stopped"

// gateSink holds back the frames and the reports of a session until it is open.
type gateSink struct {
	signals.Sink
	open chan struct{}
}

func (g *gateSink) Send(ctx context.Context, f signals.Frame) error {
	select {
	case <-g.open:
		return g.Sink.Send(ctx, f)
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}

func (g *gateSink) Report(ctx context.Context, ev signals.SessionEvent) error {
	select {
	case <-g.open:
		return g.Sink.Report(ctx, ev)
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}

// goroutine runs fn in a goroutine of the session, which Close waits for.
func (s *session) goroutine(fn func()) {
	s.wg.Add(1)
	s.svc.scheduled.Add(1)
	go func() {
		defer s.wg.Done()
		defer s.svc.scheduled.Add(-1)
		fn()
	}()
}

// resolve lists the sources of the origin. The resolver runs in a goroutine of its own, and the call returns when ctx
// ends whether or not the resolver has: its result, if it ever comes, is dropped.
func (l *Service) resolve(
	ctx context.Context, res Resource, origin signals.QuerySubject, watch bool,
) (*ResolveResult, error) {
	type answer struct {
		res *ResolveResult
		err error
	}
	select {
	case l.permits <- struct{}{}:
	default:
		return nil, errResolversBusy
	}
	got := make(chan answer, 1)
	go func() {
		defer func() { <-l.permits }() // the permit goes when the resolver has really returned
		defer func() {
			if recover() != nil {
				got <- answer{err: errResolverPanicked}
			}
		}()
		r, err := res.Resolve(ctx, ResolveRequest{Origin: origin, Watch: watch})
		got <- answer{r, err}
	}()
	select {
	case a := <-got:
		if a.err != nil {
			return nil, a.err
		}
		if a.res == nil {
			return &ResolveResult{}, nil
		}
		return a.res, nil
	case <-ctx.Done():
		return nil, context.Cause(ctx)
	}
}

// watch applies the events of the resolver until it closes them or the session ends. A resolver that closes its events
// while the session follows has stopped the catalog: the summary says so.
func (s *session) watch(events <-chan SourceEvent) {
	for {
		select {
		case <-s.ctx.Done():
			return
		case ev, ok := <-events:
			if !ok {
				if s.ctx.Err() == nil {
					s.mu.Lock()
					s.stopped = true
					s.revision++
					s.syncLocked()
					s.mu.Unlock()
				}
				return
			}
			s.mu.Lock()
			s.apply(ev)
			s.flushWants()
			s.syncLocked()
			s.mu.Unlock()
		}
	}
}

// apply puts an event of the resolver in the catalog.
func (s *session) apply(ev SourceEvent) {
	switch ev.Type {
	case SourceAdded, SourceUpdated:
		s.upsert(ev.Source, ev.Reason)
	case SourceRemoved:
		s.remove(ev.Source.ID, ev.Reason)
	}
}

// syncLocked tells the scheduler what the summary says of the catalog.
func (s *session) syncLocked() {
	info := CatalogInfo{Total: s.nLive, Revision: s.revision, Stopped: s.stopped}
	if !s.lostCount {
		info.Dropped = new(len(s.leftOut) + s.unexamined)
	}
	_ = s.sched.SetCatalog(s.ctx, info)
}

// leftOutKey is the identity of a source in leftOut: its id, or, for an id that is over its bound and is never held,
// the SHA-256 of the whole of it, so that what a session holds of each source that it left out is bounded.
type leftOutKey struct {
	id     string
	digest [sha256.Size]byte
}

// digestChunk is how much of an id is hashed at a time.
const digestChunk = 512

// keyOf is the key of an id. It does not copy the id: one over its bound is hashed a chunk at a time.
func keyOf(id string) leftOutKey {
	if len(id) <= signals.MaxSourceIDBytes {
		return leftOutKey{id: id}
	}
	hash := sha256.New()
	var chunk [digestChunk]byte
	for len(id) > 0 {
		n := copy(chunk[:], id)
		_, _ = hash.Write(chunk[:n])
		id = id[n:]
	}
	var key leftOutKey
	hash.Sum(key.digest[:0])
	return key
}

// leaveOut counts a source that was left out. One that the catalog holds, as one whose new description or instance is
// refused, stays as it was and is not counted.
func (s *session) leaveOut(id string) {
	s.svc.dropped.Add(1)
	if e := s.cat.get(id); s.lostCount || (e != nil && !e.removed) {
		return
	}
	key := keyOf(id)
	if _, counted := s.leftOut[key]; counted {
		return
	}
	if len(s.leftOut) >= maxExamined {
		s.lostCount, s.leftOut = true, nil
		return
	}
	if s.leftOut == nil {
		s.leftOut = make(map[leftOutKey]struct{})
	}
	key.id = strings.Clone(key.id) // the resolver's string may be a part of something far larger
	s.leftOut[key] = struct{}{}
}

// reasonLine is the line that says why, in the words of the SDK and the reason that the resolver gave, cleaned.
func reasonLine(word, reason string) string {
	if reason = cleanReason(reason); reason != "" {
		return word + ": " + reason
	}
	return word
}

// upsert puts a source in the catalog: a new one is given to the scheduler, one that is known is updated, and a new
// instance of it replaces its stream. A source that is beyond the bounds, or that the session has no room for, is
// dropped alone.
func (s *session) upsert(src LogSource, reason string) {
	if sourceProblem(&src) != "" {
		s.leaveOut(src.ID)
		return
	}
	old := s.cat.get(src.ID)
	e := newEntry(src)
	switch {
	case old == nil || old.removed:
		if s.nLive >= MaxCatalogSources || !s.schedule(e, "") {
			s.leaveOut(src.ID)
			return
		}
		if old != nil {
			s.removedN--
			s.removedQ = slices.DeleteFunc(s.removedQ, func(id string) bool { return id == src.ID })
		}
		s.nLive++
	case old.src.Instance == src.Instance:
		// The same instance: what the resolver says of it may have changed, and so may what the selection says of it,
		// and a source that was not ready is told to try again.
		e.ref, e.selected, e.pinned = old.ref, old.selected, old.pinned
		_ = s.sched.Update(s.ctx, e.ref, s.infoOf(e), e.src.Rank)
		if src.Instance != "" {
			_ = s.sched.Reopen(s.ctx, e.ref)
		}
		selected, pinned := s.sel.selected(e), s.sel.pinned(src.ID)
		if selected != e.selected || pinned != e.pinned {
			e.selected, e.pinned = selected, pinned
			s.wants = append(s.wants, SourceWant{Ref: e.ref, Selected: selected, Pinned: pinned})
		}
	default:
		first := ""
		if old.src.Instance != "" {
			first = reasonLine("restarted", reason)
		}
		if !s.replace(old, e, first) {
			s.leaveOut(src.ID)
			return // the scheduler refused it: the source goes on as it was
		}
	}
	delete(s.leftOut, leftOutKey{id: src.ID}) // a source that is admitted has an id within its bound
	s.cat.put(e)
	s.revision++
}

// replace gives a source a new instance. The old stream is allowed to finish, within ReplaceGrace, and the new one
// opens after it: the scheduler admits the new source now, and refuses it here if it cannot.
func (s *session) replace(old, e *entry, first string) bool {
	source := s.sourceOf(e, first)
	e.selected, e.pinned = s.sel.selected(e), s.sel.pinned(e.src.ID)
	if err := s.sched.Replace(s.ctx, old.ref, source, e.selected, e.pinned); err != nil {
		return false
	}
	e.ref = source.Ref
	return true
}

// infoOf is the source as the scheduler is told of it.
func (s *session) infoOf(e *entry) signals.SourceInfo {
	return signals.SourceInfo{
		Kind: e.src.Kind, Label: e.src.Label, Labels: e.labels, Default: e.src.Default,
	}
}

// schedule gives the source to the scheduler, and has the selection cover it if it does. It reports whether the
// scheduler took it.
func (s *session) schedule(e *entry, firstLine string) bool {
	source := s.sourceOf(e, firstLine)
	if err := s.sched.Add(s.ctx, source); err != nil {
		return false
	}
	e.ref = source.Ref
	e.selected, e.pinned = s.sel.selected(e), s.sel.pinned(e.src.ID)
	if e.selected || e.pinned {
		s.wants = append(s.wants, SourceWant{Ref: source.Ref, Selected: e.selected, Pinned: e.pinned})
	}
	return true
}

// sourceOf makes the scheduler's source of an entry, with a ref of its own.
func (s *session) sourceOf(e *entry, firstLine string) Source {
	s.nextRef++
	ref := s.nextRef
	src := e.src
	kind, known := s.svc.kinds[src.Kind]
	source := Source{
		Ref: ref, ID: src.ID, Rank: src.Rank, Info: s.infoOf(e), Pending: src.Instance == "", FirstLine: firstLine,
		Intro: Introduction{
			Source: ref, ID: src.ID, Labels: e.labels, Subject: subjectOfOrigin, NewSubject: s.subject,
		},
		Open: func(ctx context.Context, sr StreamRequest) (io.ReadCloser, error) {
			if !known || kind.Open == nil {
				return nil, signals.Unsupported(nil)
			}
			return kind.Open(ctx, s.openRequest(ref, src, sr))
		},
	}
	if known && kind.ReplayCount != nil {
		source.ReplayCount = func(ctx context.Context, sr StreamRequest) (int64, error) {
			return kind.ReplayCount(ctx, s.openRequest(ref, src, sr))
		}
	}
	return source
}

// flushWants gives the scheduler the changes of selection that wait, in one call.
func (s *session) flushWants() {
	if len(s.wants) == 0 {
		return
	}
	_ = s.sched.Wants(s.ctx, s.wants)
	s.wants = s.wants[:0]
}

// openRequest is what a kind is asked, from what the scheduler asked of the source.
func (s *session) openRequest(ref SourceRef, src LogSource, sr StreamRequest) OpenRequest {
	return OpenRequest{
		Ref: ref, Origin: s.origin, Source: src, Follow: sr.Follow, Previous: sr.Previous, TailLines: sr.TailLines,
		SinceTime: sr.SinceTime, Resume: sr.Resume,
	}
}

// remove takes a source out of the catalog, and keeps it there as removed: the latest MaxRemovedSources of them are
// kept, and every one that a selection pins.
func (s *session) remove(id, reason string) {
	delete(s.leftOut, keyOf(id))
	if len(id) > signals.MaxSourceIDBytes {
		return
	}
	e := s.cat.get(id)
	if e == nil || e.removed {
		return
	}
	if e.ref != 0 {
		_ = s.sched.RemoveWith(s.ctx, e.ref, reasonLine("removed", reason))
		e.ref = 0
	}
	e.removed, e.selected, e.pinned = true, false, false
	s.removedSeq++
	e.removedAt = s.removedSeq
	s.nLive--
	s.removedN++
	s.removedQ = append(s.removedQ, id)
	s.revision++
	_ = s.sched.Post(s.ctx, signals.SessionEvent{Kind: signals.SessionSource, Source: e.baseInfo()})
	s.evict()
}

// evict forgets the removed sources beyond the latest MaxRemovedSources, oldest first, except the ones that the
// selection pins.
func (s *session) evict() {
	if s.removedN <= MaxRemovedSources {
		return
	}
	pinned := 0
	for _, id := range s.removedQ {
		if s.sel.pinned(id) {
			pinned++
		}
	}
	drop := len(s.removedQ) - pinned - MaxRemovedSources
	kept := s.removedQ[:0]
	for _, id := range s.removedQ {
		if drop > 0 && !s.sel.pinned(id) {
			s.cat.drop(id)
			s.removedN--
			drop--
			continue
		}
		kept = append(kept, id)
	}
	s.removedQ = kept
}

// applySelectionLocked has the scheduler follow the selection for every source that it holds.
func (s *session) applySelectionLocked() {
	for _, e := range s.cat.byID {
		if e.removed || e.ref == 0 {
			continue
		}
		selected, pinned := s.sel.selected(e), s.sel.pinned(e.src.ID)
		if selected == e.selected && pinned == e.pinned {
			continue
		}
		e.selected, e.pinned = selected, pinned
		s.wants = append(s.wants, SourceWant{Ref: e.ref, Selected: selected, Pinned: pinned})
	}
	s.flushWants()
}

func (s *session) isEnded() bool {
	select {
	case <-s.ended:
		return true
	default:
		return s.ctx.Err() != nil
	}
}

// sessionErr maps the end of the scheduler to the end of the session.
func (s *session) sessionErr(err error) error {
	if errors.Is(err, ErrSchedulerEnded) || s.isEnded() {
		return signals.ErrSessionEnded
	}
	return err
}

// Update replaces the selection, and the limit unless it is zero. What the host sends is checked first and a refusal
// changes nothing.
func (s *session) Update(ctx context.Context, selection signals.Selection) (signals.SelectionResult, error) {
	if s.isEnded() {
		return signals.SelectionResult{}, signals.ErrSessionEnded
	}
	m, err := compileSelection(selection)
	if err != nil {
		return signals.SelectionResult{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	limit := max(selection.AppliedLimit(s.limit, s.ceiling), 1)
	if err = s.sched.SetLimit(ctx, limit); err != nil {
		return signals.SelectionResult{}, s.sessionErr(err)
	}
	s.sel, s.limit = m, limit
	s.revision++
	s.applySelectionLocked()
	s.evict()
	s.syncLocked()
	return signals.SelectionResult{Revision: s.revision, Limit: limit}, nil
}

// ListSources returns a page of the catalog, in the order of its labels and then its ids, with the state that each
// source has in the scheduler.
func (s *session) ListSources(ctx context.Context, req signals.SourcesRequest) (signals.SourcePage, error) {
	if s.isEnded() {
		return signals.SourcePage{}, signals.ErrSessionEnded
	}
	if err := req.Validate(); err != nil {
		return signals.SourcePage{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var page signals.SourcePage
	var listErr error
	err := s.sched.Inspect(ctx, func(in Inspector) {
		page, listErr = s.cat.list(req, func(e *entry) signals.SourceInfo {
			if e.ref != 0 {
				if info, ok := in.Info(e.ref); ok {
					return info
				}
				if !e.removed { // a new instance that waits for the old stream to end
					info := e.baseInfo()
					info.State = signals.StatePending
					return info
				}
			}
			return e.baseInfo()
		}, s.revision)
	})
	if err != nil {
		return signals.SourcePage{}, s.sessionErr(err)
	}
	return page, listErr
}

// ListFacetValues returns a page of the values of one dimension of the catalog.
func (s *session) ListFacetValues(
	_ context.Context, req signals.FacetValuesRequest,
) (signals.FacetValuePage, error) {
	if s.isEnded() {
		return signals.FacetValuePage{}, signals.ErrSessionEnded
	}
	if err := req.Validate(); err != nil {
		return signals.FacetValuePage{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cat.facetValues(req)
}

// Close ends the session, and waits until what it runs has stopped or ctx has ended. No line and no report is sent
// after it returns, and the second call is not an error.
func (s *session) Close(ctx context.Context) error {
	s.cancel(errSessionClosed)
	s.cancelReport(errSessionClosed)
	select {
	case <-s.done:
		return nil
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}
