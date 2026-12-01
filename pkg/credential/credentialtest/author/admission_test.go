package author_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/omniviewdev/plugin-sdk/pkg/credential"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/credentialtest"
)

func bearerInput() []credential.Slot {
	return []credential.Slot{{Name: "parent", Accepts: []string{credential.TypeBearer}}}
}

func bearerMeta(label string) credential.Metadata {
	return credential.Metadata{Type: credential.TypeBearer, IdentityLabel: label}
}

func upstream(h *credentialtest.Harness, mutate func(*credential.Lease)) credentialtest.Attempt {
	l := credential.Lease{Type: credential.TypeBearer, Material: credential.Bearer([]byte(providerMarker)),
		Expiry: credential.Until(h.Now().Add(time.Hour))}
	if mutate != nil {
		mutate(&l)
	}
	return credentialtest.Attempt{Inputs: map[string]credential.Lease{"parent": l}}
}

// A real host resolves every declared input before it calls an issuer. This issuer, like a simple
// plugin under test, never fetches its input, so only the host's own prerequisites can refuse one
// before the plugin is called: a name the issuer does not declare. Whether the input itself is
// defective (its type, its material, its expiry or lifetime, its revocation class) is not one of
// them: the SDK's adapter judges that only when the issuer fetches it, see
// TestDefectiveInputIsRefusedOnlyWhenFetched.
func TestIssuerInputsAreResolvedLikeAHost(t *testing.T) {
	issuer := credential.Issuer{ID: "derive", Produces: credential.TypeBearer, Revocation: credential.TTLBound,
		Requires: bearerInput(), Discover: credential.OneCandidate("only", bearerMeta("Derived")),
		Issue: func(context.Context, credential.IssueRequest) (credential.IssueResult, error) {
			return credential.Issued(credential.Bearer([]byte(providerMarker)), credential.Static()), nil
		},
	}
	h := credentialtest.Mount(t, "derive", credential.PluginOpts{Issuers: []credential.Issuer{issuer}})
	ctx := providerContext(t)
	if _, err := h.Discover(ctx, "derive"); err != nil {
		t.Fatal("discovery did not complete")
	}
	issues := func() int { return h.Count(credentialtest.Call{Method: credentialtest.MethodIssue, Issuer: "derive"}) }
	result, err := h.Issue(ctx, "derive", "only", credentialtest.Attempt{
		Inputs: map[string]credential.Lease{"other": {}}})
	if !errors.Is(err, credential.ErrUnknownSlot) || result != (credentialtest.IssuerResult{}) {
		t.Fatalf("an undeclared input was not refused as an unknown slot: %v", err)
	}
	if issues() != 0 {
		t.Fatal("a refused attempt reached the plugin")
	}
	result, err = h.Issue(ctx, "derive", "only", upstream(h, nil))
	if err != nil || result.Status != credential.StatusActive {
		t.Fatal("the control attempt with a valid input was refused")
	}
	if issues() != 1 {
		t.Fatal("the admitted attempt was not counted exactly once")
	}
}

