package credentialtest

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"strconv"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/omniviewdev/plugin-sdk/pkg/credential"
)

// A binding is the fake host's only current material. Future leases are a test
// script, not a second live cache. Keep only handle digests for stale rejections.
type binding struct {
	name, ref string
	input     bool
	current   credential.Lease
	next      []credential.Lease
	reported  map[uint64][sha256.Size]byte
	state     credential.Replacement
	watchers  map[*subscription]struct{}
}

type callbacks struct{ h *Harness }

// script validates and normalizes one slot's ordered leases. Omitted handles,
// revisions, issuers and revocation classes take defaults. Everything the SDK
// would refuse at delivery fails here with a clear, material-free error.
func (h *Harness) script(name string, accepts []string, leases []credential.Lease, immediate bool) (*binding, error) {
	if len(leases) == 0 {
		return nil, fmt.Errorf("%w: at least one lease is required", errScript)
	}
	steps := make([]credential.Lease, len(leases))
	var revision uint64
	now := h.Now()
	for i, l := range leases {
		if err := h.checkScript("lease "+strconv.Itoa(i), accepts, l, immediate, now); err != nil {
			return nil, err
		}
		if l.Revision == 0 {
			l.Revision = revision + 1
		}
		if l.Revision <= revision || l.Revision == maxRevision { // Reserve a revision for terminal withdrawal.
			return nil, scriptError(errScript, "lease "+strconv.Itoa(i),
				"a revision must be strictly greater than the previous one")
		}
		revision = l.Revision
		if len(l.Handle) == 0 {
			l.Handle = []byte(h.fresh("lease-"))
		}
		if l.Issuer == (credential.IssuerRef{}) {
			l.Issuer = scriptIssuer()
		}
		if l.Revocation == "" {
			l.Revocation = credential.TTLBound
		}
		steps[i] = l
	}
	b := &binding{name: name, ref: h.fresh("source-"), current: steps[0], next: steps[1:],
		state: credential.Replacement{Revision: steps[0].Revision, Status: credential.StatusActive}}
	steps[0] = credential.Lease{}
	return b, nil
}

// dropLocked revokes a reference and ends its open watches with terminal: ErrSourceRetired when
// the generation or its source goes away (removal, rebind), the bind-loss outcome when the pair is retired.
func (h *Harness) dropLocked(ref string, b *binding, terminal error) {
	delete(h.refs, ref)
	for stream := range b.watchers {
		stream.endLocked(terminal)
	}
	// Never erase borrowed bytes. Sever this host's references to the script.
	b.current, b.next, b.reported = credential.Lease{}, nil, nil
}

// bindLost is how an open watch ends when the authenticated bind is lost: the unauthenticated class,
// as a real host reports it, never ErrSourceRetired, which stays reserved for the retirement of a
// generation or its source.
func bindLost() error { return status.Error(codes.Unauthenticated, "") }

func (h *Harness) replaceLocked(b *binding) {
	if b.reported == nil {
		b.reported = make(map[uint64][sha256.Size]byte)
	}
	old := sha256.Sum256(b.current.Handle)
	b.reported[b.current.Revision] = old
	if !bytes.Equal(b.current.Handle, b.next[0].Handle) {
		h.denied[old] = true // Reissue supersedes the old handle; renewal in place does not.
	}
	b.current = b.next[0]
	b.next[0] = credential.Lease{}
	b.next = b.next[1:]
	b.state = credential.Replacement{Revision: b.current.Revision, Status: credential.StatusActive}
	if h.blocked(b.current) {
		// A replacement that depends on a withdrawn grant is never announced as active, because
		// Get could not deliver it: the watch stream publishes only its terminal state.
		h.withdrawLocked(b, credential.StatusUnbound)
		return
	}
	b.notifyLocked()
}

