package credential //nolint:testpackage // Exercises both ends of the private gRPC boundary.

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/baggage"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/omniviewdev/plugin-sdk/pkg/credential/protocol"
	"github.com/omniviewdev/plugin-sdk/pkg/sdk"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
	"github.com/omniviewdev/plugin-sdk/pkg/utils/timeutil"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/credential"
)

const applicationHeader = "x-private-profile"

type applicationKey struct{}

func ambientContext(ctx context.Context) context.Context {
	ctx = context.WithValue(ctx, applicationKey{}, canary)
	member, _ := baggage.NewMember("profile", canary)
	bag, _ := baggage.New(member)
	ctx = baggage.ContextWithBaggage(ctx, bag)
	if sc := trace.SpanContextFromContext(ctx); sc.IsValid() {
		state, _ := trace.ParseTraceState("profile=" + canary)
		ctx = trace.ContextWithSpanContext(ctx, sc.WithTraceState(state))
	}
	ctx = types.WithPluginContext(ctx, &types.PluginContext{
		RequestID: canary, RequesterID: canary, ResourceContext: &types.ResourceContext{Key: canary},
		Connection: &types.Connection{ID: canary, Data: map[string]any{"profile": canary}},
	})
	return metadata.NewOutgoingContext(ctx, metadata.Pairs(applicationHeader, canary,
		sdk.MDKeyConnectionData, canary, sdk.MDKeyRequestID, canary, "baggage", canary, "tracestate", "profile="+canary))
}

func requireCleanAuthorContext(ctx context.Context, t *testing.T) {
	t.Helper()
	require.Nil(t, types.PluginContextFromContext(ctx))
	require.Nil(t, ctx.Value(applicationKey{}))
	require.Zero(t, baggage.FromContext(ctx).Len())
	require.Empty(t, trace.SpanContextFromContext(ctx).TraceState().String())
	incoming, _ := metadata.FromIncomingContext(ctx)
	outgoing, _ := metadata.FromOutgoingContext(ctx)
	require.Empty(t, incoming)
	require.Empty(t, outgoing)
}

func TestDiscoveryIsolatesAuthorFromAmbientContexts(t *testing.T) {
	obs := installRPCRecorder(t)
	clock := timeutil.NewFakeClock()
	opts := testOpts(clock)
	author := make(chan context.Context, 1)
	opts.Issuers[0].Discover = func(ctx context.Context) ([]Candidate, error) {
		author <- ctx
		return nil, nil
	}
	// A foreign raw client can set any metadata. Middleware can also put
	// application values back on a request *after* gRPC accepts it.
	reinject := func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, h grpc.UnaryHandler) (any, error) {
		return h(metadata.NewIncomingContext(ambientContext(ctx), metadata.Pairs(applicationHeader, canary)), req)
	}
	f := newFixture(t, clock, opts, fixtureConfig{interceptor: reinject})
	handshake(t, f.client)
	ctx, parent := otel.Tracer("test").Start(t.Context(), "discovery-parent")
	parentID := parent.SpanContext().TraceID()
	require.True(t, parentID.IsValid())
	ctx, cancel := context.WithTimeout(ambientContext(ctx), time.Second)
	defer cancel()
	_, err := f.client.Discover(ctx, fixtureIssuer)
	require.NoError(t, err)
	call := <-author
	requireCleanAuthorContext(call, t)
	_, hasDeadline := call.Deadline()
	require.True(t, hasDeadline)
	require.Equal(t, parentID, trace.SpanContextFromContext(call).TraceID())
	_, err = f.wire.Discover(ctx, &pb.DiscoveryRequest{Version: protocol.Version, IssuerId: fixtureIssuer})
	require.NoError(t, err)
	requireCleanAuthorContext(<-author, t)
	parent.End()
	// Raw callers may deliberately carry baggage; neither the server span nor
	// the author inherits it. The SDK client's recorded parent is the caller.
	spans := obs.spans.GetSpans()
	var clientID trace.SpanID
	var serverParents []trace.SpanID
	for _, s := range spans {
		if s.Name == credentialService+"Discover" {
			require.Empty(t, s.Parent.TraceState().String())
			if s.SpanKind == trace.SpanKindClient {
				clientID = s.SpanContext.SpanID()
				require.Equal(t, parent.SpanContext().SpanID(), s.Parent.SpanID())
			} else {
				serverParents = append(serverParents, s.Parent.SpanID())
			}
		}
	}
	require.True(t, clientID.IsValid())
	require.Contains(t, serverParents, clientID)
}

func TestDiscoveryCancellationReachesAuthor(t *testing.T) {
	clock := timeutil.NewFakeClock()
	opts := testOpts(clock)
	entered, exited := make(chan struct{}), make(chan error, 1)
	opts.Issuers[0].Discover = func(ctx context.Context) ([]Candidate, error) {
		close(entered)
		<-ctx.Done()
		exited <- ctx.Err()
		return nil, ctx.Err()
	}
	f := newFixture(t, clock, opts, fixtureConfig{})
	handshake(t, f.client)
	ctx, cancel := context.WithCancel(ambientContext(t.Context()))
	defer cancel()
	result := make(chan error, 1)
	go func() { _, err := f.client.Discover(ctx, fixtureIssuer); result <- err }()
	<-entered
	cancel()
	require.Equal(t, codes.Canceled, status.Code(<-result))
	require.ErrorIs(t, <-exited, context.Canceled)
}
