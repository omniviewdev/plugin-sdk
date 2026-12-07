package credentialtest

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"maps"
	"slices"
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

// tickState is what Advance has resolved but not yet announced. denied holds the denials which predate
// the tick: a replacement is judged against them and never against a denial which another binding's
// transition causes while the tick runs, so what happens to a binding does not depend on the order the
// bindings were visited in. held keeps each binding's notices, in order, until the tick ends.
type tickState struct {
	denied map[[sha256.Size]byte]bool
	held   map[*binding][]heldNotice
}

type heldNotice struct {
	state   credential.Replacement
	parents [][]byte // The announced lease's parents: an active notice is dropped if one is gone when the tick ends.
}

// script normalizes one slot's ordered leases. Omitted handles, revisions, issuers and revocation
// classes take defaults. A lease bound to a consumer slot is checked as well: everything the SDK would
// refuse at delivery fails here with a clear, material-free error. An issuer input (input true) is not:
// it is handed over as supplied, and the SDK's adapter judges it when the issuer fetches it.
func (h *Harness) script(name string, accepts []string, leases []credential.Lease, input bool) (*binding, error) {
	if len(leases) == 0 {
		return nil, fmt.Errorf("%w: at least one lease is required", errScript)
	}
	steps := make([]credential.Lease, len(leases))
	var revision uint64
	for i, l := range leases {
		if !input {
			if err := h.checkScript("lease "+strconv.Itoa(i), accepts, l); err != nil {
				return nil, err
			}
		}
		if l.Revision == 0 {
			l.Revision = revision + 1
		}
		if !input && (l.Revision <= revision || l.Revision == maxRevision) { // Reserve a revision for terminal withdrawal.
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

// dropLocked revokes a reference and ends its open watches with terminal: revoked() when the
// generation or its source goes away (removal, rebind), the bind-loss outcome when the pair is retired.
// This is the fake host's own end of the stream. What a parked Recv on the plugin's Source reports is
// the documented set: ErrSourceRetired or PermissionDenied for a revoked reference or retired generation,
// because the host's revocation and the plugin's retirement reach the subscription separately.
func (h *Harness) dropLocked(ref string, b *binding, terminal error) {
	delete(h.refs, ref)
	for stream := range b.watchers {
		stream.endLocked(terminal)
	}
	// Never erase borrowed bytes. Sever this host's references to the script.
	b.current, b.next, b.reported = credential.Lease{}, nil, nil
}

// revoked is how the fake host ends an open watch, and refuses a call, on a reference it revoked: the
// class the SDK's own adapter uses for a source whose authority was withdrawn. It must not be
// ErrSourceRetired: the adapter carries a SourceError's gRPC class (FailedPrecondition) to the plugin, and
// a parked Recv would then see a class outside the documented pair when this end reached it first.
func revoked() error { return status.Error(codes.PermissionDenied, "") }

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
	// A replacement which a withdrawal already denied cannot be delivered, so it is never announced as
	// active: the binding ends unbound and the rest of its script is dropped, exactly as Rotate leaves it.
	// While a tick runs only the denials which predate it count here; what the tick itself denies is
	// settled when it ends, whatever order the bindings ran in.
	denied := h.denied
	if h.tick != nil {
		denied = h.tick.denied
	}
	if blockedBy(denied, b.current) {
		h.withdrawLocked(b, credential.StatusUnbound)
		return
	}
	h.announceLocked(b)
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
	h.announceLocked(b)
}

func (h *Harness) blocked(l credential.Lease) bool { return blockedBy(h.denied, l) }

// blockedBy reports whether the lease, or any parent it names, is in the denied set.
func blockedBy(denied map[[sha256.Size]byte]bool, l credential.Lease) bool {
	return denied[sha256.Sum256(l.Handle)] || anyDenied(denied, l.ParentLeases)
}

func anyDenied(denied map[[sha256.Size]byte]bool, handles [][]byte) bool {
	for _, handle := range handles {
		if denied[sha256.Sum256(handle)] {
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

// eligibleLocked decides whether the binding can serve a lease now. A bound lease which expired or lost
// a parent is withdrawn. An issuer input is handed over as scripted: its expiry, like its type, material
// and every other rule on it, is the SDK adapter's to judge when the issuer fetches it, so a defective
// input is refused exactly as behind a real host. A denial still withdraws it: that is authorization.
func (h *Harness) eligibleLocked(b *binding) error {
	if b.current.Revision != 0 {
		now := h.Now()
		if at, finite := b.current.Expiry.ExpiresAt(); finite && !at.After(now) && !b.input {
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

func (cb callbacks) Get(ctx context.Context, ref []byte, target []credential.Claim) (credential.Lease, error) {
	h := cb.h
	h.mu.Lock()
	defer h.mu.Unlock()
	b := h.refs[string(ref)]
	if b == nil {
		return credential.Lease{}, revoked()
	}
	pinned := h.reportLocked(b, target)
	err := h.eligibleLocked(b)
	h.record(Call{Method: MethodGet, Slot: b.name, Revision: b.state.Revision})
	if err != nil {
		return credential.Lease{}, err
	}
	if pinned != nil {
		return credential.Lease{}, pinned
	}
	if err = ctx.Err(); err != nil {
		return credential.Lease{}, err
	}
	return b.current, nil
}

// reportLocked records the target a Get or Watch of a consumer slot reported, and applies the target a test
// pinned for the slot as a host which authorized exactly that target would. An issuer input reports none.
func (h *Harness) reportLocked(b *binding, target []credential.Claim) error {
	if b.input {
		return nil
	}
	if h.reported == nil {
		h.reported = make(map[string][][]credential.Claim)
	}
	h.reported[b.name] = append(h.reported[b.name], slices.Clone(target))
	if want, ok := h.pinned[b.name]; ok && !sameClaims(want, target) {
		return &credential.FailureError{Kind: credential.ErrAccessRequired, Slot: b.name}
	}
	return nil
}

func sameClaims(a, b []credential.Claim) bool {
	for _, c := range a {
		if !slices.Contains(b, c) {
			return false
		}
	}
	for _, c := range b {
		if !slices.Contains(a, c) {
			return false
		}
	}
	return true
}

// ReportedTargets returns the target each Get and Watch of the consumer slot reported, oldest first, as the SDK
// sent it to the scripted host. A call which reported none is an empty entry. It never holds material or references.
func (h *Harness) ReportedTargets(slot string) [][]credential.Claim {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([][]credential.Claim, len(h.reported[slot]))
	for i, claims := range h.reported[slot] {
		out[i] = slices.Clone(claims)
	}
	return out
}

// PinTarget makes the scripted host act as one which authorized exactly this target for the consumer slot: a
// Get or Watch which reports any other set of claims (order and repeats do not matter), or none, fails with
// credential.ErrAccessRequired, as a host which compares the report with its authorization would. With no
// claims it removes the pin. The pin survives Bind. An undeclared slot is credential.ErrUnknownSlot. Build the
// claims with credential.Origin: the peers admit one spelling only, so a host compares them byte for byte.
func (h *Harness) PinTarget(slot string, claims ...credential.Claim) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.retired {
		return credential.ErrSourceRetired
	}
	if !slices.ContainsFunc(h.inventory.Slots, func(s credential.Slot) bool { return s.Name == slot }) {
		return credential.ErrUnknownSlot
	}
	if len(claims) == 0 {
		delete(h.pinned, slot)
		return nil
	}
	if h.pinned == nil {
		h.pinned = make(map[string][]credential.Claim)
	}
	h.pinned[slot] = slices.Clone(claims)
	return nil
}

func (cb callbacks) Invalidate(
	ctx context.Context, ref, handle []byte, revision uint64, reason credential.RejectionReason,
) error {
	h := cb.h
	h.mu.Lock()
	defer h.mu.Unlock()
	b := h.refs[string(ref)]
	if b == nil || b.input || reason != credential.TargetRejected {
		return revoked()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if b.current.Revision == 0 || revision != b.current.Revision || !bytes.Equal(handle, b.current.Handle) {
		if digest, ok := b.reported[revision]; !ok || digest != sha256.Sum256(handle) {
			return revoked()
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
// further along the chain, and every revision of such a lease: one a slot still
// serves stops with the later ones, however many renewals followed it. It does
// not claim remote revocation.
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
// A scripted replacement that has already expired at the new time is skipped, never
// announced as active.
//
// A replacement is never announced as active if a parent of it is gone when the tick ends:
// one which a withdrawal before the tick already denied ends the binding unbound, as Rotate
// would (the rest of its script is dropped), and one whose parent expires or is withdrawn in
// this very tick is not announced either. The whole tick is resolved before any of it is
// announced, so a watcher hears the same sequence whatever order the bindings were visited
// in, and a binding which ends the tick withdrawn announces only that withdrawal.
//
// An issuer input is never touched by the tick: it is handed over as supplied, and its expiry is judged
// by the SDK's adapter when an issuer fetches it, as eligibleLocked does. An attempt which is running
// while the clock passes the expiry of its input is still refused at publication with
// credential.ErrLeaseExpired, and a later attempt which supplies the same expired input is dispatched.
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
	h.tick = &tickState{denied: maps.Clone(h.denied), held: make(map[*binding][]heldNotice)}
	for _, b := range h.refs {
		if b.input {
			continue // Its expiry is the adapter's to judge when an issuer fetches it, not the tick's.
		}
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
	h.publishTickLocked()
	h.expireProviderLocked(now)
}

// publishTickLocked announces what the tick resolved to. Each watcher belongs to one binding, so the
// order between bindings cannot be observed. Within one tick the time is fixed and denials only grow:
// a binding which ends it withdrawn had nothing deliverable to announce, so only its withdrawal is
// published, and an active notice which a parent's end made undeliverable before the tick ended, and
// which a later one of the same binding superseded, is dropped.
func (h *Harness) publishTickLocked() {
	tick := h.tick
	h.tick = nil
	for b, notices := range tick.held {
		if b.current.Revision == 0 {
			notices = notices[len(notices)-1:]
		}
		for i, notice := range notices {
			if notice.state.Status == credential.StatusActive && i < len(notices)-1 &&
				anyDenied(h.denied, notice.parents) {
				continue
			}
			b.notifyLocked(notice.state)
		}
	}
}