// The SDK's host adapter refuses a defective input only when the issuer fetches it, so the harness
// dispatches every kind of defective input rather than refusing it first: an issuer which never fetches
// it still runs and succeeds, one which does is refused with the Internal class. The twin test in the
// harness package compares each of these outcomes with the real adapters.
func TestDefectiveInputIsRefusedOnlyWhenFetched(t *testing.T) {
	issuer := func(id string, fetch bool) credential.Issuer {
		return credential.Issuer{ID: id, Produces: credential.TypeBearer, Revocation: credential.TTLBound,
			Requires: bearerInput(), Discover: credential.OneCandidate("only", bearerMeta(id)),
			Issue: func(ctx context.Context, r credential.IssueRequest) (credential.IssueResult, error) {
				if fetch {
					l, err := r.Input(ctx, "parent")
					if err != nil {
						return nil, err
					}
					l.Wipe()
				}
				return credential.Issued(credential.Bearer([]byte(providerMarker)), credential.Static()), nil
			},
		}
	}
	h := credentialtest.Mount(t, "derive", credential.PluginOpts{
		Issuers: []credential.Issuer{issuer("idle", false), issuer("fetching", true)}})
	ctx := providerContext(t)
	for _, id := range []string{"idle", "fetching"} {
		if _, err := h.Discover(ctx, id); err != nil {
			t.Fatal("discovery did not complete")
		}
	}
	issues := func(id string) int {
		return h.Count(credentialtest.Call{Method: credentialtest.MethodIssue, Issuer: id})
	}
	oversized := make([]byte, 64<<10+1)
	for _, tc := range []struct {
		name   string
		mutate func(*credential.Lease)
	}{
		{"wrong type", func(l *credential.Lease) {
			l.Type, l.Material = credential.TypeBasic, credential.Basic([]byte("user"), []byte(providerMarker))
		}},
		{"undefined revocation class", func(l *credential.Lease) { l.Revocation = "not-a-class" }},
		{"missing token", func(l *credential.Lease) { l.Material = credential.Bearer(nil) }},
		{"undeclared field", func(l *credential.Lease) { l.Material["extra"] = []byte("x") }},
		{"oversized material", func(l *credential.Lease) { l.Material = credential.Bearer(oversized) }},
		{"overlong lease", func(l *credential.Lease) {
			l.MaxTTL, l.Expiry = time.Minute, credential.Until(h.Now().Add(time.Hour))
		}},
		{"expired", func(l *credential.Lease) { l.Expiry = credential.Until(h.Now()) }},
		{"unspecified expiry", func(l *credential.Lease) { l.Expiry = credential.Expiry{} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defective := upstream(h, tc.mutate)
			idleBefore, fetchingBefore := issues("idle"), issues("fetching")
			if result, err := h.Issue(ctx, "idle", "only", defective); err != nil ||
				result.Status != credential.StatusActive || issues("idle") != idleBefore+1 {
				t.Fatalf("an issuer which never fetches its defective input was refused: %v", err)
			}
			_, err := h.Issue(ctx, "fetching", "only", defective)
			if err == nil || status.Code(err) != codes.Internal || errors.Is(err, credential.ErrInvalidMaterial) ||
				errors.Is(err, credential.ErrLeaseExpired) || strings.Contains(err.Error(), providerMarker) ||
				issues("fetching") != fetchingBefore+1 {
				t.Fatalf("fetching a defective input was not refused with the Internal class by the adapter: %v", err)
			}
		})
	}
}

type fetched struct {
	operation, handle string
	revision          uint64
}

// An issuer which polls with a sealed ticket and fetches its input on every attempt.
func pollingIssuer(record func(fetched)) credential.Issuer {
	return credential.Issuer{ID: "poll", Produces: credential.TypeBearer, Revocation: credential.TTLBound,
		Requires: bearerInput(), Discover: credential.OneCandidate("only", bearerMeta("Polled")),
		Issue: func(ctx context.Context, r credential.IssueRequest) (credential.IssueResult, error) {
			l, err := r.Input(ctx, "parent")
			if err != nil {
				return nil, err
			}
			defer l.Wipe()
			record(fetched{r.OperationID, string(l.Handle), l.Revision})
			if len(r.PendingHandle) == 0 {
				return credential.Pending{Handle: []byte("ticket"), RetryAfter: time.Minute}, nil
			}
			return credential.Issued(credential.Bearer([]byte("derived")), credential.Static()), nil
		},
	}
}

