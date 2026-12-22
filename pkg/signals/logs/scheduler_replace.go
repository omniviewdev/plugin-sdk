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
func (s *Scheduler) Replace(ctx context.Context, old SourceRef, src Source, selected, pinned bool) error {
	return s.call(ctx, func() error {
		if s.srcs[old] == nil {
			if err := s.addLocked(src); err != nil {
				return err
			}
			s.eng.want(src.Ref, selected, pinned)
			s.apply(s.eng.take())
			return nil
		}
		info := src.Info
		info.ID, info.State = src.ID, signals.StateAvailable
		if info.Validate() != nil {
			return ErrBadSource
		}
		if len(s.srcs)+int(s.retiring.Load())+len(s.succ) >= MaxSources {
			return ErrTooManySources
		}
		if err := s.checkSubject(&src.Intro); err != nil {
			return err
		}
		def := src.Intro.NewSubject
		if def == nil {
			def = s.subjects[src.Intro.Subject].def
		}
		sizes, err := entrySizes(&src.Intro, def)
		if err != nil {
			return err
		}
		need := sizes.source + sizes.subject
		if s.reserved.Load()+s.held+need > signals.MaxSessionTableBytes {
			return ErrTablesFull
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

// advanceSuccessors takes the old source out and adds the new one for each replacement whose old stream has ended or
// whose grace has run out.
func (s *Scheduler) advanceSuccessors() {
	now := s.clock.Now()
	for old, sc := range s.succ {
		if !sc.removed {
			if s.readers[old] != nil && now.Before(sc.deadline) {
				continue
			}
			s.removeLocked(old, "")
			sc.removed = true
		}
		s.held -= sc.held
		sc.held = 0
		delete(s.succ, old)
		if s.addLocked(sc.src) == nil {
			s.eng.want(sc.src.Ref, sc.selected, sc.pinned)
			s.apply(s.eng.take())
		}
	}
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

// Reopen opens a source that its kind said was not ready (ErrSourceNotReady) again, as an update of its catalog entry
// with the same instance asks. A source that was not pending is left as it is.
func (s *Scheduler) Reopen(ctx context.Context, ref SourceRef) error {
	return s.call(ctx, func() error {
		s.eng.reopen(ref)
		s.apply(s.eng.take())
		return nil
	})
}
