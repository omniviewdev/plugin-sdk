package credentialtest //nolint:testpackage // The barriers sit between the harness and the wire.

import (
	"context"
	"errors"
	"runtime"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/omniviewdev/plugin-sdk/pkg/credential"
)

// Only a hang guard for the barriers below, never a verdict.
const dispatchWatchdog = 10 * time.Second

func awaitDispatch(t *testing.T, ch <-chan struct{}, event string) {
	t.Helper()
	timer := time.NewTimer(dispatchWatchdog)
	defer timer.Stop()
	select {
	case <-ch:
	case <-timer.C:
		t.Fatalf("timed out waiting for %s", event)
	}
}

// pollIssuer answers its first attempt with a pending ticket and every resume with a lease. The returned
// function lists the operation ID of every attempt which reached the issuer; each such attempt is also
// signalled on the channel.
func pollIssuer() (credential.Issuer, func() []string, <-chan string) {
	var mu sync.Mutex
	var operations []string
	ran := make(chan string, 16)
	issuer := credential.Issuer{ID: "poll", Produces: credential.TypeBearer, Revocation: credential.TTLBound,
		Discover: credential.OneCandidate("only", credential.Metadata{Type: credential.TypeBearer, IdentityLabel: "Poll"}),
		Issue: func(_ context.Context, r credential.IssueRequest) (credential.IssueResult, error) {
			mu.Lock()
			operations = append(operations, r.OperationID)
			mu.Unlock()
			select {
			case ran <- r.OperationID:
			default:
			}
			if len(r.PendingHandle) == 0 {
				return credential.Pending{Handle: []byte("ticket"), RetryAfter: time.Minute}, nil
			}
			return credential.Issued(credential.Bearer([]byte("derived")), credential.Static()), nil
		},
	}
	return issuer, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), operations...)
	}, ran
}

// pendingPoll mounts a pollIssuer and returns a pending receipt that is due for its next poll.
func pendingPoll(t *testing.T) (*Harness, context.Context, IssuerResult, func() []string) {
	t.Helper()
	issuer, operations, ran := pollIssuer()
	h := Mount(t, "poll", credential.PluginOpts{Issuers: []credential.Issuer{issuer}})
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	t.Cleanup(cancel)
	if _, err := h.Discover(ctx, "poll"); err != nil {
		t.Fatal("discovery did not complete")
	}
	pending, err := h.Issue(ctx, "poll", "only", Attempt{})
	if err != nil {
		t.Fatal("the first attempt did not return pending work")
	}
	<-ran // The first attempt ran before it returned; later signals belong to the resumes.
	h.Advance(pending.RetryAfter)
	return h, ctx, pending, operations
}

func isCancelled(err error) bool {
	return err != nil && (errors.Is(err, context.Canceled) || status.Code(err) == codes.Canceled)
}

// A resume cancelled after the host committed to it, but before the harness handed anything to the
// transport, is a refusal the harness made itself: nothing was spent. It reaches no issuer and the same
// receipt resumes with a fresh operation ID.
func TestResumeCancelledBeforeItIsHandedToTheTransportKeepsItsReceipt(t *testing.T) {
	h, ctx, pending, operations := pendingPoll(t)
	issues := Call{Method: MethodIssue, Issuer: "poll"}
	before := h.Count(issues)

	call, cancelCall := context.WithCancel(ctx)
	defer cancelCall()
	h.beforeSend = cancelCall // Barrier: the attempt is registered; the harness has not yet handed it over.
	_, err := h.Resume(call, pending, Attempt{})
	h.beforeSend = nil
	if !isCancelled(err) {
		t.Fatalf("the cancelled resume did not report its cancellation: %v", err)
	}
	if h.Count(issues) != before {
		t.Fatal("a call which never left the host was recorded")
	}
	if len(operations()) != 1 {
		t.Fatal("the cancelled resume reached the issuer")
	}

	if _, err = h.Resume(ctx, pending, Attempt{}); err != nil {
		t.Fatal("the unspent receipt could not be resumed")
	}
	ids := operations()
	if len(ids) != 2 || ids[1] == "" || ids[0] == ids[1] {
		t.Fatal("the retry did not carry a fresh operation ID")
	}
	if h.Count(issues) != before+1 {
		t.Fatal("the delivered retry was not counted exactly once")
	}
}

