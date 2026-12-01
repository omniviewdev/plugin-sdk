package credentialtest_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/omniviewdev/plugin-sdk/pkg/credential"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/credentialtest"
)

// Only a hang guard for the barriers below, never a verdict.
const spentWatchdog = 15 * time.Second

// A resume which is cancelled while its issuer is already running was handed to the transport, and the issuer
// holds the ticket: the receipt is spent, however the call ends. The host must not offer the same pending
// ticket to the issuer again. A host which restored the receipt on any cancelled call would run the issuer
// twice for one ticket; so would one which restored it because the call returned an error.
func TestResumeCancelledWhileItsIssuerRunsSpendsItsReceipt(t *testing.T) {
	entered, release := make(chan struct{}, 1), make(chan struct{})
	var mu sync.Mutex
	resumes := 0
	issuer := credential.Issuer{ID: "poll", Produces: credential.TypeBearer, Revocation: credential.TTLBound,
		Discover: credential.OneCandidate("only", credential.Metadata{Type: credential.TypeBearer, IdentityLabel: "Poll"}),
		Issue: func(ctx context.Context, r credential.IssueRequest) (credential.IssueResult, error) {
			if len(r.PendingHandle) == 0 {
				return credential.Pending{Handle: []byte("ticket"), RetryAfter: time.Minute}, nil
			}
			mu.Lock()
			resumes++
			first := resumes == 1
			mu.Unlock()
			if first {
				entered <- struct{}{}
				select { // The ticket is held until the test lets go, or the call is over.
				case <-release:
				case <-ctx.Done():
				}
			}
			return credential.Issued(credential.Bearer([]byte("derived")), credential.Static()), nil
		}}
	h := credentialtest.Mount(t, "poll", credential.PluginOpts{Issuers: []credential.Issuer{issuer}})
	ctx, cancel := context.WithTimeout(t.Context(), 2*spentWatchdog)
	defer cancel()
	if _, err := h.Discover(ctx, "poll"); err != nil {
		t.Fatal("discovery did not complete")
	}
	pending, err := h.Issue(ctx, "poll", "only", credentialtest.Attempt{})
	if err != nil {
		t.Fatal("the first attempt did not return pending work")
	}
	h.Advance(pending.RetryAfter)
	issues := credentialtest.Call{Method: credentialtest.MethodIssue, Issuer: "poll"}
	before := h.Count(issues)

	call, cancelCall := context.WithCancel(ctx)
	defer cancelCall()
	resumed := make(chan error, 1)
	go func() {
		_, resumeErr := h.Resume(call, pending, credentialtest.Attempt{})
		resumed <- resumeErr
	}()
	timer := time.NewTimer(spentWatchdog)
	defer timer.Stop()
	select {
	case <-entered: // The frame was admitted and the issuer is running with the ticket.
	case <-timer.C:
		t.Fatal("the resume never reached the issuer")
	}
	cancelCall()
	var first error
	select {
	case first = <-resumed:
	case <-timer.C:
		t.Fatal("the cancelled resume did not return")
	}
	recorded := h.Count(issues) - before
	_, again := h.Resume(ctx, pending, credentialtest.Attempt{})
	close(release)
	mu.Lock()
	ran := resumes
	mu.Unlock()
	if first == nil {
		t.Fatal("the cancelled resume succeeded")
	}
	if again == nil || ran != 1 {
		t.Fatalf("a ticket whose attempt had reached the issuer was offered to it again (second resume: %v, runs: %d)",
			again, ran)
	}
	if recorded != 1 {
		t.Fatalf("the attempt was recorded %d times when its call returned, want 1", recorded)
	}
}
