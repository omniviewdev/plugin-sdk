package credentialtest_test

import (
	"bytes"
	"context"
	"fmt"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	cw "github.com/omniviewdev/plugin-sdk/internal/credentialwire"
	"github.com/omniviewdev/plugin-sdk/pkg/credential"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/credentialtest"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/protocol"
)

// currentHost mounts the host which is coming: it offers credential.revocation-handle.v1. A Mount with no
// option is the host which every plugin meets today.
func currentHost() credentialtest.Option {
	return credentialtest.WithFeatures(protocol.FeatureRevocationHandle)
}

// How a call named its lease to the issuer: the private state and the revocation handle it carried.
type namedBy struct{ method, state, handle string }

// revocableIssuer returns a fresh renewal state and a fresh revocation handle with every lease, and reports how
// Renew, Observe and Revoke were told which lease they address. The two values are never the same: the
// state may hold the credential itself, and the handle holds none of it.
func revocableIssuer(calls chan<- namedBy) credential.Issuer {
	var made atomic.Int32
	lease := func() credential.IssuedLease {
		n := strconv.Itoa(int(made.Add(1)))
		l := credential.Issued(credential.Bearer([]byte("derived-token")), credential.Static())
		l.Renewable = true
		l.IssuerPrivateState = []byte("renewal-state-" + n + "-derived-token")
		l.RevocationHandle = []byte("lease-" + n)
		return l
	}
	record := func(method string, answer credential.ObservationOutcome) func(context.Context, credential.LeaseOperation) (
		credential.Observation, error,
	) {
		return func(_ context.Context, op credential.LeaseOperation) (credential.Observation, error) {
			calls <- namedBy{method, string(op.IssuerPrivateState), string(op.RevocationHandle)}
			return credential.Observation{Outcome: answer, ObservedAt: time.Unix(1, 0)}, nil
		}
	}
	return credential.Issuer{ID: "revocable", Produces: credential.TypeBearer, Revocation: credential.Verified,
		Discover: credential.OneCandidate("only", credential.Metadata{Type: credential.TypeBearer, IdentityLabel: "Robot"}),
		Issue: func(context.Context, credential.IssueRequest) (credential.IssueResult, error) {
			return lease(), nil
		},
		Renew: func(_ context.Context, op credential.LeaseOperation) (credential.IssueResult, error) {
			calls <- namedBy{"Renew", string(op.IssuerPrivateState), string(op.RevocationHandle)}
			return lease(), nil
		},
		Observe: record("Observe", credential.ObservationActive),
		Revoke:  record("Revoke", credential.ObservationRevoked),
	}
}

func receive(t *testing.T, calls <-chan namedBy) namedBy {
	t.Helper()
	select {
	case c := <-calls:
		return c
	case <-time.After(10 * time.Second):
		t.Fatal("the issuer was not called")
		return namedBy{}
	}
}

// The host which offers the feature keeps the handle the issuer returned beside the renewal state, sends Renew the
// state, and names the lease to Revoke and Observe by the handle alone.
func TestRevokeAndObserveAreSentTheRevocationHandle(t *testing.T) {
	calls := make(chan namedBy, 8)
	h := credentialtest.Mount(t, "signer", credential.PluginOpts{Issuers: []credential.Issuer{revocableIssuer(calls)}},
		currentHost())
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if _, err := h.Discover(ctx, "revocable"); err != nil {
		t.Fatal("discovery failed")
	}
	first, err := h.Issue(ctx, "revocable", "only", credentialtest.Attempt{})
	if err != nil {
		t.Fatal("the issuer did not issue")
	}
	if got := h.RevocationHandle(first); string(got) != "lease-1" || h.Unrevocable(first) {
		t.Fatal("the host did not keep the handle the issuer returned")
	}
	second, err := h.Renew(ctx, first, credentialtest.Attempt{})
	if err != nil {
		t.Fatal("the issuer did not renew")
	}
	if got := h.RevocationHandle(second); string(got) != "lease-2" {
		t.Fatal("the handle of a renewal did not replace the earlier one")
	}
	if got := h.RevocationHandle(first); got != nil {
		t.Fatal("a stale receipt still names a handle")
	}
	if renewed := receive(t, calls); renewed != (namedBy{"Renew", "renewal-state-1-derived-token", ""}) {
		t.Fatalf("Renew was not sent the renewal state alone: %v", renewed)
	}
	if _, err = h.Observe(ctx, second); err != nil {
		t.Fatal("the issuer did not answer an observation")
	}
	if _, err = h.Revoke(ctx, second); err != nil {
		t.Fatal("the issuer did not answer a revocation")
	}
	for _, method := range []string{"Observe", "Revoke"} {
		if got := receive(t, calls); got != (namedBy{method, "", "lease-2"}) {
			t.Fatalf("%s was not sent the handle alone: %v", method, got)
		}
	}
}

