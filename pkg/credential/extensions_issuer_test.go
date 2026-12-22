package credential //nolint:testpackage // Drives the private transport against independent wire peers.

import (
	"bytes"
	"context"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	cw "github.com/omniviewdev/plugin-sdk/internal/credentialwire"
	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/protocol"
	"github.com/omniviewdev/plugin-sdk/pkg/utils/timeutil"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/credential"
)

// requestTap records the requests which reach the plugin's server, as it decoded them. A frame the
// plugin refused at admission is never recorded; one it refused later, in native code, is.
type requestTap struct {
	mu       sync.Mutex
	requests map[string][]proto.Message
}

func (r *requestTap) intercept(
	ctx context.Context, in any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler,
) (any, error) {
	if m, ok := in.(proto.Message); ok {
		r.mu.Lock()
		if r.requests == nil {
			r.requests = make(map[string][]proto.Message)
		}
		r.requests[info.FullMethod] = append(r.requests[info.FullMethod], proto.Clone(m))
		r.mu.Unlock()
	}
	return next(ctx, in)
}

func (r *requestTap) seen(method string) []proto.Message {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.requests[method])
}

// boundExtended binds a plugin to a host which offers offer and serves host's callbacks.
func boundExtended(t *testing.T, clock timeutil.Clock, opts PluginOpts, offer []protocol.Feature,
	cfg fixtureConfig, host HostService, tweaks ...func(*Manager),
) (*brokerFixture, []protocol.Feature) {
	t.Helper()
	return boundBroker(t, clock, opts, offer, brokerConfig{fixtureConfig: cfg}, host, tweaks...)
}

// boundBroker is boundExtended with the whole broker configuration, so a test can observe the host's own
// connection. A tweak changes the plugin's manager after it was built and before anything is negotiated.
func boundBroker(t *testing.T, clock timeutil.Clock, opts PluginOpts, offer []protocol.Feature,
	cfg brokerConfig, host HostService, tweaks ...func(*Manager),
) (*brokerFixture, []protocol.Feature) {
	t.Helper()
	f := configuredBrokerFixture(t, clock, opts, cfg)
	for _, tweak := range tweaks {
		tweak(f.manager)
	}
	agreed, err := f.client.Negotiate(t.Context(), offer)
	require.NoError(t, err)
	_, err = f.client.Declarations(t.Context(), fixtureOwner)
	require.NoError(t, err)
	stop, err := f.client.ServeCredentials(t.Context(), host)
	require.NoError(t, err)
	t.Cleanup(stop)
	return f, agreed
}

// rawIssue is the frame the host client builds, for a sender which does not use the client.
func rawIssue(r IssueRequest) *pb.IssueRequest {
	return &pb.IssueRequest{Version: contract.CredentialWire, IssuerId: r.IssuerID, CandidateKey: r.CandidateKey,
		OperationId: r.OperationID, Target: convertList(r.Target, toClaim), Silent: r.Silent, MaxTtl: duration(r.MaxTTL)}
}

func parameterOpts(clock timeutil.Clock, seen chan<- map[string]string) PluginOpts {
	opts := testOpts(clock)
	issuer := &opts.Issuers[0]
	issuer.Parameters = []Field{{Name: "role", Required: true}, {Name: "namespace"}}
	issuer.Issue = func(_ context.Context, r IssueRequest) (IssueResult, error) {
		seen <- maps.Clone(r.Parameters)
		return handled(Issued(testMaterial(), Until(clock.Now().Add(time.Minute)))), nil
	}
	return opts
}

