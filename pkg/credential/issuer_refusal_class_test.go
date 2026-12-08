package credential //nolint:testpackage // Exercise the private authenticated transport fixture.

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	cw "github.com/omniviewdev/plugin-sdk/internal/credentialwire"
	"github.com/omniviewdev/plugin-sdk/pkg/utils/timeutil"
)

// A host retries a transient class for ever, and every retry makes the issuer mint another credential.
// A result the issuer's own SDK refuses can never be delivered by asking again, so every such refusal
// is DataLoss, the class the host's SDK gives an issued result it refuses. A panic in the issuer's
// code is not a defect of its result: it stays Internal.
func TestIssuerResultRefusalsAreDataLossAndPanicsAreInternal(t *testing.T) {
	clock := timeutil.NewFakeClock()
	finite := func(lifetime time.Duration) IssuedLease {
		return Issued(testMaterial(), Until(clock.Now().Add(lifetime)))
	}
	oversize := Issued(testMaterial(), Static())
	oversize.IssuerPrivateState = make([]byte, cw.MaxPrivateStateBytes+1)
	results := map[string]IssueResult{
		"expiry-beyond-request-cap": finite(2 * time.Hour),
		"expired-on-arrival":        finite(-time.Minute),
		"wrong-schema":              Issued(Material{"other": []byte("x")}, Static()),
		"static-under-request-cap":  Issued(testMaterial(), Static()),
		"no-expiry":                 Issued(testMaterial(), Expiry{}),
		"oversize-state":            oversize,
		"empty-pending-handle":      Pending{RetryAfter: time.Second},
		"oversize-pending-handle":   Pending{Handle: make([]byte, cw.MaxPendingBytes+1), RetryAfter: time.Second},
		"no-outcome":                nil,
	}
	badTime := func(id string) Observation {
		if id == "refused" {
			return Observation{Outcome: ObservationActive}
		}
		return Observation{Outcome: ObservationActive, ObservedAt: clock.Now()}
	}
	opts := testOpts(clock)
	issuer := &opts.Issuers[0]
	issuer.Issue = func(_ context.Context, r IssueRequest) (IssueResult, error) {
		if r.OperationID == "panic" {
			panic(canary)
		}
		return results[r.OperationID], nil
	}
	issuer.Renew = func(_ context.Context, op LeaseOperation) (IssueResult, error) {
		if op.OperationID == "panic" {
			panic(canary)
		}
		return results[op.OperationID], nil
	}
	issuer.Revoke = func(_ context.Context, op LeaseOperation) (Observation, error) {
		if op.OperationID == "panic" {
			panic(canary)
		}
		return badTime(op.OperationID), nil
	}
	issuer.Observe = issuer.Revoke
	var discovered atomic.Pointer[[]Candidate]
	issuer.Discover = func(context.Context) ([]Candidate, error) {
		found := discovered.Load()
		if found == nil {
			panic(canary)
		}
		return *found, nil
	}
	f := newFixture(t, clock, opts, fixtureConfig{bound: true})
	handshake(t, f.client)

	// A result is refused on the way out of the issuer, so every attempt below reaches the issuer once.
	expect := func(t *testing.T, id string, want codes.Code, call func(string) error, wire func(string) error) {
		t.Helper()
		require.Equal(t, want, status.Code(call(id)), id)
		raw := wire(id)
		require.Equal(t, want, status.Code(raw), id)
		require.Empty(t, status.Convert(raw).Message(), id)
	}
	for id := range results {
		t.Run("Issue/"+id, func(t *testing.T) {
			expect(t, id, codes.DataLoss, func(id string) error {
				r := testIssue()
				r.OperationID = id
				_, err := f.client.Issue(t.Context(), r)
				return err
			}, func(id string) error {
				r := testIssue()
				r.OperationID = id
				_, err := f.wire.Issue(t.Context(), rawIssue(r))
				return err
			})
		})
		t.Run("Renew/"+id, func(t *testing.T) {
			expect(t, id, codes.DataLoss, func(id string) error {
				op := testOperation()
				op.OperationID = id
				_, err := f.client.Renew(t.Context(), op)
				return err
			}, func(id string) error {
				op := testOperation()
				op.OperationID = id
				_, err := f.wire.Renew(t.Context(), toOperation(op))
				return err
			})
		})
	}
	// The issuer's panic is its own fault, not a refusal of a result.
	t.Run("Issue/panic", func(t *testing.T) {
		r := testIssue()
		r.OperationID = "panic"
		_, err := f.client.Issue(t.Context(), r)
		require.Equal(t, codes.Internal, status.Code(err))
	})
	t.Run("Renew/panic", func(t *testing.T) {
		op := testOperation()
		op.OperationID = "panic"
		_, err := f.client.Renew(t.Context(), op)
		require.Equal(t, codes.Internal, status.Code(err))
	})
	for name, call := range map[string]func(context.Context, LeaseOperation) (Observation, error){
		"Revoke": f.client.Revoke, "Observe": f.client.Observe,
	} {
		t.Run(name+"/refused", func(t *testing.T) {
			op := testOperation()
			op.OperationID = "refused"
			_, err := call(t.Context(), op)
			require.Equal(t, codes.DataLoss, status.Code(err))
		})
		t.Run(name+"/panic", func(t *testing.T) {
			op := testOperation()
			op.OperationID = "panic"
			_, err := call(t.Context(), op)
			require.Equal(t, codes.Internal, status.Code(err))
		})
	}
	t.Run("Discover", func(t *testing.T) {
		_, err := f.client.Discover(t.Context(), fixtureIssuer)
		require.Equal(t, codes.Internal, status.Code(err), "a panic in discovery")
		meta := Metadata{Type: TypeBasic, IdentityLabel: "robot"}
		many := make([]Candidate, cw.MaxCandidates+1)
		for i := range many {
			many[i] = Candidate{Key: "k", Metadata: meta}
		}
		discovered.Store(&many)
		_, err = f.client.Discover(t.Context(), fixtureIssuer)
		require.Equal(t, codes.DataLoss, status.Code(err), "too many candidates")
		foreign := []Candidate{{Key: "k", Metadata: Metadata{Type: "other.foreign/v1", IdentityLabel: "robot"}}}
		discovered.Store(&foreign)
		_, err = f.client.Discover(t.Context(), fixtureIssuer)
		require.Equal(t, codes.DataLoss, status.Code(err), "a candidate of another type")
	})
}
