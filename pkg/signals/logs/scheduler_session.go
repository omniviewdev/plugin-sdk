package logs

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/omniviewdev/plugin-sdk/pkg/severity"
	"github.com/omniviewdev/plugin-sdk/pkg/signals"
)

// ErrSourceNotReady is what a source's Open returns for a source that cannot be opened yet: the source turns pending,
// takes no slot and no failure is counted. A new instance of the source (Remove, then Add with a new Ref) opens it.
var ErrSourceNotReady = errors.New("logs: the source is not ready")

// SummaryInterval is the shortest time between two summary reports of a session.
const SummaryInterval = 250 * time.Millisecond

// CatalogInfo is what the catalog of a session tells its scheduler for the summary.
type CatalogInfo struct {
	// Dropped counts the sources that the catalog's owner named for this session and left out of the catalog; see
	// signals.Summary.Dropped. Nil is not known: an owner that does not count them, or can no longer.
	Dropped *int
	// Total is the sources of the catalog that are not removed.
	Total int
	// Revision counts the changes of the selection, the limit and the catalog, and starts at 1.
	Revision uint64
	// Stopped says that the catalog is no longer followed.
	Stopped bool
}

// Inspector reads the state of the sources of a scheduler, in the goroutine of its loop.
type Inspector interface {
	// Info returns the source as the session reports it, or false for a ref that the scheduler does not hold.
	Info(ref SourceRef) (signals.SourceInfo, bool)
}

type inspector struct{ s *Scheduler }

func (i inspector) Info(ref SourceRef) (signals.SourceInfo, bool) {
	st := i.s.srcs[ref]
	if st == nil {
		return signals.SourceInfo{}, false
	}
	info, ok := i.s.eng.info(ref)
	if !ok {
		return signals.SourceInfo{}, false
	}
	return sourceInfo(st, info), true
}

// SetCatalog sets what the summary says of the catalog, and starts the summaries: a summary is reported when the
// counts change, at most once in SummaryInterval, as the latest of them.
func (s *Scheduler) SetCatalog(ctx context.Context, info CatalogInfo) error {
	if info.Dropped != nil {
		// A copy, which the caller cannot change under the loop, and within what a report may hold.
		info.Dropped = new(min(*info.Dropped, signals.MaxSourceCount))
	}
	return s.call(ctx, func() error {
		s.cat = &info
		s.summaryDirty = true
		return nil
	})
}

// Begin says that the sources that were given a slot so far are the start of the session: it reports ready once each
// has opened, ended, failed or turned pending.
func (s *Scheduler) Begin(ctx context.Context) error {
	return s.call(ctx, func() error {
		s.eng.markStart()
		s.begun = true
		return nil
	})
}

// Post queues the report of the state of a source that the scheduler does not hold, such as one that left the
// catalog. The reports that wait are one for each source, the latest, and at most MaxSources of them: a report of one
// more source is refused with ErrTooManySources. Only the report of a source is taken.
func (s *Scheduler) Post(ctx context.Context, ev signals.SessionEvent) error {
	if ev.Kind != signals.SessionSource || ev.Validate() != nil {
		return ErrBadSource
	}
	return s.call(ctx, func() error {
		if _, held := s.posted[ev.Source.ID]; !held && len(s.posted) >= MaxSources {
			return ErrTooManySources
		}
		s.posted[ev.Source.ID] = ev
		return nil
	})
}

// Inspect runs fn in the goroutine of the scheduler's loop, so that it reads the states of the sources as they are. fn
// does not call the scheduler.
func (s *Scheduler) Inspect(ctx context.Context, fn func(Inspector)) error {
	return s.call(ctx, func() error {
		fn(inspector{s})
		return nil
	})
}

// Remove forgets a source and stops what it holds. A source whose lines were sent is retired from the tables of the
// session, and so is its subject when no other source names it: the removal waits, in the order of removals, until the
// output has room, and goes after the lifecycle lines and the lines of the source. It never waits for the output.
func (s *Scheduler) Remove(ctx context.Context, ref SourceRef) error {
	return s.RemoveWith(ctx, ref, "")
}

// RemoveWith is Remove, with a lifecycle line that goes after the last line of the source.
func (s *Scheduler) RemoveWith(ctx context.Context, ref SourceRef, note string) error {
	return s.call(ctx, func() error {
		s.dropSuccessor(ref)
		s.removeLocked(ref, note)
		return nil
	})
}

// removeLocked is RemoveWith, in the goroutine of the loop.
func (s *Scheduler) removeLocked(ref SourceRef, note string) {
	st := s.srcs[ref]
	s.eng.remove(ref)
	s.apply(s.eng.take())
	if st != nil && note != "" {
		s.marker(ref, severity.Info, note, 0)
	}
	delete(s.srcs, ref)
	delete(s.dirty, ref)
	delete(s.deferred, ref)
	if st != nil {
		s.dropSource(ref, st)
	}
	s.summaryDirty = true
}

// SourceWant is what a selection says of one source.
type SourceWant struct {
	Ref              SourceRef
	Selected, Pinned bool
}

