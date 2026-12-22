package credential //nolint:testpackage // Drive the real broker pair and observe the private bind fence.

import (
	"context"
	"fmt"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/protocol"
	"github.com/omniviewdev/plugin-sdk/pkg/utils/timeutil"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/credential"
)

func requireBindOpen(t *testing.T, done <-chan struct{}) {
	t.Helper()
	select {
	case <-done:
		t.Fatal("BindDone closed while the bind was live")
	default:
	}
}

// Order barrier: the channel is observed closed first, then a protected call
// must already be refused by the SDK. A close that raced ahead of the fence
// would let this call through (and reach the peer) at least sometimes.
func requireFencedAfterBindDone(t *testing.T, f *brokerFixture) {
	t.Helper()
	err := f.client.Validate(t.Context(), fixtureType, testMaterial())
	// A refused agreement is also unpinned, so that call fails earlier than the bind check.
	require.Contains(t, []codes.Code{codes.Unauthenticated, codes.FailedPrecondition}, status.Code(err),
		"protected call after BindDone closed")
	require.Nil(t, f.client.currentBind())
	requireBindRefusal(t, f.client, rejectCallbacks{}, codes.FailedPrecondition)
}

func TestBindDoneIsNilBeforeBindAndAfterFailedBind(t *testing.T) {
	clock := timeutil.NewFakeClock()
	f := newBrokerFixture(t, clock, testOpts(clock))
	require.Nil(t, f.client.BindDone(), "before negotiation")
	handshake(t, f.client)
	require.Nil(t, f.client.BindDone(), "negotiated, not bound")
	requireBindRefusal(t, f.client, nil, codes.FailedPrecondition)
	require.Nil(t, f.client.BindDone(), "refused before any bind began")
	var absent *PluginClient
	require.Nil(t, absent.BindDone())
}

func TestBindDoneIsNilAfterBindFailsOnTheWire(t *testing.T) {
	clock := timeutil.NewFakeClock()
	var manager atomic.Pointer[Manager]
	accepted := make(chan *hostClient, 1)
	intercept := ambiguousBindInterceptor(workerSignals(t), "lost-receipt", &manager, accepted, func() {})
	cfg := brokerConfig{fixtureConfig: fixtureConfig{interceptor: intercept}}
	f := configuredBrokerFixture(t, clock, testOpts(clock), cfg)
	manager.Store(f.manager)
	handshake(t, f.client)
	stop, err := f.client.ServeCredentials(t.Context(), rejectCallbacks{})
	require.Nil(t, stop)
	require.Equal(t, codes.Aborted, status.Code(err))
	awaitValue(t, accepted, "plugin accepted the bind before its reply was lost")
	require.Nil(t, f.client.BindDone(), "a failed bind is reported by its error, never as a lost bind")
	require.Nil(t, f.client.BindDone())
}

func TestBindDoneStaysOpenWhileBoundAndIgnoresOrdinaryFailures(t *testing.T) {
	clock := timeutil.NewFakeClock()
	f := newBrokerFixture(t, clock, testOpts(clock))
	handshake(t, f.client)
	stop, err := f.client.ServeCredentials(t.Context(), rejectCallbacks{})
	require.NoError(t, err)
	t.Cleanup(stop)
	done := f.client.BindDone()
	require.NotNil(t, done)
	require.Equal(t, done, f.client.BindDone(), "every call returns the same channel")
	requireBindOpen(t, done)

	// Local refusal, canceled caller and a refusal by the host service on the
	// callback connection are ordinary failures: none may end the bind.
	require.Error(t, f.client.Validate(t.Context(), "no.such.type/v1", testMaterial()))
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	require.Error(t, f.client.Validate(canceled, fixtureType, testMaterial()))
	callback := f.manager.callbackClient()
	require.NotNil(t, callback)
	missing := &pb.SourceRequest{Version: contract.CredentialWire, SourceRef: []byte("not-installed")}
	_, err = pb.NewCredentialHostClient(callback.conn).Get(t.Context(), missing, grpc.PerRPCCredentials(callback.auth))
	require.Error(t, err)
	requireBindOpen(t, done)
	require.NoError(t, f.client.Validate(t.Context(), fixtureType, testMaterial()), "bind still usable")
	requireBindOpen(t, done)

	stop()
	awaitSignal(t, done, "BindDone after stop")
	requireFencedAfterBindDone(t, f)
	require.Equal(t, done, f.client.BindDone(), "one-shot: the same closed channel for this client")
}

type bindDoneCase struct {
	name        string
	independent bool // The peer does its own fencing, so only the host side can observe the loss.
	lifetime    bool // Give the client a lifetime the test can end, as go-plugin does at process exit.
	trigger     func(t *testing.T, f *brokerFixture, peer *independentPairPeer, stop, endLifetime func())
}

