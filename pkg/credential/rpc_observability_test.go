package credential //nolint:testpackage // Uses the private mTLS fixture and SDK registration.

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/noop"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"

	cw "github.com/omniviewdev/plugin-sdk/internal/credentialwire"
	logging "github.com/omniviewdev/plugin-sdk/log"
	"github.com/omniviewdev/plugin-sdk/log/logtest"
	"github.com/omniviewdev/plugin-sdk/pkg/sdk"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
	"github.com/omniviewdev/plugin-sdk/pkg/utils/timeutil"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/credential"
	settingspb "github.com/omniviewdev/plugin-sdk/proto/v1/settings"
)

// Observe the SDK's gRPC duration instruments through the existing metric API,
// without adding an exporter/metric SDK to the module's dependency contract.
type rpcMetrics struct {
	noop.MeterProvider
	mu      sync.Mutex
	records []rpcMetricRecord
}

type rpcMetricRecord struct{ service, method, attributes string }

func (m *rpcMetrics) Meter(name string, opts ...metric.MeterOption) metric.Meter {
	return durationMeter{Meter: m.MeterProvider.Meter(name, opts...), metrics: m}
}

type durationMeter struct {
	metric.Meter
	metrics *rpcMetrics
}

func (m durationMeter) Float64Histogram(
	name string, opts ...metric.Float64HistogramOption,
) (metric.Float64Histogram, error) {
	h, err := m.Meter.Float64Histogram(name, opts...)
	return durationHistogram{Float64Histogram: h, name: name, metrics: m.metrics}, err
}

type durationHistogram struct {
	metric.Float64Histogram
	name    string
	metrics *rpcMetrics
}

func (durationHistogram) Enabled(context.Context) bool { return true }
func (h durationHistogram) Record(_ context.Context, _ float64, opts ...metric.RecordOption) {
	attrs := metric.NewRecordConfig(opts).Attributes()
	h.metrics.mu.Lock()
	defer h.metrics.mu.Unlock()
	service, _ := attrs.Value(attribute.Key("rpc.service"))
	method, _ := attrs.Value(attribute.Key("rpc.method"))
	record := rpcMetricRecord{service.AsString(), method.AsString(), h.name + ":" + fmt.Sprint(attrs.ToSlice())}
	h.metrics.records = append(h.metrics.records, record)
}

func (m *rpcMetrics) snapshot() []rpcMetricRecord {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.records)
}

type rpcRecorder struct {
	spans   *tracetest.InMemoryExporter
	metrics *rpcMetrics
	sink    *logtest.RecordingSink
	log     logging.Logger
}

func installRPCRecorder(t *testing.T) rpcRecorder {
	t.Helper()
	exporter := tracetest.NewInMemoryExporter()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	metrics, sink := &rpcMetrics{}, &logtest.RecordingSink{}
	prevTracer, prevMeter, prevProp := otel.GetTracerProvider(), otel.GetMeterProvider(), otel.GetTextMapPropagator()
	otel.SetTracerProvider(tp)
	otel.SetMeterProvider(metrics)
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(propagation.TraceContext{}, propagation.Baggage{}))
	t.Cleanup(func() {
		otel.SetTracerProvider(prevTracer)
		otel.SetMeterProvider(prevMeter)
		otel.SetTextMapPropagator(prevProp)
		require.NoError(t, tp.Shutdown(context.Background()))
	})
	return rpcRecorder{spans: exporter, metrics: metrics, sink: sink, log: logging.New(logging.Config{
		Backend: logging.NewSinkBackend(sink), Level: logging.NewLevelController(logging.LevelTrace),
	})}
}

type tracedForeignPeer struct {
	pb.UnimplementedCredentialPluginServer
	inventory *pb.Inventory
	headers   chan metadata.MD
}

func (p tracedForeignPeer) Negotiate(_ context.Context, req *pb.Features) (*pb.Features, error) {
	return req, nil
}
func (p tracedForeignPeer) Declarations(context.Context, *pb.Version) (*pb.Inventory, error) {
	return p.inventory, nil
}
func (p tracedForeignPeer) Discover(ctx context.Context, _ *pb.DiscoveryRequest) (*pb.Candidates, error) {
	md, _ := metadata.FromIncomingContext(ctx)
	p.headers <- md
	return nil, status.Error(codes.Unavailable, canary)
}

