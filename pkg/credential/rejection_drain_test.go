package credential //nolint:testpackage // Observe the transport reservation between independent rejection waiters.

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc"

	pb "github.com/omniviewdev/plugin-sdk/proto/v1/credential"
)

// Keep the first real Invoke on the worker's stack while its cancellation
// drains. Later calls use the same connection and reach the same native host.
type drainingRejection struct {
	grpc.ClientConnInterface
	calls   atomic.Int32
	drained chan struct{}
	resume  chan struct{}
	wait    workerWait
}

func (c *drainingRejection) Invoke(ctx context.Context, method string, in, out any, opts ...grpc.CallOption) error {
	first := method == pb.CredentialHost_Invalidate_FullMethodName && c.calls.Add(1) == 1
	err := c.ClientConnInterface.Invoke(ctx, method, in, out, opts...)
	if first {
		close(c.drained)
		if waitErr := c.wait(c.resume, "return from abandoned rejection transport"); waitErr != nil {
			return waitErr
		}
	}
	return err
}

func TestAbandonedRejectionKeepsReservationUntilTransportReturn(t *testing.T) {
	f := newGenerationFixture(t)
	ctx := t.Context()
	require.NoError(t, f.client.AttachSources(ctx, sourceConnection, 1, fixtureSourceRefs("scope")))
	n, _ := f.start(t, "scope")
	lease, err := n.source.Get(ctx)
	require.NoError(t, err)
	defer lease.Wipe()
	h := f.manager.callbackClient()
	wait := workerSignals(t)
	c := &drainingRejection{ClientConnInterface: h.conn, drained: make(chan struct{}),
		resume: make(chan struct{}), wait: wait}
	h.conn = c
	resume := sync.OnceFunc(func() { close(c.resume) })
	defer resume()
	hostGate := make(chan struct{})
	releaseHost := sync.OnceFunc(func() { close(hostGate) })
	defer releaseHost()
	f.host.mu.Lock()
	f.host.rejectGate = hostGate
	f.host.mu.Unlock()
	exporting, exportGate := make(chan struct{}), make(chan struct{})
	releaseExporter := sync.OnceFunc(func() { close(exportGate) })
	defer releaseExporter()
	var first atomic.Bool
	onCredentialSpanEnd(t, trace.SpanKindClient, pb.CredentialHost_Invalidate_FullMethodName, func() {
		if first.CompareAndSwap(false, true) {
			close(exporting)
			_ = wait(exportGate, "release abandoned rejection exporter")
		}
	})

	caller, cancel := context.WithCancel(ctx)
	defer cancel()
	left := make(chan error, 1)
	go func() { left <- n.source.Invalidate(caller, lease, TargetRejected) }()
	require.Equal(t, lease.Revision, awaitValue(t, f.host.rejections, "first native rejection"))
	s, ok := n.source.(*liveSource)
	require.True(t, ok)
	s.mu.Lock()
	original := s.rejections[lease.receipt]
	s.mu.Unlock()
	require.NotNil(t, original)
	cancel()
	require.ErrorIs(t, awaitValue(t, left, "last waiter canceled without waiting for worker"), context.Canceled)
	awaitSignal(t, c.drained, "canceled worker held inside Invoke")

	joined, next := make(chan struct{}, 1), make(chan error, 1)
	go func() { next <- s.Invalidate(&rejectionWaiter{Context: ctx, joined: joined}, lease, TargetRejected) }()
	awaitSignal(t, joined, "identical new caller reached its wait")
	s.mu.Lock()
	reserved, waiters := s.rejections[lease.receipt], original.waiters
	s.mu.Unlock()
	require.Same(t, original, reserved, "no overlapping transport reservation")
	require.Zero(t, waiters, "new caller must not join the canceled result")
	resume()
	awaitSignal(t, exporting, "abandoned worker reached export after releasing reservation")
	require.Equal(t, lease.Revision, awaitValue(t, f.host.rejections, "new native rejection during old export"))
	releaseHost()
	require.NoError(t, awaitValue(t, next, "new caller received its own live result"))
	require.Equal(t, int32(2), c.calls.Load())
	releaseExporter()
	awaitSignal(t, original.done, "abandoned worker completed its export")
}
