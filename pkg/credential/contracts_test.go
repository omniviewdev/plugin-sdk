package credential //nolint:testpackage // Exercises the package-private authenticated test fixture.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hashicorp/go-hclog"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	cw "github.com/omniviewdev/plugin-sdk/internal/credentialwire"
	logging "github.com/omniviewdev/plugin-sdk/log"
	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/protocol"
	"github.com/omniviewdev/plugin-sdk/pkg/utils/timeutil"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/credential"
)

func TestCredentialFailuresAndSecretCanary(t *testing.T) {
	clock := timeutil.NewFakeClock()
	opts := testOpts(clock)
	var captured bytes.Buffer
	log := logging.New(logging.Config{Level: logging.NewLevelController(logging.LevelTrace),
		Backend: logging.NewHCLBackend(hclog.New(&hclog.LoggerOptions{Output: &captured, Level: hclog.Trace}))})
	hint := &IssuerRef{Plugin: fixtureOwner, Issuer: fixtureIssuer}
	tests := []struct {
		key  string
		err  error
		want wantFailure
	}{
		{"required", &FailureError{Kind: ErrCredentialRequired, Slot: "registry"},
			wantFailure{code: codes.Unauthenticated}}, // The root does not require the consumer slot.
		{"reauth", ErrInteractionRequired, wantFailure{code: codes.Unauthenticated, kind: ErrInteractionRequired}},
		{"access", &FailureError{Kind: ErrAccessRequired, SuggestedIssuer: hint},
			wantFailure{code: codes.PermissionDenied, kind: ErrAccessRequired, issuer: hint}},
		{"invalid-detail", ErrCredentialRequired, wantFailure{code: codes.Internal}},
		{"native", errors.New(canary), wantFailure{code: codes.Internal}},
		{"native-grpc", status.Error(codes.Unavailable, canary), wantFailure{code: codes.Unavailable}},
		{"provider", ProviderError(fmt.Errorf("%s: %w", canary, context.Canceled)), wantFailure{code: codes.Canceled}},
		{"deadline", fmt.Errorf("%s: %w", canary, context.DeadlineExceeded), wantFailure{code: codes.DeadlineExceeded}},
		{"invalid-material", ErrInvalidMaterial, wantFailure{code: codes.InvalidArgument}},
		{"panic", nil, wantFailure{code: codes.Internal}},
	}
	opts.Issuers[0].Issue = func(_ context.Context, r IssueRequest) (IssueResult, error) {
		for _, tc := range tests {
			if tc.key == r.OperationID {
				if tc.err == nil {
					panic(canary)
				}
				return nil, tc.err
			}
		}
		return nil, ErrInvalidMaterial
	}
	f := newFixture(t, clock, opts, fixtureConfig{bound: true, logger: log})
	handshake(t, f.client)
	for _, tc := range tests {
		t.Run(tc.key, func(t *testing.T) {
			r := testIssue()
			r.OperationID, r.PendingHandle = tc.key, []byte(canary)
			_, err := f.client.Issue(t.Context(), r)
			tc.want.host(t, err)
			var trailer metadata.MD
			_, raw := f.wire.Issue(t.Context(), &pb.IssueRequest{Version: contract.CredentialWire, IssuerId: fixtureIssuer,
				CandidateKey: r.CandidateKey, OperationId: tc.key, PendingHandle: r.PendingHandle}, grpc.Trailer(&trailer))
			tc.want.wire(t, raw, trailer)
		})
	}
	issued := Issued(testMaterial(), Static())
	issued.IssuerPrivateState = []byte(canary)
	lease := testOperation()
	r := testIssue()
	r.PendingHandle = []byte(canary)
	requireCanaryRedacted(t, testMaterial(), issued, Pending{Handle: []byte(canary)}, r, lease,
		ImportRequest{Document: []byte(canary)}, ImportResult{Credentials: []CredentialDraft{{Material: testMaterial()}}},
		ProviderError(errors.New(canary)), opts, f.client)
	require.Contains(t, captured.String(), "rpc call completed with error")
	require.NotContains(t, captured.String(), canary)
	// Even a wrapped native status returned by a provider keeps only its class.
	e := ProviderError(fmt.Errorf("%s: %w", canary, status.Error(codes.NotFound, canary)))
	require.Equal(t, codes.NotFound, status.Code(e))
	require.NotContains(t, e.Error(), canary)
}

