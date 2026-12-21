package author_test

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/omniviewdev/plugin-sdk/pkg/credential"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/credentialtest"
)

// Call is written in bulk by authors and may gain fields: a positional literal must not compile.
func TestCallCannotBeWrittenPositionally(t *testing.T) {
	first := reflect.TypeFor[credentialtest.Call]().Field(0)
	if first.Name != "_" || first.PkgPath == "" || first.Type.Size() != 0 {
		t.Fatal("Call has no leading blank field, so a later field could break positional literals")
	}
	one := credentialtest.Call{Method: credentialtest.MethodGet}
	copyOfOne := one
	if one != copyOfOne {
		t.Fatal("the blank field broke Call equality")
	}
}

func derivedToken() (credential.IssueResult, error) {
	return credential.Issued(credential.Bearer([]byte(providerMarker)), credential.Static()), nil
}

func inputIssuer(
	id string, issue func(context.Context, credential.IssueRequest) (credential.IssueResult, error),
) credential.Issuer {
	return credential.Issuer{ID: id, Produces: credential.TypeBearer, Revocation: credential.TTLBound,
		Requires: bearerInput(), Discover: credential.OneCandidate("only", bearerMeta(id)), Issue: issue}
}

func issueRenewable(ctx context.Context, r credential.IssueRequest) (credential.IssueResult, error) {
	l, err := r.Input(ctx, "parent")
	if err != nil {
		return nil, err
	}
	l.Wipe()
	issued := credential.Issued(credential.Bearer([]byte("first-"+providerMarker)), credential.Static())
	issued.Renewable = true
	return issued, nil
}

func missingInputIssuers() []credential.Issuer {
	renewing := inputIssuer("renewing", issueRenewable)
	renewing.Renew = func(context.Context, credential.LeaseOperation) (credential.IssueResult, error) {
		issued := credential.Issued(credential.Bearer([]byte("second-"+providerMarker)), credential.Static())
		issued.Renewable = true
		return issued, nil // Needs no input: a silent renewal.
	}
	return []credential.Issuer{
		inputIssuer("fallback", func(ctx context.Context, r credential.IssueRequest) (credential.IssueResult, error) {
			l, err := r.Input(ctx, "parent")
			if err == nil {
				l.Wipe()
			} else if !errors.Is(err, credential.ErrCredentialRequired) {
				return nil, err
			}
			return derivedToken() // The input is optional for this issuer.
		}),
		inputIssuer("strict", func(ctx context.Context, r credential.IssueRequest) (credential.IssueResult, error) {
			l, err := r.Input(ctx, "parent")
			if err != nil {
				return nil, err
			}
			l.Wipe()
			return derivedToken()
		}),
		inputIssuer("swallow", func(ctx context.Context, r credential.IssueRequest) (credential.IssueResult, error) {
			l, err := r.Input(ctx, "parent")
			if err != nil {
				return nil, errors.New("parent is not configured") // Replaces the SDK's typed failure.
			}
			l.Wipe()
			return derivedToken()
		}),
		renewing,
	}
}

// A declared input the test leaves out is not delivered, as a host may leave it. The issuer decides
// what that means and the SDK's adapter judges the outcome; the harness does not refuse beforehand.
func TestMissingDeclaredInputIsLeftToTheIssuer(t *testing.T) {
	h := credentialtest.Mount(t, "inputs", credential.PluginOpts{Issuers: missingInputIssuers()})
	ctx := providerContext(t)
	for _, id := range []string{"fallback", "strict", "swallow", "renewing"} {
		if _, err := h.Discover(ctx, id); err != nil {
			t.Fatal("discovery did not complete")
		}
	}
	issues := func(id string) int {
		return h.Count(credentialtest.Call{Method: credentialtest.MethodIssue, Issuer: id})
	}
	t.Run("optional input absent passes", func(t *testing.T) {
		result, err := h.Issue(ctx, "fallback", "only", credentialtest.Attempt{})
		if err != nil || result.Status != credential.StatusActive || issues("fallback") != 1 {
			t.Fatalf("an issuer with a legitimate fallback was refused: %v", err)
		}
	})
	t.Run("typed failure reaches the caller naming its slot", func(t *testing.T) {
		_, err := h.Issue(ctx, "strict", "only", credentialtest.Attempt{})
		var failure *credential.FailureError
		if !errors.Is(err, credential.ErrCredentialRequired) || !errors.As(err, &failure) ||
			failure.Slot != "parent" || issues("strict") != 1 {
			t.Fatalf("the issuer did not receive and return the typed missing-input failure: %v", err)
		}
	})
	t.Run("issuer which hides the typed failure fails", func(t *testing.T) {
		result, err := h.Issue(ctx, "swallow", "only", credentialtest.Attempt{})
		if err == nil || result != (credentialtest.IssuerResult{}) || errors.Is(err, credential.ErrCredentialRequired) ||
			issues("swallow") != 1 {
			t.Fatalf("an issuer which replaced the typed failure with its own error was not judged by the adapter: %v", err)
		}
	})
	t.Run("silent renewal needing no input passes", func(t *testing.T) {
		first, err := h.Issue(ctx, "renewing", "only", upstream(h, nil))
		providerOK(t, "issue", err)
		second, err := h.Renew(ctx, first, credentialtest.Attempt{})
		if err != nil || second.Revision != 2 {
			t.Fatalf("a renewal which needs no input was refused: %v", err)
		}
	})
}

