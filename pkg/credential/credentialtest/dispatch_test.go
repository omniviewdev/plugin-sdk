package credentialtest //nolint:testpackage // The barrier sits between the harness and the wire.

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/omniviewdev/plugin-sdk/pkg/credential"
)

// A resume cancelled after the host committed to it, but before its frame leaves, reaches no issuer.
// It is not a dispatched call and it spends nothing: the same receipt resumes with a fresh operation ID.
func TestResumeCancelledBeforeItsFrameIsSentIsNotDispatchedAndKeepsItsReceipt(t *testing.T) {
	var mu sync.Mutex
	var operations []string
	issuer := credential.Issuer{ID: "poll", Produces: credential.TypeBearer, Revocation: credential.TTLBound,
		Discover: credential.OneCandidate("only", credential.Metadata{Type: credential.TypeBearer, IdentityLabel: "Poll"}),
		Issue: func(_ context.Context, r credential.IssueRequest) (credential.IssueResult, error) {
			mu.Lock()
			operations = append(operations, r.OperationID)
			mu.Unlock()
			if len(r.PendingHandle) == 0 {
				return credential.Pending{Handle: []byte("ticket"), RetryAfter: time.Minute}, nil
			}
			return credential.Issued(credential.Bearer([]byte("derived")), credential.Static()), nil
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
	issues := Call{Method: MethodIssue, Issuer: "poll"}
	before := h.Count(issues)

	call, cancelCall := context.WithCancel(ctx)
	defer cancelCall()
	h.beforeSend = cancelCall // Barrier: the receipt is taken and the attempt admitted; the frame is not sent.
	_, err = h.Resume(call, pending, Attempt{})
	h.beforeSend = nil
	if err == nil || !errors.Is(err, context.Canceled) && status.Code(err) != codes.Canceled {
		t.Fatalf("the cancelled resume did not report its cancellation: %v", err)
	}
	if h.Count(issues) != before {
		t.Fatal("a call which never left the host was recorded as dispatched")
	}
	mu.Lock()
	reached := len(operations)
	mu.Unlock()
	if reached != 1 {
		t.Fatal("the cancelled resume reached the issuer")
	}

	if _, err = h.Resume(ctx, pending, Attempt{}); err != nil {
		t.Fatal("the unspent receipt could not be resumed")
	}
	mu.Lock()
	ids := append([]string(nil), operations...)
	mu.Unlock()
	if len(ids) != 2 || ids[1] == "" || ids[0] == ids[1] {
		t.Fatal("the retry did not carry a fresh operation ID")
	}
	if h.Count(issues) != before+1 {
		t.Fatal("the delivered retry was not counted exactly once")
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
	_, stream, err := callbacks{h}.Watch(t.Context(), ref)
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

// The fake host's own terminals, observed directly where the SDK's delivery fence cannot reorder them:
// a revoked generation ends an open watch with ErrSourceRetired, a retired mount with the bind-loss
// (unauthenticated) class. ErrSourceRetired is never the answer to bind loss.
func TestWatchTerminalsAreTheHostsOwnContract(t *testing.T) {
	removed := hostWatchEnd(t, func(h *Harness) {
		if err := h.Remove(t.Context()); err != nil {
			t.Error("could not remove the profile")
		}
	})
	if !errors.Is(removed, credential.ErrSourceRetired) {
		t.Fatalf("a revoked generation did not end the watch with ErrSourceRetired: %v", removed)
	}
	lost := hostWatchEnd(t, func(h *Harness) { h.Retire() })
	if errors.Is(lost, credential.ErrSourceRetired) || status.Code(lost) != codes.Unauthenticated {
		t.Fatalf("bind loss did not end the watch with the unauthenticated class: %v", lost)
	}
}
