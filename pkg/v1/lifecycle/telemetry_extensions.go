package lifecycle

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/flight"
	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/live"
	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/privacy"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/lifecycle"
)

const (
	maxRefRequestBytes  = 2048
	maxRefResponseBytes = 64
	maxRefStreams       = 8
	refTimeout          = 100 * time.Millisecond
)

// ServeTelemetryRefs binds a dedicated reverse RPC without granting access to
// host connections. Stop retires the service with the plugin process.
// The context must have a deadline: the bind waits for any other bind of the process, and for the plugin's connection.
func (c *Client) ServeTelemetryRefs(ctx context.Context, ref func(string, string) string) (func(), error) {
	if c == nil || c.client == nil || c.broker == nil || ref == nil {
		return nil, errors.New("host telemetry broker is unavailable")
	}
	return c.serveCallback(ctx, func(server *grpc.Server) {
		pb.RegisterHostTelemetryServer(server, &refServer{ref: ref})
	}, func(ctx context.Context, id, version uint32) (uint32, error) {
		res, err := c.client.BindHostServices(ctx, &pb.BindHostServicesRequest{TelemetryBrokerId: id, Version: version})
		return res.GetVersion(), err
	}, 1, grpc.MaxRecvMsgSize(maxRefRequestBytes), grpc.MaxSendMsgSize(maxRefResponseBytes),
		grpc.MaxConcurrentStreams(maxRefStreams))
}

type refServer struct {
	pb.UnimplementedHostTelemetryServer
	ref func(string, string) string
}

func (s *refServer) Ref(_ context.Context, req *pb.RefRequest) (*pb.RefResponse, error) {
	return &pb.RefResponse{Ref: s.ref(req.GetKind(), req.GetValue())}, nil
}

func (s *Server) bindRefs(req *pb.BindHostServicesRequest) (*pb.BindHostServicesResponse, error) {
	if req.GetVersion() != 1 || req.GetHostConnectionsBrokerId() != 0 ||
		s.broker == nil || s.Telemetry == nil || s.refConn != nil || s.refsClosed {
		return nil, status.Error(codes.FailedPrecondition, "Unsupported telemetry binding.")
	}
	conn, err := dialHost(s.broker, req.GetTelemetryBrokerId())
	if err != nil {
		return nil, status.Error(codes.Unavailable, "Telemetry service is unavailable.")
	}
	s.installRefs(conn)
	return &pb.BindHostServicesResponse{Version: 1}, nil
}

func (s *Server) installRefs(conn *grpc.ClientConn) {
	s.refConn = conn
	client := pb.NewHostTelemetryClient(conn)
	s.Telemetry.BindHostRef(func(kind, value string) string {
		if kind != "connection" || value == "" || len(value) > 1024 {
			return ""
		}
		ctx, cancel := context.WithTimeout(context.Background(), refTimeout)
		defer cancel()
		res, err := client.Ref(ctx, &pb.RefRequest{Kind: kind, Value: value}, grpc.MaxCallRecvMsgSize(maxRefResponseBytes))
		if err != nil || len(res.GetRef()) != privacy.RefLen {
			return ""
		}
		for _, ch := range res.GetRef() {
			if ch < '0' || (ch > '9' && ch < 'a') || ch > 'f' {
				return ""
			}
		}
		return res.GetRef()
	})
}

// CloseTelemetry retires reverse calls and discards unfinished flight windows.
func (s *Server) CloseTelemetry() {
	s.mu.Lock()
	s.refsClosed = true
	if s.refConn != nil {
		s.Telemetry.BindHostRef(nil)
		_ = s.refConn.Close()
		s.refConn = nil
	}
	s.mu.Unlock()
	w := &s.flight
	w.mu.Lock()
	w.closed = true
	w.stop()
	w.mu.Unlock()
}

// GrantFlightV1 augments the next whole config. A host compiled against an
// older SDK can discover this method without referencing new protobuf types.
func (*Client) GrantFlightV1(cfg *pb.TelemetryConfig, dir string, deadline time.Time) {
	cfg.Flight = &pb.FlightGrant{Version: 1, Directory: dir, DeadlineUnixMs: deadline.UnixMilli()}
}

type flightWindow struct {
	mu       sync.Mutex
	recorder *flight.Recorder
	timer    *time.Timer
	closed   bool
	deadline time.Time
	dir      string
	gen      uint64
}

func (w *flightWindow) stop() {
	if w.recorder != nil {
		w.timer.Stop()
		w.recorder.Stop()
		w.recorder = nil
	}
}

func (w *flightWindow) apply(state *live.State, cfg live.Config, grant *pb.FlightGrant) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed || state.Generation() != cfg.Generation {
		return
	}
	deadline := time.UnixMilli(grant.GetDeadlineUnixMs())
	remaining := time.Until(deadline)
	valid := grant.GetVersion() == 1 && filepath.IsAbs(grant.GetDirectory()) && cfg.Level.AtLeast(privacy.LevelLocal) &&
		cfg.Profiling.Mode == live.ProfilingWindow && cfg.Profiling.Deadline.Equal(deadline) &&
		remaining > 0 && remaining <= 30*time.Second
	if w.recorder != nil && valid && deadline.Equal(w.deadline) && grant.GetDirectory() == w.dir {
		w.gen = cfg.Generation
		return
	}
	w.stop()
	if !valid {
		return
	}
	r, err := flight.Start(grant.GetDirectory(), flight.Config{})
	if err != nil {
		return // optional recorder: never break normal profiling or config updates
	}
	w.recorder, w.deadline, w.dir, w.gen = r, deadline, grant.GetDirectory(), cfg.Generation
	w.timer = time.AfterFunc(time.Until(deadline), func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		if w.recorder != r {
			return
		}
		state.PublishLocal(w.gen, func() {
			_, _ = r.Snapshot("plugin-window")
		})
		r.Stop()
		w.recorder = nil
	})
}