// sourceRevoked reports whether err is one of the two documented ends of a subscription whose source the
// host revoked or rebound: ErrSourceRetired, or a gRPC PermissionDenied status.
func sourceRevoked(err error) bool {
	return errors.Is(err, credential.ErrSourceRetired) || status.Code(err) == codes.PermissionDenied
}

// bindLost reports whether err is the one documented end of a subscription whose authenticated bind was
// lost: the unauthenticated class, never ErrSourceRetired.
func bindLost(err error) bool {
	return !errors.Is(err, credential.ErrSourceRetired) && status.Code(err) == codes.Unauthenticated
}

// An open watch ends with the contract of what was lost. When the host revokes or rebinds its source, a
// parked Recv ends with ErrSourceRetired or a gRPC PermissionDenied status: the revocation of the reference
// and the retirement of the generation reach the plugin separately, so which one comes first is not defined
// and the test accepts the pair, over several rounds so that both are reached. When the bind itself is lost
// it ends with the unauthenticated class alone. Whether the watcher is already blocked in Recv when that
// happens must not matter.
func TestOpenWatchEndsWithTheContractOfWhatWasLost(t *testing.T) {
	const rounds = 12
	for _, tc := range []struct {
		name    string
		end     func(context.Context, *testing.T, *credentialtest.Harness)
		retired bool
	}{
		{"removed profile", func(ctx context.Context, t *testing.T, h *credentialtest.Harness) {
			providerOK(t, "remove", h.Remove(ctx))
		}, true},
		{"rebound profile", func(ctx context.Context, t *testing.T, h *credentialtest.Harness) {
			providerOK(t, "rebind", h.Bind(ctx, map[string][]credential.Lease{"api": {token("b")}}))
		}, true},
		{"retired mount", func(_ context.Context, _ *testing.T, h *credentialtest.Harness) { h.Retire() }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			seen := make(map[string]int)
			// Each round has the watchdog that one round needs: the rounds of all three cases, each with a harness of
			// its own, are more work than one deadline should bound.
			round := func() string {
				ctx, cancel := context.WithTimeout(t.Context(), providerWatchdog)
				defer cancel()
				h := bearerConsumer(t, "api")
				providerOK(t, "bind", h.Bind(ctx, map[string][]credential.Lease{"api": {token("a")}}))
				stream, err := startSource(ctx, t, h, "api").Watch(ctx)
				providerOK(t, "watch", err)
				expectWatch(t, stream, 1, credential.StatusActive)
				ended := make(chan error, 1)
				go func() { _, recvErr := stream.Recv(); ended <- recvErr }()
				tc.end(ctx, t, h)
				var got error
				select {
				case got = <-ended:
				case <-time.After(providerWatchdog):
					t.Fatal("the open watch did not end")
				}
				switch {
				case got == nil:
					t.Fatal("an open watch survived the loss of its authority")
				case tc.retired && !sourceRevoked(got):
					t.Fatalf("a revoked source ended the watch with neither ErrSourceRetired nor PermissionDenied: %v", got)
				case !tc.retired && !bindLost(got):
					t.Fatalf("a lost bind did not end the watch with the unauthenticated class: %v", got)
				}
				_ = stream.Close()
				if errors.Is(got, credential.ErrSourceRetired) {
					return "ErrSourceRetired"
				}
				return status.Code(got).String()
			}
			for range rounds {
				seen[round()]++
			}
			t.Logf("%d rounds ended with %v", rounds, seen)
		})
	}
}