// A Mount is the host which every plugin meets today: it does not offer the feature, so it sends the private state
// and the SDK never delivers a handle, however the issuer's Revoke would like to read one. Naming the older host
// explicitly is the same host. An issuer which declares revocation has two ways to be called and a test of it
// runs both.
//
//nolint:gocognit // A table of cases, each run against both hosts.
func TestAMountIsTheHostWhichSendsThePrivateState(t *testing.T) {
	for name, options := range map[string][]credentialtest.Option{
		"no option":      nil,
		"named as older": {credentialtest.WithoutFeatures(protocol.FeatureRevocationHandle)},
	} {
		t.Run(name, func(t *testing.T) {
			calls := make(chan namedBy, 8)
			h := credentialtest.Mount(t, "signer",
				credential.PluginOpts{Issuers: []credential.Issuer{revocableIssuer(calls)}}, options...)
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			if _, err := h.Discover(ctx, "revocable"); err != nil {
				t.Fatal("discovery failed")
			}
			first, err := h.Issue(ctx, "revocable", "only", credentialtest.Attempt{})
			if err != nil {
				t.Fatal("the issuer did not issue")
			}
			if h.RevocationHandle(first) != nil || h.Unrevocable(first) {
				t.Fatal("the SDK delivered a handle which nobody negotiated")
			}
			if _, err = h.Observe(ctx, first); err != nil {
				t.Fatal("the issuer did not answer an observation")
			}
			if _, err = h.Revoke(ctx, first); err != nil {
				t.Fatal("the issuer did not answer a revocation")
			}
			for _, method := range []string{"Observe", "Revoke"} {
				if got := receive(t, calls); got != (namedBy{method, "renewal-state-1-derived-token", ""}) {
					t.Fatalf("%s was not sent the private state alone: %v", method, got)
				}
			}
		})
	}
}

// An issuer which declares revocation must state how each lease is revoked, once the host offers the feature:
// a handle of 1 to 512 bytes, or that the lease is unrevocable, and never neither or both. An issuer which does
// not must state nothing. The harness shows the class a host sees; a host which predates the feature takes the
// lease whatever the issuer returned.
//
//nolint:gocognit // A table of cases, each run against both hosts.
func TestTheRevocationHandleIsHeldToTheAgreement(t *testing.T) {
	for _, tc := range []struct {
		name        string
		class       credential.RevocationClass
		handle      []byte
		unrevocable bool
		current     codes.Code
	}{
		{"missing", credential.Explicit, nil, false, codes.DataLoss},
		{"one byte", credential.Explicit, []byte("h"), false, codes.OK},
		{"at the limit", credential.Explicit, bytes.Repeat([]byte("h"), cw.MaxRevocationHandleBytes), false, codes.OK},
		{"over the limit", credential.Explicit, bytes.Repeat([]byte("h"), cw.MaxRevocationHandleBytes+1), false,
			codes.DataLoss},
		{"stated unrevocable", credential.Explicit, nil, true, codes.OK},
		{"stated unrevocable beside a handle", credential.Explicit, []byte("h"), true, codes.DataLoss},
		{"a handle from an issuer which declares none", credential.TTLBound, []byte("lease"), false, codes.DataLoss},
		{"unrevocable from an issuer which declares none", credential.TTLBound, nil, true, codes.DataLoss},
		{"nothing from an issuer which declares none", credential.TTLBound, nil, false, codes.OK},
	} {
		for _, current := range []bool{true, false} {
			var options []credentialtest.Option
			want, name := codes.OK, tc.name+", older host"
			if current {
				options, want, name = []credentialtest.Option{currentHost()}, tc.current, tc.name+", current host"
			}
			t.Run(name, func(t *testing.T) {
				issuer := credential.Issuer{ID: "mint", Produces: credential.TypeBearer, Revocation: tc.class,
					Discover: credential.OneCandidate("only",
						credential.Metadata{Type: credential.TypeBearer, IdentityLabel: "Mint"}),
					Issue: func(context.Context, credential.IssueRequest) (credential.IssueResult, error) {
						l := credential.Issued(credential.Bearer([]byte("derived-token")), credential.Static())
						l.RevocationHandle, l.Unrevocable = tc.handle, tc.unrevocable
						return l, nil
					},
				}
				if tc.class != credential.TTLBound {
					issuer.Revoke = func(context.Context, credential.LeaseOperation) (credential.Observation, error) {
						return credential.Observation{Outcome: credential.ObservationRevoked, ObservedAt: time.Unix(1, 0)}, nil
					}
				}
				h := credentialtest.Mount(t, "mint", credential.PluginOpts{Issuers: []credential.Issuer{issuer}}, options...)
				ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
				defer cancel()
				if _, err := h.Discover(ctx, "mint"); err != nil {
					t.Fatal("discovery failed")
				}
				result, err := h.Issue(ctx, "mint", "only", credentialtest.Attempt{})
				if got := status.Code(err); got != want {
					t.Fatalf("the issuance ended with class %v, want %v", got, want)
				}
				if err != nil {
					return
				}
				kept := bytes.Equal(h.RevocationHandle(result), tc.handle) && h.Unrevocable(result) == tc.unrevocable
				if current && !kept {
					t.Fatal("the host did not keep what the issuer stated")
				}
				if !current && (h.RevocationHandle(result) != nil || h.Unrevocable(result)) {
					t.Fatal("the SDK delivered what nobody negotiated")
				}
			})
		}
	}
}

