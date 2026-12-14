package credentialtest

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"maps"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	cw "github.com/omniviewdev/plugin-sdk/internal/credentialwire"
	"github.com/omniviewdev/plugin-sdk/pkg/credential"
)

// Attempt grants host callbacks for one Issue, Renew or Resume RPC. The zero
// value is silent, with no inputs. Inputs are borrowed for this call only.
//
// The harness dispatches with exactly the inputs the test supplies, as a host may. A declared
// input the test leaves out is not delivered, so the issuer's own handling of it is what the test
// observes: it receives the typed credential.ErrCredentialRequired naming the slot, an issuer with
// a legitimate fallback (or a silent renewal which needs no input) succeeds, and one which hides
// that failure is judged by the SDK's real adapter, as it would be behind a real host.
//
// A supplied input is handed over as given. The harness does not judge its type, its material, its
// expiry or lifetime or its revocation class: the SDK's host adapter judges all of them only when the
// issuer fetches the input, and refuses a defective one with the Internal class, exactly as behind a
// real host. An issuer which never fetches a defective input succeeds; one which fetches it is refused.
// (The leases of a consumer's Bind script are a different contract: a script which breaks a rule
// fails at Bind.) What the harness refuses before calling the plugin are the host's own prerequisites:
// a name the issuer does not declare (credential.ErrUnknownSlot), more inputs than a frame carries, an
// input whose identity changed or whose revision went back since an earlier attempt of the same chain,
// and an input which a withdrawal denied (credential.ErrAccessRequired). An input which expires while
// the attempt runs withholds the issued lease (credential.ErrLeaseExpired), as a host which rechecks
// its grants after an upstream call would.
//
// Four fields are filled when omitted, as Bind fills them: a handle, revision 1, the test issuer and
// TTLBound. A real host which hands over the same lease with one of them missing is refused at fetch, so
// set all four to see that outcome.
//
// Renew and resume keep the identity of the inputs they started with. An omitted
// input handle or revision repeats the first attempt's; an explicit handle, type
// or issuer that differs, or a revision lower than one already given to the plugin
// by an earlier attempt (whether or not its issuer then succeeded), is
// refused. A revision may advance. An omitted issuer does not repeat: it is the test issuer again, so a
// continuation of an input which named another issuer must name it again. Each attempt still gets fresh source
// references and a fresh operation ID. Prompts must match in order.
// Target and Parameters apply only to Issue. A resume retains its original target, parameters and
// MaxTTL; leave them unset or repeat them exactly. Renew refuses both.
//
// To inspect the actual projection, set Lease to an exclusively owned, zero
// credential.Lease. An issued result transfers its material and detached
// handles to that destination; pending or failed attempts leave it unchanged.
// Wipe the lease after use. To exercise both roles, pass it explicitly to
// Bind, keep it immutable until Retire returns, then wipe it. Neither the
// issuer receipt nor a later renewal redirects an existing consumer binding.
//
// Treat an Attempt and its fields as protected. Do not mutate them during a
// call or pass them to a logger, even though normal formatting is redacted.
type Attempt struct {
	redacted
	Interactive bool
	Inputs      map[string]credential.Lease `json:"-"`
	Prompts     []PromptReply               `json:"-"`
	Target      []credential.Claim          `json:"-"`
	Parameters  map[string]string           `json:"-"` // Values for the issuer's declared parameters; never secrets.
	MaxTTL      time.Duration
	Lease       *credential.Lease `json:"-"`
}

// IssuerResult is a material-free receipt from one Harness. Status is Active
// or PendingApproval. RetryAfter is positive only for pending work. Revision
// is zero until first issue, and increases on successful renewal. Pass the
// unmodified receipt back to the same harness; never reconstruct it.
type IssuerResult struct {
	Status     credential.ReplacementStatus
	Revision   uint64
	RetryAfter time.Duration
	seal       *atomic.Bool // Unique identity; terminal timeout bit, never protected state.
}

var (
	errProviderReceipt  = errors.New("credentialtest: issuer receipt is stale, busy, or belongs to another operation")
	errProviderRetired  = errors.New("credentialtest: provider retired")
	errProviderAttempt  = errors.New("credentialtest: attempt does not match the authorized operation")
	errUnknownCandidate = errors.New("credentialtest: candidate key was not returned by Discover for this issuer")
)

// A pending chain has a bounded number of polls and a bounded fake-clock
// lifetime. No timer or goroutine keeps an author test open waiting for input.
const (
	maxProviderResumes = 8
	maxProviderPending = time.Hour
)

type providerState struct {
	redacted
	mu       sync.Mutex
	retired  bool
	receipts map[IssuerResult]*providerWork
	prompts  map[string]*promptAttempt
	inflight map[*providerWork]flightFacts // Taken receipts whose RPC has not stored them back.
}

