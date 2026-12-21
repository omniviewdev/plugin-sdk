package credential //nolint:testpackage // Drives the private transport against independent wire peers.

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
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

// Each test here pins one refusal which nothing else would notice losing: it sends raw frames, as a
// peer which ignores its agreement would, and shows both the class and that author code never ran.
//
// A host which did not negotiate a feature cannot pin the declarations that need it, so cannot bind. The
// plugin's own gates are therefore met by a host which believes the feature was agreed (or never asks)
// while the plugin did not: forgetting makes the plugin agree to less than its reply says.

// forgetting is a plugin-side interceptor: it removes the features from the offer before the plugin sees it
// and names them in its reply, so the host believes them negotiated and the plugin does not.
func forgetting(features ...protocol.Feature) grpc.UnaryServerInterceptor {
	names := offered(features)
	return func(ctx context.Context, in any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
		offer, ok := in.(*pb.Features)
		if info.FullMethod != pb.CredentialPlugin_Negotiate_FullMethodName || !ok {
			return next(ctx, in)
		}
		offer.Features = slices.DeleteFunc(slices.Clone(offer.Features), func(name string) bool {
			return slices.Contains(names, name)
		})
		out, err := next(ctx, in)
		if reply, isReply := out.(*pb.Features); isReply && err == nil {
			reply.Features = append(reply.Features, names...)
		}
		return out, err
	}
}

// A plugin which did not negotiate credential.parameters.v1 refuses the field itself, whatever it
// holds: an empty message, and values the issuer would accept. Native validation checks the declaration,
// not the agreement, so only this gate stops them.
func TestPluginRefusesParametersNobodyNegotiated(t *testing.T) {
	for _, tc := range []struct {
		name       string
		declared   []Field
		parameters *pb.Material
	}{
		{"an empty message for an issuer which declares none", nil, &pb.Material{}},
		{"valid values", []Field{{Name: "role", Required: true}},
			&pb.Material{Fields: map[string][]byte{"role": []byte("reader")}}},
		{"an empty message for optional parameters", []Field{{Name: "role"}}, &pb.Material{}},
	} {
		for _, negotiated := range []bool{false, true} {
			name, cfg, tweaks := tc.name+", negotiated", fixtureConfig{}, []func(*Manager){}
			if !negotiated {
				// The plugin declares parameters, which it would not describe to a host which did not negotiate them.
				name, cfg, tweaks = tc.name+", not negotiated",
					fixtureConfig{interceptor: forgetting(protocol.FeatureParameters)},
					[]func(*Manager){func(m *Manager) { m.needs = nil }}
			}
			t.Run(name, func(t *testing.T) {
				clock := timeutil.NewFakeClock()
				var ran atomic.Int32
				opts := testOpts(clock)
				opts.Issuers[0].Parameters = tc.declared
				opts.Issuers[0].Issue = func(context.Context, IssueRequest) (IssueResult, error) {
					ran.Add(1)
					return handled(Issued(testMaterial(), Until(clock.Now().Add(time.Minute)))), nil
				}
				f, agreed := boundExtended(t, clock, opts, currentOffer(), cfg, rejectCallbacks{}, tweaks...)
				require.Contains(t, agreed, protocol.FeatureParameters, "what the host believes")

				raw := rawIssue(testIssue())
				raw.Parameters = tc.parameters
				_, err := f.wire.Issue(t.Context(), raw)
				if negotiated {
					require.NoError(t, err)
					require.Equal(t, int32(1), ran.Load())
					return
				}
				require.Equal(t, codes.InvalidArgument, status.Code(err))
				require.Zero(t, ran.Load(), "author code ran for a field nobody negotiated")
			})
		}
	}
}

