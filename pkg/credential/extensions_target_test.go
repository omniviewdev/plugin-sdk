package credential //nolint:testpackage // Drives the private callback server with raw frames.

import (
	"context"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/protocol"
	"github.com/omniviewdev/plugin-sdk/pkg/utils/timeutil"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/credential"
)

// targetHost records the target of every Get and Watch it serves.
type targetHost struct{ targets chan []Claim }

func (h *targetHost) Get(_ context.Context, _ []byte, target []Claim) (Lease, error) {
	h.targets <- slices.Clone(target)
	return callbackTestLease(), nil
}

func (*targetHost) Invalidate(context.Context, []byte, []byte, uint64, RejectionReason) error {
	return classError(codes.Unimplemented)
}

func (h *targetHost) Watch(ctx context.Context, _ []byte, target []Claim) (Replacement, ReplacementStream, error) {
	h.targets <- slices.Clone(target)
	stream := callbackTestUpdates{
		recv:  func() (Replacement, error) { <-ctx.Done(); return Replacement{}, ctx.Err() },
		close: func() error { return nil },
	}
	return Replacement{Revision: 1, Status: StatusActive}, stream, nil
}

func (*targetHost) Prompt(context.Context, string, Prompt) (PromptDisposition, error) {
	return "", classError(codes.Unimplemented)
}

// targetHostRPC serves h as the callbacks of a bind which negotiated agreed.
func targetHostRPC(
	t *testing.T, h HostService, scope *callbackScopes, agreed []protocol.Feature, opts ...grpc.ServerOption,
) pb.CredentialHostClient {
	t.Helper()
	clock := timeutil.NewFakeClock()
	m, err := NewManager(fixtureOwner, testOpts(clock))
	require.NoError(t, err)
	transport := testTLS(t, clock)
	s := grpc.NewServer(append(opts, grpc.Creds(transport))...)
	registerHostServer(s, h, func(context.Context) bool { return true }, scope, m, clock, testCallbackGeneration(t),
		withAgreement(agreed))
	return pb.NewCredentialHostClient(connectFixture(t, s, transport, nil))
}

// A plugin which did not negotiate credential.target.v1 is refused a target before the host's
// service or its scope index sees the request, on both Get and Watch.
func TestHostServerAdmitsATargetOnlyWhenNegotiated(t *testing.T) {
	claims := []*pb.Claim{
		{Kind: ClaimOrigin, Value: "https://registry.example.test:443"},
		{Kind: ClaimOrigin, Value: "ssh://registry.example.test:22"},
	}
	for _, tc := range []struct {
		name    string
		agreed  []protocol.Feature
		refused bool
	}{
		{"no agreement", nil, true},
		{"roles only", testRoles(), true},
		{"other extensions", append(testRoles(), protocol.FeatureAudience, protocol.FeatureLeaseInputs), true},
		{"negotiated", append(testRoles(), protocol.FeatureTarget), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var scope callbackScopes
			plain, _ := callbackTestSource(t, &scope)
			host := &targetHost{targets: make(chan []Claim, 4)}
			client := targetHostRPC(t, host, &scope, tc.agreed)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			// A request without a target is what it always was.
			_, err := client.Get(ctx, plain)
			require.NoError(t, err)
			require.Nil(t, awaitValue(t, host.targets, "Get without a target"))

			withTarget := proto.CloneOf(plain)
			withTarget.Target = claims
			reply, err := client.Get(ctx, withTarget)
			stream, err2 := client.Watch(ctx, withTarget)
			require.NoError(t, err2)
			_, recvErr := stream.Recv()
			if tc.refused {
				require.Nil(t, reply)
				require.Equal(t, codes.InvalidArgument, status.Code(err))
				require.Equal(t, codes.InvalidArgument, status.Code(recvErr))
				require.Empty(t, host.targets, "the host's service saw a target nobody negotiated")
				return
			}
			require.NoError(t, err)
			require.NoError(t, recvErr)
			want := []Claim{
				{Kind: ClaimOrigin, Value: "https://registry.example.test:443"},
				{Kind: ClaimOrigin, Value: "ssh://registry.example.test:22"},
			}
			require.Equal(t, want, awaitValue(t, host.targets, "Get with a target"))
			require.Equal(t, want, awaitValue(t, host.targets, "Watch with a target"))
		})
	}
}