// flightFacts is what the fence needs of work whose RPC is running: digests only, never the
// work's own bytes, which its owner may wipe at any moment.
type flightFacts struct {
	handle  [sha256.Size]byte
	issued  bool
	parents [][sha256.Size]byte
}

func factsOf(w *providerWork) flightFacts {
	f := flightFacts{parents: slices.Clone(w.parents)}
	if len(w.handle) != 0 {
		f.handle, f.issued = sha256.Sum256(w.handle), true
	}
	return f
}

// One goroutine owns the work while an RPC is running. Neither retirement nor
// another RPC can wipe its buffers during a send. At rest the receipt index
// owns it; a pending renewal can have both an active and a pending receipt.
type providerWork struct {
	redacted
	issuer     *credential.IssuerDeclaration
	candidate  string
	target     []credential.Claim
	parameters map[string]string
	audience   []credential.Claim // What the issuer last reported as the lease's audience.
	maxTTL     time.Duration
	inputs     map[string]*inputSelection
	parents    [][sha256.Size]byte // Every ancestor any issued revision was derived from; see keepAncestry.

	active    IssuerResult
	handle    []byte
	private   []byte
	renewable bool
	withdrawn bool

	// What the issuer returned to name the lease by on Revoke and Observe, when the mount negotiated
	// credential.revocation-handle.v1 and the issuer declares revocation; nil otherwise. Kept beside the
	// private state, as a host which needs both for the live lease would, never in its place.
	revocation []byte
	// The issuer stated, with the lease, that nothing can end it early: it has no revocation handle and a host
	// does not call it to revoke. False unless the mount negotiated credential.revocation-handle.v1.
	unrevocable bool

	pending        IssuerResult
	ticket         []byte
	answer         []byte
	retryAt        time.Time
	until          time.Time
	resumes        int
	pendingParents [][sha256.Size]byte
}

// The identity of one issuer input across a continuation chain: the exact type
// and issuer, the handle actually delivered (an omitted caller handle is minted
// once, then repeated) and the highest revision delivered. Never material.
type inputSelection struct {
	typ      string
	issuer   credential.IssuerRef
	handle   []byte
	revision uint64
}

// continued fills what a continuation may omit (the handle and revision it started
// with) and reports whether l still is that input: the same type, issuer and handle,
// at a revision which has not moved back.
func (pin *inputSelection) continued(l credential.Lease) (credential.Lease, bool) {
	if len(l.Handle) == 0 {
		l.Handle = bytes.Clone(pin.handle)
	}
	if l.Revision == 0 {
		l.Revision = pin.revision
	}
	keeps := l.Type == pin.typ && l.Issuer == pin.issuer && bytes.Equal(l.Handle, pin.handle) &&
		l.Revision >= pin.revision
	return l, keeps
}

func undeclaredInput(requires []credential.Slot, supplied map[string]credential.Lease) bool {
	for name := range supplied {
		if !slices.ContainsFunc(requires, func(s credential.Slot) bool { return s.Name == name }) {
			return true
		}
	}
	return false
}

// admitAttempt applies what a real host guarantees before it calls an issuer: every input the test
// supplies is one the issuer declares, and a continuation keeps the input identity it began with
// while the revision only advances. A declared input left out is simply not delivered, and a
// supplied input is not judged here at all (see Attempt): its defects are the SDK adapter's to
// refuse when the issuer fetches it. It returns the normalized inputs to install and never changes
// w, so a refusal leaves a pending continuation spendable.
func (h *Harness) admitAttempt(
	w *providerWork, supplied map[string]credential.Lease,
) (map[string]credential.Lease, error) {
	if undeclaredInput(w.issuer.Requires, supplied) {
		return nil, credential.ErrUnknownSlot
	}
	inputs := make(map[string]credential.Lease, len(w.issuer.Requires))
	for _, slot := range w.issuer.Requires {
		l, ok := supplied[slot.Name]
		if !ok {
			continue // Left unbound, as a host may: the issuer's own handling of the missing input decides.
		}
		if l.Issuer == (credential.IssuerRef{}) {
			l.Issuer = scriptIssuer()
		}
		if pin := w.inputs[slot.Name]; pin != nil {
			var keeps bool
			if l, keeps = pin.continued(l); !keeps {
				return nil, errProviderAttempt
			}
		}
		inputs[slot.Name] = l
	}
	return inputs, nil
}

// pinInputs remembers each delivered input's identity and raises its revision
// watermark. The snapshot's order is the sorted slot order of the attempt.
func (w *providerWork) pinInputs(slots []string, delivered []credential.Lease) {
	if w.inputs == nil && len(slots) != 0 {
		w.inputs = make(map[string]*inputSelection, len(slots))
	}
	for i, slot := range slots {
		l := delivered[i]
		if pin := w.inputs[slot]; pin != nil {
			pin.revision = max(pin.revision, l.Revision)
			continue
		}
		w.inputs[slot] = &inputSelection{typ: l.Type, issuer: l.Issuer, handle: bytes.Clone(l.Handle), revision: l.Revision}
	}
}

