package signalsplugin_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/baggage"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
	signalspb "github.com/omniviewdev/plugin-sdk/proto/v1/signals"
)

const canary = "CANARY-OF-A-PLUGIN"

// installTracing makes a recording tracer provider the process's own, and the propagators that carry baggage and
// tracestate too, so that a call that leaks either shows it. It must come before the connection is made: the
// handlers of gRPC take the provider when they are built.
func installTracing(t *testing.T) *tracetest.InMemoryExporter {
	t.Helper()
	exporter := tracetest.NewInMemoryExporter()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	previous, previousPropagator := otel.GetTracerProvider(), otel.GetTextMapPropagator()
	otel.SetTracerProvider(provider)
	otel.SetTextMapPropagator(
		propagation.NewCompositeTextMapPropagator(propagation.TraceContext{}, propagation.Baggage{}))
	t.Cleanup(func() {
		otel.SetTracerProvider(previous)
		otel.SetTextMapPropagator(previousPropagator)
		require.NoError(t, provider.Shutdown(context.Background()))
	})
	return exporter
}

// everythingAbout returns every text that a span holds: its name, attributes, status, events and links.
func everythingAbout(span sdktrace.ReadOnlySpan) string {
	var out strings.Builder
	fmt.Fprint(&out, span.Name(), span.Attributes(), span.Status().Description)
	for _, event := range span.Events() {
		fmt.Fprint(&out, event.Name, event.Attributes)
	}
	for _, link := range span.Links() {
		fmt.Fprint(&out, link.Attributes)
	}
	return out.String()
}

// The SDK's generic gRPC tracing records the text of a status in a span, before the client can replace it with a
// sentence of the SDK. The signals service is kept out of it, as the credential service is, so that no text that a
// plugin wrote reaches a trace.
func TestAPluginsStatusTextReachesNoSpan(t *testing.T) {
	exporter := installTracing(t)
	detail := &errdetails.ErrorInfo{Reason: canary, Domain: canary}
	detailed, err := status.New(codes.Unavailable, canary).WithDetails(detail)
	require.NoError(t, err)

	rogueClient := clientOf(t, &rogue{
		query: func(context.Context, *signalspb.QueryRequest) (*signalspb.QueryResponse, error) {
			return nil, detailed.Err()
		},
		describe: func(context.Context, *signalspb.DescribeRequest) (*signalspb.Catalog, error) {
			return nil, detailed.Err()
		},
	})
	sdkClient := serveProvider(t, &fake{t: t,
		describe: func(context.Context, signals.DescribeRequest) (signals.Catalog, error) {
			return signals.Catalog{}, signals.Unavailable(errors.New(canary))
		},
		query: func(context.Context, signals.QueryRequest) (signals.QueryResponse, error) {
			return signals.QueryResponse{}, signals.Unavailable(errors.New(canary))
		},
	})

	ctx, parent := otel.Tracer("test").Start(t.Context(), "parent")
	for _, client := range []signals.Provider{rogueClient, sdkClient} {
		_, err = client.Query(ctx, validRequest())
		require.Equal(t, codes.Unavailable, status.Code(err))
		_, err = client.Describe(ctx, validDescribe())
		require.Equal(t, codes.Unavailable, status.Code(err))
	}
	parent.End()

	spans := exporter.GetSpans()
	require.NotEmpty(t, spans, "the recorder is wired: the caller's own span is there")
	for _, span := range spans {
		require.NotContains(t, everythingAbout(span.Snapshot()), canary, "span %q holds text of a plugin", span.Name)
		require.NotContains(t, span.Name, "SignalsPlugin", "the signals service opens no generic span")
	}
}

// A signals call carries its cancellation, its deadline and the trace ids, and nothing else of its caller's: the SDK's
// middleware would add the requester, the connection and its data from the plugin context, and a caller's own
// metadata, baggage and trace state are text that a plugin has no use for.
func TestACallCarriesOnlyItsLifetimeAndTheTraceIDs(t *testing.T) {
	installTracing(t)
	seen := make(chan metadata.MD, 2)
	plugin := make(chan *types.PluginContext, 2)
	remaining := make(chan time.Duration, 2)
	client := serveProvider(t, &fake{t: t,
		describe: func(ctx context.Context, _ signals.DescribeRequest) (signals.Catalog, error) {
			md, _ := metadata.FromIncomingContext(ctx)
			seen <- md
			plugin <- types.PluginContextFromContext(ctx)
			deadline, _ := ctx.Deadline()
			remaining <- time.Until(deadline)
			return validCatalog(), nil
		},
		query: func(ctx context.Context, _ signals.QueryRequest) (signals.QueryResponse, error) {
			md, _ := metadata.FromIncomingContext(ctx)
			seen <- md
			plugin <- types.PluginContextFromContext(ctx)
			deadline, _ := ctx.Deadline()
			remaining <- time.Until(deadline)
			return signals.QueryResponse{}, nil
		},
	})

	member, err := baggage.NewMember("user", canary)
	require.NoError(t, err)
	bag, err := baggage.New(member)
	require.NoError(t, err)
	state, err := trace.ParseTraceState("vendor=" + strings.ToLower(canary))
	require.NoError(t, err)
	ctx, parent := otel.Tracer("test").Start(t.Context(), "parent")
	defer parent.End()
	ctx = trace.ContextWithSpanContext(ctx, parent.SpanContext().WithTraceState(state))
	ctx = baggage.ContextWithBaggage(ctx, bag)
	ctx = types.WithPluginContext(ctx, &types.PluginContext{
		RequestID:   "request-" + canary,
		RequesterID: "requester-" + canary,
		Connection:  &types.Connection{ID: "connection-" + canary, Data: map[string]any{"token": canary}},
	})
	ctx = metadata.AppendToOutgoingContext(ctx, "x-leak", canary, "omniview-requester-id", canary)
	// The caller's deadline is far shorter than the request's, and it is the one that the provider sees.
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	request := validRequest()
	request.Deadline = 50 * time.Second

	_, err = client.Query(ctx, request)
	require.NoError(t, err)
	_, err = client.Describe(ctx, validDescribe())
	require.NoError(t, err)

	for range 2 {
		md := <-seen
		for key, values := range md {
			require.NotContains(t, key, "omniview-", "the plugin context is not carried")
			require.NotContains(t, key, "x-leak")
			for _, value := range values {
				require.NotContains(t, strings.ToLower(value), strings.ToLower(canary), "%s holds text of the caller", key)
			}
		}
		require.Empty(t, md.Get("baggage"))
		require.Empty(t, md.Get("tracestate"))
		parentID := md.Get("traceparent")
		require.Len(t, parentID, 1, "the trace ids are carried")
		require.Contains(t, parentID[0], parent.SpanContext().TraceID().String())
		require.Nil(t, <-plugin, "the provider is handed no plugin context of its caller's")
		require.Less(t, <-remaining, 10*time.Second, "the caller's deadline is the provider's, and not the request's 50 s")
	}
}