// nextLiveLocked drops scripted replacements which already expired by the harness clock and reports
// whether a live one remains. Rotate, a target rejection and Advance all install only a live one.
func (h *Harness) nextLiveLocked(b *binding) bool {
	b.dropExpiredNext(h.Now())
	return len(b.next) != 0
}

// dropExpiredNext skips leading replacements which already expired at now. Get would
// refuse such a revision, so the watch stream must not announce it as active either.
func (b *binding) dropExpiredNext(now time.Time) {
	for len(b.next) != 0 {
		if at, finite := b.next[0].Expiry.ExpiresAt(); !finite || at.After(now) {
			return
		}
		b.next[0] = credential.Lease{} // Never erase borrowed bytes; only sever this reference.
		b.next = b.next[1:]
	}
}

func (h *Harness) withdrawLocked(b *binding, status credential.ReplacementStatus) {
	if b.current.Revision == 0 {
		return
	}
	key := sha256.Sum256(b.current.Handle)
	h.denied[key] = true
	if b.reported == nil {
		b.reported = make(map[uint64][sha256.Size]byte)
	}
	b.reported[b.current.Revision] = key
	b.current, b.next = credential.Lease{}, nil
	b.state = credential.Replacement{Revision: b.state.Revision + 1, Status: status}
	b.notifyLocked()
}

func (h *Harness) blocked(l credential.Lease) bool {
	if h.denied[sha256.Sum256(l.Handle)] {
		return true
	}
	for _, parent := range l.ParentLeases {
		if h.denied[sha256.Sum256(parent)] {
			return true
		}
	}
	return false
}

// Withdrawing any parent blocks all dependent leases, including indirect ones,
// whether or not each occupies a consumer slot: an issued intermediate which
// nobody bound still carries the dependency from its issuer to its children.
func (h *Harness) fenceChildrenLocked() {
	for {
		changed := h.fenceIssuedLocked()
		for _, b := range h.refs {
			if b.current.Revision != 0 && h.blocked(b.current) {
				h.withdrawLocked(b, credential.StatusUnbound)
				changed = true
			}
		}
		if !changed {
			return
		}
	}
}

// fenceIssuedLocked denies the handle of every issued lease whose recorded ancestry includes a
// denied handle, so its own descendants are fenced. That covers receipts at rest and work whose RPC
// is running (it left the index when the RPC began): a withdrawal which arrives meanwhile must not
// leave a child of the withdrawn ancestor usable until the receipt is stored back.
// Cache lock, then provider lock: the order every other path uses.
func (h *Harness) fenceIssuedLocked() bool {
	if h.denied == nil {
		return false // Retired.
	}
	s := &h.provider
	s.mu.Lock()
	defer s.mu.Unlock()
	changed := false
	deny := func(handle [sha256.Size]byte, parents [][sha256.Size]byte) {
		if h.denied[handle] {
			return
		}
		for _, parent := range parents {
			if h.denied[parent] {
				h.denied[handle], changed = true, true
				return
			}
		}
	}
	for _, w := range s.receipts {
		if len(w.handle) != 0 {
			deny(sha256.Sum256(w.handle), w.parents)
		}
	}
	for _, f := range s.inflight {
		if f.issued {
			deny(f.handle, f.parents)
		}
	}
	return changed
}

func (h *Harness) eligibleLocked(b *binding) error {
	if b.current.Revision != 0 {
		now := h.Now()
		if at, finite := b.current.Expiry.ExpiresAt(); finite && !at.After(now) {
			h.withdrawLocked(b, credential.StatusExpired)
			h.fenceChildrenLocked()
		} else if h.blocked(b.current) {
			h.withdrawLocked(b, credential.StatusUnbound)
			h.fenceChildrenLocked()
		}
	}
	if b.current.Revision == 0 {
		kind := credential.ErrCredentialRequired
		if b.state.Status == credential.StatusNeedsInteraction {
			kind = credential.ErrInteractionRequired
		}
		return &credential.FailureError{Kind: kind, Slot: b.name}
	}
	return nil
}

