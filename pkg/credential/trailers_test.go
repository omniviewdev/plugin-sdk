package credential //nolint:testpackage // Drives the private generated client through its actual terminal RPC wrapper.

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	cw "github.com/omniviewdev/plugin-sdk/internal/credentialwire"
	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	rp "github.com/omniviewdev/plugin-sdk/pkg/resource/v2/plugin"
	"github.com/omniviewdev/plugin-sdk/pkg/utils/timeutil"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/credential"
)

type wantFailure struct {
	code   codes.Code
	kind   RequirementError
	slot   string
	issuer *IssuerRef
}

func (w wantFailure) host(t *testing.T, err error) {
	t.Helper()
	require.Equal(t, w.code, status.Code(err))
	require.Empty(t, status.Convert(err).Message())
	require.Empty(t, status.Convert(err).Proto().GetDetails())
	require.NotContains(t, err.Error(), canary)
	if w.code == codes.Canceled {
		require.ErrorIs(t, err, context.Canceled)
	}
	if w.code == codes.DeadlineExceeded {
		require.ErrorIs(t, err, context.DeadlineExceeded)
	}
	if w.kind == 0 {
		var detail *FailureError
		require.NotErrorAs(t, err, &detail)
		require.NotErrorIs(t, err, ErrInteractionRequired)
		require.NotErrorIs(t, err, ErrCredentialRequired)
		require.NotErrorIs(t, err, ErrAccessRequired)
		return
	}
	require.Equal(t, &FailureError{Kind: w.kind, Slot: w.slot, SuggestedIssuer: w.issuer}, err)
	require.ErrorIs(t, err, w.kind)
}

func (w wantFailure) wire(t *testing.T, err error, trailer metadata.MD) {
	t.Helper()
	require.Equal(t, w.code, status.Code(err))
	st := status.Convert(err)
	require.NotContains(t, st.Proto().String(), canary)
	f, paired := rp.CredentialFailureFromError(err, trailer)
	if w.kind == 0 {
		require.False(t, paired)
		require.Empty(t, st.Message())
		require.Empty(t, st.Proto().GetDetails())
		require.Empty(t, trailer.Get("grpc-status-details-bin"))
		return
	}
	require.True(t, paired)
	require.Equal(t, w.kind.Error(), f.GetCode())
	require.Equal(t, w.slot, f.GetSlot())
	i := f.GetSuggestedIssuer()
	if w.issuer == nil {
		require.Nil(t, i)
	} else {
		require.Equal(t, w.issuer.Plugin, i.GetPlugin())
		require.Equal(t, w.issuer.Issuer, i.GetIssuer())
	}
}

func (w wantFailure) discover(t *testing.T, f wireFixture, id string) {
	t.Helper()
	var trailer metadata.MD
	_, raw := f.wire.Discover(t.Context(), &pb.DiscoveryRequest{
		Version: contract.CredentialWire, IssuerId: id,
	}, grpc.Trailer(&trailer))
	w.wire(t, raw, trailer)
	_, err := f.client.Discover(t.Context(), id)
	w.host(t, err)
}

func addFailingIssuer(opts *PluginOpts, id string, inputs []Slot, err error) {
	issuer := opts.Issuers[0]
	issuer.ID, issuer.Requires = id, inputs
	issuer.Discover = func(context.Context) ([]Candidate, error) { return nil, err }
	opts.Issuers = append(opts.Issuers, issuer)
}

// The real manager supplies the inventory. No guarded descriptor, author
// callback or SDK error encoder filters the foreign Discover status.
type foreignFailures struct {
	*pluginServer
	discover func(context.Context, string) error
}

func (s foreignFailures) Discover(ctx context.Context, r *pb.DiscoveryRequest) (*pb.Candidates, error) {
	return nil, s.discover(ctx, r.GetIssuerId())
}

func foreignFixture(
	t *testing.T, clock timeutil.Clock, opts PluginOpts, discover func(context.Context, string) error,
) wireFixture {
	t.Helper()
	s := foreignFailures{pluginServer: uncheckedPeer(t, clock, opts), discover: discover}
	return newFixture(t, clock, opts, fixtureConfig{foreign: s})
}

// Construct both details independently of the SDK encoder so the hostile
// peer can send correctly paired statuses that violate the failure grammar.
func foreignStatus(t *testing.T, given FailureError) error {
	t.Helper()
	f := &pb.CredentialFailure{Code: given.Kind.Error(), Slot: given.Slot}
	if i := given.SuggestedIssuer; i != nil {
		f.SuggestedIssuer = &pb.IssuerRef{Plugin: i.Plugin, Issuer: i.Issuer}
	}
	s, err := status.New(given.GRPCStatus().Code(), canary).WithDetails(
		&errdetails.ErrorInfo{Domain: cw.Namespace, Reason: f.GetCode()}, f,
	)
	require.NoError(t, err)
	return s.Err()
}

