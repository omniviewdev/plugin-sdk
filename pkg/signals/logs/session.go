package logs

import (
	"context"
	"errors"
	"io"
	"slices"
	"sync"
	"time"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
)

// errSessionClosed is the cause that Close gives the context of a session.
var errSessionClosed = errors.New("logs: the session was closed")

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
	// wants are the changes of selection that wait to go to the scheduler in one call.
	wants []SourceWant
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
	cfg := Config{
		Sink: sink, Source: signals.Source{PluginID: req.Origin.PluginID, ConnectionID: req.Connection, Native: true},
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
	s := &session{
		svc: l, res: res, origin: req.Origin, req: req, sched: sched, ctx: sctx, cancel: cancel, ceiling: ceiling,
		subject: &NewSubject{PluginID: req.Origin.PluginID, Subject: req.Origin.Subject},
		ended:   make(chan struct{}), done: make(chan struct{}), cat: newCatalog(res.Dimensions), sel: sel, limit: limit,
		revision: 1,
	}
	s.goroutine(func() {
		defer close(s.ended)
		_ = sched.Run(sctx)
		cancel(context.Cause(sctx))
	})
	s.mu.Lock()
	for i := range min(len(listed.Sources), maxExamined) {
		s.upsert(listed.Sources[i], "")
	}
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
	return s, nil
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
	got := make(chan answer, 1)
	go func() {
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
	_ = s.sched.SetCatalog(s.ctx, CatalogInfo{Total: s.nLive, Revision: s.revision, Stopped: s.stopped})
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
		return
	}
	old := s.cat.get(src.ID)
	e := newEntry(src)
	switch {
	case old == nil || old.removed:
		if s.nLive >= MaxCatalogSources || !s.schedule(e, "") {
			return
		}
		if old != nil {
			s.removedN--
			s.removedQ = slices.DeleteFunc(s.removedQ, func(id string) bool { return id == src.ID })
		}
		s.nLive++
	case old.src.Instance == src.Instance:
		e.ref, e.selected, e.pinned = old.ref, old.selected, old.pinned
		if e.ref != 0 {
			_ = s.sched.Update(s.ctx, e.ref, s.infoOf(e), e.src.Rank)
		}
	default:
		first := ""
		if old.src.Instance != "" {
			first = reasonLine("restarted", reason)
		}
		if old.ref != 0 {
			_ = s.sched.RemoveWith(s.ctx, old.ref, "")
		}
		if !s.schedule(e, first) {
			e.ref = 0
		}
	}
	s.cat.put(e)
	s.revision++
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
	if err := s.sched.Add(s.ctx, source); err != nil {
		return false
	}
	e.ref = ref
	e.selected, e.pinned = s.sel.selected(e), s.sel.pinned(src.ID)
	if e.selected || e.pinned {
		s.wants = append(s.wants, SourceWant{Ref: ref, Selected: e.selected, Pinned: e.pinned})
	}
	return true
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
	select {
	case <-s.done:
		return nil
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}