// An issuer input reports no target, whatever a plugin which negotiated the feature sends for it.
func TestHostServerKeepsTargetsOutOfIssuerInputs(t *testing.T) {
	var scope callbackScopes
	input := SourceRef{Slot: "upstream", Ref: []byte(canary)}
	issuer := &pb.Issuer{Requires: []*pb.Slot{{Name: input.Slot, Accepts: []string{TypeBearer}}}}
	done, err := scope.beginOperation(t.Context(), "attempt", issuer, []SourceRef{input}, true)
	require.NoError(t, err)
	defer done()
	host := &targetHost{targets: make(chan []Claim, 4)}
	client := targetHostRPC(t, host, &scope, append(testRoles(), protocol.FeatureTarget))

	request := &pb.SourceRequest{Version: contract.CredentialWire, SourceRef: input.Ref}
	_, err = client.Get(t.Context(), request)
	require.NoError(t, err)
	require.Nil(t, awaitValue(t, host.targets, "Get of an input without a target"))

	request.Target = []*pb.Claim{{Kind: ClaimOrigin, Value: "https://registry.example.test:443"}}
	reply, err := client.Get(t.Context(), request)
	require.Nil(t, reply)
	require.Equal(t, codes.InvalidArgument, status.Code(err))
	require.Empty(t, host.targets, "the host's service saw a target for an issuer input")
}

// The vocabulary of a target is closed once the feature is negotiated: the host refuses any other kind,
// and any spelling of an origin but the canonical one, before its service sees the request.
func TestHostServerAdmitsOnlyCanonicalOriginTargets(t *testing.T) {
	canonical := &pb.Claim{Kind: ClaimOrigin, Value: "https://registry.example.test:443"}
	for _, tc := range []struct {
		name   string
		target []*pb.Claim
	}{
		{"another kind", []*pb.Claim{{Kind: "host", Value: "registry.example.test"}}},
		{"another kind with an origin", []*pb.Claim{{Kind: "url", Value: canonical.Value}}},
		{"one of two is another kind", []*pb.Claim{canonical, {Kind: "port", Value: "443"}}},
		{"host in capitals", []*pb.Claim{{Kind: ClaimOrigin, Value: "https://Registry.example.test:443"}}},
		{"default port left out", []*pb.Claim{{Kind: ClaimOrigin, Value: "https://registry.example.test"}}},
		{"user information", []*pb.Claim{{Kind: ClaimOrigin, Value: "https://user:secret@registry.example.test:443"}}},
		{"path and query", []*pb.Claim{{Kind: ClaimOrigin, Value: "https://registry.example.test:443/v2/?token=secret"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var scope callbackScopes
			request, _ := callbackTestSource(t, &scope)
			host := &targetHost{targets: make(chan []Claim, 4)}
			client := targetHostRPC(t, host, &scope, append(testRoles(), protocol.FeatureTarget))
			request.Target = tc.target

			reply, err := client.Get(t.Context(), request)
			require.Nil(t, reply)
			require.Equal(t, codes.InvalidArgument, status.Code(err))
			stream, err := client.Watch(t.Context(), request)
			require.NoError(t, err)
			_, err = stream.Recv()
			require.Equal(t, codes.InvalidArgument, status.Code(err))
			require.Empty(t, host.targets, "the host's service saw a target it does not admit")
		})
	}
}

// The host's own middleware runs after the request was decoded and checked, and may change it. What reaches
// the host's service is held to the same rule, so the guarantee HostService documents holds whoever wrote the
// request: a target which was not negotiated, or is not a canonical origin, never reaches it.
func TestHostServerRechecksTheTargetAfterMiddleware(t *testing.T) {
	add := func(claim *pb.Claim) grpc.ServerOption {
		return grpc.ChainUnaryInterceptor(func(
			ctx context.Context, req any, _ *grpc.UnaryServerInfo, next grpc.UnaryHandler,
		) (any, error) {
			if r, ok := req.(*pb.SourceRequest); ok {
				r.Target = append(r.Target, claim)
			}
			return next(ctx, req)
		})
	}
	canonical := &pb.Claim{Kind: ClaimOrigin, Value: "https://registry.example.test:443"}
	for _, tc := range []struct {
		name    string
		agreed  []protocol.Feature
		claim   *pb.Claim
		allowed bool
	}{
		{"a canonical origin it negotiated", append(testRoles(), protocol.FeatureTarget), canonical, true},
		{"another kind", append(testRoles(), protocol.FeatureTarget),
			&pb.Claim{Kind: "host", Value: "registry.example.test"}, false},
		{"an origin which is not canonical", append(testRoles(), protocol.FeatureTarget),
			&pb.Claim{Kind: ClaimOrigin, Value: "https://Registry.example.test:443"}, false},
		{"a canonical origin nobody negotiated", testRoles(), canonical, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var scope callbackScopes
			request, _ := callbackTestSource(t, &scope) // The frame the client sends carries no target.
			host := &targetHost{targets: make(chan []Claim, 4)}
			client := targetHostRPC(t, host, &scope, tc.agreed, add(tc.claim))

			reply, err := client.Get(t.Context(), request)
			if tc.allowed {
				require.NoError(t, err)
				require.Equal(t, []Claim{{Kind: tc.claim.GetKind(), Value: tc.claim.GetValue()}},
					awaitValue(t, host.targets, "Get with a target"))
				return
			}
			require.Nil(t, reply)
			require.Equal(t, codes.InvalidArgument, status.Code(err))
			require.Empty(t, host.targets, "the host's service saw a target nobody admitted")
		})
	}
}
