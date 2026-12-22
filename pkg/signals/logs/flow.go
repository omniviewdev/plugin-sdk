package logs

import (
	"context"
	"sync"
)

// flow bounds what the readers of a session have handed over and the sender has not yet sent. It is the credit of logs
// v2's flow, with a second bound that logs v2 does not have: a source holds at most perSource of the total, so a
// source that is noisy leaves room for the others, and what waits for credit is served in the order that it asked.
//
// A reader acquires the credit of its lines before it hands them over, and the sender releases it when the frame that
// carries them has been taken by the session's sink, so a host that stops reading stops the readers and not the
// scheduler. A request that is larger than a bound is admitted when nothing is held over the total, or when its source
// holds nothing over the share, so that no request waits for ever, and what is held is at most a bound and one request.
//
// Order. A request that waits for the room of the session is served before any that asked after it, so that a stream
// of small requests cannot keep a large one waiting for ever. A request that waits only because its source holds its
// share is passed over: the source waits for itself, and the others do not wait for it.
type flow struct {
	mu        sync.Mutex
	total     int64
	perSource int64
	used      int64
	bySource  map[SourceRef]int64
	queue     []*waiter
	// onWait is called, without the lock, when a request has to wait: what the readers have handed over may be in a batch
	// that has not gone, and holds the credit that the request waits for.
	onWait func()
}

// waiter is a request for credit that has to wait.
type waiter struct {
	src     SourceRef
	n       int64
	granted chan struct{}
	done    bool
}

func newFlow(total, perSource int64) *flow {
	return &flow{total: total, perSource: perSource, bySource: make(map[SourceRef]int64)}
}

type verdict uint8

const (
	grantable verdict = iota
	waitsForSource
	waitsForTotal
)

// verdict says whether a request can be granted now, and if not, what it waits for.
func (f *flow) verdict(src SourceRef, n int64) verdict {
	if f.used != 0 && f.used+n > f.total {
		return waitsForTotal
	}
	if held := f.bySource[src]; held != 0 && held+n > f.perSource {
		return waitsForSource
	}
	return grantable
}

func (f *flow) grant(src SourceRef, n int64) {
	f.used += n
	f.bySource[src] += n
}

// acquire waits until n fits in the budget of the session and of the source, or ctx ends.
func (f *flow) acquire(ctx context.Context, src SourceRef, n int64) error {
	f.mu.Lock()
	if len(f.queue) == 0 && f.verdict(src, n) == grantable {
		f.grant(src, n)
		f.mu.Unlock()
		return nil
	}
	w := &waiter{src: src, n: n, granted: make(chan struct{})}
	f.queue = append(f.queue, w)
	f.serve()
	queued := !w.done
	f.mu.Unlock()
	if f.onWait != nil && queued {
		f.onWait()
	}
	select {
	case <-w.granted:
		return nil
	case <-ctx.Done():
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if w.done {
		return nil // it was granted as the context ended: the caller has the credit, and gives it back
	}
	for i, q := range f.queue {
		if q == w {
			f.queue = append(f.queue[:i], f.queue[i+1:]...)
			break
		}
	}
	f.serve() // what waited behind it may no longer have to
	return context.Cause(ctx)
}

// serve grants what can be granted, in the order that it asked: a request that waits for the room of the session stops
// the scan, and one that waits for its source's share is passed over.
func (f *flow) serve() {
	kept := f.queue[:0]
	blocked := false
	for _, w := range f.queue {
		if blocked {
			kept = append(kept, w)
			continue
		}
		switch f.verdict(w.src, w.n) {
		case grantable:
			f.grant(w.src, w.n)
			w.done = true
			close(w.granted)
		case waitsForSource:
			kept = append(kept, w)
		case waitsForTotal:
			kept = append(kept, w)
			blocked = true
		}
	}
	clear(f.queue[len(kept):])
	f.queue = kept
}

// release gives credit of the source back, and grants what waits.
func (f *flow) release(src SourceRef, n int64) {
	if n <= 0 {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.used -= n
	if left := f.bySource[src] - n; left > 0 {
		f.bySource[src] = left
	} else {
		delete(f.bySource, src)
	}
	f.serve()
}

// held reports what the session and one source hold.
func (f *flow) held(src SourceRef) (int64, int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.used, f.bySource[src]
}

// waiting is how many requests wait for credit.
func (f *flow) waiting() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.queue)
}