func TestIssuerParametersAreValidatedOnBothSides(t *testing.T) {
	clock := timeutil.NewFakeClock()
	seen := make(chan map[string]string, 8)
	tap := &requestTap{}
	f, agreed := boundExtended(t, clock, parameterOpts(clock, seen), currentOffer(),
		fixtureConfig{interceptor: tap.intercept}, rejectCallbacks{})
	require.Contains(t, agreed, protocol.FeatureParameters)
	ctx := t.Context()
	method := pb.CredentialPlugin_Issue_FullMethodName

	good := testIssue()
	good.Parameters = map[string]string{"role": "reader", "namespace": "team-a"}
	out, err := f.client.Issue(ctx, good)
	require.NoError(t, err)
	require.IsType(t, IssuedLease{}, out)
	require.Equal(t, good.Parameters, awaitValue(t, seen, "issuer parameters"))
	require.Len(t, tap.seen(method), 1)

	// The SDK cannot tell a secret from other text, so a value which merely looks like one is
	// accepted: parameters are not secret by contract, and only their grammar is enforced.
	lookalike := testIssue()
	lookalike.Parameters = map[string]string{"role": "AKIAIOSFODNN7EXAMPLE"}
	_, err = f.client.Issue(ctx, lookalike)
	require.NoError(t, err)
	require.Equal(t, lookalike.Parameters, awaitValue(t, seen, "issuer parameters"))
	require.Len(t, tap.seen(method), 2)

	for _, tc := range []struct {
		name   string
		values map[string]string
	}{
		{"missing required", map[string]string{"namespace": "team-a"}},
		{"no values", nil},
		{"unknown name", map[string]string{"role": "reader", "bogus": "x"}},
		{"empty value", map[string]string{"role": ""}},
		{"over the limit", map[string]string{"role": strings.Repeat("a", cw.MaxParameterBytes+1)}},
		{"more than one line", map[string]string{"role": "a\nb"}},
		{"control character", map[string]string{"role": "a\x00b"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := len(tap.seen(method))
			r := testIssue()
			r.Parameters = tc.values
			_, err := f.client.Issue(ctx, r)
			require.Equal(t, codes.InvalidArgument, status.Code(err))
			require.Len(t, tap.seen(method), before, "the host sent a frame the plugin would refuse")

			// A sender which skips the client is refused by the plugin, before the issuer runs.
			raw := rawIssue(r)
			raw.Parameters = parameterFrame(tc.values)
			_, err = f.wire.Issue(ctx, raw)
			require.Equal(t, codes.InvalidArgument, status.Code(err))
			require.Empty(t, seen)
		})
	}
}

// Neither an old host nor an old plugin is sent a parameter, and a plugin which did not negotiate the
// field refuses it from a sender that ignores the agreement, before native code runs.
func TestParametersNeverReachAPeerWithoutTheFeature(t *testing.T) {
	for _, tc := range []struct {
		name      string
		offer     []protocol.Feature
		oldPlugin bool
	}{
		{"old host", testRoles(), false},
		{"old plugin", currentOffer(), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clock := timeutil.NewFakeClock()
			opts := testOpts(clock)
			tap := &requestTap{}
			cfg := fixtureConfig{interceptor: tap.intercept}
			if tc.oldPlugin {
				peer := uncheckedPeer(t, clock, opts)
				peer.manager.extensions = nil // This plugin never heard of the extensions.
				cfg.foreign = peer
			}
			f, agreed := boundExtended(t, clock, opts, tc.offer, cfg, rejectCallbacks{})
			require.NotContains(t, agreed, protocol.FeatureParameters)
			ctx := t.Context()
			method := pb.CredentialPlugin_Issue_FullMethodName

			r := testIssue()
			r.Parameters = map[string]string{"role": "reader"} // The issuer declares none.
			_, err := f.client.Issue(ctx, r)
			require.Equal(t, codes.InvalidArgument, status.Code(err))
			require.Empty(t, tap.seen(method))

			_, err = f.client.Issue(ctx, testIssue())
			require.NoError(t, err)
			frames := tap.seen(method)
			require.Len(t, frames, 1)
			require.Nil(t, frames[0].(*pb.IssueRequest).GetParameters(), "the request carried a field nobody negotiated")

			raw := rawIssue(testIssue())
			raw.Parameters = parameterFrame(map[string]string{"role": "reader"})
			_, err = f.wire.Issue(ctx, raw)
			require.Equal(t, codes.InvalidArgument, status.Code(err))
		})
	}
}

