package lifecycle

import (
	"context"
	"io"
	"os"
	"sync"

	"github.com/hashicorp/go-plugin"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"

	"github.com/omniviewdev/plugin-sdk/pkg/activity"
	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	"github.com/omniviewdev/plugin-sdk/pkg/diagnostics"
	"github.com/omniviewdev/plugin-sdk/pkg/profiling"
	"github.com/omniviewdev/plugin-sdk/pkg/telemetry"
	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/live"
	"github.com/omniviewdev/plugin-sdk/pkg/v1/hostconnections"
	"github.com/omniviewdev/plugin-sdk/pkg/v1/hostgraph"
	lifecyclepb "github.com/omniviewdev/plugin-sdk/proto/v1/lifecycle"
)

// Server implements the PluginLifecycle gRPC service.
// It is auto-populated by sdk.Plugin.Serve() — plugin authors never touch it.
type Server struct {
	lifecyclepb.UnimplementedPluginLifecycleServer

	PluginID           string
	Version            string
	SDKProtocolVersion int32
	Capabilities       []string
	ProfilingStatus    func() profiling.Status
	// Diagnostics snapshots in-plugin measurements; nil serves an empty snapshot.
	Diagnostics func(diagnostics.Options) ([]*lifecyclepb.DiagMetric, bool)
	// SensitiveLiterals lists literals seen this session; nil serves an empty list.
	SensitiveLiterals func() ([]telemetry.SensitiveLiteral, bool)
	// Health supplies readiness and reasons for HealthCheck; nil uses the
	// process-wide telemetry.Health().
	Health *telemetry.HealthTracker
	// StartUnixNano identifies this process incarnation to the host.
	StartUnixNano int64
	// Telemetry receives the host's settings; nil answers SetTelemetryConfig
	// with Unimplemented.
	Telemetry       *live.State
	HostConnections *hostconnections.Binding
	Activities      *activity.Binding
	// HostGraph is the process-scoped host graph binding. The host binds it once with HostGraphBinding.Bind; nil
	// answers every bind with FailedPrecondition.
	HostGraph *hostgraph.Binding
	broker    *plugin.GRPCBroker
	// hostGraphDial opens the broker connection of the host graph service. Nil dials through the broker.
	hostGraphDial func(uint32) (*grpc.ClientConn, error)
	mu            sync.Mutex
	bound         bool
	refConn       io.Closer
	refsClosed    bool
	flight        flightWindow
}

// GetInfo returns the process metadata captured at lifecycle registration.
func (s *Server) GetInfo(_ context.Context, _ *emptypb.Empty) (*lifecyclepb.GetInfoResponse, error) {
	return &lifecyclepb.GetInfoResponse{
		PluginId:               s.PluginID,
		Version:                s.Version,
		SdkProtocolVersion:     s.SDKProtocolVersion,
		HostConnectionsVersion: contract.HostConnectionsWire,
	}, nil
}

// GetCapabilities returns the registered capability snapshot. Direct callers must not mutate its slice. It refuses
// a snapshot that holds a name the capability list does not know.
func (s *Server) GetCapabilities(_ context.Context, _ *emptypb.Empty) (*lifecyclepb.GetCapabilitiesResponse, error) {
	if err := validateCapabilities(s.Capabilities); err != nil {
		return nil, status.Error(codes.FailedPrecondition, err.Error())
	}
	return &lifecyclepb.GetCapabilitiesResponse{
		Capabilities: s.Capabilities,
	}, nil
}

// HealthCheck reports that this plugin process serves RPCs; it does not probe
// providers. Status stays SERVING while the process answers, so a v1 host sees
// no change. Readiness and reasons carry the plugin's own view: the host reads
// them to set omniview.plugin.health{state}.
func (s *Server) HealthCheck(_ context.Context, _ *emptypb.Empty) (*lifecyclepb.HealthCheckResponse, error) {
	tracker := s.Health
	if tracker == nil {
		tracker = telemetry.Health()
	}
	snap := tracker.Snapshot()
	resp := &lifecyclepb.HealthCheckResponse{
		Status:    lifecyclepb.ServingStatus_SERVING_STATUS_SERVING,
		Readiness: readinessToProto(snap.Readiness),
	}
	if len(snap.Reasons) > 0 {
		resp.Reasons = make([]*lifecyclepb.DegradedReason, 0, len(snap.Reasons))
	}
	for _, r := range snap.Reasons {
		resp.Reasons = append(resp.Reasons, &lifecyclepb.DegradedReason{
			Code:  lifecyclepb.DegradedReasonCode(r.Code) + 1,
			Scope: lifecyclepb.DegradedReasonScope(r.Scope) + 1,
			Count: r.Count,
		})
	}
	return resp, nil
}

func readinessToProto(r telemetry.Readiness) lifecyclepb.HealthReadiness {
	switch r {
	case telemetry.ReadinessStarting:
		return lifecyclepb.HealthReadiness_HEALTH_READINESS_STARTING
	case telemetry.ReadinessReady:
		return lifecyclepb.HealthReadiness_HEALTH_READINESS_READY
	case telemetry.ReadinessDegraded:
		return lifecyclepb.HealthReadiness_HEALTH_READINESS_DEGRADED
	case telemetry.ReadinessFailing:
		return lifecyclepb.HealthReadiness_HEALTH_READINESS_FAILING
	default:
		return lifecyclepb.HealthReadiness_HEALTH_READINESS_UNSPECIFIED
	}
}

