package credential //nolint:testpackage // Exercise the host's private transport against an independent wire peer.

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	cw "github.com/omniviewdev/plugin-sdk/internal/credentialwire"
	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/protocol"
	rp "github.com/omniviewdev/plugin-sdk/pkg/resource/v2/plugin"
	"github.com/omniviewdev/plugin-sdk/pkg/utils/timeutil"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/credential"
)

func negotiationClient(t *testing.T, intercept grpc.UnaryServerInterceptor) *PluginClient {
	t.Helper()
	clock := timeutil.NewFakeClock()
	opts := testOpts(clock)
	cfg := fixtureConfig{foreign: uncheckedPeer(t, clock, opts), interceptor: intercept}
	return newFixture(t, clock, opts, cfg).client
}

type negotiationProbe struct {
	reply *pb.Features
	err   error

	replace      atomic.Bool
	offers       atomic.Int32
	declarations atomic.Int32
	discoveries  atomic.Int32
}

func (p *negotiationProbe) intercept(
	ctx context.Context, in any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler,
) (any, error) {
	switch info.FullMethod {
	case pb.CredentialPlugin_Negotiate_FullMethodName:
		p.offers.Add(1)
		out, err := next(ctx, in)
		if p.replace.Load() {
			return p.reply, p.err // The peer can advertise independently of the SDK's answer.
		}
		return out, err
	case pb.CredentialPlugin_Declarations_FullMethodName:
		p.declarations.Add(1)
	case pb.CredentialPlugin_Discover_FullMethodName:
		p.discoveries.Add(1)
	}
	return next(ctx, in)
}

func requireDiscoveryClosed(t *testing.T, client *PluginClient) {
	t.Helper()
	candidates, err := client.Discover(t.Context(), fixtureIssuer)
	require.Equal(t, codes.FailedPrecondition, status.Code(err))
	require.Nil(t, candidates)
}

func requireAgreementClosed(t *testing.T, client *PluginClient) {
	t.Helper()
	inventory, err := client.Declarations(t.Context(), fixtureOwner)
	require.Equal(t, codes.FailedPrecondition, status.Code(err))
	require.Empty(t, inventory)
	requireDiscoveryClosed(t, client)
}

func TestHostNegotiatesOnlyTheKnownIntersection(t *testing.T) {
	// The peer advertises implemented but unoffered roles, a known future role, and an unknown optional role.
	peer := negotiationProbe{reply: &pb.Features{Version: contract.CredentialWire, Features: append(offered(testRoles()),
		string(protocol.FeaturePrompt), "credential.future.v2")}}
	peer.replace.Store(true)
	client := negotiationClient(t, peer.intercept)
	ctx := t.Context()
	agreed, err := client.Negotiate(ctx, []protocol.Feature{protocol.FeatureSlots})
	require.Equal(t, codes.FailedPrecondition, status.Code(err))
	require.Nil(t, agreed)
	requireAgreementClosed(t, client)
	require.Zero(t, peer.declarations.Load())
	require.Zero(t, peer.discoveries.Load())

	offer := []protocol.Feature{protocol.FeatureSlots, protocol.FeatureMaterial}
	agreed, err = client.Negotiate(ctx, offer)
	require.NoError(t, err)
	require.Equal(t, []protocol.Feature{protocol.FeatureMaterial, protocol.FeatureSlots}, agreed)
	agreed[1] = protocol.FeatureIssuers // The caller cannot change the installed set either.
	inventory, err := client.Declarations(ctx, fixtureOwner)
	require.NoError(t, err)
	require.NotEmpty(t, inventory.Issuers)
	requireDiscoveryClosed(t, client)

	peer.replace.Store(false) // Withdrawing unoffered roles does not change the agreement or the pin.
	_, err = client.Negotiate(ctx, offer)
	require.NoError(t, err)
	_, err = client.Declarations(ctx, fixtureOwner)
	require.NoError(t, err)
	require.Equal(t, int32(1), peer.declarations.Load())
	require.Zero(t, peer.discoveries.Load())
}

