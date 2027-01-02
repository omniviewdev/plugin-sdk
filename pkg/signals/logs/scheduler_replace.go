package logs

import (
	"context"
	"time"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
)

// ReplaceGrace is how long the stream of a source that has a new instance may go on after the new instance was
// announced: the old stream is allowed to finish, since the last lines of a container that crashed, often the panic,
// are what a viewer is looking for, and what it has not finished by then is cut.
const ReplaceGrace = 30 * time.Second

// successor is a source that replaces another when the other's stream has ended, or the grace has run out.
type successor struct {
	src              Source
	selected, pinned bool
	deadline         time.Time
	held             int64
	removed          bool
}

// Replace gives a source a new instance: src takes the place of the source with the ref old, and its stream opens when
// the stream of old has ended or ReplaceGrace has passed, whichever is first, so that the lines of the old stream are
// all before the lines of the new one. src is admitted now, with the room that it needs in the tables held back: a
// source that would not be admitted is refused here, and old goes on as it was. selected and pinned are what the
// selection says of it, and Wants changes them until it is added.
//
// A source has one replacement at a time: when old is itself a replacement that waits, src takes its place, so that the
// latest instance is the one that opens and the grace that was running goes on. The next reader of a source starts
// after the previous one has returned, so a source never has two.
func (s *Scheduler) Replace(ctx context.Context, old SourceRef, src Source, selected, pinned bool) error {
	return s.call(ctx, func() error {
		if sc := s.queuedFor(old); sc != nil {
			need, err := s.admit(&src, sc.held, false)
			if err != nil {
				return err
			}
			s.held += need - sc.held
			sc.src, sc.selected, sc.pinned, sc.held = src, selected, pinned, need
			return nil
		}
		if s.srcs[old] == nil {
			if err := s.addLocked(src); err != nil {
				return err
			}
			s.eng.want(SourceWant{Ref: src.Ref, Selected: selected, Pinned: pinned})
			s.apply(s.eng.take())
			return nil
		}
		need, err := s.admit(&src, 0, true)
		if err != nil {
			return err
		}
		s.dropSuccessor(old)
		s.succ[old] = &successor{
			src: src, selected: selected, pinned: pinned, deadline: s.clock.Now().Add(ReplaceGrace), held: need,
		}
		s.held += need
		s.advanceSuccessors()
		return nil
	})
}

// queuedFor is the replacement that waits, whose source has the ref, or nil.
func (s *Scheduler) queuedFor(ref SourceRef) *successor {
	for _, sc := range s.succ {
		if sc.src.Ref == ref {
			return sc
		}
	}
	return nil
}

// admit says what the tables of the session must hold back for src, and refuses it as Add would. credit is what is
// already held for the replacement that src takes the place of, and newSlot says that src takes a slot of its own.
func (s *Scheduler) admit(src *Source, credit int64, newSlot bool) (int64, error) {
	info := src.Info
	info.ID, info.State = src.ID, signals.StateAvailable
	if info.Validate() != nil {
		return 0, ErrBadSource
	}
	if newSlot && len(s.srcs)+int(s.retiring.Load())+len(s.succ) >= MaxSources {
		return 0, ErrTooManySources
	}
	if err := s.checkSubject(&src.Intro); err != nil {
		return 0, err
	}
	def := src.Intro.NewSubject
	if def == nil {
		def = s.subjects[src.Intro.Subject].def
	}
	sizes, err := entrySizes(&src.Intro, def)
	if err != nil {
		return 0, err
	}
	need := sizes.source + sizes.subject
	if s.reserved.Load()+s.held-credit+need > signals.MaxSessionTableBytes {
		return 0, ErrTablesFull
	}
	return need, nil
}

// advanceSuccessors takes the old source out when its stream has ended or its grace has run out, which cancels the
// reader, and adds the new one when the reader has returned: a reader that does not stop holds its source and no more.
func (s *Scheduler) advanceSuccessors() {
	now := s.clock.Now()
	stuck := int64(0)
	for old, sc := range s.succ {
		if !sc.removed {
			if s.readers[old] != nil && now.Before(sc.deadline) {
				continue
			}
			s.removeLocked(old, "")
			sc.removed = true
		}
		if s.readers[old] != nil {
			stuck++
			continue
		}
		s.held -= sc.held
		sc.held = 0
		delete(s.succ, old)
		if s.addLocked(sc.src) == nil {
			s.eng.want(SourceWant{Ref: sc.src.Ref, Selected: sc.selected, Pinned: sc.pinned})
			s.apply(s.eng.take())
		}
	}
	s.stuck.Store(stuck)
}

// successorDeadline is when the earliest old stream that is waited for has to be cut.
func (s *Scheduler) successorDeadline() (time.Time, bool) {
	var at time.Time
	have := false
	for old, sc := range s.succ {
		if s.readers[old] != nil && !sc.removed && (!have || sc.deadline.Before(at)) {
			at, have = sc.deadline, true
		}
	}
	return at, have
}

// dropSuccessor forgets the replacement that waits for ref, or that is the replacement with the ref, and gives back
// the room that it held.
func (s *Scheduler) dropSuccessor(ref SourceRef) {
	for old, sc := range s.succ {
		if old == ref || sc.src.Ref == ref {
			s.held -= sc.held
			delete(s.succ, old)
			if sc.src.Ref == ref && !sc.removed {
				s.removeLocked(old, "")
			}
		}
	}
}

// updateSuccessorWant records what the selection says of a replacement that has not been added yet, and says whether
// ref was one.
func (s *Scheduler) updateSuccessorWant(ref SourceRef, selected, pinned bool) bool {
	for _, sc := range s.succ {
		if sc.src.Ref == ref {
			sc.selected, sc.pinned = selected, pinned
			return true
		}
	}
	return false
}

// Stuck is how many old readers were cancelled at the end of their grace and have not returned yet.
func (s *Scheduler) Stuck() int64 { return s.stuck.Load() }

// Reopen opens a source that its kind said was not ready (ErrSourceNotReady) again, as an update of its catalog entry
// with the same instance asks. A source that was not pending is left as it is.
func (s *Scheduler) Reopen(ctx context.Context, ref SourceRef) error {
	return s.call(ctx, func() error {
		s.eng.reopen(ref)
		s.apply(s.eng.take())
		return nil
	})
}
