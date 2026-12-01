package logsv2

import (
	"slices"
	"time"
)

const (
	// BreakerThreshold is how many permanent failures of one class in a row hold promotions back.
	BreakerThreshold = 3
	// StartBurst is how many sources a session opens at once.
	StartBurst = 10
	// StartInterval is the time between the openings of a session after its burst: ten each second.
	StartInterval = 100 * time.Millisecond
	// ReconnectInitialDelay is the first backoff of a source that reconnects.
	ReconnectInitialDelay = time.Second
	// ReconnectMaxDelay is the longest backoff.
	ReconnectMaxDelay = 30 * time.Second
	// MaxAttemptsWithoutFollow is how many attempts a session that does not follow gives a source
	// that keeps failing with a transient error before it fails the source; a session that follows
	// retries for as long as the source is selected.
	MaxAttemptsWithoutFollow = 5
	// ResumeMaxLines and ResumeMaxBytes bound a resume: the lines a resumed source may be
	// asked for, and the lines and bytes that are dropped to find the point where it stopped.
	ResumeMaxLines = 1000
	// ResumeMaxBytes is the other bound of a resume.
	ResumeMaxBytes = 1 << 20
	// StableAfter is how long a stream must have been open for its next failure to start the
	// backoff over.
	StableAfter = 30 * time.Second
)

// startBucket limits the openings of a session to StartBurst at once and then one every
// StartInterval: the generic cell rate algorithm, with the time at which the bucket would be
// empty as its only state.
type startBucket struct{ empty time.Time }

func newStartBucket() startBucket { return startBucket{} }

// allow spends a start if one is available.
func (b *startBucket) allow(now time.Time) bool {
	if b.empty.Before(now) {
		b.empty = now
	}
	if b.empty.Sub(now) > (StartBurst-1)*StartInterval {
		return false
	}
	b.empty = b.empty.Add(StartInterval)
	return true
}

// nextAt is when the next start is allowed.
func (b *startBucket) nextAt() time.Time {
	return b.empty.Add(-(StartBurst - 1) * StartInterval)
}

// active counts the sources that hold a slot and are not being stopped.
func (s *scheduler) active() int { return len(s.holders) - s.stoppingN }

// reconcile brings the slots in line with the selection, the pins and the limit:
//
//   - lowering the limit stops unpinned sources, lowest first, then pins, until the sources that
//     stream fit the limit (rule 4);
//   - a pin takes a free slot, and when none is free stops the lowest-ordered unpinned source,
//     never a pin (rule 2); under an open breaker it stops none, because nothing would start in its place;
//   - free slots go to the waiting sources in order: pin, rank, id (rule 3).
//
// A source that streams keeps streaming: nothing here compares ranks of sources that hold slots (rule 1).
func (s *scheduler) reconcile() {
	for s.active() > s.limit {
		victim := s.victim(true)
		if victim == nil {
			break
		}
		s.preempt(victim)
	}
	for s.waitingPins > 0 && !s.breakerOpen() && s.limit-s.active() < s.waitingPins {
		victim := s.victim(false)
		if victim == nil {
			break
		}
		s.preempt(victim)
	}
	s.promote()
	s.drainStarts()
}

// victim picks the source to stop: the lowest-ordered one that is not pinned or, when pins may
// be stopped too and nothing else is left, the lowest-ordered pin.
func (s *scheduler) victim(allowPins bool) *entry {
	var pick *entry
	for e := range s.holders {
		if e.stopping || (e.pinned && !allowPins) {
			continue
		}
		switch {
		case pick == nil,
			pick.pinned && !e.pinned,
			pick.pinned == e.pinned && pick.before(e):
			pick = e
		}
	}
	return pick
}

// preempt takes a slot from a source, which waits for another.
func (s *scheduler) preempt(e *entry) {
	s.leaveQueues(e)
	s.stopSlot(e)
	s.setWaiting(e)
}

// promote gives free slots to the waiting sources in order, while the breaker is closed.
func (s *scheduler) promote() {
	for !s.breakerOpen() {
		if s.promoteNext() == nil {
			return
		}
	}
}

// promoteNext gives a free slot, if there is one, to the waiting source that streams first. A
// waiting source whose reader has not returned yet waits for it, and the next one is taken.
func (s *scheduler) promoteNext() *entry {
	if len(s.holders) >= s.limit {
		return nil
	}
	var aside []*entry
	var promoted *entry
	for promoted == nil && s.waiting.Len() > 0 {
		e := s.waiting.pop()
		if e.pinned {
			s.waitingPins--
		}
		if e.run != nil {
			// Its reader has not returned yet: it waits for it.
			aside = append(aside, e)
			continue
		}
		s.assignSlot(e)
		promoted = e
	}
	for _, e := range aside {
		s.waiting.push(e)
		if e.pinned {
			s.waitingPins++
		}
	}
	return promoted
}