func TestTypedNilFailureError(t *testing.T) {
	var missing *FailureError
	require.Equal(t, RequirementError(0).Error(), missing.Error())
	require.NoError(t, missing.Unwrap())
	require.Equal(t, codes.Internal, missing.GRPCStatus().Code())

	wrapped := fmt.Errorf("%s: %w", canary, missing)
	canceled := status.Error(codes.Canceled, canary)
	required := &FailureError{Kind: ErrCredentialRequired, Slot: "api"}
	internal := wantFailure{code: codes.Internal}
	interrupt := wantFailure{code: codes.Canceled}
	action := wantFailure{code: codes.Unauthenticated, kind: ErrCredentialRequired, slot: "api"}
	tests := []struct {
		id   string
		err  error
		want wantFailure
	}{
		{"nil-direct", missing, internal},
		{"nil-wrapped", wrapped, internal},
		{"nil-only-join", errors.Join(missing, wrapped), internal},
		{"nil-then-bare", errors.Join(missing, ErrCredentialRequired), internal},
		{"nil-then-canceled", errors.Join(missing, canceled), interrupt},
		{"canceled-then-nil", errors.Join(canceled, missing), interrupt},
		{"nil-then-unavailable", errors.Join(wrapped, status.Error(codes.Unavailable, canary)),
			wantFailure{code: codes.Unavailable}},
		{"nil-then-required", errors.Join(wrapped, required), action},
		{"required-then-nil", errors.Join(required, wrapped), action},
	}
	clock := timeutil.NewFakeClock()
	opts := testOpts(clock)
	inputs := []Slot{{Name: "api", Accepts: []string{TypeOpaque}}}
	for _, tc := range tests {
		addFailingIssuer(&opts, tc.id, inputs, tc.err)
	}
	f := newFixture(t, clock, opts, fixtureConfig{})
	handshake(t, f.client)
	for _, tc := range tests {
		t.Run(tc.id, func(t *testing.T) {
			wantFailure{code: tc.want.code}.host(t, ProviderError(tc.err))
			tc.want.discover(t, f, tc.id)
		})
	}
}

func TestCredentialFailureUsesWholeBranches(t *testing.T) {
	clock := timeutil.NewFakeClock()
	opts := testOpts(clock)
	inputs := []Slot{
		{Name: "left", Accepts: []string{TypeOpaque}},
		{Name: "right", Accepts: []string{TypeOpaque}},
		{Name: "api", Accepts: []string{TypeOpaque}},
	}
	required := &FailureError{Kind: ErrCredentialRequired, Slot: "api"}
	reauth := &FailureError{Kind: ErrInteractionRequired, Slot: "left"}
	access := func(issuer string) *FailureError {
		return &FailureError{Kind: ErrAccessRequired, Slot: "left", SuggestedIssuer: &IssuerRef{
			Plugin: "external", Issuer: issuer,
		}}
	}
	unauth := wantFailure{code: codes.Unauthenticated}
	tests := []struct {
		id   string
		err  error
		want wantFailure
	}{
		{"interaction-then-required", errors.Join(ErrInteractionRequired, required), unauth},
		{"wrapped-required", fmt.Errorf("%s: %w", canary, required),
			wantFailure{code: codes.Unauthenticated, kind: ErrCredentialRequired, slot: "api"}},
		{"bare-then-detail", errors.Join(ErrAccessRequired, reauth), unauth},
		{"detail-then-bare", fmt.Errorf("%s: %w", canary, errors.Join(reauth, ErrAccessRequired)), unauth},
		{"two-slots", fmt.Errorf("%w and %w", reauth, &FailureError{Kind: reauth.Kind, Slot: "right"}), unauth},
		{"two-suggestions", errors.Join(access("first"), access("second")), wantFailure{code: codes.PermissionDenied}},
		{"same-action", errors.Join(access("login"), fmt.Errorf("%s: %w", canary, access("login"))),
			wantFailure{code: codes.PermissionDenied, kind: ErrAccessRequired, slot: "left",
				issuer: &IssuerRef{Plugin: "external", Issuer: "login"}}},
		{"bare-and-identical-detail", errors.Join(ErrAccessRequired, &FailureError{Kind: ErrAccessRequired}),
			wantFailure{code: codes.PermissionDenied, kind: ErrAccessRequired}},
		{"one-action", errors.Join(errors.New(canary), fmt.Errorf("%w", reauth)),
			wantFailure{code: codes.Unauthenticated, kind: reauth.Kind, slot: "left"}},
		{"cancel-joined", errors.Join(reauth, fmt.Errorf("%s: %w", canary, context.Canceled)),
			wantFailure{code: codes.Canceled}},
		{"deadline-joined", fmt.Errorf("%w and %w", context.DeadlineExceeded, access("login")),
			wantFailure{code: codes.DeadlineExceeded}},
		{"cancel-conflict", errors.Join(access("first"), access("second"), context.Canceled),
			wantFailure{code: codes.Canceled}},
		{"grpc-cancel-conflict", errors.Join(access("first"), access("second"), status.Error(codes.Canceled, canary)),
			wantFailure{code: codes.Canceled}},
		{"grpc-deadline", errors.Join(reauth, status.Error(codes.DeadlineExceeded, canary)),
			wantFailure{code: codes.DeadlineExceeded}},
	}
	for _, tc := range tests {
		addFailingIssuer(&opts, tc.id, inputs, tc.err)
	}
	f := newFixture(t, clock, opts, fixtureConfig{})
	handshake(t, f.client)
	for _, tc := range tests {
		t.Run(tc.id, func(t *testing.T) { tc.want.discover(t, f, tc.id) })
	}
}