func parentDigests(inputs []credential.Lease) [][sha256.Size]byte {
	n := len(inputs)
	for _, l := range inputs {
		n += len(l.ParentLeases)
	}
	out := make([][sha256.Size]byte, 0, n)
	for _, l := range inputs {
		out = append(out, sha256.Sum256(l.Handle))
		for _, parent := range l.ParentLeases {
			out = append(out, sha256.Sum256(parent))
		}
	}
	return out
}

// keepAncestry adds this revision's inputs, and the parents they name, to the ancestry the fence
// consults. It never drops one: a consumer may still be bound to an earlier revision of this handle,
// whose projection names only its own direct inputs, and the withdrawal of any older ancestor must
// keep stopping it however many renewals, with or without inputs, came after. The public envelope
// of a lease still lists direct parents only.
func (w *providerWork) keepAncestry(inputs []credential.Lease) {
	for _, digest := range parentDigests(inputs) {
		if !slices.Contains(w.parents, digest) {
			w.parents = append(w.parents, digest)
		}
	}
}

func (w *providerWork) clearPending() {
	clear(w.ticket)
	clear(w.answer)
	w.ticket, w.answer = nil, nil
	w.pending = IssuerResult{}
	w.pendingParents = nil
	w.retryAt = time.Time{}
}

func (w *providerWork) wipe() {
	w.clearPending()
	clear(w.handle)
	clear(w.private)
	clear(w.revocation)
	for _, pin := range w.inputs {
		clear(pin.handle) // Our own copy; never the caller's script.
	}
	*w = providerWork{}
}

func (w *providerWork) expirePending() {
	w.pending.seal.Store(true)
	w.clearPending()
}

// Called under h.mu by Advance. An in-flight RPC owns its own work and
// performs the same lifetime check before restoring it to the index.
func (h *Harness) expireProviderLocked(now time.Time) {
	s := &h.provider
	s.mu.Lock()
	defer s.mu.Unlock()
	for r, w := range s.receipts {
		if r == w.pending && !now.Before(w.until) {
			delete(s.receipts, r)
			w.expirePending()
			if w.active.seal == nil {
				w.wipe()
			}
		}
	}
}

func (h *Harness) retireProvider() {
	s := &h.provider
	s.mu.Lock()
	defer s.mu.Unlock()
	s.retired = true
	for _, work := range s.receipts {
		work.wipe()
	}
	s.receipts, s.inflight = nil, nil
	for _, attempt := range s.prompts {
		attempt.close()
	}
	s.prompts = nil
}

func (h *Harness) providerIssuer(id string) *credential.IssuerDeclaration {
	for i := range h.inventory.Issuers {
		d := &h.inventory.Issuers[i]
		if d.ID == id {
			return d
		}
	}
	return nil
}

// Validate runs the schema and native validators on the mounted type handler.
// Only a call that reaches the plugin is recorded.
func (h *Harness) Validate(ctx context.Context, id string, material credential.Material) error {
	return h.client.Validate(ctx, id, material)
}

// Describe asks the mounted type handler for metadata, not native validation.
func (h *Harness) Describe(ctx context.Context, id string, material credential.Material) (credential.Metadata, error) {
	return h.client.Describe(ctx, id, material)
}

// Import sends a protected document to its mounted handler. The caller owns
// any returned draft material and should wipe it after its assertions.
func (h *Harness) Import(ctx context.Context, request credential.ImportRequest) (credential.ImportResult, error) {
	return h.client.Import(ctx, request)
}

// Discover obtains the issuer's metadata-only candidate snapshot. Issue accepts
// only a key from the latest snapshot returned for the same issuer, as a host
// offers only keys an issuer has just discovered.
func (h *Harness) Discover(ctx context.Context, issuer string) ([]credential.Candidate, error) {
	candidates, err := h.client.Discover(ctx, issuer)
	if err == nil && h.providerIssuer(issuer) != nil {
		keys := make(map[string]struct{}, len(candidates))
		for _, c := range candidates {
			keys[c.Key] = struct{}{}
		}
		h.mu.Lock()
		if h.discovered == nil {
			h.discovered = make(map[string]map[string]struct{})
		}
		h.discovered[issuer] = keys
		h.mu.Unlock()
	}
	return candidates, err
}

func (h *Harness) discoveredKey(issuer, key string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	_, ok := h.discovered[issuer][key]
	return ok
}