func TestBindDoneClosesOnEveryRetirementAfterTheFence(t *testing.T) {
	for _, tc := range []bindDoneCase{
		{name: "host stop", trigger: func(_ *testing.T, _ *brokerFixture, _ *independentPairPeer, stop, _ func()) { stop() }},
		{name: "primary connection ended", independent: true,
			trigger: func(t *testing.T, f *brokerFixture, _ *independentPairPeer, _, _ func()) {
				require.NoError(t, f.conn.Close())
			}},
		{name: "plugin closes only its callback connection", independent: true,
			trigger: func(t *testing.T, f *brokerFixture, peer *independentPairPeer, _, _ func()) {
				conn := awaitValue(t, peer.callback, "independent peer's proven callback")
				require.NoError(t, conn.Close())
				// The primary connection is still healthy: only the host's own
				// observation of the callback connection can have ended the bind.
				_, err := f.wire.Validate(t.Context(), &pb.TypedMaterial{Version: contract.CredentialWire, TypeId: fixtureType,
					Material: &pb.Material{Fields: testMaterial()}})
				require.NoError(t, err)
			}},
		{name: "SDK plugin closes only its callback connection",
			trigger: func(t *testing.T, f *brokerFixture, _ *independentPairPeer, _, _ func()) {
				callback := f.manager.callbackClient()
				require.NotNil(t, callback)
				conn, ok := callback.conn.(*grpc.ClientConn)
				require.True(t, ok, "expected broker gRPC connection, got %T", callback.conn)
				require.NoError(t, conn.Close())
			}},
		{name: "refused renegotiation",
			trigger: func(t *testing.T, f *brokerFixture, _ *independentPairPeer, _, _ func()) {
				_, err := f.client.Negotiate(t.Context(), []protocol.Feature{"credential.unknown.v1"})
				require.Equal(t, codes.InvalidArgument, status.Code(err))
			}},
		{name: "plugin process closed",
			trigger: func(_ *testing.T, f *brokerFixture, _ *independentPairPeer, _, _ func()) { f.retire() }},
		{name: "process lifetime ended", lifetime: true,
			trigger: func(_ *testing.T, _ *brokerFixture, _ *independentPairPeer, _, end func()) { end() }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var f *brokerFixture
			var peer *independentPairPeer
			if tc.independent {
				f, peer = independentPairFixture(t, nil, brokerConfig{})
			} else {
				clock := timeutil.NewFakeClock()
				f = newBrokerFixture(t, clock, testOpts(clock))
				handshake(t, f.client)
			}
			endLifetime := func() {}
			if tc.lifetime {
				ctx, cancel := context.WithCancel(f.client.lifetime)
				t.Cleanup(cancel)
				f.client.lifetime, endLifetime = ctx, cancel
			}
			stop, err := f.client.ServeCredentials(t.Context(), rejectCallbacks{})
			require.NoError(t, err)
			t.Cleanup(stop)
			done := f.client.BindDone()
			require.NotNil(t, done)
			requireBindOpen(t, done)
			tc.trigger(t, f, peer, stop, endLifetime)
			awaitSignal(t, done, "BindDone after "+tc.name)
			requireFencedAfterBindDone(t, f)
			require.Equal(t, done, f.client.BindDone())
		})
	}
}

func TestBindDoneConcurrentReadersSeeOneChannelAndTheClose(t *testing.T) {
	const readers = 32
	clock := timeutil.NewFakeClock()
	f := newBrokerFixture(t, clock, testOpts(clock))
	handshake(t, f.client)
	stop, err := f.client.ServeCredentials(t.Context(), rejectCallbacks{})
	require.NoError(t, err)
	t.Cleanup(stop)
	want := f.client.BindDone()
	started, closed, mismatched := make(chan struct{}, readers), make(chan struct{}, readers), make(chan struct{}, readers)
	var wg sync.WaitGroup
	for range readers {
		wg.Add(1)
		go func() { // Reports through channels only: never touches t.
			defer wg.Done()
			for range 50 {
				if f.client.BindDone() != want {
					mismatched <- struct{}{}
				}
			}
			started <- struct{}{}
			<-f.client.BindDone()
			closed <- struct{}{}
		}()
	}
	for range readers {
		awaitSignal(t, started, "reader finished its reads")
	}
	require.Empty(t, mismatched)
	stop()
	for range readers {
		awaitSignal(t, closed, "reader released by the close")
	}
	wg.Wait()
	require.Empty(t, mismatched)
}

func TestBindDoneAddsNoGoroutinesAcrossBindCycles(t *testing.T) {
	const cycles = 100
	cycle := func(t *testing.T) {
		clock := timeutil.NewFakeClock()
		f := newBrokerFixture(t, clock, testOpts(clock))
		handshake(t, f.client)
		stop, err := f.client.ServeCredentials(t.Context(), rejectCallbacks{})
		require.NoError(t, err)
		done := f.client.BindDone()
		for range 10 {
			require.Equal(t, done, f.client.BindDone())
		}
		stop()
		awaitSignal(t, done, "BindDone after stop")
	}
	// Torn-down fixtures finish unwinding asynchronously: wait for the count to
	// fall to the allowance, bounded by the deadlock watchdog.
	settled := func(limit int) int {
		deadline := time.Now().Add(testWatchdog)
		n := runtime.NumGoroutine()
		for n > limit && time.Now().Before(deadline) {
			time.Sleep(time.Millisecond)
			n = runtime.NumGoroutine()
		}
		return n
	}
	t.Run("warm-up", cycle)
	baseline := runtime.NumGoroutine()
	for i := range cycles {
		t.Run(fmt.Sprintf("cycle-%d", i), cycle)
	}
	const slack = 5
	require.LessOrEqual(t, settled(baseline+slack), baseline+slack,
		"goroutines after %d bind/retire cycles, baseline %d", cycles, baseline)
}