func TestOuterFailureScopeUsesDecodedRequest(t *testing.T) {
	clock := timeutil.NewFakeClock()
	opts := testOpts(clock)
	inputs := []Slot{{Name: "cloud", Accepts: []string{TypeOpaque}}}
	required := &FailureError{Kind: ErrCredentialRequired, Slot: "cloud"}
	addFailingIssuer(&opts, "with-input", inputs, required)
	addFailingIssuer(&opts, "joined", inputs, required)
	outer := func(ctx context.Context, in any, _ *grpc.UnaryServerInfo, h grpc.UnaryHandler) (any, error) {
		switch r := in.(type) {
		case *pb.DiscoveryRequest:
			switch r.GetIssuerId() {
			case fixtureIssuer:
				r.IssuerId = "with-input" // Rewriting the request cannot lend its slot to the decoded issuer.
			case "with-input":
				r.IssuerId = fixtureIssuer
			default:
				_, inner := h(ctx, in)
				return nil, errors.Join(inner, ErrAccessRequired)
			}
			return nil, required
		case *pb.TypedMaterial:
			return nil, required
		default:
			return h(ctx, in)
		}
	}
	f := newFixture(t, clock, opts, fixtureConfig{bound: true, interceptor: outer})
	handshake(t, f.client)
	classOnly := wantFailure{code: codes.Unauthenticated}
	classOnly.discover(t, f, fixtureIssuer)
	classOnly.discover(t, f, "joined")
	wantFailure{code: codes.Unauthenticated, kind: ErrCredentialRequired, slot: "cloud"}.discover(t, f, "with-input")
	// A type call has no issuer, even though the inventory contains this input.
	var trailer metadata.MD
	_, raw := f.wire.Describe(t.Context(), &pb.TypedMaterial{Version: contract.CredentialWire, TypeId: fixtureType,
		Material: &pb.Material{Fields: testMaterial()}}, grpc.Trailer(&trailer))
	classOnly.wire(t, raw, trailer)
	_, err := f.client.Describe(t.Context(), fixtureType, testMaterial())
	classOnly.host(t, err)
}