// Issue calls the mounted issuer for the selected candidate. The harness keeps
// only the protected state needed to continue the lifecycle, not a second copy
// of the material. A pending result authorizes no lease delivery. The candidate
// must come from Discover and every declared input must be supplied (see
// Attempt); a refusal on either count calls no plugin code.
func (h *Harness) Issue(ctx context.Context, issuer, candidate string, a Attempt) (IssuerResult, error) {
	if err := checkAttempt(ctx, a); err != nil {
		return IssuerResult{}, err
	}
	d := h.providerIssuer(issuer)
	if d == nil {
		return IssuerResult{}, errProviderAttempt
	}
	if !h.discoveredKey(issuer, candidate) {
		return IssuerResult{}, errUnknownCandidate
	}
	w := &providerWork{issuer: d, candidate: candidate, target: slices.Clone(a.Target), maxTTL: a.MaxTTL,
		parameters: maps.Clone(a.Parameters)}
	inputs, err := h.admitAttempt(w, a.Inputs)
	if err != nil {
		return IssuerResult{}, err
	}
	a.Inputs = inputs
	return h.issueAttempt(ctx, w, a)
}

// Resume spends a pending receipt on a fresh attempt of the same Issue or
// Renew. Advance past the retry hint to poll, or present a scripted form or
// loopback answer immediately on an explicitly interactive resume. Neither a
// silent call nor another receipt can receive that answer. A chain permits at
// most eight resumes in one hour of harness time; a resume the harness refuses itself does not count.
//
// The receipt is spent as soon as the request is handed to the transport, whatever follows: success,
// failure, cancellation, a deadline, an issuer which never started. The outcome of a cancelled or
// timed-out attempt is unknown here as it is for a real host (the issuer may have run, may still be
// running, or may start after the call returned), so the same ticket is never offered again. Only a
// refusal the harness makes itself before handing anything over leaves the receipt unspent: an input
// it refuses, a retry hint which is not yet due, an answer for a silent resume, a changed target or
// lifetime, or a context which had already ended. An issuer must still make a repeated resume of the
// same pending handle safe, because a real host may deliver one again, with a fresh operation ID. The
// harness never offers a spent ticket again, and refuses its receipt like any stale one: after a
// cancellation start a new Issue to run the flow again.
func (h *Harness) Resume(ctx context.Context, result IssuerResult, a Attempt) (IssuerResult, error) {
	if err := checkAttempt(ctx, a); err != nil {
		return IssuerResult{}, err
	}
	w, err := h.take(result, "Resume")
	if err != nil {
		return IssuerResult{}, err
	}
	now := h.Now()
	switch {
	case !now.Before(w.until) || w.resumes >= maxProviderResumes:
		w.expirePending()
		return IssuerResult{}, h.store(w, context.DeadlineExceeded)
	case len(w.answer) != 0 && !a.Interactive,
		len(w.answer) == 0 && now.Before(w.retryAt),
		a.MaxTTL != 0 && a.MaxTTL != w.maxTTL,
		len(a.Target) != 0 && !slices.Equal(a.Target, w.target),
		len(a.Parameters) != 0 && !maps.Equal(a.Parameters, w.parameters):
		return IssuerResult{}, h.store(w, errProviderAttempt)
	}
	inputs, err := h.admitAttempt(w, a.Inputs)
	if err != nil {
		return IssuerResult{}, h.store(w, err)
	}
	a.Inputs = inputs
	w.resumes++
	return h.issueAttempt(ctx, w, a)
}

// Renew extends one issued revision. The host handle is unchanged on success;
// the old receipt cannot address the replacement revision. A pending renewal
// leaves its old receipt available for Observe or Revoke between attempts, and
// so does a renewal whose outcome is unknown (cancelled or timed out): only the
// pending ticket it may have produced is spent, as Resume describes. That old receipt may be passed to
// Renew, Observe or Revoke again.
func (h *Harness) Renew(ctx context.Context, result IssuerResult, a Attempt) (IssuerResult, error) {
	if err := checkAttempt(ctx, a); err != nil {
		return IssuerResult{}, err
	}
	if len(a.Target) != 0 || len(a.Parameters) != 0 {
		return IssuerResult{}, errProviderAttempt
	}
	w, err := h.take(result, "Renew")
	if err != nil {
		return IssuerResult{}, err
	}
	inputs, err := h.admitAttempt(w, a.Inputs)
	if err != nil {
		return IssuerResult{}, h.store(w, err)
	}
	a.Inputs = inputs
	w.maxTTL, w.resumes, w.until = a.MaxTTL, 0, time.Time{}
	return h.issueAttempt(ctx, w, a)
}

// Audience returns the target claims the issuer reported for the active lease the receipt addresses, as
// the SDK delivered them to the host. It is nil when the issuer reported none and for a stale receipt.
func (h *Harness) Audience(result IssuerResult) []credential.Claim {
	s := &h.provider
	s.mu.Lock()
	defer s.mu.Unlock()
	w := s.receipts[result]
	if w == nil || result != w.active {
		return nil
	}
	return slices.Clone(w.audience)
}

