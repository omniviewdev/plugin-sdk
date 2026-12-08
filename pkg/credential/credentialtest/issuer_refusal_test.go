package credentialtest

import (
	"context"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	cw "github.com/omniviewdev/plugin-sdk/internal/credentialwire"
	"github.com/omniviewdev/plugin-sdk/pkg/credential"
)

// A host retries a transient class for ever and each retry makes the issuer mint again, so the harness
// must show an author what a host sees: a result the SDK refuses to deliver is DataLoss, a panic in the
// issuer's own code is Internal.
func TestIssuerResultRefusalsReachTheAuthorWithTheClassAHostSees(t *testing.T) {
	bearer := func() credential.Material { return credential.Bearer([]byte("derived")) }
	farFuture := time.Date(9000, time.January, 1, 0, 0, 0, 0, time.UTC)
	oversize := credential.Issued(bearer(), credential.Static())
	oversize.IssuerPrivateState = make([]byte, cw.MaxPrivateStateBytes+1)
	results := map[string]credential.IssueResult{
		"expiry-beyond-request-cap": credential.Issued(bearer(), credential.Until(farFuture)),
		"expired-on-arrival":        credential.Issued(bearer(), credential.Until(time.Unix(1, 0))),
		"wrong-schema":              credential.Issued(credential.Material{"other": []byte("x")}, credential.Static()),
		"static-under-request-cap":  credential.Issued(bearer(), credential.Static()),
		"oversize-state":            oversize,
		"empty-pending-handle":      credential.Pending{RetryAfter: time.Second},
		"no-outcome":                nil,
	}
	candidates := make([]credential.Candidate, 0, len(results)+1)
	meta := credential.Metadata{Type: credential.TypeBearer, IdentityLabel: "Refusals"}
	for id := range results {
		candidates = append(candidates, credential.Candidate{Key: id, Metadata: meta})
	}
	candidates = append(candidates, credential.Candidate{Key: "panic", Metadata: meta})
	issuer := credential.Issuer{ID: "refusals", Produces: credential.TypeBearer, Revocation: credential.TTLBound,
		Discover: func(context.Context) ([]credential.Candidate, error) { return candidates, nil },
		Issue: func(_ context.Context, r credential.IssueRequest) (credential.IssueResult, error) {
			if r.CandidateKey == "panic" {
				panic("issuer bug")
			}
			return results[r.CandidateKey], nil
		},
	}
	h := Mount(t, "refusals", credential.PluginOpts{Issuers: []credential.Issuer{issuer}})
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if _, err := h.Discover(ctx, "refusals"); err != nil {
		t.Fatal("discovery did not complete")
	}
	for id := range results {
		_, err := h.Issue(ctx, "refusals", id, Attempt{MaxTTL: time.Hour})
		if status.Code(err) != codes.DataLoss {
			t.Errorf("%s: the author saw %s, a host sees DataLoss", id, status.Code(err))
		}
	}
	if _, err := h.Issue(ctx, "refusals", "panic", Attempt{MaxTTL: time.Hour}); status.Code(err) != codes.Internal {
		t.Errorf("a panicking issuer: the author saw %s, a host sees Internal", status.Code(err))
	}
}