// Wants is Want for many sources in one call of the loop: the sources are all selected before any of them has been
// heard from, so that a source that fails at once does not hold back the ones that were selected with it.
func (s *Scheduler) Wants(ctx context.Context, wants []SourceWant) error {
	return s.call(ctx, func() error {
		if len(s.succ) > 0 {
			wants = slices.DeleteFunc(slices.Clone(wants), func(w SourceWant) bool {
				return s.updateSuccessorWant(w.Ref, w.Selected, w.Pinned)
			})
		}
		s.eng.want(wants...)
		s.apply(s.eng.take())
		return nil
	})
}

// Update replaces what the reports of a source say of it, and its rank, without stopping its stream: the order of the
// sources that wait changes, and the order of those that stream does not.
func (s *Scheduler) Update(ctx context.Context, ref SourceRef, info signals.SourceInfo, rank []int64) error {
	info.ID, info.State = "x", signals.StateAvailable
	if info.Validate() != nil || len(rank) > MaxSourceRankValues {
		return ErrBadSource
	}
	return s.call(ctx, func() error {
		st := s.srcs[ref]
		if st == nil {
			for _, sc := range s.succ {
				if sc.src.Ref == ref {
					sc.src.Info, sc.src.Rank = info, slices.Clone(rank)
				}
			}
			return nil
		}
		st.src.Info, st.src.Rank = info, slices.Clone(rank)
		s.eng.setRank(ref, rank)
		s.apply(s.eng.take())
		return nil
	})
}

// summary counts the sources of the session, as the engine holds them and the catalog said.
func (s *Scheduler) summary() signals.Summary {
	c := s.eng.counts
	return signals.Summary{
		Total:          new(s.cat.Total),
		Selected:       new(s.eng.nSelected),
		Waiting:        new(c[signals.StateWaiting]),
		Pending:        new(c[signals.StatePending]),
		Failed:         new(c[signals.StateFailed]),
		Dropped:        s.cat.Dropped,
		Streaming:      c[signals.StateConnecting] + c[signals.StateStreaming] + c[signals.StateReconnecting],
		FailureClass:   s.eng.failureClass(),
		Limit:          s.eng.cfg.Limit,
		Ceiling:        s.eng.cfg.Ceiling,
		Revision:       s.cat.Revision,
		CatalogStopped: s.cat.Stopped,
	}
}

// flushSession reports what the session holds back as far as the output has room: the reports of the sources that
// left, the summary when its interval has passed, and the readiness of the session.
func (s *Scheduler) flushSession() {
	for id, ev := range s.posted {
		if !s.hasRoom() {
			return
		}
		delete(s.posted, id)
		s.report(ev)
	}
	// The interval keeps a stream of changes from being a stream of summaries. A session that has nothing left to do has
	// no more changes to wait for: its last counts go at once, and it ends after them.
	if now := s.clock.Now(); s.cat != nil && s.summaryDirty && (!now.Before(s.nextSummary) || s.idle()) {
		if !s.hasRoom() {
			return
		}
		s.summaryDirty = false
		s.nextSummary = now.Add(SummaryInterval)
		// One summary waits at a time: the one that is queued is replaced by the latest counts.
		ev := &signals.SessionEvent{Kind: signals.SessionSummary, Summary: s.summary()}
		s.dropQueuedSummary()
		s.sealBatch()
		s.push(outItem{event: ev})
		s.queuedSummary = ev
	}
	if s.begun && !s.readySent && s.eng.readyNow() {
		if !s.hasRoom() {
			return
		}
		s.readySent = true
		s.report(signals.SessionEvent{Kind: signals.SessionReady})
	}
}

// dropQueuedSummary takes the summary that is queued and not yet taken by the sender out of the output.
func (s *Scheduler) dropQueuedSummary() {
	if s.queuedSummary == nil {
		return
	}
	s.outMu.Lock()
	defer s.outMu.Unlock()
	for i := range s.out {
		if s.out[i].event == s.queuedSummary {
			s.outSize -= s.out[i].size()
			s.out = slices.Delete(s.out, i, i+1)
			break
		}
	}
	s.queuedSummary = nil
}

// idle says that the session has no source that is, or will be, streaming, and nothing held back for the output.
func (s *Scheduler) idle() bool {
	return len(s.dirty) == 0 && len(s.deferred) == 0 && len(s.removals) == 0 && s.eng.complete()
}

// sessionPending says that something that a report is held back for is waiting.
func (s *Scheduler) sessionPending() bool {
	return len(s.posted) > 0 || len(s.succ) > 0 || (s.cat != nil && s.summaryDirty) || (s.begun && !s.readySent)
}

// summaryDeadline is when the summary that waits may go, if one waits for its interval.
func (s *Scheduler) summaryDeadline() (time.Time, bool) {
	if s.cat == nil || !s.summaryDirty || !s.clock.Now().Before(s.nextSummary) {
		return time.Time{}, false
	}
	return s.nextSummary, true
}