func TestRedirectedCallbackCannotBorrowRequestedIssuersSlot(t *testing.T) {
	clock := timeutil.NewFakeClock()
	opts := testOpts(clock)
	required := &FailureError{Kind: ErrCredentialRequired, Slot: "cloud"}
	inputs := []Slot{{Name: "cloud", Accepts: []string{TypeOpaque}}}
	addFailingIssuer(&opts, "requested", inputs, required)
	addFailingIssuer(&opts, "with-cloud", inputs, required)
	addFailingIssuer(&opts, "without-cloud", nil, required)
	for _, tc := range []struct {
		run  string
		want wantFailure
	}{
		{"without-cloud", wantFailure{code: codes.Unauthenticated}},
		{"with-cloud", wantFailure{code: codes.Unauthenticated, kind: ErrCredentialRequired, slot: "cloud"}},
	} {
		t.Run(tc.run, func(t *testing.T) {
			redirect := func(ctx context.Context, in any, _ *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
				if r, ok := in.(*pb.DiscoveryRequest); ok && r.GetIssuerId() == "requested" {
					in = &pb.DiscoveryRequest{Version: r.GetVersion(), IssuerId: tc.run}
				}
				return next(ctx, in)
			}
			f := newFixture(t, clock, opts, fixtureConfig{interceptor: redirect})
			handshake(t, f.client)
			tc.want.discover(t, f, "requested") // Check raw trailers as well as the typed host error.
		})
	}
}

func requireCanaryRedacted(t *testing.T, values ...any) {
	t.Helper()
	decimalBytes := fmt.Sprintf("%d", []byte(canary))
	for _, v := range values {
		for _, format := range []string{"%v", "%+v", "%#v", "%s"} {
			text := fmt.Sprintf(format, v)
			require.NotContains(t, text, canary)
			require.NotContains(t, text, decimalBytes)
		}
	}
}

func TestIssuerInputsAndInteractionRequireNegotiatedCallbacks(t *testing.T) {
	clock := timeutil.NewFakeClock()
	for _, mode := range []string{"input", "interaction"} {
		t.Run(mode, func(t *testing.T) {
			opts := testOpts(clock)
			if mode == "input" {
				opts.Issuers[0].Requires = []Slot{{Name: "cloud", Accepts: []string{TypeOpaque}}}
			} else {
				opts.Issuers[0].Interaction = []PromptKind{KindDeviceCode}
			}
			var calls atomic.Int32
			opts.Issuers[0].Issue = func(context.Context, IssueRequest) (IssueResult, error) {
				calls.Add(1)
				return nil, errors.New(canary)
			}
			opts.Issuers[0].Renew = func(context.Context, LeaseOperation) (IssueResult, error) {
				calls.Add(1)
				return nil, errors.New(canary)
			}
			f := newBrokerFixture(t, clock, opts)
			ctx := t.Context()
			roles := []protocol.Feature{protocol.FeatureMaterial, protocol.FeatureIssuers}
			want := codes.Unauthenticated // Without host callbacks even the bind is unavailable.
			if mode == "interaction" {
				roles = append(roles, protocol.FeatureHostCallback)
				want = codes.FailedPrecondition // The bind alone cannot enable prompts.
			}
			_, err := f.client.Negotiate(ctx, roles)
			require.NoError(t, err)
			d, err := f.client.Declarations(ctx, fixtureOwner)
			require.NoError(t, err)
			require.Equal(t, opts.Issuers[0].Requires, d.Issuers[0].Requires)
			require.Equal(t, opts.Issuers[0].Interaction, d.Issuers[0].Interaction)
			stop, bindErr := f.client.ServeCredentials(ctx, rejectCallbacks{})
			if mode == "interaction" {
				require.NoError(t, bindErr)
				t.Cleanup(stop)
			} else {
				require.Error(t, bindErr)
			}
			_, err = f.client.Issue(ctx, testIssue())
			require.Equal(t, want, status.Code(err))
			_, err = f.client.Renew(ctx, testOperation())
			require.Equal(t, want, status.Code(err))
			_, err = f.wire.Issue(ctx, &pb.IssueRequest{
				Version: contract.CredentialWire, IssuerId: fixtureIssuer, CandidateKey: "candidate", OperationId: "attempt",
			})
			require.Equal(t, want, status.Code(err))
			require.Empty(t, status.Convert(err).Message())
			_, err = f.wire.Renew(t.Context(), toOperation(testOperation()))
			require.Equal(t, want, status.Code(err))
			require.Zero(t, calls.Load())
		})
	}
}

