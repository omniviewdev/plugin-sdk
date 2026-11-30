package author_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/omniviewdev/plugin-sdk/pkg/credential"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/credentialtest"
)

func renewableToken(value string) credential.IssuedLease {
	issued := credential.Issued(credential.Bearer([]byte(value)), credential.Static())
	issued.Renewable = true
	return issued
}

// A consumer can still serve an earlier revision of an issued lease. Its chain goes through an
// input to a root, so withdrawing the root must stop that revision however many renewals followed,
// including renewals which take no input and so name no ancestor of their own.
func TestWithdrawalFencesAnEarlierRevisionAfterRenewalsWhichTakeNoInput(t *testing.T) {
	mid := credential.Issuer{ID: "mid", Produces: credential.TypeBearer, Revocation: credential.TTLBound,
		Requires: []credential.Slot{{Name: "p", Accepts: []string{credential.TypeBearer}}},
		Discover: credential.OneCandidate("only", bearerMeta("mid")),
		Issue: func(ctx context.Context, r credential.IssueRequest) (credential.IssueResult, error) {
			l, err := r.Input(ctx, "p")
			if err != nil {
				return nil, err
			}
			l.Wipe()
			return renewableToken("first-" + providerMarker), nil
		},
		Renew: func(context.Context, credential.LeaseOperation) (credential.IssueResult, error) {
			return renewableToken("renewed-" + providerMarker), nil // A silent renewal: it takes no input.
		},
	}
	for _, renewals := range []int{0, 1, 3} {
		t.Run(map[int]string{0: "no renewal", 1: "one renewal", 3: "three renewals"}[renewals], func(t *testing.T) {
			h := credentialtest.Mount(t, "chain", credential.PluginOpts{Issuers: []credential.Issuer{mid},
				Slots: []credential.Slot{{Name: "first", Accepts: []string{credential.TypeBearer}},
					{Name: "last", Accepts: []string{credential.TypeBearer}}}})
			ctx := providerContext(t)
			if _, err := h.Discover(ctx, "mid"); err != nil {
				t.Fatal("discovery did not complete")
			}
			root := token("root-" + providerMarker)
			root.Handle = []byte("handle-root")
			// P is only a scripted input: it keeps no record of its own, and names the root as its parent.
			p := credential.Lease{Type: credential.TypeBearer, Handle: []byte("handle-p"), Expiry: credential.Static(),
				Material: credential.Bearer([]byte("p-" + providerMarker)), ParentLeases: [][]byte{root.Handle}}
			var revisionOne credential.Lease
			t.Cleanup(func() { h.Retire(); revisionOne.Wipe() })
			issued, err := h.Issue(ctx, "mid", "only", credentialtest.Attempt{
				Inputs: map[string]credential.Lease{"p": p}, Lease: &revisionOne})
			providerOK(t, "issue revision 1", err)
			for range renewals {
				issued, err = h.Renew(ctx, issued, credentialtest.Attempt{})
				providerOK(t, "renew without an input", err)
			}
			if issued.Revision != uint64(1+renewals) {
				t.Fatal("the renewals did not advance the issued revision")
			}
			// The consumer binds, and so keeps serving, revision 1 of the lease.
			providerOK(t, "bind", h.Bind(ctx, map[string][]credential.Lease{"first": {root}, "last": {revisionOne}}))
			live := startSources(ctx, t, h, "first", "last")
			expectToken(ctx, t, live["last"], "first-"+providerMarker, 1) // Control: it is deliverable before the withdrawal.
			providerOK(t, "withdraw the root", h.Withdraw("first"))
			l, getErr := live["last"].Get(ctx)
			l.Wipe()
			if !errors.Is(getErr, credential.ErrCredentialRequired) {
				t.Fatalf("revision 1 stayed deliverable after its root was withdrawn (%d renewals): %v", renewals, getErr)
			}
		})
	}
}

// startSources starts one generation and returns its named sources.
func startSources(
	ctx context.Context, t *testing.T, h *credentialtest.Harness, names ...string,
) map[string]credential.Source {
	t.Helper()
	sources := make(chan map[string]credential.Source, 1)
	providerOK(t, "start", h.Start(ctx, func(start context.Context) (func(), error) {
		got := make(map[string]credential.Source, len(names))
		for _, name := range names {
			s, lookupErr := credential.SourceFor(start, name)
			if lookupErr != nil {
				return nil, lookupErr
			}
			got[name] = s
		}
		sources <- got
		return nil, nil //nolint:nilnil // The test holds the sources; nothing needs cleanup.
	}))
	return <-sources
}

// The input revision a continuation may not go below is the highest one the plugin was given, whether
// or not the issuer then succeeded: a failed attempt which fetched revision 9 has delivered it.
func TestInputRevisionWatermarkAdvancesEvenWhenTheIssuerFails(t *testing.T) {
	var failing atomic.Bool
	fetch := func(ctx context.Context, input func(context.Context, string) (credential.Lease, error)) error {
		l, err := input(ctx, "parent")
		if err != nil {
			return err
		}
		l.Wipe()
		return nil
	}
	issuer := credential.Issuer{ID: "derive", Produces: credential.TypeBearer, Revocation: credential.TTLBound,
		Requires: bearerInput(), Discover: credential.OneCandidate("only", bearerMeta("derive")),
		Issue: func(ctx context.Context, r credential.IssueRequest) (credential.IssueResult, error) {
			if err := fetch(ctx, r.Input); err != nil {
				return nil, err
			}
			return renewableToken("first-" + providerMarker), nil
		},
		Renew: func(ctx context.Context, op credential.LeaseOperation) (credential.IssueResult, error) {
			if err := fetch(ctx, op.Input); err != nil {
				return nil, err
			}
			if failing.Load() {
				return nil, errors.New("upstream refused the renewal") // After the input was delivered.
			}
			return renewableToken("renewed-" + providerMarker), nil
		},
	}
	h := credentialtest.Mount(t, "derive", credential.PluginOpts{Issuers: []credential.Issuer{issuer}})
	ctx := providerContext(t)
	if _, err := h.Discover(ctx, "derive"); err != nil {
		t.Fatal("discovery did not complete")
	}
	input := func(revision uint64) credentialtest.Attempt {
		return upstream(h, func(l *credential.Lease) { l.Handle, l.Revision = []byte("stable"), revision })
	}
	renews := func() int {
		return h.Count(credentialtest.Call{Method: credentialtest.MethodRenew, Issuer: "derive", Revision: 1})
	}
	issued, err := h.Issue(ctx, "derive", "only", input(5))
	providerOK(t, "issue", err)

	failing.Store(true)
	if _, err = h.Renew(ctx, issued, input(9)); err == nil {
		t.Fatal("the failing renewal succeeded")
	}
	delivered := renews()
	if delivered != 1 {
		t.Fatal("the failing renewal did not reach the issuer")
	}
	if _, err = h.Renew(ctx, issued, input(7)); err == nil {
		t.Fatal("a renewal went back to an input revision which an earlier, failed attempt had already delivered")
	}
	if renews() != delivered {
		t.Fatal("the refused renewal reached the plugin")
	}

	// The failed attempt kept its receipt: the same revision, or a newer one, still renews.
	failing.Store(false)
	next, err := h.Renew(ctx, issued, input(9))
	providerOK(t, "renew at the delivered revision", err)
	if next.Revision != 2 || renews() != delivered+1 {
		t.Fatal("the delivered revision could not renew the receipt a failed attempt left behind")
	}
}
