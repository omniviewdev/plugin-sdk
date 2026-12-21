package sdk

import (
	"context"
	"os"
	"runtime"
	"sync/atomic"
	"time"

	"google.golang.org/grpc/stats"

	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/crash"
	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/live"
	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/privacy"
)

type writerEvidence struct {
	state *live.State
	dir   string
	next  atomic.Uint64
	taken atomic.Bool
	done  chan struct{}
}

func newWriterEvidence(state *live.State) *writerEvidence {
	dir := os.Getenv(crash.EnvMonitorDir)
	if dir == "" || os.Getenv(crash.EnvMonitor) == "1" || os.Getenv("OMNIVIEW_FLIGHT_RECORDER") == "off" {
		return nil
	}
	return &writerEvidence{state: state, dir: dir, done: make(chan struct{})}
}

type writerConnKey struct{}

func (w *writerEvidence) TagConn(ctx context.Context, _ *stats.ConnTagInfo) context.Context {
	return context.WithValue(ctx, writerConnKey{}, w.next.Add(1))
}

func (*writerEvidence) HandleConn(context.Context, stats.ConnStats) {}
func (*writerEvidence) HandleRPC(context.Context, stats.RPCStats)   {}
func (*writerEvidence) TagRPC(ctx context.Context, _ *stats.RPCTagInfo) context.Context {
	return ctx
}

// HandleServerWriteFailure is an optional grpc-go stats extension. Never wait
// for profiling or disk I/O on the failing connection's teardown path. Its
// context may already be canceled; retain only the local ordinal.
func (w *writerEvidence) HandleServerWriteFailure(ctx context.Context, class string) {
	ordinal, _ := ctx.Value(writerConnKey{}).(uint64)
	if ordinal == 0 || (class != "timeout" && class != "closed" && class != "io") {
		return
	}
	cfg := w.state.Config()
	if !cfg.Level.AtLeast(privacy.LevelLocal) || !w.taken.CompareAndSwap(false, true) {
		return
	}
	at := time.Now().UTC()
	const (
		maxCallbackPCs = 32
		skipFrames     = 2 // runtime.Callers and HandleServerWriteFailure
	)
	pcs := make([]uintptr, maxCallbackPCs)
	n := runtime.Callers(skipFrames, pcs)
	go func() {
		defer close(w.done)
		crash.SaveWriterEvidence(w.dir, w.state, cfg.Generation, at, ordinal, class, pcs[:n])
	}()
}