// GetProfilingStatus reports current listener facts and this process's PID.
func (s *Server) GetProfilingStatus(_ context.Context, _ *emptypb.Empty) (*lifecyclepb.ProfilingStatusResponse, error) {
	var status profiling.Status
	if s.ProfilingStatus != nil {
		status = s.ProfilingStatus()
	}
	return &lifecyclepb.ProfilingStatusResponse{
		Running: status.Running,
		Url:     status.URL,
		Error:   status.Error,
		Pid:     int64(os.Getpid()),
	}, nil
}

// schema1Refusal is what a host that cannot read schema 2 is answered.
const schema1Refusal = "diagnostics schema 1 is no longer served: this plugin serves schema 2 and up, " +
	"so update Omniview to read its diagnostics"

// GetDiagnostics returns the bounded measurement snapshot, of schema 2. A host
// that understands less, one that sends no version among them, is refused with
// Unimplemented: it reads no diagnostics of this plugin, and nothing else of the
// plugin changes. The metric budget is the one the host granted in its telemetry
// config.
func (s *Server) GetDiagnostics(
	_ context.Context, req *lifecyclepb.GetDiagnosticsRequest,
) (*lifecyclepb.GetDiagnosticsResponse, error) {
	if req.GetMaxSchemaVersion() < diagnostics.SchemaVersion {
		return nil, status.Error(codes.Unimplemented, schema1Refusal)
	}
	response := &lifecyclepb.GetDiagnosticsResponse{
		SchemaVersion:      diagnostics.SchemaVersion,
		PluginId:           s.PluginID,
		ProcessStartUnixNs: s.StartUnixNano,
		BuildInfo:          diagnostics.BuildInfo(s.Version),
	}
	if s.Diagnostics != nil {
		var opts diagnostics.Options
		if s.Telemetry != nil {
			opts.Budget = s.Telemetry.Config().DiagMetricBudget
		}
		response.Metrics, response.Truncated = s.Diagnostics(opts)
	}
	return response, nil
}

// GetSensitiveLiterals returns the bounded list of literals the plugin has seen.
// It never logs them.
func (s *Server) GetSensitiveLiterals(
	_ context.Context, _ *lifecyclepb.GetSensitiveLiteralsRequest,
) (*lifecyclepb.GetSensitiveLiteralsResponse, error) {
	response := &lifecyclepb.GetSensitiveLiteralsResponse{}
	if s.SensitiveLiterals == nil {
		return response, nil
	}
	list, truncated := s.SensitiveLiterals()
	response.Truncated = truncated
	response.Literals = make([]*lifecyclepb.SensitiveLiteral, 0, len(list))
	for _, lit := range list {
		response.Literals = append(response.Literals, &lifecyclepb.SensitiveLiteral{
			Kind:  literalKindToProto(lit.Kind),
			Value: lit.Value,
		})
	}
	return response, nil
}

func literalKindToProto(kind telemetry.LiteralKind) lifecyclepb.SensitiveLiteralKind {
	switch kind {
	case telemetry.LiteralContext:
		return lifecyclepb.SensitiveLiteralKind_SENSITIVE_LITERAL_KIND_CONTEXT
	case telemetry.LiteralServer:
		return lifecyclepb.SensitiveLiteralKind_SENSITIVE_LITERAL_KIND_SERVER
	case telemetry.LiteralNamespace:
		return lifecyclepb.SensitiveLiteralKind_SENSITIVE_LITERAL_KIND_NAMESPACE
	case telemetry.LiteralOther:
		return lifecyclepb.SensitiveLiteralKind_SENSITIVE_LITERAL_KIND_OTHER
	default:
		return lifecyclepb.SensitiveLiteralKind_SENSITIVE_LITERAL_KIND_OTHER
	}
}

// BindHostServices binds each host callback independently, once per process.
func (s *Server) BindHostServices(_ context.Context, req *lifecyclepb.BindHostServicesRequest) (*lifecyclepb.BindHostServicesResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if req.GetTelemetryBrokerId() != 0 {
		return s.bindRefs(req)
	}
	if req.GetVersion() != contract.HostConnectionsWire || req.GetHostConnectionsBrokerId() == 0 {
		return nil, status.Error(codes.FailedPrecondition, "Unsupported host connections binding.")
	}
	if s.bound {
		return nil, status.Error(codes.FailedPrecondition, "Host connections service is already bound.")
	}
	if s.broker == nil || s.HostConnections == nil {
		return nil, status.Error(codes.FailedPrecondition, "Host connections service is unavailable.")
	}
	conn, err := dialHost(s.broker, req.GetHostConnectionsBrokerId())
	if err != nil {
		return nil, status.Error(codes.Unavailable, "Host connections service is unavailable.")
	}
	if err := s.HostConnections.Bind(conn); err != nil {
		conn.Close()
		return nil, status.Error(codes.FailedPrecondition, "Host connections service is already bound.")
	}
	s.bound = true
	return &lifecyclepb.BindHostServicesResponse{Version: contract.HostConnectionsWire}, nil
}