// The breaker is half open (rule 7). After BreakerThreshold permanent failures of one class in a
// row no waiting source is promoted, so that sources that cannot be read are not asked for again
// and again. A breaker that only a source that opens could close would hold the rest back for
// ever when nothing is left to open, though: so, once it has been open for a backoff, one waiting
// source is let through. The backoff doubles with every failure that repeats the run. A source that
// opens closes the breaker; one that fails the same way arms the next probe.

// probeBusy reports whether the source that was let through still holds its slot: it has neither
// opened, which would have closed the breaker, nor failed.
func (s *scheduler) probeBusy() bool { return s.probe != nil && s.probe.slot }

// settleProbe arms the probe of an open breaker while a waiting source could take a free slot,
// and disarms it when none could.
func (s *scheduler) settleProbe() {
	if s.permRun < BreakerThreshold || s.waiting.Len() == 0 || len(s.holders) >= s.limit || s.probeBusy() {
		s.probeAt = time.Time{}
		return
	}
	if s.probeAt.IsZero() {
		s.probeAt = s.clock.Now().Add(s.backoff(s.permRun - BreakerThreshold + 1))
	}
}

// letOneThrough gives a free slot to the waiting source that streams first, past the breaker.
func (s *scheduler) letOneThrough() {
	if s.permRun < BreakerThreshold {
		return
	}
	if e := s.promoteNext(); e != nil {
		s.probe = e
	}
}

// assignSlot gives a slot to a waiting source; its stream opens as soon as a start is allowed.
func (s *scheduler) assignSlot(e *entry) {
	if s.initializing {
		s.startSet[e] = struct{}{}
	}
	e.slot = true
	s.holders[e] = struct{}{}
	s.setState(e, StateConnecting)
	e.queued = true
	s.startQueue = append(s.startQueue, e)
}

// freeSlot takes a slot back from a source whose reader has returned.
func (s *scheduler) freeSlot(e *entry) {
	e.slot = false
	e.retryAt = time.Time{}
	delete(s.holders, e)
}

// stopSlot makes a source give up its slot: its reader is told to stop and the slot is free
// when the reader has returned; a source without a reader gives it up at once.
func (s *scheduler) stopSlot(e *entry) {
	if !e.slot {
		return
	}
	if e.run == nil {
		s.freeSlot(e)
		return
	}
	if !e.stopping {
		e.stopping = true
		s.stoppingN++
		e.run.cancel()
	}
}

// release stops whatever a source that is no longer selected, or has left the catalog, holds.
func (s *scheduler) release(e *entry) {
	s.leaveQueues(e)
	s.stopSlot(e)
}

// drainStarts opens the sources that were given a slot, the one that streams first before the
// others, as far as the start rate allows.
func (s *scheduler) drainStarts() {
	now := s.clock.Now()
	for len(s.startQueue) > 0 {
		if !s.bucket.allow(now) {
			return
		}
		best := 0
		for i, e := range s.startQueue {
			if e.before(s.startQueue[best]) {
				best = i
			}
		}
		e := s.startQueue[best]
		s.startQueue = slices.Delete(s.startQueue, best, best+1)
		e.queued = false
		s.startReader(e)
	}
}

// slotDeadline is when the next source that reconnects is due, when the next start is allowed
// for the sources that wait for one, or when the open breaker lets a source through.
func (s *scheduler) slotDeadline() (time.Time, bool) {
	var at time.Time
	have := false
	if len(s.startQueue) > 0 {
		at, have = s.bucket.nextAt(), true
	}
	if !s.probeAt.IsZero() && (!have || s.probeAt.Before(at)) {
		at, have = s.probeAt, true
	}
	for e := range s.holders {
		if e.state == StateReconnecting && !e.retryAt.IsZero() && (!have || e.retryAt.Before(at)) {
			at, have = e.retryAt, true
		}
	}
	return at, have
}

// onSlotTimer lets a source through an open breaker whose backoff is over, queues the sources
// whose backoff is over for a start, and starts what the rate allows.
func (s *scheduler) onSlotTimer(now time.Time) {
	if !s.probeAt.IsZero() && !s.probeAt.After(now) {
		s.probeAt = time.Time{}
		s.letOneThrough()
	}
	var due []*entry
	for e := range s.holders {
		if e.state == StateReconnecting && !e.retryAt.IsZero() && !e.retryAt.After(now) {
			due = append(due, e)
		}
	}
	slices.SortFunc(due, func(a, b *entry) int {
		return compareStreamingOrder(a.pinned, a.src.Rank, a.ref, b.pinned, b.src.Rank, b.ref)
	})
	for _, e := range due {
		e.retryAt = time.Time{}
		s.setState(e, StateConnecting)
		e.queued = true
		s.startQueue = append(s.startQueue, e)
	}
	s.drainStarts()
}