func TestForeignPeerCannotSendProseToHostTelemetry(t *testing.T) {
	obs := installRPCRecorder(t)
	clock := timeutil.NewFakeClock()
	opts := testOpts(clock)
	m, err := NewManager(fixtureOwner, opts)
	require.NoError(t, err)
	peer := tracedForeignPeer{inventory: m.inventory, headers: make(chan metadata.MD, 1)}
	f := newFixture(t, clock, opts, fixtureConfig{logger: obs.log, foreign: peer})
	handshake(t, f.client)
	ctx, parent := otel.Tracer("test").Start(t.Context(), "discovery-parent")
	_, err = f.client.Discover(ambientContext(ctx), fixtureIssuer)
	parent.End()
	require.Equal(t, codes.Unavailable, status.Code(err))
	require.Empty(t, status.Convert(err).Message())
	require.NotContains(t, err.Error(), canary)
	headers := <-peer.headers
	for _, key := range []string{sdk.MDKeyRequestID, sdk.MDKeyRequesterID, sdk.MDKeyConnectionID,
		sdk.MDKeyConnectionData, sdk.MDKeyResourceKey, sdk.MDKeyProtocolVersion, applicationHeader, "baggage", "tracestate"} {
		require.Empty(t, headers.Get(key), key)
	}
	require.Len(t, headers.Get(traceparent), 1)
	require.NotContains(t, fmt.Sprint(headers), canary)
	assertCredentialTelemetry(t, obs, credentialService+"Discover",
		[]trace.SpanKind{trace.SpanKindClient}, codes.Unavailable, "")
}

func TestCredentialServerTelemetryUsesOnlyAdmittedCodes(t *testing.T) {
	obs := installRPCRecorder(t)
	clock := timeutil.NewFakeClock()
	opts := testOpts(clock)
	opts.Issuers[0].Discover = func(context.Context) ([]Candidate, error) {
		return nil, fmt.Errorf("%s: %w", canary, ErrAccessRequired)
	}
	f := newFixture(t, clock, opts, fixtureConfig{logger: obs.log})
	handshake(t, f.client)
	_, err := f.client.Discover(t.Context(), fixtureIssuer)
	require.ErrorIs(t, err, ErrAccessRequired)
	require.Empty(t, status.Convert(err).Message())
	require.NotContains(t, err.Error(), canary)
	assertCredentialTelemetry(t, obs, credentialService+"Discover",
		[]trace.SpanKind{trace.SpanKindClient, trace.SpanKindServer}, codes.PermissionDenied, ErrAccessRequired.Error())
	require.Contains(t, fmt.Sprint(obs.sink.Records()), "rpc call completed with error")
}

func assertCredentialTelemetry(t *testing.T, obs rpcRecorder, name string, expected []trace.SpanKind,
	code codes.Code, reason string,
) {
	t.Helper()
	var found []trace.SpanKind
	for _, s := range obs.spans.GetSpans() {
		require.NotContains(t, fmt.Sprint(s.Name, s.Status, s.Events, s.Attributes), canary)
		if s.Name != name {
			continue
		}
		found = append(found, s.SpanKind)
		require.Equal(t, credentialScope, s.InstrumentationScope.Name)
		require.Empty(t, s.Status.Description)
		require.Empty(t, s.Events)
		want := []attribute.KeyValue{attribute.Int(codeAttribute, int(code))}
		if reason != "" {
			want = append(want, attribute.String(failureAttribute, reason))
		}
		require.ElementsMatch(t, want, s.Attributes)
	}
	require.ElementsMatch(t, expected, found)
	for _, record := range obs.metrics.snapshot() {
		credentialMethod := strings.HasPrefix(strings.TrimPrefix(record.method, "/"), cw.Namespace+".") ||
			strings.HasPrefix(record.service, cw.Namespace+".")
		require.False(t, credentialMethod, "credential method recorded by generic instrument: %s/%s",
			record.service, record.method)
		require.NotContains(t, record.attributes, canary)
	}
	records := obs.sink.Records()
	require.NotEmpty(t, records)
	require.NotContains(t, fmt.Sprint(records), canary)
	for _, record := range records {
		for _, field := range record.Fields {
			if err, ok := field.Value.(error); ok {
				require.NotContains(t, status.Convert(err).Proto().String(), canary)
			}
		}
	}
}