// A lease which nothing can end early (an STS session, the token of an account the issuer did not create) states
// so instead of a handle. The host which offers the feature then settles it as unknown without calling the issuer:
// it has no handle to call it by. An older host never hears the statement and calls the issuer as it always did.
//
//nolint:gocognit // One lease settled on each of two hosts.
func TestAnUnrevocableLeaseIsSettledWithoutACall(t *testing.T) {
	newIssuer := func(calls chan<- namedBy) credential.Issuer {
		return credential.Issuer{ID: "sts", Produces: credential.TypeBearer, Revocation: credential.Explicit,
			Discover: credential.OneCandidate("only",
				credential.Metadata{Type: credential.TypeBearer, IdentityLabel: "Session"}),
			Issue: func(context.Context, credential.IssueRequest) (credential.IssueResult, error) {
				l := credential.Issued(credential.Bearer([]byte("session-token")), credential.Static())
				l.Unrevocable = true
				return l, nil
			},
			Revoke: func(_ context.Context, op credential.LeaseOperation) (credential.Observation, error) {
				calls <- namedBy{"Revoke", string(op.IssuerPrivateState), string(op.RevocationHandle)}
				return credential.Observation{Outcome: credential.ObservationUnknown, ObservedAt: time.Unix(1, 0)}, nil
			},
		}
	}
	revoked := credentialtest.Call{Method: credentialtest.MethodRevoke, Issuer: "sts", Revision: 1}
	t.Run("current host", func(t *testing.T) {
		calls := make(chan namedBy, 4)
		h := credentialtest.Mount(t, "sts", credential.PluginOpts{Issuers: []credential.Issuer{newIssuer(calls)}},
			currentHost())
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		if _, err := h.Discover(ctx, "sts"); err != nil {
			t.Fatal("discovery failed")
		}
		receipt, err := h.Issue(ctx, "sts", "only", credentialtest.Attempt{})
		if err != nil {
			t.Fatal("an unrevocable lease was refused for having no handle")
		}
		if !h.Unrevocable(receipt) || h.RevocationHandle(receipt) != nil {
			t.Fatal("the host did not hear that the lease is unrevocable")
		}
		observed, err := h.Observe(ctx, receipt)
		if err != nil || observed.Outcome != credential.ObservationUnknown {
			t.Fatal("an observation of an unrevocable lease was not answered unknown")
		}
		revoked1, err := h.Revoke(ctx, receipt)
		if err != nil || revoked1.Outcome != credential.ObservationUnknown {
			t.Fatal("the revocation of an unrevocable lease was not settled unknown")
		}
		if _, err = h.Revoke(ctx, receipt); err == nil {
			t.Fatal("the revocation left its receipt live")
		}
		if h.Count(revoked) != 0 || len(calls) != 0 {
			t.Fatal("the host called an issuer for a lease which has no handle to be named by")
		}
	})
	t.Run("older host", func(t *testing.T) {
		calls := make(chan namedBy, 4)
		h := credentialtest.Mount(t, "sts", credential.PluginOpts{Issuers: []credential.Issuer{newIssuer(calls)}})
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		if _, err := h.Discover(ctx, "sts"); err != nil {
			t.Fatal("discovery failed")
		}
		receipt, err := h.Issue(ctx, "sts", "only", credentialtest.Attempt{})
		if err != nil {
			t.Fatal("the lease was refused by a host which never heard of the statement")
		}
		if h.Unrevocable(receipt) {
			t.Fatal("the SDK delivered a statement which nobody negotiated")
		}
		if _, err = h.Revoke(ctx, receipt); err != nil {
			t.Fatal("the issuer did not answer a revocation")
		}
		if got := receive(t, calls); got != (namedBy{"Revoke", "", ""}) || h.Count(revoked) != 1 {
			t.Fatalf("the older host did not call the issuer as it always did: %v", got)
		}
	})
}