func awsIssuerOpts(clock timeutil.Clock, ran *atomic.Int32) PluginOpts {
	meta := func(typeID string) Metadata { return Metadata{Type: typeID, IdentityLabel: "cloud"} }
	aws := func() IssueResult {
		ran.Add(1)
		keys := AWSCredentials([]byte("AKIAEXAMPLE"), []byte("example-secret"), nil)
		return handled(Issued(keys, Until(clock.Now().Add(time.Minute))))
	}
	observe := func(context.Context, LeaseOperation) (Observation, error) {
		ran.Add(1)
		return Observation{Outcome: ObservationRevoked, ObservedAt: clock.Now()}, nil
	}
	return PluginOpts{Issuers: []Issuer{
		{
			ID: "produces", Produces: TypeAWSCredentials, Revocation: Verified,
			Discover: func(context.Context) ([]Candidate, error) {
				ran.Add(1)
				return []Candidate{{Key: "candidate", Metadata: meta(TypeAWSCredentials)}}, nil
			},
			Issue:  func(context.Context, IssueRequest) (IssueResult, error) { return aws(), nil },
			Renew:  func(context.Context, LeaseOperation) (IssueResult, error) { return aws(), nil },
			Revoke: observe, Observe: observe,
		},
		{
			ID: "consumes", Produces: TypeBearer, Revocation: TTLBound,
			Requires: []Slot{{Name: "cloud", Accepts: []string{TypeAWSCredentials}}},
			Discover: func(context.Context) ([]Candidate, error) {
				ran.Add(1)
				return []Candidate{{Key: "candidate", Metadata: meta(TypeBearer)}}, nil
			},
			Issue: func(context.Context, IssueRequest) (IssueResult, error) {
				ran.Add(1)
				return Issued(Bearer([]byte(canary)), Until(clock.Now().Add(time.Minute))), nil
			},
		},
	}}
}

// An issuer whose output or input is the AWS type is not served to a peer which did not negotiate the
// type, by any operation: that peer could not read the type ID in what the plugin sends.
func TestPluginServesAnAWSIssuerOnlyAfterTheAgreement(t *testing.T) {
	for _, negotiated := range []bool{false, true} {
		name, cfg, tweaks := "negotiated", fixtureConfig{}, []func(*Manager){}
		if !negotiated {
			name, cfg, tweaks = "not negotiated", fixtureConfig{interceptor: forgetting(protocol.FeatureAWSCredentials)},
				[]func(*Manager){func(m *Manager) { m.needs = nil }}
		}
		t.Run(name, func(t *testing.T) {
			clock := timeutil.NewFakeClock()
			var ran atomic.Int32
			f, agreed := boundExtended(t, clock, awsIssuerOpts(clock, &ran), currentOffer(), cfg, rejectCallbacks{},
				tweaks...)
			require.Contains(t, agreed, protocol.FeatureAWSCredentials, "what the host believes")
			ctx := t.Context()
			op := toOperation(LeaseOperation{IssuerID: "produces", OperationID: "attempt", LeaseHandle: []byte("lease"),
				Revision: 1, Silent: true, MaxTTL: time.Hour})
			// Revoke and Observe name the lease by its revocation handle, as the host negotiated one.
			named := toOperation(LeaseOperation{IssuerID: "produces", OperationID: "attempt", LeaseHandle: []byte("lease"),
				Revision: 1, Silent: true, MaxTTL: time.Hour, RevocationHandle: []byte(handleCanary)})
			issue := func(issuer string) *pb.IssueRequest {
				return rawIssue(IssueRequest{IssuerID: issuer, CandidateKey: "candidate", OperationID: "attempt",
					Silent: true, MaxTTL: time.Hour})
			}
			for _, call := range []struct {
				name string
				do   func() error
			}{
				{"discover what produces it", func() error {
					_, err := f.wire.Discover(ctx, &pb.DiscoveryRequest{Version: contract.CredentialWire, IssuerId: "produces"})
					return err
				}},
				{"discover what requires it", func() error {
					_, err := f.wire.Discover(ctx, &pb.DiscoveryRequest{Version: contract.CredentialWire, IssuerId: "consumes"})
					return err
				}},
				{"issue what produces it", func() error { _, err := f.wire.Issue(ctx, issue("produces")); return err }},
				{"issue what requires it", func() error { _, err := f.wire.Issue(ctx, issue("consumes")); return err }},
				{"renew", func() error { _, err := f.wire.Renew(ctx, op); return err }},
				{"revoke", func() error { _, err := f.wire.Revoke(ctx, named); return err }},
				{"observe", func() error { _, err := f.wire.Observe(ctx, named); return err }},
			} {
				before := ran.Load()
				err := call.do()
				if negotiated {
					require.NoError(t, err, call.name)
					require.Equal(t, before+1, ran.Load(), call.name)
					continue
				}
				require.Equal(t, codes.FailedPrecondition, status.Code(err), call.name)
				require.Equal(t, before, ran.Load(), call.name+": author code ran for a type nobody negotiated")
			}
		})
	}
}