// A continuation stands for the same input lease: an omitted handle repeats
// the one delivered first, an explicit one must match, and the revision may
// advance but never moves back. Only the references and operation IDs are new.
func TestContinuationKeepsInputIdentityAndNeverMovesItsRevisionBack(t *testing.T) {
	var mu sync.Mutex
	var attempts []fetched
	issuer := pollingIssuer(func(f fetched) {
		mu.Lock()
		attempts = append(attempts, f)
		mu.Unlock()
	})
	h := credentialtest.Mount(t, "poll", credential.PluginOpts{Issuers: []credential.Issuer{issuer}})
	ctx := providerContext(t)
	if _, err := h.Discover(ctx, "poll"); err != nil {
		t.Fatal("discovery did not complete")
	}
	input := func(handle string, revision uint64) credentialtest.Attempt {
		return upstream(h, func(l *credential.Lease) { l.Handle, l.Revision = []byte(handle), revision })
	}
	seen := func() []fetched {
		mu.Lock()
		defer mu.Unlock()
		return append([]fetched(nil), attempts...)
	}
	issues := func() int {
		return h.Count(credentialtest.Call{Method: credentialtest.MethodIssue, Issuer: "poll"})
	}
	// An omitted handle is minted once. The resume must deliver the very same lease.
	pending, err := h.Issue(ctx, "poll", "only", input("", 8))
	providerOK(t, "first attempt", err)
	h.Advance(pending.RetryAfter)
	_, err = h.Resume(ctx, pending, input("", 8))
	providerOK(t, "resume with an omitted handle", err)
	if got := seen(); len(got) != 2 || got[0].handle == "" || got[0].handle != got[1].handle ||
		got[0].operation == got[1].operation || got[0].revision != 8 || got[1].revision != 8 {
		t.Fatal("the resume did not keep its input identity with a fresh operation")
	}
	// An explicit identity: regress, switch handles, then advance.
	pending, err = h.Issue(ctx, "poll", "only", input("stable", 8))
	providerOK(t, "second chain", err)
	h.Advance(pending.RetryAfter)
	before := issues()
	if _, err = h.Resume(ctx, pending, input("stable", 7)); err == nil {
		t.Fatal("a resume moved an input revision backwards")
	}
	if _, err = h.Resume(ctx, pending, input("different", 8)); err == nil {
		t.Fatal("a resume switched to another input lease")
	}
	if issues() != before {
		t.Fatal("a refused resume reached the plugin")
	}
	_, err = h.Resume(ctx, pending, input("stable", 9)) // The refusals above did not spend the receipt.
	providerOK(t, "resume with an advanced revision", err)
	got := seen()
	if len(got) != 4 || got[2].handle != "stable" || got[3].handle != "stable" || got[3].revision != 9 {
		t.Fatal("the advanced input was not delivered under its stable identity")
	}
}

// Withdrawing a lease fences everything issued from it, even through an
// intermediate lease which nobody ever bound to a consumer slot.
func TestWithdrawalFencesDescendantsThroughAnUnboundIntermediate(t *testing.T) {
	derive := func(id, input string) credential.Issuer {
		return credential.Issuer{ID: id, Produces: credential.TypeBearer, Revocation: credential.TTLBound,
			Requires: []credential.Slot{{Name: input, Accepts: []string{credential.TypeBearer}}},
			Discover: credential.OneCandidate(id, bearerMeta(id)),
			Issue: func(ctx context.Context, r credential.IssueRequest) (credential.IssueResult, error) {
				l, err := r.Input(ctx, input)
				if err != nil {
					return nil, err
				}
				defer l.Wipe()
				return credential.Issued(credential.Bearer([]byte(id+"-"+providerMarker)), credential.Static()), nil
			},
		}
	}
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
	t.Cleanup(func() { h.Retire(); middle.Wipe(); tip.Wipe() })
	_, err := h.Issue(ctx, "middle", "middle", credentialtest.Attempt{
		Inputs: map[string]credential.Lease{"root": root}, Lease: &middle})
	providerOK(t, "issue the middle lease", err)
	_, err = h.Issue(ctx, "tip", "tip", credentialtest.Attempt{
		Inputs: map[string]credential.Lease{"middle": middle}, Lease: &tip})
	providerOK(t, "issue the tip lease", err)
	// The root and the tip are bound; the middle lease only exists as an input and a parent.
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
		return nil, nil //nolint:nilnil // The test holds the sources; nothing needs cleanup.
	}))
	live := <-sources
	l, err := live["last"].Get(ctx)
	l.Wipe()
	providerOK(t, "get through the intact chain", err)
	providerOK(t, "withdraw the root", h.Withdraw("first"))
	l, err = live["last"].Get(ctx)
	l.Wipe()
	if !errors.Is(err, credential.ErrCredentialRequired) {
		t.Fatal("a descendant stayed deliverable after its grandparent was withdrawn")
	}
}