func TestPromptAdvertisementNeedsPinnedInteractionDeclaration(t *testing.T) {
	offer := []protocol.Feature{protocol.FeatureMaterial, protocol.FeatureHostCallback, protocol.FeaturePrompt}
	peer := negotiationProbe{reply: &pb.Features{Version: contract.CredentialWire, Features: offered(offer)}}
	peer.replace.Store(true)
	client := negotiationClient(t, peer.intercept)
	agreed, err := client.Negotiate(t.Context(), offer)
	require.NoError(t, err)
	require.ElementsMatch(t, offer, agreed)
	_, err = client.Declarations(t.Context(), fixtureOwner)
	require.Equal(t, codes.DataLoss, status.Code(err), "no issuer in this inventory declared interaction")
	requireDiscoveryClosed(t, client)
}

func TestHostRefusedReofferRetiresAgreementAndPin(t *testing.T) {
	all := testRoles()
	frame := func(roles ...protocol.Feature) *pb.Features {
		return &pb.Features{Version: contract.CredentialWire, Features: offered(roles)}
	}
	wrongVersion := frame(all...)
	wrongVersion.Version++
	materialOnly := []protocol.Feature{protocol.FeatureMaterial}
	unimplemented := []protocol.Feature{protocol.FeatureMaterial, "credential.future.v1"}
	denied := rp.CredentialRPCError(&pb.CredentialFailure{Code: cw.AccessRequired})
	for _, tc := range []struct {
		name  string
		offer []protocol.Feature
		reply *pb.Features
		err   error
		code  codes.Code
	}{
		{"mismatched-agreement", materialOnly, frame(all...), nil, codes.FailedPrecondition},
		{"unsupported-local-role", unimplemented, nil, nil, codes.InvalidArgument},
		{"duplicate-local-role", []protocol.Feature{protocol.FeatureMaterial, protocol.FeatureMaterial},
			nil, nil, codes.InvalidArgument},
		{"oversized-local-offer", make([]protocol.Feature, cw.MaxFeatures+1), nil, nil, codes.InvalidArgument},
		{"wrong-peer-version", all, wrongVersion, nil, codes.DataLoss},
		{"malformed-advertisement", all, frame(protocol.FeatureMaterial, "?"), nil, codes.DataLoss},
		{"missing-peer-material", all, frame(protocol.FeatureIssuers), nil, codes.FailedPrecondition},
		{"peer-refusal", all, nil, denied, codes.PermissionDenied},
	} {
		t.Run(tc.name, func(t *testing.T) {
			peer := negotiationProbe{reply: tc.reply, err: tc.err}
			client := negotiationClient(t, peer.intercept)
			ctx := t.Context()
			handshake(t, client)
			candidates, err := client.Discover(ctx, fixtureIssuer)
			require.NoError(t, err)
			require.Len(t, candidates, 1)

			peer.replace.Store(true)
			agreed, err := client.Negotiate(ctx, tc.offer)
			require.Equal(t, tc.code, status.Code(err))
			require.Nil(t, agreed)
			if tc.code == codes.InvalidArgument {
				require.Equal(t, int32(1), peer.offers.Load(), "invalid local offer reached the peer")
			} else {
				require.Equal(t, int32(2), peer.offers.Load())
			}
			requireAgreementClosed(t, client)
			require.Equal(t, int32(1), peer.declarations.Load())
			require.Equal(t, int32(1), peer.discoveries.Load())

			peer.replace.Store(false)
			_, err = client.Negotiate(ctx, all)
			require.NoError(t, err)
			requireDiscoveryClosed(t, client)
			_, err = client.Declarations(ctx, fixtureOwner)
			require.NoError(t, err)
			require.Equal(t, int32(2), peer.declarations.Load(), "the host must fetch a fresh inventory")
			candidates, err = client.Discover(ctx, fixtureIssuer)
			require.NoError(t, err)
			require.Len(t, candidates, 1)
			require.Equal(t, int32(2), peer.discoveries.Load())
		})
	}
}

