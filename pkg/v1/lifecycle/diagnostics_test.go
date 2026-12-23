package lifecycle

import (
	"context"
	"net"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/proto"

	"github.com/omniviewdev/plugin-sdk/pkg/diagnostics"
	"github.com/omniviewdev/plugin-sdk/pkg/telemetry"
	lifecyclepb "github.com/omniviewdev/plugin-sdk/proto/v1/lifecycle"
)

func dial(t *testing.T, register func(*grpc.Server)) *Client {
	t.Helper()
	listener := bufconn.Listen(1 << 20)
	server := grpc.NewServer()
	register(server)
	go server.Serve(listener)
	t.Cleanup(server.Stop)
	conn, err := grpc.NewClient("passthrough:///diag", grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) {
		return listener.Dial()
	}), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return NewClient(lifecyclepb.NewPluginLifecycleClient(conn))
}

func TestGetDiagnosticsRoundTrip(t *testing.T) {
	reg := diagnostics.NewRegistry()
	c, _ := reg.Counter("omniview.plugin.self.calls", "1")
	c.Add(3, diagnostics.Attr{Key: diagnostics.KeyOutcome, Value: "ok"})
	client := dial(t, func(s *grpc.Server) {
		lifecyclepb.RegisterPluginLifecycleServer(s, &Server{
			PluginID: "p", Diagnostics: reg.SnapshotFor, StartUnixNano: reg.StartUnixNano(),
		})
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	resp, err := client.GetDiagnostics(ctx, 2)
	if err != nil {
		t.Fatal(err)
	}
	metrics := resp.GetMetrics()
	if resp.GetSchemaVersion() != 2 || resp.GetPluginId() != "p" || len(metrics) != 1+diagnostics.RuntimeSlots {
		t.Fatalf("%+v", resp)
	}
	if resp.GetProcessStartUnixNs() != reg.StartUnixNano() || metrics[0].GetPoints()[0].GetValue() != 3 {
		t.Fatalf("%+v", resp)
	}
}

func TestGetDiagnosticsWithoutRegistryIsEmptyNotUnimplemented(t *testing.T) {
	client := dial(t, func(s *grpc.Server) { lifecyclepb.RegisterPluginLifecycleServer(s, &Server{PluginID: "p"}) })
	resp, err := client.GetDiagnostics(context.Background(), 2)
	if err != nil || len(resp.GetMetrics()) != 0 || resp.GetSchemaVersion() != 2 {
		t.Fatalf("%+v %v", resp, err)
	}
}

// A host built before schema 2 (it asks for 1, or says nothing) loses its diagnostics read and nothing else: the plugin
// takes no snapshot, answers health as before, and serves the next read of a host that asks for schema 2.
func TestAHostThatAsksForSchema1IsRefusedAndLosesOnlyThatRead(t *testing.T) {
	pulls := 0
	client := dial(t, func(s *grpc.Server) {
		lifecyclepb.RegisterPluginLifecycleServer(s, &Server{
			PluginID: "p", Health: telemetry.NewHealthTracker(),
			Diagnostics: func(diagnostics.Options) ([]*lifecyclepb.DiagMetric, bool) {
				pulls++
				return nil, false
			},
		})
	})
	ctx := t.Context()
	before, err := client.HealthCheck(ctx)
	if err != nil {
		t.Fatal(err)
	}
	const sentence = "diagnostics schema 1 is no longer served: this plugin serves schema 2 and up, " +
		"so update Omniview to read its diagnostics"
	for _, ask := range []uint32{0, 1} {
		resp, refused := client.GetDiagnostics(ctx, ask)
		if resp != nil || status.Code(refused) != codes.Unimplemented || status.Convert(refused).Message() != sentence {
			t.Errorf("asking %d: %v %v", ask, resp, refused)
		}
	}
	if pulls != 0 {
		t.Errorf("a refused read took %d snapshots", pulls)
	}
	after, err := client.HealthCheck(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !proto.Equal(before, after) {
		t.Errorf("health changed: %v -> %v", before, after)
	}
	if _, err = client.GetDiagnostics(ctx, 2); err != nil || pulls != 1 {
		t.Errorf("the next schema 2 read: %v, %d snapshots", err, pulls)
	}
}

func TestOlderServerReportsUnimplemented(t *testing.T) {
	client := dial(t, func(s *grpc.Server) { // a server lacking the method entirely
		s.RegisterService(&grpc.ServiceDesc{ServiceName: "omniview.sdk.lifecycle.v1.PluginLifecycle", HandlerType: (*interface{})(nil)}, struct{}{})
	})
	_, err := client.GetDiagnostics(context.Background(), 1)
	if status.Code(err) != codes.Unimplemented {
		t.Fatalf("want Unimplemented, got %v", err)
	}
}

func TestGetSensitiveLiteralsRoundTrip(t *testing.T) {
	client := dial(t, func(s *grpc.Server) {
		lifecyclepb.RegisterPluginLifecycleServer(s, &Server{SensitiveLiterals: func() ([]telemetry.SensitiveLiteral, bool) {
			return []telemetry.SensitiveLiteral{
				{Kind: telemetry.LiteralContext, Value: "prod-eu"},
				{Kind: telemetry.LiteralServer, Value: "10.0.0.1"},
				{Kind: telemetry.LiteralNamespace, Value: "payments"},
				{Kind: telemetry.LiteralOther, Value: "x"},
			}, true
		}})
	})
	resp, err := client.GetSensitiveLiterals(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := []lifecyclepb.SensitiveLiteralKind{
		lifecyclepb.SensitiveLiteralKind_SENSITIVE_LITERAL_KIND_CONTEXT,
		lifecyclepb.SensitiveLiteralKind_SENSITIVE_LITERAL_KIND_SERVER,
		lifecyclepb.SensitiveLiteralKind_SENSITIVE_LITERAL_KIND_NAMESPACE,
		lifecyclepb.SensitiveLiteralKind_SENSITIVE_LITERAL_KIND_OTHER,
	}
	values := []string{"prod-eu", "10.0.0.1", "payments", "x"}
	if !resp.GetTruncated() || len(resp.GetLiterals()) != 4 {
		t.Fatalf("%+v", resp)
	}
	for i, lit := range resp.GetLiterals() {
		if lit.GetKind() != want[i] || lit.GetValue() != values[i] {
			t.Fatalf("%d: %+v", i, lit)
		}
	}
}

func TestGetSensitiveLiteralsWithoutProviderIsEmpty(t *testing.T) {
	client := dial(t, func(s *grpc.Server) { lifecyclepb.RegisterPluginLifecycleServer(s, &Server{}) })
	resp, err := client.GetSensitiveLiterals(context.Background())
	if err != nil || len(resp.GetLiterals()) != 0 || resp.GetTruncated() {
		t.Fatalf("%+v %v", resp, err)
	}
}

// legacyLifecycle models a plugin built before the RPC existed.
type legacyLifecycle struct {
	lifecyclepb.UnimplementedPluginLifecycleServer
}

func TestGetSensitiveLiteralsUnimplementedIsEmpty(t *testing.T) {
	client := dial(t, func(s *grpc.Server) { lifecyclepb.RegisterPluginLifecycleServer(s, legacyLifecycle{}) })
	resp, err := client.GetSensitiveLiterals(context.Background())
	if err != nil || resp == nil || len(resp.GetLiterals()) != 0 {
		t.Fatalf("%+v %v", resp, err)
	}
}

func TestGetSensitiveLiteralsPropagatesOtherErrors(t *testing.T) {
	client := dial(t, func(s *grpc.Server) { lifecyclepb.RegisterPluginLifecycleServer(s, failingLifecycle{}) })
	if _, err := client.GetSensitiveLiterals(context.Background()); status.Code(err) != codes.Unavailable {
		t.Fatalf("%v", err)
	}
}

type failingLifecycle struct {
	lifecyclepb.UnimplementedPluginLifecycleServer
}

func (failingLifecycle) GetSensitiveLiterals(
	context.Context, *lifecyclepb.GetSensitiveLiteralsRequest,
) (*lifecyclepb.GetSensitiveLiteralsResponse, error) {
	return nil, status.Error(codes.Unavailable, "down")
}
