package credentialtest

import (
	"context"
	"io"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/omniviewdev/plugin-sdk/pkg/credential"
)

// The real adapter also bounds its send queue. A stopped reader must never
// block a host rotation, and overflow requires a fresh subscription/snapshot.
const watchDepth = 8

type subscription struct {
	h       *Harness
	binding *binding
	ctx     context.Context
	updates chan credential.Replacement
	done    chan struct{}
	err     error // protected by h.mu
}

// notifyLocked publishes state to every watcher of b. A watcher whose queue is full ends and must
// subscribe again for a fresh snapshot.
func (b *binding) notifyLocked(state credential.Replacement) {
	for watcher := range b.watchers {
		select {
		case watcher.updates <- state:
		default:
			watcher.endLocked(status.Error(codes.ResourceExhausted, ""))
		}
	}
}

// announceLocked publishes b's new state, or holds it until the end of the tick Advance is resolving, so
// that what a watcher hears depends on where the tick ends and not on the order its parts ran in.
func (h *Harness) announceLocked(b *binding) {
	if h.tick != nil {
		h.tick.held[b] = append(h.tick.held[b], heldNotice{state: b.state, parents: b.current.ParentLeases})
		return
	}
	b.notifyLocked(b.state)
}

func (s *subscription) endLocked(err error) {
	if s.err == nil {
		s.err = err
		delete(s.binding.watchers, s)
		close(s.done)
	}
}

func (cb callbacks) Watch(
	ctx context.Context, ref []byte, target []credential.Claim,
) (credential.Replacement, credential.ReplacementStream, error) {
	h := cb.h
	h.mu.Lock()
	defer h.mu.Unlock()
	b := h.refs[string(ref)]
	if b == nil || b.input {
		return credential.Replacement{}, nil, status.Error(codes.PermissionDenied, "")
	}
	if err := ctx.Err(); err != nil {
		return credential.Replacement{}, nil, err
	}
	if err := h.reportLocked(b, target); err != nil {
		h.record(Call{Method: MethodWatch, Slot: b.name, Revision: b.state.Revision})
		return credential.Replacement{}, nil, err
	}
	_ = h.eligibleLocked(b) // Watch can report expiration even when Get cannot deliver.
	s := &subscription{h: h, binding: b, ctx: ctx,
		updates: make(chan credential.Replacement, watchDepth), done: make(chan struct{})}
	if b.watchers == nil {
		b.watchers = make(map[*subscription]struct{})
	}
	b.watchers[s] = struct{}{}
	h.record(Call{Method: MethodWatch, Slot: b.name, Revision: b.state.Revision})
	return b.state, s, nil
}

func (s *subscription) Recv() (credential.Replacement, error) {
	var item credential.Replacement
	select {
	case item = <-s.updates:
	case <-s.ctx.Done():
	case <-s.done:
	}
	s.h.mu.Lock()
	defer s.h.mu.Unlock()
	if s.err != nil {
		return credential.Replacement{}, s.err
	}
	if err := s.ctx.Err(); err != nil {
		s.endLocked(err)
		return credential.Replacement{}, err
	}
	return item, nil
}

func (s *subscription) Close() error {
	s.h.mu.Lock()
	defer s.h.mu.Unlock()
	s.endLocked(io.EOF)
	return nil
}