func TestRefusalRetiresInFlightHostNegotiationAndDeclarations(t *testing.T) {
	var hold atomic.Bool
	var inventories atomic.Int32
	arrived, release := make(chan struct{}, 2), make(chan struct{})
	client := negotiationClient(t, func(
		ctx context.Context, in any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler,
	) (any, error) {
		out, err := next(ctx, in)
		if info.FullMethod == pb.CredentialPlugin_Declarations_FullMethodName {
			inventories.Add(1)
		}
		if hold.Load() && err == nil {
			arrived <- struct{}{}
			select {
			case <-release:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return out, err
	})
	ctx := t.Context()
	_, err := client.Negotiate(ctx, testRoles())
	require.NoError(t, err)
	hold.Store(true)
	results := make(chan error, 2)
	go func() {
		_, callErr := client.Negotiate(ctx, testRoles())
		results <- callErr
	}()
	go func() {
		_, callErr := client.Declarations(ctx, fixtureOwner)
		results <- callErr
	}()
	for range 2 {
		select {
		case <-arrived:
		case early := <-results:
			t.Fatalf("RPC returned before the peer held both replies: %v", early)
		}
	}
	hold.Store(false)
	_, err = client.Negotiate(ctx, []protocol.Feature{"credential.future.v1"})
	require.Equal(t, codes.InvalidArgument, status.Code(err))
	requireAgreementClosed(t, client)
	_, err = client.Negotiate(ctx, testRoles()) // Same roles, but neither old reply belongs to this agreement.
	require.NoError(t, err)
	close(release)
	for range 2 {
		require.Equal(t, codes.FailedPrecondition, status.Code(<-results))
	}
	requireDiscoveryClosed(t, client)
	_, err = client.Declarations(ctx, fixtureOwner)
	require.NoError(t, err)
	require.Equal(t, int32(2), inventories.Load())
	candidates, err := client.Discover(ctx, fixtureIssuer)
	require.NoError(t, err)
	require.Len(t, candidates, 1)
}

// Pause after typed role admission, before the generated method reaches the
// terminal connection. All requests and responses still cross the real wire.
type beforeDiscover struct {
	pb.CredentialPluginClient
	before func()
}

func (c beforeDiscover) Discover(
	ctx context.Context, r *pb.DiscoveryRequest, opts ...grpc.CallOption,
) (*pb.Candidates, error) {
	c.before()
	return c.CredentialPluginClient.Discover(ctx, r, opts...)
}

func TestInFlightHostFailureCannotBorrowLaterInventory(t *testing.T) {
	const slot = "later"
	failure := foreignStatus(t, FailureError{Kind: ErrCredentialRequired, Slot: slot})
	revised := testOpts(timeutil.NewFakeClock())
	revised.Issuers[0].Requires = []Slot{{Name: slot, Accepts: []string{TypeOpaque}}}
	inventory, err := authorInventory(revised)
	require.NoError(t, err)

	var useRevised atomic.Bool
	client := negotiationClient(t, func(
		ctx context.Context, in any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler,
	) (any, error) {
		switch info.FullMethod {
		case pb.CredentialPlugin_Declarations_FullMethodName:
			if useRevised.Load() {
				return inventory, nil
			}
		case pb.CredentialPlugin_Discover_FullMethodName:
			return nil, failure
		}
		return next(ctx, in)
	})
	ctx := t.Context()
	handshake(t, client)
	wire := client.rpc
	client.rpc = beforeDiscover{wire, func() {
		_, refuse := client.Negotiate(ctx, []protocol.Feature{"credential.future.v1"})
		require.Equal(t, codes.InvalidArgument, status.Code(refuse))
		useRevised.Store(true)
		handshake(t, client)
	}}
	_, err = client.Discover(ctx, fixtureIssuer)
	wantFailure{code: codes.Unauthenticated}.host(t, err)
	client.rpc = wire
	_, err = client.Discover(ctx, fixtureIssuer)
	wantFailure{code: codes.Unauthenticated, kind: ErrCredentialRequired, slot: slot}.host(t, err)
}
