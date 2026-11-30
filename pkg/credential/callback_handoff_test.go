package credential //nolint:testpackage // Observe the real receiver's cleanup while its synchronous exporter runs.

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"

	"github.com/omniviewdev/plugin-sdk/pkg/utils/timeutil"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/credential"
)

func TestSourceWatchCanCloseReentrantlyAndJoinCleanupFromExporter(t *testing.T) {
	f := newGenerationFixture(t)
	ctx := t.Context()
	require.NoError(t, f.client.AttachSources(ctx, sourceConnection, 1, fixtureSourceRefs("watch-ref")))
	n, _ := f.start(t, "watch-ref")
	links := make(chan (<-chan struct{}), 1)
	store := f.manager.sources
	require.True(t, store.publish(sourceConnection, func() {
		set := store.entries[sourceConnection].set
		set.ctx = &observedAttachmentLinks{Context: set.ctx, registered: links}
	}))
	var stream ReplacementStream
	var link, upstream <-chan struct{}
	ready := make(chan struct{})
	var exports atomic.Int32
	var detached, joined, stopped atomic.Bool
	onCredentialSpanEnd(t, trace.SpanKindClient, pb.CredentialHost_Watch_FullMethodName, func() {
		select {
		case <-ready:
		default:
			return
		}
		exports.Add(1)
		select {
		case <-link:
			detached.Store(true) // The first close, not the reentrant close, released the attachment link.
		default:
		}
		closed := make(chan error, 1)
		go func() { closed <- stream.Close() }()
		select {
		case err := <-closed:
			joined.Store(err == nil)
		case <-time.After(testWatchdog):
			return // Release even a broken implementation so teardown cannot deadlock.
		}
		select {
		case <-upstream:
			stopped.Store(true)
		case <-time.After(testWatchdog):
		}
	})
	var err error
	stream, err = n.source.Watch(ctx)
	require.NoError(t, err)
	_, err = nextSourceReplacement(t, stream)
	require.NoError(t, err)
	link = awaitValue(t, links, "registered Watch attachment link")
	upstream = awaitValue(t, f.host.streams, "live native Watch").done
	close(ready)
	require.NoError(t, stream.Close())
	require.Equal(t, int32(1), exports.Load(), "exactly one terminal span")
	require.True(t, detached.Load(), "release the source link before End")
	require.True(t, joined.Load(), "exporter joined a concurrent Close before the first Close returned")
	require.True(t, stopped.Load(), "exporter joined the native subscription's cancellation")
	item, err := nextSourceReplacement(t, stream)
	wantFailure{code: codes.Canceled}.host(t, err)
	require.Zero(t, item)
}

type onWatchTerminal struct {
	grpc.ClientStream
	run func()
}

func (s onWatchTerminal) RecvMsg(out any) error {
	err := s.ClientStream.RecvMsg(out)
	if err != nil {
		s.run()
	}
	return err
}

func interruptWatchReceipt(ready <-chan struct{}, cancel context.CancelFunc, stream *ReplacementStream,
	closeStream bool, interrupted *atomic.Bool,
) func() {
	return func() {
		select {
		case <-ready:
		default:
			return
		}
		if !closeStream {
			cancel()
			interrupted.Store(true)
			return
		}
		done := make(chan error, 1)
		go func() { done <- (*stream).Close() }()
		select {
		case err := <-done:
			interrupted.Store(err == nil)
		case <-time.After(testWatchdog):
		}
	}
}

