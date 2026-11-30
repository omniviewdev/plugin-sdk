package credential

import (
	"context"
	"crypto/sha256"
	"sync"

	"google.golang.org/grpc/codes"
)

// One callback client belongs to one bind. Its namespace contains only live
// reference digests and installation end signals, never material, raw handles,
// contexts or native registry objects. Lease publication holds the read lock.
type receiverRefs struct {
	mu   sync.RWMutex
	live map[[sha256.Size]byte]receiverRefEnd
}

type receiverRefEnd struct {
	parent, installation <-chan struct{}
}

// Consult the original parent as well as this installation: a sanitized RPC
// context may notify its WithCancel child on a different goroutine.
func (r *receiverRefs) activeLocked(key [sha256.Size]byte) bool {
	end := r.live[key]
	if end.installation == nil {
		return false
	}
	select {
	case <-end.parent:
		return false
	case <-end.installation:
		return false
	default:
		return true
	}
}

func (r *receiverRefs) permitsLocked(keys [][sha256.Size]byte) bool {
	for _, key := range keys {
		if r.activeLocked(key) {
			return false
		}
	}
	return true
}

// Both attachment publication and native issuer entry use this lifetime.
// An issuer without inputs needs no index (or even a callback client).
func (h *hostClient) sourceLifetime(parent context.Context, count int, ref func(int) []byte) (
	context.Context, context.CancelFunc, error,
) {
	life, cancel := context.WithCancel(parent)
	if err := parent.Err(); err != nil {
		cancel()
		return nil, nil, ProviderError(err)
	}
	if count == 0 {
		return life, cancel, nil
	}
	keys := make([][sha256.Size]byte, count) // Both input lists already passed bounded, unique wire admission.
	for i := range keys {
		keys[i] = sha256.Sum256(ref(i))
	}
	end := receiverRefEnd{parent: parent.Done(), installation: life.Done()}
	r := &h.refs
	r.mu.Lock()
	for _, key := range keys {
		if r.activeLocked(key) {
			r.mu.Unlock()
			cancel()
			return nil, nil, classError(codes.FailedPrecondition)
		}
	}
	if r.live == nil {
		r.live = make(map[[sha256.Size]byte]receiverRefEnd, count)
	}
	for _, key := range keys {
		r.live[key] = end
	}
	r.mu.Unlock()

	forget := func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		for _, key := range keys {
			if r.live[key] == end { // A late cancellation cannot delete a newer installation.
				delete(r.live, key)
			}
		}
		keys = nil // An author retaining a retired source does not retain its index keys.
		if len(r.live) == 0 {
			r.live = nil
		}
	}
	stop := context.AfterFunc(life, forget)
	return life, func() { stop(); cancel(); forget() }, nil
}