// A plugin's own middleware can answer an Issue without the native handler, which is where the values of
// the parameters are checked. The reply is then held to the same declaration: an issuance for values the
// issuer never admitted is not delivered.
func TestPluginRefusesAnInterceptedIssueWithBadParameters(t *testing.T) {
	clock := timeutil.NewFakeClock()
	var ran atomic.Int32
	opts := testOpts(clock)
	opts.Issuers[0].Parameters = []Field{{Name: "role", Required: true}}
	opts.Issuers[0].Issue = func(context.Context, IssueRequest) (IssueResult, error) {
		ran.Add(1)
		return handled(Issued(testMaterial(), Until(clock.Now().Add(time.Minute)))), nil
	}
	intercept := func(ctx context.Context, in any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
		if info.FullMethod == pb.CredentialPlugin_Issue_FullMethodName {
			return resultFrame(handled(Issued(testMaterial(), Until(clock.Now().Add(time.Minute))))), nil // Not the issuer.
		}
		return next(ctx, in)
	}
	f, agreed := boundExtended(t, clock, opts, currentOffer(), fixtureConfig{interceptor: intercept}, rejectCallbacks{})
	require.Contains(t, agreed, protocol.FeatureParameters)

	for _, tc := range []struct {
		name   string
		values map[string]string
		code   codes.Code
	}{
		{"valid values", map[string]string{"role": "reader"}, codes.OK},
		{"an undeclared name", map[string]string{"role": "reader", "bogus": "x"}, codes.DataLoss},
		{"a missing required name", nil, codes.DataLoss},
		{"an empty value", map[string]string{"role": ""}, codes.DataLoss},
		{"more than one line", map[string]string{"role": "a\nb"}, codes.DataLoss},
		{"over the limit", map[string]string{"role": strings.Repeat("a", cw.MaxParameterBytes+1)}, codes.DataLoss},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := rawIssue(testIssue())
			raw.Parameters = parameterFrame(tc.values)
			_, err := f.wire.Issue(t.Context(), raw)
			require.Equal(t, tc.code, status.Code(err))
			require.Zero(t, ran.Load(), "the issuer ran for a reply its middleware gave")
		})
	}
}

// clientTap records the frames the host's own connection sends, before the plugin can refuse any of them.
type clientTap struct {
	mu     sync.Mutex
	frames map[string][]proto.Message
}

func (c *clientTap) intercept(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn,
	invoker grpc.UnaryInvoker, opts ...grpc.CallOption,
) error {
	if m, ok := req.(proto.Message); ok {
		c.mu.Lock()
		if c.frames == nil {
			c.frames = make(map[string][]proto.Message)
		}
		c.frames[method] = append(c.frames[method], proto.Clone(m))
		c.mu.Unlock()
	}
	return invoker(ctx, method, req, reply, cc, opts...)
}

func (c *clientTap) options(host *Plugin) []grpc.DialOption {
	return []grpc.DialOption{host.GRPCDialOption(), grpc.WithChainUnaryInterceptor(c.intercept)}
}

func (c *clientTap) sent(method string) []proto.Message {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.frames[method])
}