// The history counts what reached the plugin. A refusal before dispatch is
// not an operation, while an admitted one is recorded even if it then fails.
func TestCallHistoryCountsOnlyDispatchedOperations(t *testing.T) {
	const typeID = "registry.robot/v1"
	robot := credential.Type{ID: typeID, Extends: credential.TypeBearer,
		Validate: func(context.Context, credential.Material) error { return errors.New(providerMarker) }}
	ttl := credential.Issuer{ID: "ttl", Produces: credential.TypeBearer, Revocation: credential.TTLBound,
		Discover: credential.OneCandidate("only", bearerMeta("TTL")),
		Issue: func(context.Context, credential.IssueRequest) (credential.IssueResult, error) {
			return credential.Issued(credential.Bearer([]byte(providerMarker)), credential.Static()), nil
		},
	}
	h := credentialtest.Mount(t, "registry", credential.PluginOpts{
		Types: []credential.Type{robot}, Issuers: []credential.Issuer{ttl}})
	ctx := providerContext(t)
	material := credential.Bearer([]byte(providerMarker))
	if err := h.Validate(ctx, "unknown.type/v1", material); err == nil {
		t.Fatal("an undeclared type was validated")
	}
	if _, err := h.Describe(ctx, typeID, material); err == nil {
		t.Fatal("a type without a describer described material")
	}
	if _, err := h.Import(ctx, credential.ImportRequest{Type: typeID, Document: []byte(providerMarker)}); err == nil {
		t.Fatal("a type without an importer imported a document")
	}
	if _, err := h.Discover(ctx, "undeclared"); err == nil {
		t.Fatal("an undeclared issuer discovered candidates")
	}
	if got := len(h.Calls()); got != 0 {
		t.Fatalf("%d operations were recorded although none left the host", got)
	}
	if err := h.Validate(ctx, typeID, material); err == nil {
		t.Fatal("the native validator's refusal was lost")
	}
	if _, err := h.Discover(ctx, "ttl"); err != nil {
		t.Fatal("discovery did not complete")
	}
	issued, err := h.Issue(ctx, "ttl", "only", credentialtest.Attempt{})
	providerOK(t, "issue", err)
	if _, err = h.Revoke(ctx, issued); err == nil {
		t.Fatal("an issuer without a revoker revoked remotely")
	}
	h.AssertCalls(
		credentialtest.Call{Method: credentialtest.MethodValidate},
		credentialtest.Call{Method: credentialtest.MethodDiscover, Issuer: "ttl"},
		credentialtest.Call{Method: credentialtest.MethodIssue, Issuer: "ttl"},
	)
}

// The host only offers an issuer a key that issuer's latest Discover returned.
func TestIssueNeedsACandidateTheIssuerDiscovered(t *testing.T) {
	issuer := credential.Issuer{ID: "pick", Produces: credential.TypeBearer, Revocation: credential.TTLBound,
		Discover: func(context.Context) ([]credential.Candidate, error) {
			return []credential.Candidate{{Key: "real", Metadata: bearerMeta("Real")}}, nil
		},
		Issue: func(context.Context, credential.IssueRequest) (credential.IssueResult, error) {
			return credential.Issued(credential.Bearer([]byte(providerMarker)), credential.Static()), nil
		},
	}
	h := credentialtest.Mount(t, "pick", credential.PluginOpts{Issuers: []credential.Issuer{issuer}})
	ctx := providerContext(t)
	if _, err := h.Issue(ctx, "pick", "real", credentialtest.Attempt{}); err == nil {
		t.Fatal("an issuer was asked to issue before any discovery")
	}
	if _, err := h.Discover(ctx, "pick"); err != nil {
		t.Fatal("discovery did not complete")
	}
	if _, err := h.Issue(ctx, "pick", "never-discovered", credentialtest.Attempt{}); err == nil {
		t.Fatal("an issuer was asked to issue a key it never discovered")
	}
	if h.Count(credentialtest.Call{Method: credentialtest.MethodIssue, Issuer: "pick"}) != 0 {
		t.Fatal("a refused candidate reached the plugin")
	}
	if _, err := h.Issue(ctx, "pick", "real", credentialtest.Attempt{}); err != nil {
		t.Fatal("a discovered key was refused")
	}
}