// Rotate and a target rejection never install a replacement which has already expired by the
// harness clock: they skip to the next live one, or report that none is left.
func TestRotateAndInvalidateNeverInstallAnExpiredReplacement(t *testing.T) {
	ctx := providerContext(t)
	revisions := func(h *credentialtest.Harness, third bool) []credential.Lease {
		now := h.Now()
		first, second, last := token("first"), token("second"), token("third")
		second.Expiry = credential.Until(now.Add(5 * time.Second))
		last.Expiry = credential.Until(now.Add(20 * time.Second))
		if !third {
			return []credential.Lease{first, second}
		}
		return []credential.Lease{first, second, last}
	}
	setup := func(t *testing.T, third bool) (*credentialtest.Harness, credential.Source, credential.ReplacementStream) {
		t.Helper()
		h := bearerConsumer(t, "api")
		providerOK(t, "bind", h.Bind(ctx, map[string][]credential.Lease{"api": revisions(h, third)}))
		source := startSource(ctx, t, h, "api")
		stream, err := source.Watch(ctx)
		providerOK(t, "watch", err)
		t.Cleanup(func() { _ = stream.Close() })
		expectWatch(t, stream, 1, credential.StatusActive)
		h.Advance(10 * time.Second) // The first lease is static, so Advance itself replaces nothing.
		return h, source, stream
	}
	t.Run("rotate skips the expired revision", func(t *testing.T) {
		h, source, stream := setup(t, true)
		providerOK(t, "rotate", h.Rotate("api"))
		expectWatch(t, stream, 3, credential.StatusActive)
		expectToken(ctx, t, source, "third", 3)
	})
	t.Run("target rejection skips the expired revision", func(t *testing.T) {
		_, source, stream := setup(t, true)
		rejected, err := source.Get(ctx)
		providerOK(t, "get", err)
		providerOK(t, "invalidate", source.Invalidate(ctx, rejected, credential.TargetRejected))
		rejected.Wipe()
		expectWatch(t, stream, 3, credential.StatusActive)
		expectToken(ctx, t, source, "third", 3)
	})
	t.Run("none live is reported", func(t *testing.T) {
		h, source, _ := setup(t, false)
		if err := h.Rotate("api"); err == nil {
			t.Fatal("Rotate installed a replacement although every scripted one had expired")
		}
		rejected, err := source.Get(ctx)
		providerOK(t, "get", err)
		providerOK(t, "invalidate", source.Invalidate(ctx, rejected, credential.TargetRejected))
		rejected.Wipe()
		l, err := source.Get(ctx)
		l.Wipe()
		if !errors.Is(err, credential.ErrInteractionRequired) {
			t.Fatalf("a rejection with no live replacement did not need interaction: %v", err)
		}
	})
}

// gatedDeriver derives each issuer's lease from its one input and parks a renewal until it is released.
func gatedDeriver(entered chan<- struct{}, release <-chan struct{}) func(id, input string) credential.Issuer {
	var enter sync.Once
	return func(id, input string) credential.Issuer {
		return credential.Issuer{ID: id, Produces: credential.TypeBearer, Revocation: credential.TTLBound,
			Requires: []credential.Slot{{Name: input, Accepts: []string{credential.TypeBearer}}},
			Discover: credential.OneCandidate(id, bearerMeta(id)),
			Issue: func(ctx context.Context, r credential.IssueRequest) (credential.IssueResult, error) {
				l, err := r.Input(ctx, input)
				if err != nil {
					return nil, err
				}
				defer l.Wipe()
				issued := credential.Issued(credential.Bearer([]byte(id+"-"+providerMarker)), credential.Static())
				issued.Renewable = true
				return issued, nil
			},
			Renew: func(ctx context.Context, op credential.LeaseOperation) (credential.IssueResult, error) {
				enter.Do(func() { close(entered) })
				select {
				case <-release:
				case <-ctx.Done():
					return nil, ctx.Err()
				}
				l, err := op.Input(ctx, input)
				if err != nil {
					return nil, err
				}
				l.Wipe()
				return credential.Issued(credential.Bearer([]byte("renewed-"+providerMarker)), credential.Static()), nil
			},
		}
	}
}

