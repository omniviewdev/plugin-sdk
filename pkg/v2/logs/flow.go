package logsv2

import (
	"context"
	"sync"
)

// flowBudget is the line content, and its overhead, that one session holds in memory between
// its readers and its output.
const flowBudget = 4 << 20

// flow bounds what a session's readers have handed to the scheduler and the scheduler has not
// yet sent. A reader acquires the credit of its lines before it hands them over and the
// scheduler releases it when the batch that carries them has been sent, so a consumer that
// stops reading stops the readers, not the scheduler: the scheduler keeps serving its calls.
type flow struct {
	mu     sync.Mutex
	budget int64
	used   int64
	wake   chan struct{}
}

func newFlow(budget int64) *flow { return &flow{budget: budget, wake: make(chan struct{})} }

// acquire waits until n fits in the budget, or ctx ends. A request larger than the budget is
// admitted when nothing else is held, so that no request waits for ever.
func (f *flow) acquire(ctx context.Context, n int64) error {
	for {
		f.mu.Lock()
		if f.used == 0 || f.used+n <= f.budget {
			f.used += n
			f.mu.Unlock()
			return nil
		}
		wake := f.wake
		f.mu.Unlock()
		select {
		case <-wake:
		case <-ctx.Done():
			return context.Cause(ctx)
		}
	}
}

// release gives credit back.
func (f *flow) release(n int64) {
	if n <= 0 {
		return
	}
	f.mu.Lock()
	f.used -= n
	close(f.wake)
	f.wake = make(chan struct{})
	f.mu.Unlock()
}