func TestAudienceCrossesOnlyWhenNegotiated(t *testing.T) {
	audience := []Claim{originClaim(t, "https://registry.example.test")}
	for _, tc := range []struct {
		name  string
		offer []protocol.Feature
		want  []Claim
	}{
		{"old host", testRoles(), nil},
		{"current host", currentOffer(), audience},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clock := timeutil.NewFakeClock()
			opts := testOpts(clock)
			issuer := &opts.Issuers[0]
			issue, renew := issuer.Issue, issuer.Renew
			stamp := func(out IssueResult, err error) (IssueResult, error) {
				if lease, ok := out.(IssuedLease); ok && err == nil {
					lease.Target = audience
					return lease, nil
				}
				return out, err
			}
			issuer.Issue = func(ctx context.Context, r IssueRequest) (IssueResult, error) { return stamp(issue(ctx, r)) }
			issuer.Renew = func(ctx context.Context, r LeaseOperation) (IssueResult, error) { return stamp(renew(ctx, r)) }
			f, agreed := boundExtended(t, clock, opts, tc.offer, fixtureConfig{}, rejectCallbacks{})
			require.Equal(t, tc.want != nil, slices.Contains(agreed, protocol.FeatureAudience))
			ctx := t.Context()

			issued, err := f.client.Issue(ctx, testIssue())
			require.NoError(t, err)
			require.Equal(t, tc.want, issued.(IssuedLease).Target)
			renewed, err := f.client.Renew(ctx, testOperation())
			require.NoError(t, err)
			require.Equal(t, tc.want, renewed.(IssuedLease).Target)

			// The frames themselves, as another implementation of the host would read them.
			reply, err := f.wire.Issue(ctx, rawIssue(testIssue()))
			require.NoError(t, err)
			require.Equal(t, tc.want, convertList(reply.GetIssued().GetTarget(), fromClaim))
			renew2, err := f.wire.Renew(ctx, toOperation(testOperation()))
			require.NoError(t, err)
			require.Equal(t, tc.want, convertList(renew2.GetIssued().GetTarget(), fromClaim))
		})
	}
}

// A plugin which states an audience the host did not negotiate is refused, not trusted to be harmless.
func TestHostRefusesAnAudienceItDidNotNegotiate(t *testing.T) {
	for _, tc := range []struct {
		name  string
		offer []protocol.Feature
		code  codes.Code
	}{
		{"old host", testRoles(), codes.DataLoss},
		{"current host", currentOffer(), codes.OK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clock := timeutil.NewFakeClock()
			opts := testOpts(clock)
			peer := uncheckedPeer(t, clock, opts)
			intercept := func(
				ctx context.Context, in any, _ *grpc.UnaryServerInfo, next grpc.UnaryHandler,
			) (any, error) {
				out, err := next(ctx, in)
				if reply, ok := out.(*pb.IssueResult); ok && err == nil && reply.GetIssued() != nil {
					reply.GetIssued().Target = []*pb.Claim{{Kind: ClaimOrigin, Value: "https://registry.example.test:443"}}
				}
				return out, err
			}
			f, _ := boundExtended(t, clock, opts, tc.offer, fixtureConfig{foreign: peer, interceptor: intercept},
				rejectCallbacks{})
			out, err := f.client.Issue(t.Context(), testIssue())
			require.Equal(t, tc.code, status.Code(err))
			if err == nil {
				require.Equal(t, []Claim{{Kind: ClaimOrigin, Value: "https://registry.example.test:443"}}, out.(IssuedLease).Target)
			}
		})
	}
}