func TestAuthorOutputEnforcement(t *testing.T) {
	clock := timeutil.NewFakeClock()
	opts := testOpts(clock)
	cases := map[string]IssueResult{
		"unknown-field":    Issued(Material{"token": []byte(canary), "other": []byte(canary)}, Static()),
		"required-field":   Issued(Material{}, Static()),
		"oversize-field":   Issued(Material{"token": make([]byte, cw.MaxMaterialBytes+1)}, Static()),
		"no-expiry":        Issued(testMaterial(), Expiry{}),
		"expired":          Issued(testMaterial(), Until(clock.Now())),
		"max-ttl":          Issued(testMaterial(), Until(clock.Now().Add(2*time.Hour))),
		"unbounded-ttl":    Issued(testMaterial(), UnknownUntilRejected()),
		"oversize-pending": Pending{Handle: make([]byte, cw.MaxPendingBytes+1), RetryAfter: time.Second},
		"empty-pending":    Pending{RetryAfter: time.Second},
		"no-retry":         Pending{Handle: []byte(canary)},
		"nil":              nil,
	}
	opts.Issuers[0].Issue = func(_ context.Context, r IssueRequest) (IssueResult, error) {
		return cases[r.OperationID], nil
	}
	opts.Types[0].Describe = func(context.Context, Material) (Metadata, error) {
		return Metadata{Type: TypeBasic, IdentityLabel: "robot"}, nil
	}
	opts.Types[0].Import = func(context.Context, ImportRequest) (ImportResult, error) {
		meta := Metadata{Type: "other.foreign/v1", IdentityLabel: "robot"}
		return ImportResult{Credentials: []CredentialDraft{{Key: "x", Metadata: meta, Material: testMaterial()}}}, nil
	}
	opts.Issuers[0].Discover = func(context.Context) ([]Candidate, error) {
		return []Candidate{{Key: "x", Metadata: Metadata{Type: TypeBasic, IdentityLabel: "robot"}}}, nil
	}
	f := newFixture(t, clock, opts, fixtureConfig{bound: true})
	handshake(t, f.client)
	for key := range cases {
		r := testIssue()
		r.OperationID = key
		result, err := f.client.Issue(t.Context(), r)
		require.Nil(t, result, key)
		require.Equal(t, codes.DataLoss, status.Code(err), key)
	}
	_, err := f.client.Describe(t.Context(), fixtureType, testMaterial())
	require.Equal(t, codes.Internal, status.Code(err))
	_, err = f.client.Import(t.Context(), ImportRequest{Type: fixtureType, Document: []byte(canary)})
	require.Equal(t, codes.Internal, status.Code(err))
	_, err = f.client.Discover(t.Context(), fixtureIssuer)
	require.Equal(t, codes.DataLoss, status.Code(err))
}

// Simulate a peer that bypasses SDK output checks. Type/schema substitutions
// here are individually well-formed; only the pinned declarations expose them.
func hostileReply(kind string, clock timeutil.Clock) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, in any, _ *grpc.UnaryServerInfo, h grpc.UnaryHandler) (any, error) {
		out, err := h(ctx, in)
		switch r := out.(type) {
		case *pb.Candidates:
			switch kind {
			case "candidate":
				r.GetCandidates()[0].GetMetadata().TypeId = TypeBasic
			case "version":
				r.Version++
			case "status":
				return nil, status.Error(codes.PermissionDenied, canary)
			}
		case *pb.Description:
			r.GetMetadata().TypeId = TypeBasic
		case *pb.ImportDrafts:
			r.GetCredentials()[0].GetMetadata().TypeId = "foreign.thing/v1"
		case *pb.IssueResult:
			switch kind {
			case "schema":
				r.GetIssued().GetMaterial().Fields = map[string][]byte{"other": []byte(canary)}
			case "ttl":
				at := timestamppb.New(clock.Now().Add(2 * time.Hour))
				r.GetIssued().GetExpiry().Kind = &pb.Expiry_ExpiresAt{ExpiresAt: at}
			case "duration":
				r.GetIssued().MaxTtl = &durationpb.Duration{Seconds: 315576000000}
			}
		}
		return out, err
	}
}