// ordinaryProbe is a service that has nothing to do with credentials: the settings service, whose one unary call stands
// for every ordinary service of a plugin.
type ordinaryProbe struct {
	settingspb.UnimplementedSettingsPluginServer
	received chan *types.PluginContext
}

func (t ordinaryProbe) ListSettings(
	ctx context.Context, _ *emptypb.Empty,
) (*settingspb.ListSettingsResponse, error) {
	t.received <- types.PluginContextFromContext(ctx)
	return &settingspb.ListSettingsResponse{}, nil
}

type spanShape struct {
	name, scope string
	kind        trace.SpanKind
	attrs       []attribute.KeyValue
}

func TestOrdinarySpansAndAmbientContextAreUnchanged(t *testing.T) {
	var baseline []spanShape
	var ordinary []rpcMetricRecord
	for _, mode := range []struct{ sdkFilter, observer bool }{{false, false}, {true, false}, {true, true}} {
		obs := installRPCRecorder(t)
		shapes := recordOrdinaryCall(t, obs, mode.sdkFilter, mode.observer)
		require.Len(t, shapes, 2)
		metrics := obs.metrics.snapshot()
		require.True(t, slices.ContainsFunc(metrics, func(r rpcMetricRecord) bool {
			return strings.HasSuffix(r.method, "ListSettings")
		}), "the unfiltered RPC must produce a duration with its method")
		if !mode.sdkFilter {
			baseline = shapes
		} else {
			require.ElementsMatch(t, baseline, shapes, "existing client and server span names and attributes")
			if mode.observer {
				require.ElementsMatch(t, ordinary, metrics, "the credential option must not change ordinary metrics")
			} else {
				ordinary = metrics
			}
		}
	}
}

func recordOrdinaryCall(t *testing.T, obs rpcRecorder, sdkFilter, observer bool) []spanShape {
	t.Helper()
	transport := testTLS(t, timeutil.NewFakeClock())
	var server *grpc.Server
	var dial []grpc.DialOption
	if sdkFilter {
		server = sdk.GRPCServerFactoryWithLogger(obs.log, []grpc.ServerOption{grpc.Creds(transport)})
		dial = sdk.GRPCDialOptionsWithLogger(obs.log)
	} else {
		// The control is the same pinned otelgrpc handler with its unfiltered unary behavior.
		server = grpc.NewServer(grpc.Creds(transport), grpc.StatsHandler(otelgrpc.NewServerHandler()))
		dial = []grpc.DialOption{grpc.WithStatsHandler(otelgrpc.NewClientHandler())}
	}
	if observer {
		dial = append(dial, new(Plugin).GRPCDialOption())
	}
	peer := ordinaryProbe{received: make(chan *types.PluginContext, 1)}
	settingspb.RegisterSettingsPluginServer(server, peer)
	conn := connectFixture(t, server, transport, dial)
	ctx := ambientContext(t.Context())
	_, err := settingspb.NewSettingsPluginClient(conn).ListSettings(ctx, &emptypb.Empty{})
	require.NoError(t, err)
	server.GracefulStop() // Wait for server End stats, not a duration-based verdict.
	pc := awaitValue(t, peer.received, "ordinary context")
	if sdkFilter {
		require.NotNil(t, pc)
		require.Equal(t, canary, pc.Connection.ID)
		require.Equal(t, canary, pc.Connection.Data["profile"])
		require.Equal(t, canary, pc.RequesterID)
		require.Equal(t, canary, pc.ResourceContext.Key)
	}
	var shapes []spanShape
	for _, s := range obs.spans.GetSpans() {
		shapes = append(shapes, spanShape{s.Name, s.InstrumentationScope.Name, s.SpanKind, s.Attributes})
	}
	return shapes
}