// RevocationHandle returns the revocation handle the issuer returned for the active lease the receipt
// addresses, as the SDK delivered it to the host: what a host keeps to revoke the lease later, and what
// Revoke and Observe send the issuer in place of its private state. It is nil for an issuer which
// declares no revocation, for a lease the issuer stated unrevocable, for a stale receipt and unless the
// mount offered credential.revocation-handle.v1 (see WithFeatures: the SDK omits the handle toward a
// host which did not, whatever the issuer returned). The caller owns the returned bytes and should
// wipe them.
func (h *Harness) RevocationHandle(result IssuerResult) []byte {
	s := &h.provider
	s.mu.Lock()
	defer s.mu.Unlock()
	w := s.receipts[result]
	if w == nil || result != w.active {
		return nil
	}
	return bytes.Clone(w.revocation)
}

// Unrevocable reports whether the issuer stated, with the active lease the receipt addresses, that nothing
// can end it early, as the SDK delivered the statement to the host: the lease has no revocation handle,
// and the host settles it as revocation unknown without calling the issuer. It is false for a stale
// receipt and unless the mount offered credential.revocation-handle.v1 (see WithFeatures): the SDK
// omits the statement toward a host which did not.
func (h *Harness) Unrevocable(result IssuerResult) bool {
	s := &h.provider
	s.mu.Lock()
	defer s.mu.Unlock()
	w := s.receipts[result]
	return w != nil && result == w.active && w.unrevocable
}

func checkAttempt(ctx context.Context, a Attempt) error {
	if err := ctx.Err(); err != nil {
		return credential.ProviderError(err)
	}
	if a.MaxTTL < 0 || len(a.Target) > cw.MaxClaims || len(a.Inputs) > cw.MaxParentLeases ||
		len(a.Parameters) > cw.MaxParameters {
		return errProviderAttempt
	}
	if a.Lease != nil && !reflect.ValueOf(a.Lease).Elem().IsZero() {
		return errors.New("credentialtest: lease destination is not empty")
	}
	return nil
}

// take removes every alias before releasing the lock. Simultaneous use fails
// closed without holding any lock needed by a reentrant callback.
func (h *Harness) take(result IssuerResult, method string) (*providerWork, error) {
	s := &h.provider
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.retired {
		return nil, errProviderRetired
	}
	w := s.receipts[result]
	if w == nil {
		if method == "Resume" && result.seal != nil && result.seal.Load() {
			return nil, context.DeadlineExceeded
		}
		return nil, errProviderReceipt
	}
	if method == "Resume" {
		if result != w.pending {
			return nil, errProviderReceipt
		}
	} else if result != w.active || method == "Renew" && (!w.renewable || w.withdrawn || w.pending.seal != nil) {
		return nil, errProviderReceipt
	}
	delete(s.receipts, w.active)
	delete(s.receipts, w.pending)
	// The RPC owns the work until it is stored back. Keep its handle and ancestry visible to the
	// fence, as digests, so a withdrawal during the RPC still reaches the work's descendants.
	if s.inflight == nil {
		s.inflight = make(map[*providerWork]flightFacts)
	}
	s.inflight[w] = factsOf(w)
	return w, nil
}

// store transfers ownership back to the index or clears terminal state. The
// end of a successful issued RPC wins a later caller cancellation: its lease
// can still be addressed for observation or cleanup on a healthy mount.
func (h *Harness) store(w *providerWork, err error) error {
	// Cache -> provider. Retire and Advance fence publication on the cache
	// lock; neither lock spans an RPC, author callback, or event recorder.
	h.mu.Lock()
	defer h.mu.Unlock()
	s := &h.provider
	s.mu.Lock()
	defer s.mu.Unlock()
	return h.storeLocked(w, err)
}

func (h *Harness) storeLocked(w *providerWork, err error) error {
	s := &h.provider
	delete(s.inflight, w)
	if h.retired || s.retired {
		w.wipe()
		return errProviderRetired
	}
	if w.pending.seal != nil && !h.Now().Before(w.until) {
		w.expirePending()
	}
	if w.active.seal == nil && w.pending.seal == nil {
		w.wipe()
		return err
	}
	if s.receipts == nil {
		s.receipts = make(map[IssuerResult]*providerWork)
	}
	if w.active.seal != nil {
		s.receipts[w.active] = w
	}
	if w.pending.seal != nil {
		s.receipts[w.pending] = w
	}
	return err
}

// operation is what the host sends of its lease to Renew: the lease's own handle and revision, and the
// issuer's private state.
func (w *providerWork) operation(id string) credential.LeaseOperation {
	return credential.LeaseOperation{IssuerID: w.issuer.ID, OperationID: id, LeaseHandle: w.handle,
		Revision: w.active.Revision, IssuerPrivateState: w.private}
}

