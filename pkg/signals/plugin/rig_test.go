package signalsplugin_test

import (
	"context"
	"net"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"

	logging "github.com/omniviewdev/plugin-sdk/log"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/sdk"
	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	"github.com/omniviewdev/plugin-sdk/pkg/signals/unit"
	signalspb "github.com/omniviewdev/plugin-sdk/proto/v1/signals"
)

const (
	testPlugin = "kubernetes"
	testStart  = 1_795_000_000_000_000
)

// fake is a provider whose calls are functions that a test sets. A call that a test did not set fails the test: a
// request that is refused must never reach it.
type fake struct {
	t        testing.TB
	describe func(context.Context, signals.DescribeRequest) (signals.Catalog, error)
	query    func(context.Context, signals.QueryRequest) (signals.QueryResponse, error)
}

func (f *fake) Describe(ctx context.Context, r signals.DescribeRequest) (signals.Catalog, error) {
	if f.describe == nil {
		f.t.Errorf("provider code ran: Describe")
		return signals.Catalog{}, nil
	}
	return f.describe(ctx, r)
}

func (f *fake) Query(ctx context.Context, r signals.QueryRequest) (signals.QueryResponse, error) {
	if f.query == nil {
		f.t.Errorf("provider code ran: Query")
		return signals.QueryResponse{}, nil
	}
	return f.query(ctx, r)
}

// neverCalled is a provider that fails the test when any of its code runs.
func neverCalled(t testing.TB) *fake { return &fake{t: t} }

// serve serves what register installs on a server that is made as a plugin's is, and returns a connection to it.
func serve(t testing.TB, register func(*grpc.Server)) *grpc.ClientConn {
	t.Helper()
	server := sdk.GRPCServerFactoryWithLogger(logging.NewNop(), []grpc.ServerOption{grpc.MaxSendMsgSize(64 << 20)})
	register(server)
	listener := bufconn.Listen(1 << 20)
	go func() { _ = server.Serve(listener) }()
	conn, err := grpc.NewClient("passthrough:///signals",
		append(sdk.GRPCDialOptionsWithLogger(logging.NewNop()),
			grpc.WithTransportCredentials(insecure.NewCredentials()),
			grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return listener.Dial() }))...)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close(); server.Stop(); _ = listener.Close() })
	return conn
}

// podSubject is the subject of a pod of the connection "prod".
func podSubject(name string) resourcev2.Subject {
	incarnation := "uid-" + name
	return resourcev2.Subject{
		Route: resourcev2.AccessRoute{Connection: "prod"},
		Reference: &resourcev2.ResourceReference{
			Address: resourcev2.ResourceAddress{
				Provider:  "kubernetes",
				Authority: "auth-1",
				Type:      "core/v1/Pod",
				Scope:     []resourcev2.ScopeEntry{{Dimension: "namespace", Value: "default"}},
				ID:        name,
			},
			Incarnation: &incarnation,
		},
	}
}

// validRequest is a current read of one signal of one pod, which Validate accepts.
func validRequest() signals.QueryRequest {
	return signals.QueryRequest{
		Connection: "prod",
		Subjects:   []signals.QuerySubject{{PluginID: testPlugin, Subject: podSubject("api-1")}},
		Signals:    []string{"cpu_usage"},
		Window:     signals.ReadWindow{Current: &signals.CurrentRead{At: testStart}},
		Deadline:   5 * time.Second,
	}
}

func validDescribe() signals.DescribeRequest { return signals.DescribeRequest{Connection: "prod"} }

func validCatalog() signals.Catalog {
	return signals.Catalog{
		Epoch: "e1",
		Descriptors: []signals.Descriptor{{
			ID:      "cpu_usage",
			Kind:    signals.KindSeries,
			Unit:    unit.Cores,
			Display: "CPU usage",
			Applies: signals.Applies{
				Connection: true,
				Targets:    []signals.Target{{Provider: "kubernetes", Type: "core/v1/Pod"}},
			},
			Source:      signals.Source{PluginID: testPlugin, ConnectionID: "prod", Native: true},
			MinInterval: 15 * time.Second,
		}},
	}
}

