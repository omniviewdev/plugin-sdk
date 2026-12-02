package logtest

import (
	"sync"
	"testing"
	"time"
)

// mustHappen is the default bound of the wait for something that has to happen. It only bounds a
// failure: no outcome of a test depends on it, because time in a harness is a fake clock the test
// moves.
const mustHappen = 10 * time.Second

// repoll is how long a wait goes without a wake before it looks at the condition again: some of
// what a condition reads (the snapshot of a session) is not announced by anyone.
const repoll = time.Millisecond

// changed wakes every wait of the package when anything a condition may read has changed. It is
// shared, so a wake can be spurious for a wait of a parallel test; a wait only looks again.
var changed = &signal{ch: make(chan struct{})}

type signal struct {
	mu sync.Mutex
	ch chan struct{}
}

func (s *signal) broadcast() {
	s.mu.Lock()
	close(s.ch)
	s.ch = make(chan struct{})
	s.mu.Unlock()
}

// await returns once cond holds, or reports the failure that fail makes of what was awaited.
func (s *signal) await(t testing.TB, timeout time.Duration, what string, fail func(string), cond func() bool) {
	t.Helper()
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	tick := time.NewTicker(repoll)
	defer tick.Stop()
	for {
		s.mu.Lock()
		ch := s.ch
		s.mu.Unlock()
		if cond() {
			return
		}
		select {
		case <-ch:
		case <-tick.C:
		case <-deadline.C:
			fail("timed out after " + timeout.String() + " waiting for " + what)
			return
		}
	}
}