// A resume which the harness refuses itself, before it hands anything to the transport, spends neither the
// receipt nor the chain's budget of resumes. A chain gets eight resumes which reach the plugin; refused
// ones do not count, however many there are, so the delivered one still succeeds after more refusals than
// the budget holds.
func TestResumesRefusedBeforeTheHandOverLeaveTheResumeBudgetAlone(t *testing.T) {
	h, ctx, pending, operations := pendingPoll(t)
	for i := range maxProviderResumes + 1 {
		call, cancelCall := context.WithCancel(ctx)
		h.beforeSend = cancelCall // Barrier: the attempt is registered; the harness has not yet handed it over.
		_, err := h.Resume(call, pending, Attempt{})
		h.beforeSend = nil
		cancelCall()
		if !isCancelled(err) {
			t.Fatalf("refused resume %d did not report its cancellation: %v", i+1, err)
		}
	}
	if len(operations()) != 1 {
		t.Fatal("a refused resume reached the issuer")
	}
	if _, err := h.Resume(ctx, pending, Attempt{}); err != nil {
		t.Fatalf("the budget was consumed by resumes which never left the host: %v", err)
	}
	if len(operations()) != 2 {
		t.Fatal("the delivered resume did not reach the issuer exactly once")
	}
}

// awaitCount waits, with a bound, until the history holds want calls equal to call.
func awaitCount(t *testing.T, h *Harness, call Call, want int) {
	t.Helper()
	deadline := time.Now().Add(dispatchWatchdog)
	for h.Count(call) != want {
		if time.Now().After(deadline) {
			t.Fatalf("the history never held %d calls of %s", want, call.Method)
		}
		runtime.Gosched()
	}
}

// A resume whose call is cancelled while its frame is still on its way to the plugin has an unknown
// outcome, as it has for a real host. Nothing has run and nothing is recorded when the call returns, yet
// the frame may still be admitted, and the ticket is spent: it is never offered again. The late frame is
// recorded when it arrives, and the issuer has seen the ticket at most once.
func TestResumeCancelledWhileItsFrameIsStillOnItsWayIsSpent(t *testing.T) {
	h, ctx, pending, operations := pendingPoll(t)
	issues := Call{Method: MethodIssue, Issuer: "poll"}
	before := h.Count(issues)

	arrived, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	hold := func() { // Runs on the plugin's goroutine: it must not fail the test from here.
		once.Do(func() { close(arrived) })
		select {
		case <-release:
		case <-t.Context().Done():
		}
	}
	h.beforeAdmit.Store(&hold)
	t.Cleanup(func() { h.beforeAdmit.Store(nil) })
	call, cancelCall := context.WithCancel(ctx)
	defer cancelCall()
	resumed := make(chan error, 1)
	go func() {
		_, resumeErr := h.Resume(call, pending, Attempt{})
		resumed <- resumeErr
	}()
	awaitDispatch(t, arrived, "the resume's frame to reach the plugin's interceptor")
	cancelCall()
	timer := time.NewTimer(dispatchWatchdog)
	defer timer.Stop()
	select {
	case err := <-resumed:
		if !isCancelled(err) {
			t.Fatalf("the cancelled resume did not report its cancellation: %v", err)
		}
	case <-timer.C:
		t.Fatal("the cancelled resume did not return while its frame waited at the plugin")
	}
	if h.Count(issues) != before || len(operations()) != 1 {
		t.Fatal("the frame was recorded or run before the plugin admitted it")
	}

	if _, err := h.Resume(ctx, pending, Attempt{}); !errors.Is(err, errProviderReceipt) {
		t.Fatalf("a ticket whose request was handed to the transport was not refused as spent: %v", err)
	}

	close(release) // The late frame is admitted now.
	awaitCount(t, h, issues, before+1)
	if len(operations()) > 2 {
		t.Fatal("the issuer saw the ticket more than once")
	}
}