func TestFailureSlotUsesOnlyThisIssuersDeclaredInputs(t *testing.T) {
	cloud := []Slot{{Name: "cloud", Accepts: []string{TypeOpaque}}}
	external := &IssuerRef{Plugin: "other-plugin", Issuer: "sign-in"}
	unauth := wantFailure{code: codes.Unauthenticated}
	denied := wantFailure{code: codes.PermissionDenied}
	access := wantFailure{code: codes.PermissionDenied, kind: ErrAccessRequired, issuer: external}
	reauth := wantFailure{code: codes.Unauthenticated, kind: ErrInteractionRequired}
	tests := []struct {
		id        string
		inputs    []Slot
		given     FailureError
		want      wantFailure
		malformed bool // The foreign peer's original pair must fail strict raw admission.
	}{
		{"consumer-slot", nil, FailureError{Kind: ErrCredentialRequired, Slot: "registry"}, unauth, false},
		{"sibling-input", nil, FailureError{Kind: ErrCredentialRequired, Slot: "cloud"}, unauth, false},
		{"absent-input", cloud, FailureError{Kind: ErrCredentialRequired, Slot: "not-declared"}, unauth, false},
		{"missing-input", cloud, FailureError{Kind: ErrCredentialRequired}, unauth, true},
		{"declared", cloud, FailureError{Kind: ErrCredentialRequired, Slot: "cloud"},
			wantFailure{code: codes.Unauthenticated, kind: ErrCredentialRequired, slot: "cloud"}, false},
		{"reauth-slotless", cloud, FailureError{Kind: ErrInteractionRequired}, reauth, false},
		{"access-slotless", cloud, FailureError{Kind: ErrAccessRequired, SuggestedIssuer: external}, access, false},
		{"reauth-absent", cloud, FailureError{Kind: ErrInteractionRequired, Slot: "not-declared"}, unauth, false},
		{"access-absent", cloud, FailureError{Kind: ErrAccessRequired, Slot: "not-declared", SuggestedIssuer: external},
			denied, false},
		{"reauth-declared", cloud, FailureError{Kind: ErrInteractionRequired, Slot: "cloud"},
			wantFailure{code: codes.Unauthenticated, kind: ErrInteractionRequired, slot: "cloud"}, false},
		{"reauth-sibling", nil, FailureError{Kind: ErrInteractionRequired, Slot: "cloud"}, unauth, false},
		{"access-sibling", nil, FailureError{Kind: ErrAccessRequired, Slot: "cloud", SuggestedIssuer: external},
			denied, false},
		{"access-declared", cloud, FailureError{Kind: ErrAccessRequired, Slot: "cloud", SuggestedIssuer: external},
			wantFailure{code: codes.PermissionDenied, kind: ErrAccessRequired, slot: "cloud", issuer: external}, false},
		{"bad-required-slot", cloud, FailureError{Kind: ErrCredentialRequired, Slot: "bad/slot"}, unauth, true},
		{"bad-reauth-slot", cloud, FailureError{Kind: ErrInteractionRequired, Slot: "UPPER"}, unauth, true},
		{"bad-access-slot", cloud, FailureError{Kind: ErrAccessRequired, Slot: "input--name", SuggestedIssuer: external},
			denied, true},
		{"bad-suggestion", cloud, FailureError{Kind: ErrAccessRequired, Slot: "cloud",
			SuggestedIssuer: &IssuerRef{Plugin: "bad/plugin", Issuer: "login"}}, wantFailure{code: codes.Internal}, true},
		{"bad-suggested-issuer", cloud, FailureError{Kind: ErrAccessRequired,
			SuggestedIssuer: &IssuerRef{Plugin: "external", Issuer: "BAD"}}, wantFailure{code: codes.Internal}, true},
		{"wrong-suggestion-kind", cloud, FailureError{Kind: ErrInteractionRequired, SuggestedIssuer: external},
			wantFailure{code: codes.Internal}, true},
	}
	clock := timeutil.NewFakeClock()
	opts := testOpts(clock)
	peerErrors := make(map[string]error, len(tests))
	for _, tc := range tests {
		addFailingIssuer(&opts, tc.id, tc.inputs, &tc.given)
		peerErrors[tc.id] = foreignStatus(t, tc.given)
	}
	native := newFixture(t, clock, opts, fixtureConfig{})
	foreign := foreignFixture(t, clock, opts, func(_ context.Context, id string) error { return peerErrors[id] })
	handshake(t, native.client)
	handshake(t, foreign.client)
	for _, tc := range tests {
		t.Run(tc.id, func(t *testing.T) {
			tc.want.discover(t, native, tc.id)
			var trailer metadata.MD
			_, raw := foreign.wire.Discover(t.Context(), &pb.DiscoveryRequest{
				Version: contract.CredentialWire, IssuerId: tc.id,
			}, grpc.Trailer(&trailer))
			detail, admitted := rp.CredentialFailureFromError(raw, trailer)
			require.Equal(t, !tc.malformed, admitted)
			if admitted {
				require.Equal(t, tc.given.Kind.Error(), detail.GetCode())
				require.Equal(t, tc.given.Slot, detail.GetSlot())
			}
			_, err := foreign.client.Discover(t.Context(), tc.id)
			if tc.malformed {
				wantFailure{code: tc.given.GRPCStatus().Code()}.host(t, err)
			} else {
				tc.want.host(t, err)
			}
		})
	}
}