// The SDK refuses the one mistake it can see in a handle: the credential the lease carries, in a secret field of
// its material, inside the handle. A host would then keep it where it keeps what it revokes by. The older host
// never receives the handle, so there is nothing to refuse there.
func TestAHandleWhichHoldsTheLeasesSecretIsRefused(t *testing.T) {
	const token = "derived-token-value"
	for _, tc := range []struct {
		name    string
		handle  string
		current codes.Code
	}{
		{"a lease ID and a server", "lease-42@vault.example.test", codes.OK},
		{"the secret itself", token, codes.DataLoss},
		{"the secret inside a longer handle", "lease-42:" + token + "@vault.example.test", codes.DataLoss},
	} {
		for _, current := range []bool{true, false} {
			var options []credentialtest.Option
			want, name := codes.OK, tc.name+", older host"
			if current {
				options, want, name = []credentialtest.Option{currentHost()}, tc.current, tc.name+", current host"
			}
			t.Run(name, func(t *testing.T) {
				issuer := credential.Issuer{ID: "mint", Produces: credential.TypeBearer, Revocation: credential.Explicit,
					Discover: credential.OneCandidate("only",
						credential.Metadata{Type: credential.TypeBearer, IdentityLabel: "Mint"}),
					Issue: func(context.Context, credential.IssueRequest) (credential.IssueResult, error) {
						l := credential.Issued(credential.Bearer([]byte(token)), credential.Static())
						l.RevocationHandle = []byte(tc.handle)
						return l, nil
					},
					Revoke: func(context.Context, credential.LeaseOperation) (credential.Observation, error) {
						return credential.Observation{Outcome: credential.ObservationRevoked, ObservedAt: time.Unix(1, 0)}, nil
					},
				}
				h := credentialtest.Mount(t, "mint", credential.PluginOpts{Issuers: []credential.Issuer{issuer}}, options...)
				ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
				defer cancel()
				if _, err := h.Discover(ctx, "mint"); err != nil {
					t.Fatal("discovery failed")
				}
				if _, err := h.Issue(ctx, "mint", "only", credentialtest.Attempt{}); status.Code(err) != want {
					t.Fatalf("the issuance ended with class %v, want %v", status.Code(err), want)
				}
			})
		}
	}
}

// ExampleMount_revocationHandle shows an issuer which names each lease it makes by a handle of its own: all that
// Revoke needs, and none of the state which renews the lease. The host which offers the feature keeps the handle
// and sends Revoke that alone; the host every plugin meets today sends the private state. The issuer's Revoke
// reads the lease from either, so the example mounts both.
func ExampleMount_revocationHandle() {
	issuer := credential.Issuer{ID: "keys", Produces: credential.TypeBearer, Revocation: credential.Explicit,
		Discover: credential.OneCandidate("robot", credential.Metadata{Type: credential.TypeBearer, IdentityLabel: "Robot"}),
		Issue: func(context.Context, credential.IssueRequest) (credential.IssueResult, error) {
			lease := credential.Issued(credential.Bearer([]byte("token")), credential.Static())
			lease.IssuerPrivateState = []byte("state-of-upstream-lease-42") // What renews the lease: never in the handle.
			lease.RevocationHandle = []byte("upstream-lease-42")            // The upstream's ID for the lease, not the token.
			return lease, nil
		},
		Revoke: func(_ context.Context, op credential.LeaseOperation) (credential.Observation, error) {
			fmt.Printf("revoking: handle %q, %d bytes of private state\n", op.RevocationHandle, len(op.IssuerPrivateState))
			return credential.Observation{Outcome: credential.ObservationRevoked, ObservedAt: time.Now()}, nil
		},
	}
	for _, host := range []struct {
		name    string
		options []credentialtest.Option
	}{
		{"older host", nil},
		{"current host", []credentialtest.Option{credentialtest.WithFeatures(protocol.FeatureRevocationHandle)}},
	} {
		fmt.Println(host.name)
		t := newExampleT()
		h := credentialtest.Mount(t, "vault", credential.PluginOpts{Issuers: []credential.Issuer{issuer}}, host.options...)
		ctx := context.Background()
		_, _ = h.Discover(ctx, "keys")
		receipt, _ := h.Issue(ctx, "keys", "robot", credentialtest.Attempt{})
		fmt.Printf("the host keeps %q\n", h.RevocationHandle(receipt))
		_, _ = h.Revoke(ctx, receipt)
		t.Close()
	}
	// Output:
	// older host
	// the host keeps ""
	// revoking: handle "", 26 bytes of private state
	// current host
	// the host keeps "upstream-lease-42"
	// revoking: handle "upstream-lease-42", 0 bytes of private state
}
