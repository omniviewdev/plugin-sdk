package signalsplugin

import (
	"context"
	"sync"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
)

// flow is the credit of one session, on the side of the plugin that sends. A frame costs the bytes of its message
// (frameCredit), and the host releases the credit of every frame up to a sequence number by acknowledging it. A sender
// that has none waits, and no row is dropped in the plugin: a host that stops taking frames stops the provider's
// readers, and what the plugin holds is at most the budget and one frame.
//
// The account is the list of what each frame that the host has not acknowledged cost, oldest first, so a number of an
// acknowledgement is read against what was sent. An acknowledgement of a frame that was never sent is the
// acknowledgement of the last one that was, and one of a frame that is acknowledged already is nothing.
type flow struct {
	mu     sync.Mutex
	budget int
	used   int
	// sent and acked are the sequence numbers of the last frame sent and of the last acknowledged. held[i] is what the
	// frame numbered acked+1+i cost.
	sent, acked uint64
	held        []int
	head        int
	wake        chan struct{}
}

func newFlow(budget int) *flow { return &flow{budget: budget, wake: make(chan struct{})} }

// next returns the sequence number that the next frame has: sequence numbers start at one.
func (f *flow) next() uint64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.sent + 1
}

// wait returns when n fits in what is left of the budget: nil for room. It returns the cause of ctx when ctx ends
// first, and signals.ErrSessionEnded when one of the two channels of the session's end closes first. A frame that is
// larger than the budget goes when nothing else is held, so that no frame waits for ever.
func (f *flow) wait(ctx context.Context, n int, ended, stopped <-chan struct{}) error {
	for {
		f.mu.Lock()
		if f.used == 0 || f.used+n <= f.budget {
			f.mu.Unlock()
			return nil
		}
		wake := f.wake
		f.mu.Unlock()
		select {
		case <-wake:
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-ended:
			return signals.ErrSessionEnded
		case <-stopped:
			return signals.ErrSessionEnded
		}
	}
}

// fits reports whether n fits in what is left of the budget now: whether wait would return at once.
func (f *flow) fits(n int) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.used == 0 || f.used+n <= f.budget
}

// commit charges a frame that is sent. The caller has waited for room, and a session has one sender, so the room is
// still there.
func (f *flow) commit(n int) {
	f.mu.Lock()
	f.used += n
	f.sent++
	f.held = append(f.held, n)
	f.mu.Unlock()
}

// ack releases the credit of the frames up to seq, and no more than were sent.
func (f *flow) ack(seq uint64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	seq = min(seq, f.sent)
	if seq <= f.acked {
		return
	}
	for f.acked < seq {
		f.used -= f.held[f.head]
		f.head++
		f.acked++
	}
	// Forget what is released, without moving what is held at each ack.
	if f.head > 64 && f.head*2 > len(f.held) {
		f.held = append(f.held[:0], f.held[f.head:]...)
		f.head = 0
	}
	close(f.wake)
	f.wake = make(chan struct{})
}