// addressed is what the host sends of its lease to Revoke and Observe. Where the mount negotiated
// credential.revocation-handle.v1 and the issuer declares revocation, the lease is named by the revocation
// handle the issuer returned and not by its private state, which the scripted host does not send; anywhere
// else it is named by the private state, as it always was.
func (h *Harness) addressed(w *providerWork, id string) credential.LeaseOperation {
	op := w.operation(id)
	if h.handles && (w.issuer.Revocation == credential.Explicit || w.issuer.Revocation == credential.Verified) {
		op.IssuerPrivateState, op.RevocationHandle = nil, w.revocation
	}
	return op
}

// Reauthorize at admission and at publication, including after a reentrant
// issuer has advanced the clock or withdrawn a parent. An input script never
// lends its mutable bytes to the retained provider work.
func (h *Harness) issuerGrantLocked(w *providerWork, inputs []credential.Lease, now time.Time) error {
	if h.retired {
		return errProviderRetired
	}
	if len(w.handle) != 0 && h.denied[sha256.Sum256(w.handle)] {
		return credential.ErrAccessRequired
	}
	for _, deps := range [][][sha256.Size]byte{w.parents, w.pendingParents} {
		for _, digest := range deps {
			if h.denied[digest] {
				return credential.ErrAccessRequired
			}
		}
	}
	if !w.until.IsZero() && !now.Before(w.until) {
		return context.DeadlineExceeded
	}
	for _, l := range inputs {
		if at, finite := l.Expiry.ExpiresAt(); finite && !now.Before(at) {
			return credential.ErrLeaseExpired
		}
		if h.refs[string(l.Handle)] != nil || h.blocked(l) {
			return credential.ErrAccessRequired
		}
	}
	return nil
}

// liveExpiry is the part of an input's expiry which the host still authorizes against while an attempt
// runs. An input which had already expired when the attempt was handed over is not judged again: the SDK
// adapter refuses it when the issuer fetches it. One which expires during the attempt withholds the result.
func liveExpiry(e credential.Expiry, dispatchedAt time.Time) credential.Expiry {
	if at, finite := e.ExpiresAt(); finite && !at.After(dispatchedAt) {
		return credential.Static()
	}
	return e
}

// rpcResult is what one issuer RPC produced. handed reports whether the request was handed to the
// transport. A failure before that was a refusal the harness made itself, deterministically, and spent
// nothing. From then on the outcome is unknown whatever the call returned: the issuer may have run, may
// still be running, or may start after the call returned.
type rpcResult struct {
	out    credential.IssueResult
	answer []byte
	inputs []credential.Lease
	handed bool
}

func (h *Harness) issueRPC(ctx context.Context, w *providerWork, a Attempt) (rpcResult, error) {
	id := h.fresh("attempt")
	method := "Issue"
	if w.active.seal != nil {
		method = "Renew"
	}
	refs, release, err := h.installInputs(w.issuer.Requires, a.Inputs)
	if err != nil {
		return rpcResult{}, err
	}
	defer release()
	prompt := &promptAttempt{issuer: w.issuer.ID, interactive: a.Interactive, steps: a.Prompts,
		done: ctx.Done(), work: w}
	s := &h.provider
	h.mu.Lock()
	// Snapshot the installed, normalized envelope: an omitted input handle
	// was minted by installInputs, or repeated from the first attempt. No
	// material or callback authority is kept. Of an expiry only the part the host still authorizes
	// against is kept (see liveExpiry).
	dispatchNow := h.Now()
	inputs := make([]credential.Lease, len(refs))
	for i, ref := range refs {
		b := h.refs[string(ref.Ref)]
		if b == nil || b.current.Revision == 0 {
			h.mu.Unlock()
			return rpcResult{}, credential.ErrAccessRequired
		}
		l := &b.current
		inputs[i] = credential.Lease{Type: l.Type, Issuer: l.Issuer, Handle: l.Handle, Revision: l.Revision,
			ParentLeases: l.ParentLeases, Expiry: liveExpiry(l.Expiry, dispatchNow)}
	}
	if err = h.issuerGrantLocked(w, inputs, dispatchNow); err != nil {
		h.mu.Unlock()
		return rpcResult{}, err
	}
	s.mu.Lock()
	if s.retired {
		s.mu.Unlock()
		h.mu.Unlock()
		return rpcResult{}, errProviderRetired
	}
	if s.prompts == nil {
		s.prompts = make(map[string]*promptAttempt)
	}
	prompt.inputs = inputs
	s.prompts[id] = prompt
	s.mu.Unlock()
	h.mu.Unlock()
	if h.beforeSend != nil {
		h.beforeSend() // Test barrier; only in-package tests set it.
	}
	// The last refusal the harness can make itself: a caller who gave up before the request was handed
	// over spent nothing. From the next line on the outcome is unknown, whatever the call returns.
	handed := false
	var out credential.IssueResult
	switch {
	case ctx.Err() != nil:
		err = credential.ProviderError(ctx.Err())
	case method == "Issue":
		handed = true
		out, err = h.client.Issue(ctx, credential.IssueRequest{IssuerID: w.issuer.ID, CandidateKey: w.candidate,
			OperationID: id, Target: w.target, MaxTTL: w.maxTTL, Silent: !a.Interactive, Inputs: refs,
			PendingHandle: w.ticket, ProtectedPromptAnswer: w.answer, Parameters: w.parameters})
	default:
		handed = true
		op := w.operation(id)
		op.MaxTTL, op.Silent, op.Inputs = w.maxTTL, !a.Interactive, refs
		op.PendingHandle, op.ProtectedPromptAnswer = w.ticket, w.answer
		out, err = h.client.Renew(ctx, op)
	}
	s.mu.Lock()
	delete(s.prompts, id)
	answer := prompt.answer
	prompt.answer = nil
	if err == nil {
		err = prompt.failure
		if err == nil && prompt.next != len(prompt.steps) {
			err = errPromptScript
		}
	}
	prompt.close()
	s.mu.Unlock()
	return rpcResult{out: out, answer: answer, inputs: inputs, handed: handed}, err
}