func TestFailureNeedsPinnedInputBeforeBecomingActionable(t *testing.T) {
	clock := timeutil.NewFakeClock()
	opts := testOpts(clock)
	opts.Issuers[0].Requires = []Slot{{Name: "cloud", Accepts: []string{TypeOpaque}}}
	paired := foreignStatus(t, FailureError{Kind: ErrCredentialRequired, Slot: "cloud"})
	var described atomic.Int32
	opts.Types[0].Describe = func(context.Context, Material) (Metadata, error) {
		described.Add(1)
		return Metadata{}, paired
	}
	peer := foreignFailures{pluginServer: uncheckedPeer(t, clock, opts),
		discover: func(context.Context, string) error { return paired }}
	f := configuredBrokerFixture(t, clock, opts, brokerConfig{fixtureConfig: fixtureConfig{foreign: peer}})
	require.Nil(t, f.client.manager, "exercise a genuinely unpinned host")
	// Even a generated call below the public role gate cannot infer a slot from the peer's error.
	_, err := f.client.rpc.Discover(t.Context(), &pb.DiscoveryRequest{
		Version: contract.CredentialWire, IssuerId: fixtureIssuer,
	})
	wantFailure{code: codes.Unauthenticated}.host(t, err)
	handshake(t, f.client)
	_, err = f.client.Discover(t.Context(), fixtureIssuer)
	wantFailure{code: codes.Unauthenticated, kind: ErrCredentialRequired, slot: "cloud"}.host(t, err)
	stop, err := f.client.ServeCredentials(t.Context(), rejectCallbacks{})
	require.NoError(t, err)
	t.Cleanup(stop)
	// This type call has the same pinned inventory, authenticated peer and paired
	// error, but no issuer. It cannot borrow the input from Discover.
	_, err = f.client.rpc.Describe(t.Context(), &pb.TypedMaterial{Version: contract.CredentialWire, TypeId: fixtureType,
		Material: &pb.Material{Fields: testMaterial()}})
	wantFailure{code: codes.Unauthenticated}.host(t, err)
	require.Equal(t, int32(1), described.Load(), "bound Describe reached the foreign handler returning the paired slot")
}

func TestHostPairsEachTerminalVerdictWithItsOwnTrailer(t *testing.T) {
	// The foreign peer does not run this SDK's server-side error sanitizer.
	// Its incomplete error detail is intentionally not paired with ErrorInfo.
	detail := &pb.CredentialFailure{Code: cw.CredentialRequired, Slot: "registry"}
	st, err := status.New(codes.Unauthenticated, canary).WithDetails(detail)
	require.NoError(t, err)
	clock := timeutil.NewFakeClock()
	opts := testOpts(clock)
	ids := []string{"registry", "cloud", "unpaired"}
	inputs := []Slot{{Name: "registry", Accepts: []string{TypeOpaque}}, {Name: "cloud", Accepts: []string{TypeOpaque}}}
	for _, id := range ids {
		addFailingIssuer(&opts, id, inputs, nil)
	}
	arrived := make(chan struct{}, len(ids))
	release := make(chan struct{})
	f := foreignFixture(t, clock, opts, func(ctx context.Context, id string) error {
		arrived <- struct{}{}
		select {
		case <-release:
		case <-ctx.Done():
			return ctx.Err()
		}
		if id == "unpaired" {
			return st.Err()
		}
		return rp.CredentialRPCError(&pb.CredentialFailure{Code: cw.CredentialRequired, Slot: id})
	})
	handshake(t, f.client)
	type result struct {
		id  string
		err error
	}
	results := make(chan result, len(ids))
	for _, id := range ids {
		go func() {
			_, callErr := f.client.Discover(t.Context(), id)
			results <- result{id: id, err: callErr}
		}()
	}
	for range ids {
		select {
		case <-arrived:
		case r := <-results:
			t.Fatalf("%s returned before all RPCs reached the peer: %v", r.id, r.err)
		}
	}
	close(release)
	for range ids {
		r := <-results
		require.Equal(t, codes.Unauthenticated, status.Code(r.err))
		require.NotContains(t, r.err.Error(), canary)
		require.Empty(t, status.Convert(r.err).Message())
		var failure *FailureError
		if r.id == "unpaired" {
			require.NotErrorAs(t, r.err, &failure)
			continue
		}
		require.ErrorAs(t, r.err, &failure)
		require.Equal(t, r.id, failure.Slot)
		require.ErrorIs(t, r.err, ErrCredentialRequired)
	}
}