func TestHostChecksAdmittedRepliesAgainstDeclarations(t *testing.T) {
	clock := timeutil.NewFakeClock()
	opts := testOpts(clock)
	for _, kind := range []string{"candidate", "description", "draft", "schema", "ttl", "version", "duration", "status"} {
		t.Run(kind, func(t *testing.T) {
			f := newFixture(t, clock, opts, fixtureConfig{
				bound: true, foreign: uncheckedPeer(t, clock, opts), interceptor: hostileReply(kind, clock),
			})
			handshake(t, f.client)
			var err error
			switch kind {
			case "candidate", "version", "status":
				_, err = f.client.Discover(t.Context(), fixtureIssuer)
			case "description":
				_, err = f.client.Describe(t.Context(), fixtureType, testMaterial())
			case "draft":
				_, err = f.client.Import(t.Context(), ImportRequest{Type: fixtureType, Document: []byte(canary)})
			default:
				_, err = f.client.Issue(t.Context(), testIssue())
			}
			want := codes.DataLoss
			if kind == "status" {
				want = codes.PermissionDenied
			}
			require.Equal(t, want, status.Code(err))
			require.Empty(t, status.Convert(err).Message())
			require.NotContains(t, err.Error(), canary)
		})
	}
}

func TestServerNegotiationCommitsOnlyTheReceivedIntersection(t *testing.T) {
	clock := timeutil.NewFakeClock()
	s := uncheckedPeer(t, clock, testOpts(clock))
	offer := []protocol.Feature{protocol.FeatureMaterial, protocol.FeatureIssuers, protocol.FeaturePrompt}
	for _, invalid := range []*pb.Features{
		{Version: contract.CredentialWire + 1, Features: offered(offer)},
		{Version: contract.CredentialWire, Features: []string{string(protocol.FeatureIssuers)}},
		{Version: contract.CredentialWire, Features: []string{string(protocol.FeatureMaterial), "bad name"}},
	} {
		reply, err := s.Negotiate(t.Context(), invalid)
		require.Nil(t, reply)
		require.Equal(t, codes.FailedPrecondition, status.Code(err))
		require.Nil(t, s.agreement.features)
	}
	reply, err := s.Negotiate(t.Context(), &pb.Features{Version: contract.CredentialWire, Features: offered(offer)})
	require.NoError(t, err)
	require.ElementsMatch(t, offered(testRoles()), reply.GetFeatures()) // Full advertisement, not an echo.
	want := []protocol.Feature{protocol.FeatureIssuers, protocol.FeatureMaterial}
	host, err := protocol.Negotiate(contract.CredentialWire, reply.GetVersion(), offer, features(reply.GetFeatures()), nil)
	require.NoError(t, err)
	require.Equal(t, want, host)
	require.Equal(t, host, s.agreement.features)
	_, err = s.Negotiate(t.Context(), &pb.Features{Version: contract.CredentialWire, Features: offered(testRoles())})
	require.Equal(t, codes.FailedPrecondition, status.Code(err))
	require.Equal(t, want, s.agreement.features) // A refused reoffer does not overwrite the process agreement.
}

func TestMutualRoleRequired(t *testing.T) {
	clock := timeutil.NewFakeClock()
	f := newFixture(t, clock, testOpts(clock), fixtureConfig{})
	_, err := f.client.Negotiate(t.Context(), []protocol.Feature{protocol.FeatureMaterial, protocol.FeatureSlots})
	require.NoError(t, err)
	_, err = f.client.Declarations(t.Context(), fixtureOwner)
	require.NoError(t, err)
	_, err = f.wire.Discover(t.Context(), &pb.DiscoveryRequest{Version: contract.CredentialWire, IssuerId: fixtureIssuer})
	require.Equal(t, codes.FailedPrecondition, status.Code(err))
	_, err = f.client.Negotiate(t.Context(), testRoles())
	require.Equal(t, codes.FailedPrecondition, status.Code(err))
	_, err = f.client.Discover(t.Context(), fixtureIssuer)
	require.Equal(t, codes.FailedPrecondition, status.Code(err))
}