func (h *Harness) issueAttempt(ctx context.Context, w *providerWork, a Attempt) (IssuerResult, error) {
	rpc, err := h.issueRPC(ctx, w, a)
	issued, received := rpc.out.(credential.IssuedLease)
	if received && a.Lease == nil {
		issued.Material.Wipe()
		issued.Material = nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.provider.mu.Lock()
	defer h.provider.mu.Unlock()
	if err != nil && !rpc.handed {
		// Refused here, before anything was handed to the transport: nothing was spent. The continuation, its
		// sealed answer and its resume budget stay as they were, as for any other refusal made before the hand-over.
		w.resumes = max(w.resumes-1, 0)
		return IssuerResult{}, h.storeLocked(w, err)
	}
	// From here on the request was handed to the transport and its outcome is unknown, whatever the call
	// returned: the ticket is spent and never restored.
	now := h.Now()
	if err == nil {
		err = h.issuerGrantLocked(w, rpc.inputs, now)
	}
	w.clearPending() // Spends the ticket and the previous challenge, never the caller's storage.
	// The plugin may have been given these inputs, whatever the issuer then did with them (or whether the
	// call was cancelled): a later attempt may not go back to an earlier revision of any input.
	w.pinInputs(slices.Sorted(maps.Keys(a.Inputs)), rpc.inputs)
	receipt, err := h.settleIssuerReplyLocked(w, rpc.out, rpc.answer, rpc.inputs, now, err)
	if err = h.storeLocked(w, err); err != nil {
		issued.Material.Wipe()
		return IssuerResult{}, err
	}
	if received && a.Lease != nil {
		*a.Lease = w.project(h.owner, issued, rpc.inputs)
	}
	return receipt, nil
}

// Move only accepted state into the work. Clear every unclaimed reply buffer;
// the separate material projection is handed off only after storeLocked.
func (h *Harness) settleIssuerReplyLocked(
	w *providerWork, out credential.IssueResult, answer []byte, inputs []credential.Lease, now time.Time, err error,
) (IssuerResult, error) {
	switch v := out.(type) {
	case credential.Pending:
		if err == nil && w.resumes >= maxProviderResumes {
			err = context.DeadlineExceeded
		}
		if err == nil {
			if w.until.IsZero() {
				w.until = now.Add(maxProviderPending)
			}
			w.pending = IssuerResult{Status: credential.StatusPendingApproval, Revision: w.active.Revision,
				RetryAfter: v.RetryAfter, seal: new(atomic.Bool)}
			w.retryAt = now.Add(v.RetryAfter)
			w.ticket, w.answer, w.pendingParents = v.Handle, answer, parentDigests(inputs)
			return w.pending, nil
		}
		clear(v.Handle)
	case credential.IssuedLease:
		if err == nil && len(answer) != 0 {
			err = errPromptScript // Presentation cannot stand in for an answer.
		}
		if err == nil {
			err = h.acceptIssuerLeaseLocked(w, v, inputs, now)
		}
		if err == nil {
			return w.active, nil
		}
		clear(v.IssuerPrivateState)
		clear(v.RevocationHandle)
	default:
		if err == nil {
			err = errProviderAttempt
		}
	}
	clear(answer)
	return IssuerResult{}, err
}

func (h *Harness) acceptIssuerLeaseLocked(
	w *providerWork, v credential.IssuedLease, inputs []credential.Lease, now time.Time,
) error {
	if w.handle == nil {
		w.handle = []byte(h.fresh("lease"))
	}
	if h.denied[sha256.Sum256(w.handle)] || h.refs[string(w.handle)] != nil {
		return errProviderAttempt
	}
	for _, input := range inputs {
		if bytes.Equal(input.Handle, w.handle) {
			return errProviderAttempt
		}
	}
	if at, finite := v.Expiry.ExpiresAt(); finite && !now.Before(at) {
		return credential.ErrLeaseExpired
	}
	clear(w.private)
	clear(w.revocation)
	w.private, w.renewable = v.IssuerPrivateState, v.Renewable
	w.revocation, w.unrevocable = v.RevocationHandle, v.Unrevocable
	w.active = IssuerResult{Status: credential.StatusActive, Revision: w.active.Revision + 1, seal: new(atomic.Bool)}
	w.keepAncestry(inputs)
	w.candidate, w.target, w.parameters, w.audience = "", nil, nil, slices.Clone(v.Target)
	return nil
}

func (w *providerWork) project(
	owner string, issued credential.IssuedLease, inputs []credential.Lease,
) credential.Lease {
	var parents [][]byte
	if len(inputs) != 0 {
		parents = make([][]byte, len(inputs))
		for i := range inputs {
			parents[i] = bytes.Clone(inputs[i].Handle)
		}
	}
	return credential.Lease{
		Type: w.issuer.Produces, Issuer: credential.IssuerRef{Plugin: owner, Issuer: w.issuer.ID},
		Handle: bytes.Clone(w.handle), Revision: w.active.Revision, ParentLeases: parents, Revocation: w.issuer.Revocation,
		Expiry: issued.Expiry, Renewable: issued.Renewable, RenewAfter: issued.RenewAfter, MaxTTL: issued.MaxTTL,
		Material: issued.Material,
	}
}

// Revoke stops local delivery of this handle and its dependants before
// contacting the issuer, even if it has no remote kill switch. It abandons
// pending renewal. An uncertain result is not confirmation; a verified issuer
// retains its private state until Observe confirms revocation. The issuer is
// sent the lease as the host the mount stands for sends it: with the revocation
// handle and no private state where the mount offered
// credential.revocation-handle.v1 (see WithFeatures), with the private state and
// no handle otherwise. A lease the issuer stated unrevocable has no handle to
// call it by: it is withdrawn locally and settled as unknown without calling the
// issuer, as a host settles it.
func (h *Harness) Revoke(ctx context.Context, result IssuerResult) (credential.Observation, error) {
	return h.observeIssuer(ctx, result, true)
}

// Observe queries the issuer, not a cached status. A confirmed revocation
// retires the receipt and clears its host-owned handle and private state. It
// names the lease as Revoke does; a lease the issuer stated unrevocable is
// answered unknown without calling the issuer.
func (h *Harness) Observe(ctx context.Context, result IssuerResult) (credential.Observation, error) {
	return h.observeIssuer(ctx, result, false)
}

func (h *Harness) withdrawIssuerHandle(handle []byte) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.retired {
		h.denied[sha256.Sum256(handle)] = true
		h.fenceChildrenLocked()
	}
}