func TestRevokeAndObserveTakeInputsOnlyByAgreement(t *testing.T) {
	for _, tc := range []struct {
		name    string
		offer   []protocol.Feature
		current bool
	}{
		{"old host", testRoles(), false},
		{"current host", currentOffer(), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clock := timeutil.NewFakeClock()
			opts := testOpts(clock)
			opts.Issuers[0].Requires = []Slot{{Name: "cloud", Accepts: []string{TypeBearer}}}
			fetched := make(chan bool, 8)
			ask := func(ctx context.Context, op LeaseOperation) (Observation, error) {
				lease, err := op.Input(ctx, "cloud")
				fetched <- err == nil && bytes.Equal(lease.Material["token"], []byte(canary))
				lease.Wipe()
				return Observation{Outcome: ObservationRevoked, ObservedAt: clock.Now()}, nil
			}
			opts.Issuers[0].Revoke, opts.Issuers[0].Observe = ask, ask
			host := &callbackTestHost{get: func(context.Context, []byte) (Lease, error) { return issuerParentLease(2), nil }}
			tap := &requestTap{}
			f, agreed := boundExtended(t, clock, opts, tc.offer, fixtureConfig{interceptor: tap.intercept}, host)
			require.Equal(t, tc.current, slices.Contains(agreed, protocol.FeatureLeaseInputs))
			ctx := t.Context()

			withInput := testRevocation(agreed)
			withInput.Inputs = []SourceRef{{Slot: "cloud", Ref: []byte("input-reference")}}
			for _, call := range []struct {
				name   string
				method string
				client func(context.Context, LeaseOperation) (Observation, error)
				raw    func(context.Context, *pb.LeaseOperation, ...grpc.CallOption) (*pb.Observation, error)
			}{
				{"revoke", pb.CredentialPlugin_Revoke_FullMethodName, f.client.Revoke, f.wire.Revoke},
				{"observe", pb.CredentialPlugin_Observe_FullMethodName, f.client.Observe, f.wire.Observe},
			} {
				t.Run(call.name, func(t *testing.T) {
					// Without inputs the call is what it always was.
					before := len(tap.seen(call.method))
					out, err := call.client(ctx, testRevocation(agreed))
					require.NoError(t, err)
					require.Equal(t, ObservationRevoked, out.Outcome)
					require.False(t, awaitValue(t, fetched, "issuer run"), "an input came from nowhere")
					frames := tap.seen(call.method)
					require.Len(t, frames, before+1)
					require.Empty(t, frames[before].(*pb.LeaseOperation).GetInputs())

					raw := toOperation(withInput)
					raw.Inputs = sourceFrames(withInput.Inputs)
					if !tc.current {
						// A host which did not negotiate it sends nothing, and the plugin refuses a sender which does.
						_, err = call.client(ctx, withInput)
						require.Equal(t, codes.InvalidArgument, status.Code(err))
						_, err = call.raw(ctx, raw)
						require.Equal(t, codes.InvalidArgument, status.Code(err))
						require.Len(t, tap.seen(call.method), before+1)
						require.Empty(t, fetched)
						return
					}
					out, err = call.client(ctx, withInput)
					require.NoError(t, err)
					require.Equal(t, ObservationRevoked, out.Outcome)
					require.True(t, awaitValue(t, fetched, "issuer run"), "the issuer could not fetch its input")

					// Neither can prompt: an answer, or an input the issuer does not declare, is refused on both sides.
					answered := withInput
					answered.ProtectedPromptAnswer = []byte("answer")
					_, err = call.client(ctx, answered)
					require.Equal(t, codes.InvalidArgument, status.Code(err))
					rawAnswer := toOperation(answered)
					rawAnswer.Inputs, rawAnswer.ProtectedPromptAnswer = raw.GetInputs(), answered.ProtectedPromptAnswer
					_, err = call.raw(ctx, rawAnswer)
					require.Equal(t, codes.InvalidArgument, status.Code(err))
					undeclared := testRevocation(agreed)
					undeclared.Inputs = []SourceRef{{Slot: "other", Ref: []byte("input-reference")}}
					_, err = call.client(ctx, undeclared)
					require.Equal(t, codes.InvalidArgument, status.Code(err))
					rawUndeclared := toOperation(undeclared)
					rawUndeclared.Inputs = sourceFrames(undeclared.Inputs)
					_, err = call.raw(ctx, rawUndeclared)
					require.Equal(t, codes.InvalidArgument, status.Code(err))
					require.Empty(t, fetched, "a refused call reached the issuer")
				})
			}
		})
	}
}

func TestImportedAWSDraftNeedsItsFeature(t *testing.T) {
	secret := Material{"access_key_id": []byte("AKIAEXAMPLE"), "secret_access_key": []byte("example-secret")}
	for _, tc := range []struct {
		name  string
		offer []protocol.Feature
		code  codes.Code
	}{
		{"old host", testRoles(), codes.Internal}, // The plugin will not hand over a type the host cannot read.
		{"current host", currentOffer(), codes.OK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clock := timeutil.NewFakeClock()
			opts := testOpts(clock)
			opts.Types[0].Import = func(context.Context, ImportRequest) (ImportResult, error) {
				return ImportResult{Credentials: []CredentialDraft{{Key: "draft", Material: secret,
					Metadata: Metadata{Type: TypeAWSCredentials, IdentityLabel: "robot"}}}}, nil
			}
			f, _ := boundExtended(t, clock, opts, tc.offer, fixtureConfig{}, rejectCallbacks{})
			result, err := f.client.Import(t.Context(), ImportRequest{Type: fixtureType, Document: []byte(canary)})
			require.Equal(t, tc.code, status.Code(err))
			if err == nil {
				require.Equal(t, TypeAWSCredentials, result.Credentials[0].Metadata.Type)
				require.Equal(t, secret, result.Credentials[0].Material)
			}
		})
	}
}