// A host sends no inputs with a Revoke or an Observe to a plugin it did not agree with: the tap is on
// the host's own connection, so it sees what was sent and not only what the plugin accepted.
func TestHostSendsNoLeaseInputsWithoutTheAgreement(t *testing.T) {
	for _, tc := range []struct {
		name      string
		offer     []protocol.Feature
		oldPlugin bool
		agreed    bool
	}{
		{"old host", testRoles(), false, false},
		{"old plugin", currentOffer(), true, false},
		{"both current", currentOffer(), false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clock := timeutil.NewFakeClock()
			opts := testOpts(clock)
			opts.Issuers[0].Requires = []Slot{{Name: "cloud", Accepts: []string{TypeBearer}}}
			tap := &clientTap{}
			bc := brokerConfig{dialOptions: tap.options}
			if tc.oldPlugin {
				peer := uncheckedPeer(t, clock, opts)
				peer.manager.extensions = nil // This plugin never heard of the extensions.
				bc.foreign = peer
			}
			f, agreed := boundBroker(t, clock, opts, tc.offer, bc, rejectCallbacks{})
			require.Equal(t, tc.agreed, slices.Contains(agreed, protocol.FeatureLeaseInputs))

			withInput := testRevocation(agreed)
			withInput.Inputs = []SourceRef{{Slot: "cloud", Ref: []byte("input-reference")}}
			for _, call := range []struct {
				name, method string
				do           func(context.Context, LeaseOperation) (Observation, error)
			}{
				{"revoke", pb.CredentialPlugin_Revoke_FullMethodName, f.client.Revoke},
				{"observe", pb.CredentialPlugin_Observe_FullMethodName, f.client.Observe},
			} {
				_, err := call.do(t.Context(), withInput)
				frames := tap.sent(call.method)
				if tc.agreed {
					require.NoError(t, err, call.name)
					require.Len(t, frames, 1, call.name)
					require.Len(t, frames[0].(*pb.LeaseOperation).GetInputs(), 1, call.name)
					continue
				}
				require.Equal(t, codes.InvalidArgument, status.Code(err), call.name)
				require.Empty(t, frames, call.name+": the host sent inputs to a peer which did not agree")
			}
		})
	}
}

// An audience is dropped toward a host which did not negotiate one, whatever it holds, and the issuance
// proceeds. Toward a host which did, an audience the peers do not admit fails the issuance with the DataLoss
// class, never the Internal class of a frame nobody could build.
func TestAudienceThePeersDoNotAdmit(t *testing.T) {
	many := make([]Claim, cw.MaxClaims+1)
	for i := range many {
		many[i] = originClaim(t, "https://host"+strconv.Itoa(i)+".example.test")
	}
	good := originClaim(t, "https://registry.example.test")
	for _, tc := range []struct {
		name     string
		audience []Claim
	}{
		{"more than 32 claims", many},
		{"a repeated claim", []Claim{good, good}},
		{"another kind", []Claim{{Kind: "host", Value: "registry.example.test"}}},
		{"an origin which is not canonical", []Claim{{Kind: ClaimOrigin, Value: "https://Registry.example.test"}}},
		{"user information in an origin",
			[]Claim{{Kind: ClaimOrigin, Value: "https://user:secret@registry.example.test:443"}}},
		{"a claim with no kind", []Claim{{Value: good.Value}}},
	} {
		for _, negotiated := range []bool{false, true} {
			offer, name := testRoles(), tc.name+", not negotiated"
			if negotiated {
				offer, name = currentOffer(), tc.name+", negotiated"
			}
			t.Run(name, func(t *testing.T) {
				clock := timeutil.NewFakeClock()
				opts := testOpts(clock)
				stamp := func(out IssueResult, err error) (IssueResult, error) {
					lease, ok := out.(IssuedLease)
					if !ok || err != nil {
						return out, err
					}
					lease.Target = tc.audience
					return lease, nil
				}
				issue, renew := opts.Issuers[0].Issue, opts.Issuers[0].Renew
				opts.Issuers[0].Issue = func(ctx context.Context, r IssueRequest) (IssueResult, error) {
					return stamp(issue(ctx, r))
				}
				opts.Issuers[0].Renew = func(ctx context.Context, r LeaseOperation) (IssueResult, error) {
					return stamp(renew(ctx, r))
				}
				f, _ := boundExtended(t, clock, opts, offer, fixtureConfig{}, rejectCallbacks{})
				ctx := t.Context()

				issued, issueErr := f.client.Issue(ctx, testIssue())
				renewed, renewErr := f.client.Renew(ctx, testOperation())
				rawIssued, rawIssueErr := f.wire.Issue(ctx, rawIssue(testIssue()))
				rawRenewed, rawRenewErr := f.wire.Renew(ctx, toOperation(testOperation()))
				if negotiated {
					for _, err := range []error{issueErr, renewErr, rawIssueErr, rawRenewErr} {
						require.Equal(t, codes.DataLoss, status.Code(err))
					}
					return
				}
				require.NoError(t, issueErr)
				require.NoError(t, renewErr)
				require.NoError(t, rawIssueErr)
				require.NoError(t, rawRenewErr)
				require.Empty(t, issued.(IssuedLease).Target)
				require.Empty(t, renewed.(IssuedLease).Target)
				require.Empty(t, rawIssued.GetIssued().GetTarget(), "the frame carried an audience nobody negotiated")
				require.Empty(t, rawRenewed.GetIssued().GetTarget(), "the frame carried an audience nobody negotiated")
			})
		}
	}
}