func (h *Harness) observeIssuer(ctx context.Context, result IssuerResult, revoke bool) (credential.Observation, error) {
	if err := ctx.Err(); err != nil {
		return credential.Observation{}, credential.ProviderError(err)
	}
	method, rpc := "Observe", h.client.Observe
	if revoke {
		method, rpc = "Revoke", h.client.Revoke
	}
	w, err := h.take(result, method)
	if err != nil {
		return credential.Observation{}, err
	}
	if revoke {
		w.withdrawn = true
		w.clearPending()
		h.withdrawIssuerHandle(w.handle)
	}
	if w.unrevocable {
		// The issuer stated that nothing can end this lease, so there is no handle to name it by and a
		// host does not call it. Revoke has withdrawn it locally above, which retires the receipt.
		obs := credential.Observation{Outcome: credential.ObservationUnknown, ObservedAt: h.Now()}
		if revoke {
			w.wipe()
		}
		if err = h.store(w, nil); err != nil {
			return credential.Observation{}, err
		}
		return obs, nil
	}
	// The interceptor records this only if it passes client-side admission and reaches the wire.
	obs, err := rpc(ctx, h.addressed(w, h.fresh("attempt")))
	confirmed := err == nil && obs.Outcome == credential.ObservationRevoked
	if !revoke && confirmed {
		h.withdrawIssuerHandle(w.handle)
	}
	localOnly := revoke && !w.issuer.Revokes && !w.issuer.Observes
	if localOnly || confirmed && (!revoke || w.issuer.Revocation != credential.Verified) {
		w.wipe()
	}
	if err = h.store(w, err); err != nil {
		return credential.Observation{}, err
	}
	return obs, nil
}
