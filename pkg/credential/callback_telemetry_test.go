package credential //nolint:testpackage // Run both protected adapters through the SDK's real middleware.

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/omniviewdev/plugin-sdk/pkg/sdk"
	"github.com/omniviewdev/plugin-sdk/pkg/utils/timeutil"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/credential"
)

type telemetryHost struct{ contexts chan context.Context }

func (h telemetryHost) Get(ctx context.Context, _ []byte, _ []Claim) (Lease, error) {
	h.contexts <- ctx
	return Lease{Type: TypeBearer, Issuer: IssuerRef{Plugin: fixtureOwner, Issuer: fixtureIssuer},
		Handle: []byte("lease-" + canary), Revision: 1, Expiry: Static(), Revocation: TTLBound, Material: testMaterial()}, nil
}

func (h telemetryHost) Invalidate(ctx context.Context, _, _ []byte, _ uint64, _ RejectionReason) error {
	h.contexts <- ctx
	panic(canary) // SDK recovery must run before generic middleware sees this.
}

func (h telemetryHost) Watch(ctx context.Context, _ []byte, _ []Claim) (Replacement, ReplacementStream, error) {
	h.contexts <- ctx
	return Replacement{Revision: 1, Status: StatusActive}, telemetryUpdates{}, nil
}

type telemetryUpdates struct{}

func (telemetryUpdates) Recv() (Replacement, error) {
	return Replacement{}, fmt.Errorf("%s: %w", canary, &FailureError{Kind: ErrAccessRequired, Slot: "api"})
}

func (telemetryUpdates) Close() error { return nil }

func (h telemetryHost) Prompt(ctx context.Context, _ string, _ Prompt) (PromptDisposition, error) {
	h.contexts <- ctx
	return "", fmt.Errorf("%s: %w", canary, ErrInteractionRequired)
}

func TestCallbackTelemetryAndContextExcludeProtectedData(t *testing.T) {
	obs := installRPCRecorder(t)
	clock := timeutil.NewFakeClock()
	opts := testOpts(clock)
	opts.Issuers[0].Interaction = []PromptKind{KindDeviceCode}
	opts.Slots = []Slot{{Name: "api", Accepts: []string{TypeBearer}}}
	m, err := NewManager(fixtureOwner, opts)
	require.NoError(t, err)
	c := &sourceCursor{ref: []byte(canary), slot: m.inventory.GetSlots()[0]}
	var scope callbackScopes
	publish, err := scope.stageSources("profile", 1, []SourceRef{{Slot: "api", Ref: c.ref}}, m.inventory.GetSlots())
	require.NoError(t, err)
	publish(true)
	end, err := scope.beginOperation(t.Context(), "attempt", m.inventory.GetIssuers()[0], nil, false)
	require.NoError(t, err)
	defer end()

	host := telemetryHost{contexts: make(chan context.Context, 4)}
	transport := testTLS(t, clock)
	var headers wireTraceHeaders
	server := sdk.GRPCServerFactoryWithLogger(obs.log,
		[]grpc.ServerOption{grpc.Creds(transport), grpc.InTapHandle(headers.record)})
	gate := func(ctx context.Context) bool { _, ok := incomingChannel(ctx); return ok }
	generation := testCallbackGeneration(t)
	registerHostServer(server, host, gate, &scope, m, clock, generation)
	conn := connectFixture(t, server, transport, sdk.GRPCDialOptionsWithLogger(obs.log))
	auth := channelCheck(func(tlsChannel) (map[string]string, error) {
		return nil, nil //nolint:nilnil // Verify the selected channel without adding headers.
	})
	client := newHostClient(conn, m, clock, auth, generation)
	ctx, parent := otel.Tracer("test").Start(t.Context(), "callback-parent")
	ctx = ambientContext(ctx)
	lease, err := client.get(ctx, c)
	require.NoError(t, err)
	defer lease.Wipe()
	err = client.invalidate(ctx, c, lease, TargetRejected)
	require.Equal(t, codes.Internal, status.Code(err))
	challenge := DeviceCodePrompt{VerificationURI: "https://issuer.example", UserCode: canary}
	_, err = client.prompt(ctx, "attempt", challenge, nil)
	require.ErrorIs(t, err, ErrInteractionRequired)
	watch, err := client.watch(ctx, c)
	require.NoError(t, err)
	current, err := watch.Recv()
	require.NoError(t, err)
	require.Equal(t, Replacement{Revision: 1, Status: StatusActive}, current)
	_, err = watch.Recv()
	require.ErrorIs(t, err, ErrAccessRequired)
	require.NoError(t, watch.Close())
	server.GracefulStop()
	parent.End()
	for range cap(host.contexts) {
		call := awaitValue(t, host.contexts, "sanitized host callback context")
		requireCleanAuthorContext(call, t)
		require.Equal(t, parent.SpanContext().TraceID(), trace.SpanContextFromContext(call).TraceID())
	}
	for _, call := range []struct {
		method string
		code   codes.Code
		reason string
	}{
		{pb.CredentialHost_Get_FullMethodName, codes.OK, ""},
		{pb.CredentialHost_Invalidate_FullMethodName, codes.Internal, ""},
		{pb.CredentialHost_Prompt_FullMethodName, codes.Unauthenticated, ErrInteractionRequired.Error()},
		{pb.CredentialHost_Watch_FullMethodName, codes.PermissionDenied, ErrAccessRequired.Error()},
	} {
		headers.assertLinkOnly(t, call.method, parent.SpanContext().TraceID())
		assertCredentialTelemetry(t, obs, strings.TrimPrefix(call.method, "/"),
			[]trace.SpanKind{trace.SpanKindServer, trace.SpanKindClient}, call.code, call.reason)
	}
}

func TestAttachTelemetryExcludesReferences(t *testing.T) {
	obs := installRPCRecorder(t)
	clock := timeutil.NewFakeClock()
	f := newFixture(t, clock, testOpts(clock), fixtureConfig{bound: true, logger: obs.log})
	handshake(t, f.client)
	refs := []SourceRef{{Slot: "registry", Ref: []byte(canary)}}
	err := f.client.AttachSources(ambientContext(t.Context()), "profile", 1, refs)
	require.Equal(t, codes.FailedPrecondition, status.Code(err), "no managed controller")
	assertCredentialTelemetry(t, obs, credentialService+"AttachSources",
		[]trace.SpanKind{trace.SpanKindClient, trace.SpanKindServer}, codes.FailedPrecondition, "")
}