// Dropping or refusing an audience never touches the value the issuer returned, whether it returned a
// lease or a pointer to one, and never changes any other result.
func TestWithAudienceLeavesTheIssuersValueAlone(t *testing.T) {
	s := &pluginServer{}
	require.NoError(t, s.agreement.install(testRoles()))
	claims := []Claim{originClaim(t, "https://registry.example.test")}

	lease := IssuedLease{Target: claims}
	out, err := s.withAudience(lease, nil)
	require.NoError(t, err)
	require.Empty(t, out.(IssuedLease).Target)
	require.Equal(t, claims, lease.Target)

	pointer := &IssuedLease{Target: claims}
	out, err = s.withAudience(pointer, nil)
	require.NoError(t, err)
	require.Empty(t, out.(IssuedLease).Target)
	require.Equal(t, claims, pointer.Target)

	pending := Pending{Handle: []byte("ticket"), RetryAfter: time.Second}
	out, err = s.withAudience(pending, nil)
	require.NoError(t, err)
	require.Equal(t, pending, out)
	out, err = s.withAudience((*IssuedLease)(nil), nil)
	require.NoError(t, err)
	require.Nil(t, out.(*IssuedLease))
	_, err = s.withAudience(lease, ErrInvalidMaterial)
	require.ErrorIs(t, err, ErrInvalidMaterial, "an error from the issuer is the issuer's")

	negotiated := &pluginServer{}
	require.NoError(t, negotiated.agreement.install(currentOffer()))
	_, err = negotiated.withAudience(IssuedLease{Target: []Claim{{Kind: "host", Value: "x"}}}, nil)
	require.ErrorIs(t, err, errInvalidAudience)
	require.Equal(t, codes.DataLoss, providerClass(err))
	out, err = negotiated.withAudience(pointer, nil)
	require.NoError(t, err)
	require.Same(t, pointer, out, "an admitted audience is delivered as it was returned")
}

// A host refuses an audience of a kind or spelling outside the vocabulary from a plugin which skipped its
// own check, as it refuses one it did not negotiate.
func TestHostRefusesAnAudienceOutsideTheVocabulary(t *testing.T) {
	for _, tc := range []struct {
		name     string
		audience []*pb.Claim
		code     codes.Code
	}{
		{"canonical origin", []*pb.Claim{{Kind: ClaimOrigin, Value: "https://registry.example.test:443"}}, codes.OK},
		{"another kind", []*pb.Claim{{Kind: "host", Value: "registry.example.test"}}, codes.DataLoss},
		{"an origin which is not canonical", []*pb.Claim{{Kind: ClaimOrigin, Value: "https://Registry.example.test"}},
			codes.DataLoss},
		{"user information", []*pb.Claim{{Kind: ClaimOrigin, Value: "https://u:p@registry.example.test:443"}},
			codes.DataLoss},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clock := timeutil.NewFakeClock()
			opts := testOpts(clock)
			peer := uncheckedPeer(t, clock, opts)
			intercept := func(ctx context.Context, in any, _ *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
				out, err := next(ctx, in)
				if reply, ok := out.(*pb.IssueResult); ok && err == nil && reply.GetIssued() != nil {
					reply.GetIssued().Target = tc.audience
				}
				return out, err
			}
			f, _ := boundExtended(t, clock, opts, currentOffer(), fixtureConfig{foreign: peer, interceptor: intercept},
				rejectCallbacks{})
			_, err := f.client.Issue(t.Context(), testIssue())
			require.Equal(t, tc.code, status.Code(err))
		})
	}
}