// Whatever follows the hand-over spends the ticket, including a failure of the issuer.
func TestResumeWhoseIssuerFailsSpendsItsReceipt(t *testing.T) {
	var mu sync.Mutex
	runs := 0
	issuer := credential.Issuer{ID: "poll", Produces: credential.TypeBearer, Revocation: credential.TTLBound,
		Discover: credential.OneCandidate("only", credential.Metadata{Type: credential.TypeBearer, IdentityLabel: "Poll"}),
		Issue: func(_ context.Context, r credential.IssueRequest) (credential.IssueResult, error) {
			if len(r.PendingHandle) == 0 {
				return credential.Pending{Handle: []byte("ticket"), RetryAfter: time.Minute}, nil
			}
			mu.Lock()
			runs++
			mu.Unlock()
			return nil, credential.ErrInvalidMaterial
		},
	}
	h := Mount(t, "poll", credential.PluginOpts{Issuers: []credential.Issuer{issuer}})
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if _, err := h.Discover(ctx, "poll"); err != nil {
		t.Fatal("discovery did not complete")
	}
	pending, err := h.Issue(ctx, "poll", "only", Attempt{})
	if err != nil {
		t.Fatal("the first attempt did not return pending work")
	}
	h.Advance(pending.RetryAfter)
	if _, err = h.Resume(ctx, pending, Attempt{}); err == nil {
		t.Fatal("the failing resume succeeded")
	}
	if _, err = h.Resume(ctx, pending, Attempt{}); !errors.Is(err, errProviderReceipt) {
		t.Fatalf("a ticket whose attempt failed was not refused as spent: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if runs != 1 {
		t.Fatalf("the issuer saw the ticket %d times, want 1", runs)
	}
}

// Revoke and Observe carry an operation ID too, but nothing consumes it. No per-operation state outlives its
// call, however many calls the test makes: an Issue or Renew attempt, its callback references and its
// prompt record are gone when its RPC returns. The history still records every call.
func TestNoPerOperationStateOutlivesItsCall(t *testing.T) {
	issued := func() credential.IssuedLease {
		l := credential.Issued(credential.Bearer([]byte("derived")), credential.Static())
		l.Renewable = true
		return l
	}
	issuer := credential.Issuer{ID: "keep", Produces: credential.TypeBearer, Revocation: credential.Explicit,
		Discover: credential.OneCandidate("only", credential.Metadata{Type: credential.TypeBearer, IdentityLabel: "Keep"}),
		Issue: func(context.Context, credential.IssueRequest) (credential.IssueResult, error) {
			return issued(), nil
		},
		Renew: func(context.Context, credential.LeaseOperation) (credential.IssueResult, error) {
			return issued(), nil
		},
		Observe: func(context.Context, credential.LeaseOperation) (credential.Observation, error) {
			return credential.Observation{Outcome: credential.ObservationActive, ObservedAt: time.Unix(1, 0)}, nil
		},
		Revoke: func(context.Context, credential.LeaseOperation) (credential.Observation, error) {
			return credential.Observation{Outcome: credential.ObservationUnknown, ObservedAt: time.Unix(1, 0)}, nil
		},
	}
	h := Mount(t, "keep", credential.PluginOpts{Issuers: []credential.Issuer{issuer}})
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if _, err := h.Discover(ctx, "keep"); err != nil {
		t.Fatal("discovery did not complete")
	}
	receipt, err := h.Issue(ctx, "keep", "only", Attempt{})
	if err != nil {
		t.Fatal("the issuer did not issue")
	}
	if receipt, err = h.Renew(ctx, receipt, Attempt{}); err != nil {
		t.Fatal("the issuer did not renew")
	}
	const calls = 20
	for range calls {
		if _, err = h.Observe(ctx, receipt); err != nil {
			t.Fatal("the issuer did not answer an observation")
		}
	}
	for range calls {
		if _, err = h.Revoke(ctx, receipt); err != nil {
			t.Fatal("the issuer did not answer a revocation")
		}
	}
	h.provider.mu.Lock()
	inflight, prompts := len(h.provider.inflight), len(h.provider.prompts)
	h.provider.mu.Unlock()
	if inflight != 0 || prompts != 0 {
		t.Fatalf("%d receipts and %d prompt records outlived their calls", inflight, prompts)
	}
	for _, method := range []string{MethodObserve, MethodRevoke} {
		if got := h.Count(Call{Method: method, Issuer: "keep", Revision: 2}); got != calls {
			t.Fatalf("%s was recorded %d times, want %d", method, got, calls)
		}
	}
}

// hostWatchEnd opens a watch on the fake host's own source and reports how it ended once end ran.
func hostWatchEnd(t *testing.T, end func(*Harness)) error {
	t.Helper()
	h := Mount(t, "images", credential.PluginOpts{
		Slots: []credential.Slot{{Name: "api", Accepts: []string{credential.TypeBearer}}}})
	lease := credential.Lease{Type: credential.TypeBearer, Material: credential.Bearer([]byte("one")),
		Expiry: credential.Static()}
	if err := h.Bind(t.Context(), map[string][]credential.Lease{"api": {lease}}); err != nil {
		t.Fatal("could not bind the slot")
	}
	h.mu.Lock()
	ref := []byte(h.slots["api"].ref)
	h.mu.Unlock()
	_, stream, err := callbacks{h}.Watch(t.Context(), ref, nil)
	if err != nil {
		t.Fatal("could not open a watch on the host")
	}
	ended := make(chan error, 1)
	go func() { _, recvErr := stream.Recv(); ended <- recvErr }()
	end(h)
	select {
	case got := <-ended:
		return got
	case <-time.After(10 * time.Second):
		t.Fatal("the host's watch did not end")
		return nil
	}
}

// endsAsLostBind reports whether err is the one documented end of a subscription whose authenticated bind
// was lost: the unauthenticated class, never ErrSourceRetired.
func endsAsLostBind(err error) bool {
	return !errors.Is(err, credential.ErrSourceRetired) && status.Code(err) == codes.Unauthenticated
}

// The fake host's own terminals, observed directly where the SDK's delivery fence cannot reorder them. A
// revoked or rebound source ends an open watch with the class the host refuses a revoked reference with
// (PermissionDenied, never ErrSourceRetired: the adapter would carry that as FailedPrecondition), and a
// retired mount ends it with the bind-loss (unauthenticated) class. What a parked Recv on the plugin's
// side reports is the documented pair, because the plugin may apply the retirement first.
func TestWatchTerminalsAreTheHostsOwnContract(t *testing.T) {
	for name, end := range map[string]func(*Harness) error{
		"removed profile": func(h *Harness) error { return h.Remove(t.Context()) },
		"rebound profile": func(h *Harness) error {
			return h.Bind(t.Context(), map[string][]credential.Lease{"api": {{Type: credential.TypeBearer,
				Material: credential.Bearer([]byte("two")), Expiry: credential.Static()}}})
		},
	} {
		got := hostWatchEnd(t, func(h *Harness) {
			if err := end(h); err != nil {
				t.Errorf("%s: the host could not revoke the source", name)
			}
		})
		if !revokedByTheHost(got) {
			t.Fatalf("%s: a revoked source did not end the watch with PermissionDenied: %v", name, got)
		}
	}
	lost := hostWatchEnd(t, func(h *Harness) { h.Retire() })
	if !endsAsLostBind(lost) {
		t.Fatalf("bind loss did not end the watch with the unauthenticated class: %v", lost)
	}
}
