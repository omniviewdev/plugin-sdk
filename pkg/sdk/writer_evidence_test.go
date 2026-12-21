package sdk //nolint:testpackage // exercises the plugin stats extension

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/stats"

	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/crash"
	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/live"
	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/privacy"
)

type writerFaultListener struct {
	net.Listener
	accepted chan net.Conn
}

func (l *writerFaultListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	select {
	case l.accepted <- conn:
	default:
	}
	return conn, nil
}

func TestWriterEvidenceTransport(t *testing.T) {
	t.Run("direct", func(t *testing.T) { testWriterEvidenceTransport(t, grpc.WriteBufferSize(0)) })
	t.Run("buffered", func(t *testing.T) { testWriterEvidenceTransport(t) })
}

func testWriterEvidenceTransport(t *testing.T, opts ...grpc.ServerOption) {
	dir := t.TempDir()
	t.Setenv(crash.EnvMonitorDir, dir)
	t.Setenv(crash.EnvMonitor, "")
	t.Setenv("OMNIVIEW_FLIGHT_RECORDER", "")
	w := newWriterEvidence(live.New(privacy.LevelLocal))
	tcp, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	listener := &writerFaultListener{Listener: tcp, accepted: make(chan net.Conn, 1)}
	server := GRPCServerFactory(append(opts,
		grpc.StatsHandler(w),
		grpc.ChainUnaryInterceptor(func(
			ctx context.Context, req any, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler,
		) (any, error) {
			reply, handlerErr := handler(ctx, req)
			if deadlineErr := (<-listener.accepted).SetWriteDeadline(time.Now().Add(-time.Second)); deadlineErr != nil {
				return nil, deadlineErr
			}
			return reply, handlerErr
		}),
	))
	healthpb.RegisterHealthServer(server, health.NewServer())
	go func() { _ = server.Serve(listener) }()
	defer server.Stop()
	client, err := grpc.NewClient("passthrough:///"+tcp.Addr().String(),
		grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	defer client.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	_, err = healthpb.NewHealthClient(client).Check(ctx, &healthpb.HealthCheckRequest{})
	require.Error(t, err)
	require.NoError(t, ctx.Err(), "pending RPC should fail before its own deadline")
	select {
	case <-ctx.Done():
		t.Fatalf("transport did not publish writer evidence: %v, tagged=%d taken=%v", err, w.next.Load(), w.taken.Load())
	case <-w.done:
	}
	files := sessionFiles(t, dir)
	require.Len(t, files, 1)
	data, err := os.ReadFile(files[0])
	require.NoError(t, err)
	require.Contains(t, string(data), `"class":"timeout"`)
	require.Contains(t, string(data), `"connection":1`)
}

func TestWriterEvidence(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(crash.EnvMonitorDir, dir)
	t.Setenv(crash.EnvMonitor, "")
	t.Setenv("OMNIVIEW_FLIGHT_RECORDER", "off")
	state := live.New(privacy.LevelOff)
	require.Nil(t, newWriterEvidence(state))
	t.Setenv("OMNIVIEW_FLIGHT_RECORDER", "")
	w := newWriterEvidence(state)
	first := w.TagConn(t.Context(), nil)
	w.HandleServerWriteFailure(first, "io")
	require.Empty(t, sessionFiles(t, dir))
	_, applied, err := state.Apply(live.Config{Level: privacy.LevelLocal, Generation: 1}, nil)
	require.NoError(t, err)
	require.True(t, applied)
	ctx, cancel := context.WithCancel(w.TagConn(t.Context(), &stats.ConnTagInfo{
		RemoteAddr: &net.UnixAddr{Name: "/private/peer-secret"},
	}))
	cancel()
	w.HandleServerWriteFailure(ctx, "timeout: token-secret")
	w.HandleServerWriteFailure(ctx, "timeout")
	w.HandleConn(ctx, &stats.ConnEnd{})
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() { w.HandleServerWriteFailure(first, "closed") })
	}
	wg.Wait()
	select {
	case <-w.done:
	case <-time.After(5 * time.Second):
		t.Fatal("writer snapshot did not finish")
	}
	files := sessionFiles(t, dir)
	require.Len(t, files, 1)
	info, err := os.Stat(files[0])
	require.NoError(t, err)
	require.Less(t, info.Size(), int64(64<<10))
	data, err := os.ReadFile(files[0])
	require.NoError(t, err)
	for _, forbidden := range []string{"secret", "/", `\`, ".go:", "0x", "goroutine "} {
		require.NotContains(t, string(data), forbidden)
	}
	var report struct {
		Connection uint64   `json:"connection"`
		Class      string   `json:"class"`
		Callback   []string `json:"callback"`
	}
	require.NoError(t, json.Unmarshal(data, &report))
	require.Equal(t, uint64(2), report.Connection)
	require.Equal(t, "timeout", report.Class)
	require.Contains(t, report.Callback, "sdk.TestWriterEvidence")
}

func TestWriterEvidenceGenerationAndRetention(t *testing.T) {
	dir := t.TempDir()
	state := live.New(privacy.LevelLocal)
	now := time.Now().UTC()
	for i, level := range []privacy.Level{privacy.LevelOff, privacy.LevelLocal} {
		_, _, err := state.Apply(live.Config{Generation: uint64(i + 1), Level: level}, nil)
		require.NoError(t, err)
		crash.SaveWriterEvidence(dir, state, 0, now, 1, "io", nil)
		require.Empty(t, sessionFiles(t, dir))
	}
	old := filepath.Join(dir, "writer-1.evidence")
	require.NoError(t, os.WriteFile(old, []byte("old"), 0o600))
	past := now.Add(-8 * 24 * time.Hour)
	require.NoError(t, os.Chtimes(old, past, past))
	start := now.Truncate(time.Second)
	crash.SaveWriterEvidence(dir, state, 2, start, 2, "closed", nil)
	require.NoFileExists(t, old)
	for i := range 11 {
		crash.SaveWriterEvidence(dir, state, 2, start.Add(time.Duration(i+1)), 3, "io", nil)
	}
	require.Len(t, sessionFiles(t, dir), 10)
}