// A host matches on the class of a failed issuance, so the classes are part of the contract: an audience the
// peers do not admit, a lease whose material breaks its schema and a lease which has already expired are
// all refused by the plugin with DataLoss, which the host does not retry. No error value crosses to the
// host in any of them.
func TestUndeliverableLeasesAreRefusedWithTheirOwnClasses(t *testing.T) {
	clock := timeutil.NewFakeClock()
	valid := func() IssuedLease { return Issued(testMaterial(), Until(clock.Now().Add(time.Minute))) }
	for _, tc := range []struct {
		name  string
		lease func() IssuedLease
		code  codes.Code
	}{
		{"material which breaks the schema", func() IssuedLease {
			return Issued(Material{"other": []byte("x")}, Until(clock.Now().Add(time.Minute)))
		}, codes.DataLoss},
		{"a lease which has expired", func() IssuedLease {
			return Issued(testMaterial(), Until(clock.Now().Add(-time.Minute)))
		}, codes.DataLoss},
		{"an audience the peers do not admit", func() IssuedLease {
			lease := valid()
			lease.Target = []Claim{{Kind: "host", Value: "registry.example.test"}}
			return lease
		}, codes.DataLoss},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := testOpts(clock)
			opts.Issuers[0].Issue = func(context.Context, IssueRequest) (IssueResult, error) { return tc.lease(), nil }
			f, _ := boundExtended(t, clock, opts, currentOffer(), fixtureConfig{}, rejectCallbacks{})
			_, err := f.client.Issue(t.Context(), testIssue())
			require.Equal(t, tc.code, status.Code(err))
			_, err = f.wire.Issue(t.Context(), rawIssue(testIssue()))
			require.Equal(t, tc.code, status.Code(err))
		})
	}
}

// An issuer which declares inputs can ask for one in a Revoke or an Observe whenever the extension is
// negotiated. The host may have bound none, which Input then reports as a missing credential naming the
// slot, as for Renew. Without the extension those operations receive no input authority at all.
func TestRevokeAndObserveReportAnInputTheHostDidNotBind(t *testing.T) {
	for _, tc := range []struct {
		name   string
		offer  []protocol.Feature
		agreed bool
	}{
		{"old host", testRoles(), false},
		{"current host", currentOffer(), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clock := timeutil.NewFakeClock()
			opts := testOpts(clock)
			opts.Issuers[0].Requires = []Slot{{Name: "cloud", Accepts: []string{TypeBearer}}}
			asked := make(chan error, 2)
			ask := func(ctx context.Context, op LeaseOperation) (Observation, error) {
				lease, err := op.Input(ctx, "cloud")
				lease.Wipe()
				asked <- err
				return Observation{Outcome: ObservationRevoked, ObservedAt: clock.Now()}, nil
			}
			opts.Issuers[0].Revoke, opts.Issuers[0].Observe = ask, ask
			f, agreedFeatures := boundExtended(t, clock, opts, tc.offer, fixtureConfig{}, rejectCallbacks{})

			for _, call := range []struct {
				name string
				do   func(context.Context, LeaseOperation) (Observation, error)
			}{{"revoke", f.client.Revoke}, {"observe", f.client.Observe}} {
				_, err := call.do(t.Context(), testRevocation(agreedFeatures))
				require.NoError(t, err, call.name)
				got := awaitValue(t, asked, call.name)
				if !tc.agreed {
					require.ErrorIs(t, got, ErrUnknownSlot, call.name)
					continue
				}
				var missing *FailureError
				require.ErrorAs(t, got, &missing, call.name)
				require.ErrorIs(t, got, ErrCredentialRequired, call.name)
				require.Equal(t, "cloud", missing.Slot, call.name)
			}
		})
	}
}