func (cb callbacks) Get(ctx context.Context, ref []byte) (credential.Lease, error) {
	h := cb.h
	h.mu.Lock()
	defer h.mu.Unlock()
	b := h.refs[string(ref)]
	if b == nil {
		return credential.Lease{}, status.Error(codes.PermissionDenied, "")
	}
	err := h.eligibleLocked(b)
	h.record(Call{Method: MethodGet, Slot: b.name, Revision: b.state.Revision})
	if err != nil {
		return credential.Lease{}, err
	}
	if err = ctx.Err(); err != nil {
		return credential.Lease{}, err
	}
	return b.current, nil
}

func (cb callbacks) Invalidate(
	ctx context.Context, ref, handle []byte, revision uint64, reason credential.RejectionReason,
) error {
	h := cb.h
	h.mu.Lock()
	defer h.mu.Unlock()
	b := h.refs[string(ref)]
	if b == nil || b.input || reason != credential.TargetRejected {
		return status.Error(codes.PermissionDenied, "")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if b.current.Revision == 0 || revision != b.current.Revision || !bytes.Equal(handle, b.current.Handle) {
		if digest, ok := b.reported[revision]; !ok || digest != sha256.Sum256(handle) {
			return status.Error(codes.PermissionDenied, "")
		}
		h.record(Call{Method: MethodInvalidate, Slot: b.name, Revision: revision})
		return nil // A genuine stale report cannot refresh a replacement.
	}
	h.record(Call{Method: MethodInvalidate, Slot: b.name, Revision: revision})
	if h.nextLiveLocked(b) {
		h.replaceLocked(b)
	} else {
		h.withdrawLocked(b, credential.StatusNeedsInteraction)
	}
	h.fenceChildrenLocked()
	return nil
}

// Rotate publishes the next scripted lease under the same binding and native
// generation. Watchers get a revision, never bytes; call Get for the replacement.
func (h *Harness) Rotate(slot string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.retired {
		return credential.ErrSourceRetired
	}
	b := h.slots[slot]
	if b == nil || !h.nextLiveLocked(b) {
		return errScript
	}
	h.replaceLocked(b)
	h.fenceChildrenLocked()
	return nil
}

// Withdraw stops local delivery and notifies watchers at a new revision. It
// also fences every lease issued through this one as an issuer input, whether
// that descendant is bound to a slot, an issued intermediate nobody bound, or
// further along the chain. It does not claim remote revocation.
func (h *Harness) Withdraw(slot string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.retired {
		return credential.ErrSourceRetired
	}
	b := h.slots[slot]
	if b == nil || b.current.Revision == 0 {
		return errScript
	}
	h.withdrawLocked(b, credential.StatusUnbound)
	h.fenceChildrenLocked()
	return nil
}

// Advance synchronously runs all scripted replacement and expiry transitions
// due at the new fake time. A renew-after hint consumes the next scripted lease;
// without a replacement the current lease remains usable only until finite expiry.
// A scripted replacement that has already expired at the new time is skipped,
// never announced as active.
func (h *Harness) Advance(d time.Duration) {
	h.mu.Lock()
	if h.retired || d < 0 {
		h.mu.Unlock()
		h.t.Error("cannot advance a retired credential harness or move time backward")
		return
	}
	defer h.mu.Unlock()
	h.clock.Advance(d)
	now := h.Now()
	for _, b := range h.refs {
		for b.current.Revision != 0 {
			at, finite := b.current.Expiry.ExpiresAt()
			expired := finite && !at.After(now)
			due := !b.current.RenewAfter.IsZero() && !b.current.RenewAfter.After(now)
			if expired || due {
				b.dropExpiredNext(now)
			}
			if len(b.next) != 0 && (expired || due) {
				h.replaceLocked(b)
				continue
			}
			if expired {
				h.withdrawLocked(b, credential.StatusExpired)
			}
			break
		}
	}
	h.fenceChildrenLocked()
	h.expireProviderLocked(now)
}