// A withdrawal which arrives while a descendant's renewal is still running must fence that
// descendant at once, not when its receipt is stored back: no window where a child of a withdrawn
// ancestor still serves material.
func TestWithdrawalFencesDescendantsOfWorkStillInFlight(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	derive := gatedDeriver(entered, release)
	h := credentialtest.Mount(t, "chain", credential.PluginOpts{
		Issuers: []credential.Issuer{derive("middle", "root"), derive("tip", "middle")},
		Slots: []credential.Slot{{Name: "first", Accepts: []string{credential.TypeBearer}},
			{Name: "last", Accepts: []string{credential.TypeBearer}}},
	})
	ctx := providerContext(t)
	for _, id := range []string{"middle", "tip"} {
		if _, err := h.Discover(ctx, id); err != nil {
			t.Fatal("discovery did not complete")
		}
	}
	root := token("root-" + providerMarker)
	root.Handle = []byte("handle-root")
	var middle, tip credential.Lease
	releaseRenewal := sync.OnceFunc(func() { close(release) })
	t.Cleanup(func() { releaseRenewal(); h.Retire(); middle.Wipe(); tip.Wipe() })
	rootInput := map[string]credential.Lease{"root": root}
	issued, err := h.Issue(ctx, "middle", "middle", credentialtest.Attempt{Inputs: rootInput, Lease: &middle})
	providerOK(t, "issue the middle lease", err)
	// The tip is issued from an input which names the middle lease as its only ancestor, so the tip's own
	// record does not reach the root: only the middle lease's record can fence the tip when the root goes.
	asParent := credential.Lease{Type: credential.TypeBearer, Handle: middle.Handle, Expiry: credential.Static(),
		Material: credential.Bearer([]byte("middle-" + providerMarker))}
	_, err = h.Issue(ctx, "tip", "tip", credentialtest.Attempt{
		Inputs: map[string]credential.Lease{"middle": asParent}, Lease: &tip})
	providerOK(t, "issue the tip lease", err)
	providerOK(t, "bind", h.Bind(ctx, map[string][]credential.Lease{"first": {root}, "last": {tip}}))
	sources := make(chan map[string]credential.Source, 1)
	providerOK(t, "start", h.Start(ctx, func(start context.Context) (func(), error) {
		got := make(map[string]credential.Source)
		for _, name := range []string{"first", "last"} {
			s, lookupErr := credential.SourceFor(start, name)
			if lookupErr != nil {
				return nil, lookupErr
			}
			got[name] = s
		}
		sources <- got
		return func() {}, nil
	}))
	live := <-sources
	// Control: the tip is deliverable, with its own token at revision 1, before anything is withdrawn.
	expectToken(ctx, t, live["last"], "tip-"+providerMarker, 1)
	renewed := make(chan error, 1)
	go func() {
		_, renewErr := h.Renew(ctx, issued, credentialtest.Attempt{Inputs: rootInput})
		renewed <- renewErr
	}()
	waitProviderEvent(t, entered, "the renewal to be in flight")
	providerOK(t, "withdraw the root", h.Withdraw("first"))
	l, err := live["last"].Get(ctx)
	l.Wipe()
	if !errors.Is(err, credential.ErrCredentialRequired) {
		t.Fatal("a child stayed deliverable while its parent's renewal was in flight after an ancestor was withdrawn")
	}
	releaseRenewal()
	select {
	case renewErr := <-renewed:
		if renewErr == nil {
			t.Fatal("a lease was renewed although its ancestor had been withdrawn")
		}
	case <-time.After(providerWatchdog):
		t.Fatal("the renewal did not finish")
	}
}

// A refused bind must leave the running generation alone: the refusal comes before anything is
// detached, whereas the real attach would refuse the same name only after revoking the old sources.
func TestBindingAnUndeclaredSlotLeavesTheRunningGenerationUntouched(t *testing.T) {
	h := bearerConsumer(t, "api")
	ctx := providerContext(t)
	providerOK(t, "bind", h.Bind(ctx, map[string][]credential.Lease{"api": {token("live")}}))
	source := startSource(ctx, t, h, "api")
	err := h.Bind(ctx, map[string][]credential.Lease{"api": {token("other")}, "typo": {token("x")}})
	if !errors.Is(err, credential.ErrUnknownSlot) {
		t.Fatalf("an undeclared slot was not refused as unknown: %v", err)
	}
	expectToken(ctx, t, source, "live", 1) // The old source still serves its original lease.
	err = h.Start(ctx, func(context.Context) (func(), error) { return func() {}, nil })
	if err == nil {
		t.Fatal("the refused bind restarted or replaced the running generation")
	}
}