// A plugin which skips its own check is stopped by the host: it never hands a draft of a type this
// host did not negotiate to a caller.
func TestHostRefusesAnAWSDraftItDidNotNegotiate(t *testing.T) {
	for _, tc := range []struct {
		name  string
		offer []protocol.Feature
		code  codes.Code
	}{
		{"old host", testRoles(), codes.DataLoss},
		{"current host", currentOffer(), codes.OK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clock := timeutil.NewFakeClock()
			opts := testOpts(clock)
			peer := uncheckedPeer(t, clock, opts)
			draft := &pb.ImportDrafts{Version: contract.CredentialWire, Credentials: []*pb.CredentialDraft{{
				LocalKey: "draft", Metadata: &pb.Metadata{TypeId: TypeAWSCredentials, IdentityLabel: "robot"},
				Material: &pb.Material{Fields: map[string][]byte{
					"access_key_id": []byte("AKIAEXAMPLE"), "secret_access_key": []byte("example-secret"),
				}},
			}}}
			intercept := func(
				ctx context.Context, in any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler,
			) (any, error) {
				if info.FullMethod == pb.CredentialPlugin_Import_FullMethodName {
					return proto.CloneOf(draft), nil
				}
				return next(ctx, in)
			}
			f, _ := boundExtended(t, clock, opts, tc.offer, fixtureConfig{foreign: peer, interceptor: intercept},
				rejectCallbacks{})
			_, err := f.client.Import(t.Context(), ImportRequest{Type: fixtureType, Document: []byte(canary)})
			require.Equal(t, tc.code, status.Code(err))
		})
	}
}

// A plugin's own middleware can answer without, or after, the native handler. What it answers is held
// to the agreement too: the plugin never sends a host a field or a type that host did not negotiate.
func TestPluginRefusesAnInterceptedReplyBeyondTheAgreement(t *testing.T) {
	audience := []*pb.Claim{{Kind: ClaimOrigin, Value: "https://registry.example.test:443"}}
	draft := &pb.ImportDrafts{Version: contract.CredentialWire, Credentials: []*pb.CredentialDraft{{
		LocalKey: "draft", Metadata: &pb.Metadata{TypeId: TypeAWSCredentials, IdentityLabel: "robot"},
		Material: &pb.Material{Fields: map[string][]byte{
			"access_key_id": []byte("AKIAEXAMPLE"), "secret_access_key": []byte("example-secret"),
		}},
	}}}
	for _, tc := range []struct {
		name  string
		offer []protocol.Feature
		code  codes.Code
	}{
		{"old host", testRoles(), codes.DataLoss},
		{"current host", currentOffer(), codes.OK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clock := timeutil.NewFakeClock()
			intercept := func(
				ctx context.Context, in any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler,
			) (any, error) {
				switch info.FullMethod {
				case pb.CredentialPlugin_Issue_FullMethodName:
					out, err := next(ctx, in)
					if reply, ok := out.(*pb.IssueResult); ok && err == nil && reply.GetIssued() != nil {
						reply.GetIssued().Target = audience // After the native handler left it out.
					}
					return out, err
				case pb.CredentialPlugin_Import_FullMethodName:
					return proto.CloneOf(draft), nil // Instead of the native handler.
				}
				return next(ctx, in)
			}
			f, _ := boundExtended(t, clock, testOpts(clock), tc.offer, fixtureConfig{interceptor: intercept},
				rejectCallbacks{})
			ctx := t.Context()

			issued, err := f.wire.Issue(ctx, rawIssue(testIssue()))
			require.Equal(t, tc.code, status.Code(err))
			imported, err := f.wire.Import(ctx, &pb.ImportRequest{Version: contract.CredentialWire, TypeId: fixtureType,
				Document: []byte(canary)})
			require.Equal(t, tc.code, status.Code(err))
			if tc.code == codes.OK {
				require.Len(t, issued.GetIssued().GetTarget(), 1)
				require.Len(t, imported.GetCredentials(), 1)
			}
		})
	}
}
