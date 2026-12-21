package lifecycle

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/test/bufconn"

	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/live"
	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/privacy"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/lifecycle"
)

func TestTelemetryRefV1(t *testing.T) {
	s := &Server{Telemetry: live.New(privacy.LevelLocal)}
	t.Cleanup(s.CloseTelemetry)
	cfg := &pb.TelemetryConfig{Generation: 1, Level: pb.TelemetryLevel_TELEMETRY_LEVEL_LOCAL}
	ack, err := s.SetTelemetryConfig(t.Context(), cfg)
	require.NoError(t, err)
	require.Contains(t, ack.GetCapabilities(), "telemetry.ref.v1")
	require.Contains(t, ack.GetCapabilities(), "telemetry.flight.v1")
	ref := s.Telemetry.Ref
	require.Empty(t, ref("connection", "prod"))

	const valid = "0123456789abcdef"
	listener := bufconn.Listen(4096)
	host := grpc.NewServer()
	t.Cleanup(host.Stop)
	pb.RegisterHostTelemetryServer(host, &refServer{ref: func(kind, value string) string {
		if kind != "connection" || len(value) > 1024 {
			t.Errorf("unexpected host lookup: %s (%d bytes)", kind, len(value))
		}
		switch value {
		case "malformed":
			return "not-a-valid-hash"
		case "revoke":
			_, _, applyErr := s.Telemetry.Apply(live.Config{Generation: 2, Level: privacy.LevelOff}, nil)
			if applyErr != nil {
				t.Error(applyErr)
			}
		}
		return valid
	}})
	go func() { _ = host.Serve(listener) }()
	conn, err := dialBuffer(listener)
	require.NoError(t, err)
	s.installRefs(conn)
	require.Equal(t, valid, ref("connection", "prod"))
	require.Empty(t, ref("other", "prod"))
	require.Empty(t, ref("connection", strings.Repeat("x", 1025)))
	require.Empty(t, ref("connection", "malformed"))
	require.Empty(t, ref("connection", "revoke"))
	require.Empty(t, ref("connection", "prod"))
	cfg.Generation = 3
	_, err = s.SetTelemetryConfig(t.Context(), cfg)
	require.NoError(t, err)
	require.Equal(t, valid, ref("connection", "prod"))
	s.CloseTelemetry()
	require.Empty(t, ref("connection", "prod"))
}

func TestFlightGrantV1(t *testing.T) {
	s := &Server{Telemetry: live.New(privacy.LevelLocal)}
	dir := t.TempDir()
	cfg := &pb.TelemetryConfig{Level: pb.TelemetryLevel_TELEMETRY_LEVEL_LOCAL, Profiling: &pb.TelemetryProfiling{
		Mode: pb.TelemetryProfilingMode_TELEMETRY_PROFILING_MODE_WINDOW,
	}}
	apply := func() {
		cfg.Generation++
		_, err := s.SetTelemetryConfig(context.Background(), cfg)
		require.NoError(t, err)
	}
	active := func() bool {
		s.flight.mu.Lock()
		defer s.flight.mu.Unlock()
		return s.flight.recorder != nil && s.flight.recorder.Enabled()
	}
	grant := func(left time.Duration) {
		deadline := time.Now().Add(left)
		cfg.Profiling.DeadlineUnixMs = deadline.UnixMilli()
		new(Client).GrantFlightV1(cfg, dir, deadline)
	}
	t.Cleanup(s.CloseTelemetry)
	apply() // old host
	require.False(t, active())
	grant(time.Minute)
	apply()
	require.False(t, active())
	grant(5 * time.Second)
	cfg.Flight.Version++
	apply()
	require.False(t, active())
	cfg.Flight.Version = 1
	apply()
	require.True(t, active())
	cfg.Flight = nil
	apply()
	require.False(t, active())
	grant(5 * time.Second)
	apply()
	require.True(t, active())
	cfg.Level = pb.TelemetryLevel_TELEMETRY_LEVEL_OFF
	apply()
	require.False(t, active())
	cfg.Level = pb.TelemetryLevel_TELEMETRY_LEVEL_LOCAL
	cfg.Generation -= 2
	apply() // stale grant after revocation
	require.False(t, active())
	cfg.Generation++
	grant(300 * time.Millisecond)
	apply()
	require.True(t, active())
	require.Eventually(t, func() bool { return !active() }, 3*time.Second, 10*time.Millisecond)
	paths, err := filepath.Glob(filepath.Join(dir, "*.trace"))
	require.NoError(t, err)
	require.Len(t, paths, 1)
	data, err := os.ReadFile(paths[0])
	require.NoError(t, err)
	require.Equal(t, "go 1.", string(data[:5]))
	grant(5 * time.Second)
	apply()
	require.True(t, active())
	s.CloseTelemetry()
	require.False(t, active())
}