func TestWatchWithholdsActionableTerminalAfterCancellationOrClose(t *testing.T) {
	for _, tc := range []struct {
		stage string
		close bool
	}{{"exporter", false}, {"exporter", true}, {"interceptor", false}, {"interceptor", true}} {
		event := "cancel"
		if tc.close {
			event = "close"
		}
		t.Run(tc.stage+"-"+event, func(t *testing.T) {
			m := hostClientManager(t, TypeBearer)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var stream ReplacementStream
			ready := make(chan struct{})
			var interrupted atomic.Bool
			interrupt := interruptWatchReceipt(ready, cancel, &stream, tc.close, &interrupted)
			var dial []grpc.DialOption
			if tc.stage == "exporter" {
				onCredentialSpanEnd(t, trace.SpanKindClient, pb.CredentialHost_Watch_FullMethodName, interrupt)
			} else {
				dial = append(dial, grpc.WithStreamInterceptor(func(ctx context.Context, desc *grpc.StreamDesc,
					conn *grpc.ClientConn, method string, open grpc.Streamer, opts ...grpc.CallOption,
				) (grpc.ClientStream, error) {
					s, err := open(ctx, desc, conn, method, opts...)
					if err != nil {
						return nil, err
					}
					return onWatchTerminal{s, interrupt}, nil
				}))
			}
			h := callbackReceiptPeer(t, "watch-detail").client(t, timeutil.NewFakeClock(), m, dial...)
			var err error
			stream, err = h.watch(ctx, hostClientCursor(m, "watch"))
			require.NoError(t, err)
			close(ready)
			defer stream.Close()
			_, err = nextSourceReplacement(t, stream)
			require.NoError(t, err)
			for range 2 {
				item, recvErr := nextSourceReplacement(t, stream)
				wantFailure{code: codes.Canceled}.host(t, recvErr)
				require.Zero(t, item)
			}
			require.True(t, interrupted.Load())
		})
	}
}

type observeRejectionHandle struct {
	grpc.ClientConnInterface
	sent chan<- []byte
}

func (p observeRejectionHandle) Invoke(ctx context.Context, method string, in, out any, opts ...grpc.CallOption) error {
	if msg, ok := in.(*pb.Rejection); ok {
		p.sent <- msg.GetLeaseHandle()
	}
	return p.ClientConnInterface.Invoke(ctx, method, in, out, opts...)
}

func TestRejectionWorkerReleasesReservationAndBytesBeforeExport(t *testing.T) {
	f := newGenerationFixture(t)
	ctx := t.Context()
	require.NoError(t, f.client.AttachSources(ctx, sourceConnection, 1, fixtureSourceRefs("report-ref")))
	n, _ := f.start(t, "report-ref")
	l, err := n.source.Get(ctx)
	require.NoError(t, err)
	defer l.Wipe()
	h := f.manager.callbackClient()
	sent := make(chan []byte, 1)
	h.conn = observeRejectionHandle{h.conn, sent}
	releaseHost := make(chan struct{})
	returnHost := sync.OnceFunc(func() { close(releaseHost) })
	defer returnHost()
	f.host.mu.Lock()
	f.host.rejectGate = releaseHost
	f.host.mu.Unlock()
	atEnd, returnExport := holdCredentialReceipt(t, pb.CredentialHost_Invalidate_FullMethodName)
	defer returnExport()
	done := make(chan error, 1)
	go func() { done <- n.source.Invalidate(ctx, l, TargetRejected) }()
	require.Equal(t, l.Revision, awaitValue(t, f.host.rejections, "native rejection in flight"))
	alias := awaitValue(t, sent, "worker-owned transmitted handle")
	require.Equal(t, l.Handle, alias)
	s, ok := n.source.(*liveSource)
	require.True(t, ok)
	s.mu.Lock()
	pending := s.rejections[l.receipt]
	s.mu.Unlock()
	require.NotNil(t, pending, "positive control: the live RPC occupies the exact receipt")
	returnHost()
	awaitSignal(t, atEnd, "successful Invalidate held in terminal exporter")
	require.True(t, s.mu.TryLock(), "no source mutex under exporter")
	reserved := s.rejections[l.receipt] != nil
	s.mu.Unlock()
	require.False(t, reserved, "a reentrant report must not join the call currently exporting")
	require.Equal(t, make([]byte, len(alias)), alias)
	require.Equal(t, []byte("lease/report-ref"), l.Handle, "the worker may wipe only its detached bytes")
	select {
	case <-pending.done:
		t.Fatal("published the worker result before the last delivery fence")
	default:
	}
	returnExport()
	require.NoError(t, awaitValue(t, done, "original waiter's admitted result"))
}