// numericResponse is the current value of cpu_usage for the pods, which Validate accepts.
func numericResponse(t testing.TB, pods int) signals.QueryResponse {
	t.Helper()
	b := signals.NewNumeric(signals.NumericSpec{
		Rows:          pods,
		Signal:        "cpu_usage",
		Display:       "CPU usage",
		Unit:          unit.Cores,
		IdentityScope: signals.ScopeName,
		Source:        signals.Source{PluginID: testPlugin, ConnectionID: "prod", Native: true},
	})
	for i := range pods {
		n, err := b.AddSubject(testPlugin, podSubject("pod-"+strconv.Itoa(i)))
		require.NoError(t, err)
		if i%4 == 0 {
			b.NoValue(n, signals.StatusMissing, 0)
			continue
		}
		b.Value(n, float64(i)/10, testStart+int64(i))
	}
	frame, err := b.Frame()
	require.NoError(t, err)
	return signals.QueryResponse{Frames: []signals.Frame{frame}}
}

// seriesResponse is a series on a grid for the connection itself, with a gap.
func seriesResponse(t testing.TB) signals.QueryResponse {
	t.Helper()
	b := signals.NewGridSeries(signals.SeriesSpec{
		Rows:    12,
		Signal:  "cpu_usage",
		Display: "CPU usage",
		Unit:    unit.Cores,
		Labels:  []signals.Label{{Key: "pod", Value: "api-1"}},
		Source:  signals.Source{PluginID: testPlugin, ConnectionID: "prod", Native: true},
	}, signals.Grid{From: testStart, Step: 15_000_000})
	_, err := b.AddSubject(testPlugin, resourcev2.Subject{Route: resourcev2.AccessRoute{Connection: "prod"}})
	require.NoError(t, err)
	for i := range 12 {
		if i == 5 {
			b.Gap()
			continue
		}
		b.Point(0.25 + float64(i)/10)
	}
	frame, err := b.Frame()
	require.NoError(t, err)
	return signals.QueryResponse{Frames: []signals.Frame{frame}, NextCursor: "next-1"}
}

// rogue is a server of the signals service that is not the SDK's: what a plugin built on another version, or a hostile
// one, could send. Each call is a function that a test sets.
type rogue struct {
	describe func(context.Context, *signalspb.DescribeRequest) (*signalspb.Catalog, error)
	query    func(context.Context, *signalspb.QueryRequest) (*signalspb.QueryResponse, error)
	open     func(signalspb.SignalsPlugin_OpenServer) error

	configure func(context.Context, *signalspb.ConfigureRequest) (*signalspb.ConfigureResponse, error)
	find      func(context.Context, *signalspb.FindSourcesRequest) (*signalspb.FindSourcesResponse, error)
}

func (r *rogue) Configure(
	ctx context.Context, in *signalspb.ConfigureRequest,
) (*signalspb.ConfigureResponse, error) {
	return r.configure(ctx, in)
}

func (r *rogue) FindSources(
	ctx context.Context, in *signalspb.FindSourcesRequest,
) (*signalspb.FindSourcesResponse, error) {
	return r.find(ctx, in)
}

func (r *rogue) Describe(ctx context.Context, in *signalspb.DescribeRequest) (*signalspb.Catalog, error) {
	return r.describe(ctx, in)
}

func (r *rogue) Query(ctx context.Context, in *signalspb.QueryRequest) (*signalspb.QueryResponse, error) {
	return r.query(ctx, in)
}

func (r *rogue) Open(stream signalspb.SignalsPlugin_OpenServer) error {
	if r.open == nil {
		return nil
	}
	return r.open(stream)
}

func serveRogue(t testing.TB, r *rogue) *grpc.ClientConn {
	t.Helper()
	return serve(t, func(s *grpc.Server) { signalspb.RegisterSignalsPluginServer(s, r) })
}
