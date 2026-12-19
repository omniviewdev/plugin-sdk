package telemetrytest

import (
	"context"
	"net"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"

	"github.com/omniviewdev/plugin-sdk/pkg/diagnostics"
	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/live"
	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/privacy"
	"github.com/omniviewdev/plugin-sdk/pkg/v1/lifecycle"
	lifecyclepb "github.com/omniviewdev/plugin-sdk/proto/v1/lifecycle"
)

const fakeHostBuffer = 1 << 16

// FakeHost plays the host side of the lifecycle RPCs against a real
// lifecycle.Server over an in-memory connection: it sends telemetry config
// and pulls diagnostics, the way the Omniview host does.
type FakeHost struct {
	// State is the live telemetry state the plugin side holds.
	State *live.State
	// Client is the raw lifecycle client, for RPCs this type does not wrap.
	Client lifecyclepb.PluginLifecycleClient

	conn   *grpc.ClientConn
	server *grpc.Server
	// opts follows the last config the host sent.
	opts diagnostics.Options
	gen  uint64
}

// NewFakeHost serves a lifecycle server for pluginID whose diagnostics come
// from reg (nil serves none), and registers cleanup with t. The plugin starts
// at privacy.LevelAll with schema 1 and the default budget, like a plugin
// that no host has configured yet.
func NewFakeHost(t testing.TB, pluginID string, reg *diagnostics.Registry) *FakeHost {
	t.Helper()
	h := &FakeHost{State: live.New(privacy.LevelAll)}
	srv := &lifecycle.Server{PluginID: pluginID, Telemetry: h.State}
	if reg != nil {
		srv.StartUnixNano = reg.StartUnixNano()
		srv.Diagnostics = reg.SnapshotFor
	}
	lis := bufconn.Listen(fakeHostBuffer)
	h.server = grpc.NewServer()
	lifecyclepb.RegisterPluginLifecycleServer(h.server, srv)
	go func() { _ = h.server.Serve(lis) }()
	conn, err := grpc.NewClient("passthrough:///fakehost",
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return lis.Dial() }),
	)
	if err != nil {
		h.server.Stop()
		t.Fatalf("telemetrytest: dial fake host: %v", err)
	}
	h.conn = conn
	h.Client = lifecyclepb.NewPluginLifecycleClient(conn)
	t.Cleanup(func() {
		_ = conn.Close()
		h.server.Stop()
	})
	return h
}

// SetConfig sends cfg as the next generation. A zero cfg.Generation is
// replaced by the next number in sequence. cfg.Level must be set.
func (h *FakeHost) SetConfig(
	ctx context.Context, cfg *lifecyclepb.TelemetryConfig,
) (*lifecyclepb.TelemetryConfigAck, error) {
	if cfg.GetGeneration() == 0 {
		h.gen++
		cfg.Generation = h.gen
	} else {
		h.gen = cfg.GetGeneration()
	}
	ack, err := h.Client.SetTelemetryConfig(ctx, cfg)
	if err == nil && ack.GetAppliedGeneration() == cfg.GetGeneration() {
		h.opts = diagnostics.Options{Schema: cfg.GetDiagSchemaVersion(), Budget: cfg.GetDiagMetricBudget()}
	}
	return ack, err
}

// SetLevel sends a config with only a level and the diagnostics settings of
// the last config.
func (h *FakeHost) SetLevel(
	ctx context.Context, level lifecyclepb.TelemetryLevel,
) (*lifecyclepb.TelemetryConfigAck, error) {
	return h.SetConfig(ctx, &lifecyclepb.TelemetryConfig{
		Level:             level,
		DiagSchemaVersion: h.opts.Schema,
		DiagMetricBudget:  h.opts.Budget,
	})
}

// PullDiagnostics asks for diagnostics at the newest schema the last config
// announced (schema 1 when none did) and fails t when the response breaks
// AssertDiagnosticsBudget for the schema and budget it states.
func (h *FakeHost) PullDiagnostics(t testing.TB) *lifecyclepb.GetDiagnosticsResponse {
	t.Helper()
	resp, err := h.Client.GetDiagnostics(t.Context(), &lifecyclepb.GetDiagnosticsRequest{MaxSchemaVersion: h.opts.Schema})
	if err != nil {
		t.Fatalf("telemetrytest: GetDiagnostics: %v", err)
	}
	served := diagnostics.Options{Schema: resp.GetSchemaVersion(), Budget: h.opts.Budget}
	AssertDiagnosticsBudget(t, resp.GetMetrics(), served)
	return resp
}
