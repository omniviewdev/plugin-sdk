package credential //nolint:testpackage // Drive the private readiness wait and the real bind with Ready held back.

import (
	"context"
	"encoding/json"
	"errors"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/balancer"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/connectivity"
	"google.golang.org/grpc/resolver"
	"google.golang.org/grpc/serviceconfig"
	"google.golang.org/grpc/status"

	"github.com/omniviewdev/plugin-sdk/pkg/utils/timeutil"
)

// scriptedConn scripts the states a ClientConn publishes. A wait consumes exactly one scripted state
// and nothing depends on elapsed time. Like grpc, it refuses to wait on a context which has ended,
// and it records the context error each wait received.
type scriptedConn struct {
	state   connectivity.State
	script  []connectivity.State
	block   bool          // After the script: wait for the context, like a ClientConn whose state stays.
	waiting chan struct{} // Receives once when a wait blocks.
	waits   []connectivity.State
	waitErr []error
}

func (s *scriptedConn) GetState() connectivity.State { return s.state }

func (s *scriptedConn) WaitForStateChange(ctx context.Context, from connectivity.State) bool {
	s.waits = append(s.waits, from)
	s.waitErr = append(s.waitErr, ctx.Err())
	if ctx.Err() != nil {
		return false
	}
	if len(s.script) != 0 {
		s.state, s.script = s.script[0], s.script[1:]
		return true
	}
	if s.block {
		s.waiting <- struct{}{}
		<-ctx.Done()
	}
	return false
}

func observerFor(original context.Context) *dialObserver { return &dialObserver{first: original} }

func TestAwaitReadyWaitsForPublishedReady(t *testing.T) {
	ended, end := context.WithCancel(t.Context())
	end()
	expired, expire := context.WithCancel(t.Context())
	expire()
	for _, tc := range []struct {
		name     string
		conn     scriptedConn
		wait     context.Context
		original context.Context
		waits    []connectivity.State
		final    connectivity.State
	}{
		{"lagging state catches up", scriptedConn{state: connectivity.Connecting,
			script: []connectivity.State{connectivity.Ready}}, t.Context(), t.Context(),
			[]connectivity.State{connectivity.Connecting}, connectivity.Ready},
		{"a failure ends the wait", scriptedConn{state: connectivity.Connecting,
			script: []connectivity.State{connectivity.TransientFailure, connectivity.Ready}}, t.Context(), t.Context(),
			[]connectivity.State{connectivity.Connecting}, connectivity.TransientFailure},
		{"idle is never waited on", scriptedConn{state: connectivity.Idle,
			script: []connectivity.State{connectivity.Ready}}, t.Context(), t.Context(), nil, connectivity.Idle},
		{"a failed connection is never waited on", scriptedConn{state: connectivity.TransientFailure,
			script: []connectivity.State{connectivity.Ready}}, t.Context(), t.Context(), nil,
			connectivity.TransientFailure},
		// The fake checks the context it receives: a wait which dropped the bind deadline would be
		// handed a live context here, consume the scripted Ready and fail the final-state check.
		{"expired wait context", scriptedConn{state: connectivity.Connecting,
			script: []connectivity.State{connectivity.Ready}}, expired, t.Context(),
			[]connectivity.State{connectivity.Connecting}, connectivity.Connecting},
		{"already ready", scriptedConn{state: connectivity.Ready}, t.Context(), t.Context(), nil, connectivity.Ready},
		{"shutdown is final", scriptedConn{state: connectivity.Shutdown,
			script: []connectivity.State{connectivity.Ready}}, t.Context(), t.Context(), nil, connectivity.Shutdown},
		{"ended socket is never waited on", scriptedConn{state: connectivity.Connecting,
			script: []connectivity.State{connectivity.Ready}}, t.Context(), ended, nil, connectivity.Connecting},
		{"missing socket is never waited on", scriptedConn{state: connectivity.Connecting,
			script: []connectivity.State{connectivity.Ready}}, t.Context(), nil, nil, connectivity.Connecting},
	} {
		t.Run(tc.name, func(t *testing.T) {
			observerFor(tc.original).awaitReady(tc.wait, &tc.conn)
			require.Equal(t, tc.waits, tc.conn.waits)
			require.Equal(t, tc.final, tc.conn.GetState())
			if tc.wait == expired {
				require.Len(t, tc.conn.waitErr, 1)
				require.Error(t, tc.conn.waitErr[0], "the wait was not given the expired context")
			}
		})
	}
}

// A wait blocked on a connecting connection must end when the original socket ends, so a callback
// transport lost in that window fails the bind at once (Unavailable, from observe) rather than at
// the bind deadline, and when the caller gives up. Either way the wait leaves nothing running.
func TestAwaitReadyEndsWhenTheOriginalSocketEndsOrTheCallerGivesUp(t *testing.T) {
	for _, end := range []string{"original socket ends", "caller context ends"} {
		t.Run(end, func(t *testing.T) {
			original, endOriginal := context.WithCancel(t.Context())
			defer endOriginal()
			caller, endCaller := context.WithCancel(t.Context())
			defer endCaller()
			conn := &scriptedConn{state: connectivity.Connecting, block: true, waiting: make(chan struct{}, 1)}
			done := make(chan struct{})
			go func() {
				defer close(done)
				observerFor(original).awaitReady(caller, conn)
			}()
			awaitSignal(t, conn.waiting, "the wait to block on a connecting connection")
			if end == "original socket ends" {
				endOriginal()
			} else {
				endCaller()
			}
			awaitSignal(t, done, "the wait to end")
			require.Equal(t, []connectivity.State{connectivity.Connecting}, conn.waits)
		})
	}
}

// The tests below force the publication gap on a real callback ClientConn inside the real bind. A
// pick_first wrapper splits the one {Ready, picker} update into {Connecting, ready picker}, which
// already lets the proof RPC complete, and publishes Ready only when the test releases it: the
// observable sequence of grpc-go's picker-before-state ordering, held open. A test may hold another
// state over the ready picker: the RPCs complete on a connection which reports that state.
type readyGate struct {
	lag       connectivity.State // What is published over the ready picker.
	installed chan struct{}
	release   chan struct{}
	published chan struct{}
	once      sync.Once
}

func (g *readyGate) open() { g.once.Do(func() { close(g.release) }) }

// One-shot, selected by the registered wrappers. Inert until a test arms it.
var armedGate atomic.Pointer[readyGate] //nolint:gochecknoglobals // Process-wide gRPC registries select it.

type gapBuilder struct{ balancer.Builder }

func (b gapBuilder) Build(cc balancer.ClientConn, opts balancer.BuildOptions) balancer.Balancer {
	return b.Builder.Build(&gapConn{ClientConn: cc}, opts)
}

func (b gapBuilder) ParseConfig(c json.RawMessage) (serviceconfig.LoadBalancingConfig, error) {
	parser, ok := b.Builder.(balancer.ConfigParser)
	if !ok {
		return nil, errors.New("pick_first no longer parses its config")
	}
	return parser.ParseConfig(c)
}

type gapConn struct{ balancer.ClientConn }

func (c *gapConn) UpdateState(s balancer.State) {
	if s.ConnectivityState == connectivity.Ready {
		if g := armedGate.Swap(nil); g != nil {
			c.ClientConn.UpdateState(balancer.State{ConnectivityState: g.lag, Picker: s.Picker})
			close(g.installed)
			go func() {
				<-g.release
				c.ClientConn.UpdateState(s)
				close(g.published)
			}()
			return
		}
	}
	c.ClientConn.UpdateState(s)
}

// grpc parses its empty default service config, and so captures the stock pick_first builder, in its
// own init. Only a service config parsed later sees the wrapper: the passthrough resolver supplies
// one while a gate is armed.
type gapResolverBuilder struct{ resolver.Builder }

func (b gapResolverBuilder) Build(
	target resolver.Target, cc resolver.ClientConn, opts resolver.BuildOptions,
) (resolver.Resolver, error) {
	if armedGate.Load() != nil {
		cc = &gapResolverConn{ClientConn: cc}
	}
	return b.Builder.Build(target, cc, opts)
}

type gapResolverConn struct{ resolver.ClientConn }

func (c *gapResolverConn) UpdateState(s resolver.State) error {
	s.ServiceConfig = c.ParseServiceConfig(`{"loadBalancingConfig":[{"pick_first":{}}]}`)
	return c.ClientConn.UpdateState(s)
}

// grpc documents balancer.Register and resolver.Register as init-time only and not thread-safe, so the
// wrappers are registered here, before any test runs, never lazily by whichever test arms a gate first. They
// stay inert until a gate is armed: the balancer wrapper only forwards, and the resolver wrapper acts only
// while a gate is armed.
//
//nolint:gochecknoinits // The gRPC registries accept registrations only during initialization.
func init() {
	if inner := balancer.Get("pick_first"); inner != nil {
		balancer.Register(gapBuilder{inner})
	}
	if inner := resolver.Get("passthrough"); inner != nil {
		resolver.Register(gapResolverBuilder{inner})
	}
}

func wrappersRegistered() bool {
	_, balancerWrapped := balancer.Get("pick_first").(gapBuilder)
	_, resolverWrapped := resolver.Get("passthrough").(gapResolverBuilder)
	return balancerWrapped && resolverWrapped
}

// An armed gate holds back the first connection which starts connecting while it is armed, whichever test
// made that connection: no test in this package may run in parallel with one which arms a gate, and none does.
func armGap(t *testing.T, lag connectivity.State) *readyGate {
	t.Helper()
	if !wrappersRegistered() {
		t.Fatal("the gRPC pick_first or passthrough builder was not wrapped at init")
	}
	g := &readyGate{lag: lag, installed: make(chan struct{}), release: make(chan struct{}),
		published: make(chan struct{})}
	armedGate.Store(g)
	t.Cleanup(func() { armedGate.CompareAndSwap(g, nil); g.open() })
	return g
}

// The registries are initialization-time only, so the wrappers must already be in place when the first
// test of the process starts, and inert until a gate is armed.
func TestGapWrappersAreRegisteredAtInit(t *testing.T) {
	if !wrappersRegistered() {
		t.Fatal("the gate's gRPC wrappers were not registered by init")
	}
	if armedGate.Load() != nil {
		t.Fatal("a gate was armed before any test asked for one")
	}
}

// Only a hang guard for the state barriers below, never a verdict.
const gapWatchdog = 10 * time.Second

// Each end of a bind waits under its own frame.
const (
	pluginWaits = "bindingServer).connect("
	hostWaits   = "PluginClient).ServeCredentials("
)

func inAwaitReady(caller string) bool {
	buf := make([]byte, 4<<20)
	for g := range strings.SplitSeq(string(buf[:runtime.Stack(buf, true)]), "\n\n") {
		if strings.Contains(g, "dialObserver).awaitReady(") && strings.Contains(g, caller) {
			return true
		}
	}
	return false
}

type served struct {
	stop func()
	err  error
}

// untilWaitOrReturn is a state barrier: caller's goroutine is inside the readiness wait, or the
// host's ServeCredentials has returned.
func untilWaitOrReturn(t *testing.T, ch <-chan served, caller string) (bool, served) {
	t.Helper()
	deadline := time.Now().Add(gapWatchdog)
	for {
		select {
		case r := <-ch:
			return false, r
		default:
		}
		if inAwaitReady(caller) {
			return true, served{}
		}
		if time.Now().After(deadline) {
			t.Fatal("neither the readiness wait nor a bind result was observed")
		}
		runtime.Gosched()
	}
}

func untilWaitLeft(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(gapWatchdog)
	for inAwaitReady(pluginWaits) {
		if time.Now().After(deadline) {
			t.Fatal("a goroutine is still inside the readiness wait")
		}
		runtime.Gosched()
	}
}

// untilClosed is a state barrier: the plugin's binding has been closed. The host's bind result does not
// order the plugin's own handler. With the primary connection closed or the host cancelled, the host sees
// the failure at once while the handler is still on its way from the end of the wait to its close.
func untilClosed(t *testing.T, b *pluginBinding) {
	t.Helper()
	deadline := time.Now().Add(gapWatchdog)
	for {
		b.mu.RLock()
		closed := b.closed
		b.mu.RUnlock()
		if closed {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the plugin never closed its binding")
		}
		runtime.Gosched()
	}
}

func forcedGap(ctx context.Context, t *testing.T) (*brokerFixture, *readyGate, <-chan served) {
	t.Helper()
	clock := timeutil.NewFakeClock()
	f := newBrokerFixture(t, clock, testOpts(clock))
	handshake(t, f.client)
	g := armGap(t, connectivity.Connecting)
	ch := make(chan served, 1)
	go func() {
		stop, err := f.client.ServeCredentials(ctx, rejectCallbacks{})
		ch <- served{stop, err}
	}()
	awaitSignal(t, g.installed, "ready picker installed while the published state lags")
	return f, g, ch
}

// Removing the readiness wait from the bind passes every unit test above. This one fails it with the
// symptom of the original CI failure: the bind returns Unavailable while Ready is still unpublished.
func TestBindWaitsForReadyPublicationOnTheRealCallbackConnection(t *testing.T) {
	f, g, ch := forcedGap(t.Context(), t)
	inWait, r := untilWaitOrReturn(t, ch, pluginWaits)
	if !inWait {
		t.Fatalf("bind returned while Ready was still unpublished: stop=%t code=%s", r.stop != nil, status.Code(r.err))
	}
	if f.manager.callbackClient() != nil {
		t.Fatal("the callback client was published before Ready")
	}
	g.open()
	r = awaitValue(t, ch, "bind result")
	awaitSignal(t, g.published, "Ready publication")
	if r.err != nil || r.stop == nil || f.manager.callbackClient() == nil {
		t.Fatalf("bind did not complete after Ready was published: code=%s", status.Code(r.err))
	}
	r.stop()
}

// The host observes its primary connection at the end of the bind, and the same gap is open there:
// every RPC which negotiates and binds can finish before that connection publishes Ready.
func TestServeCredentialsWaitsForReadyPublicationOnTheRealPrimaryConnection(t *testing.T) {
	clock := timeutil.NewFakeClock()
	g := armGap(t, connectivity.Connecting) // Before the dial, so that the gate takes the primary connection.
	f := newBrokerFixture(t, clock, testOpts(clock))
	handshake(t, f.client)
	awaitSignal(t, g.installed, "ready picker installed while the published state lags")
	require.Equal(t, connectivity.Connecting, f.conn.GetState())
	ch := make(chan served, 1)
	go func() {
		stop, err := f.client.ServeCredentials(t.Context(), rejectCallbacks{})
		ch <- served{stop, err}
	}()
	inWait, r := untilWaitOrReturn(t, ch, hostWaits)
	if !inWait {
		t.Fatalf("bind returned while Ready was still unpublished: stop=%t code=%s", r.stop != nil, status.Code(r.err))
	}
	g.open()
	r = awaitValue(t, ch, "bind result")
	awaitSignal(t, g.published, "Ready publication")
	require.NoError(t, r.err)
	require.NotNil(t, r.stop)
	r.stop()
}

// Only Connecting is the publication gap. A primary connection which reports that it is idle or
// failing is lost to the bind, even while its original socket is still open: the bind is refused,
// not waited out to its deadline.
func TestServeCredentialsRefusesALostPrimaryConnectionAtOnce(t *testing.T) {
	for _, state := range []connectivity.State{connectivity.Idle, connectivity.TransientFailure} {
		t.Run(state.String(), func(t *testing.T) {
			clock := timeutil.NewFakeClock()
			g := armGap(t, state)
			f := newBrokerFixture(t, clock, testOpts(clock))
			handshake(t, f.client)
			awaitSignal(t, g.installed, "ready picker installed under a lost state")
			require.Equal(t, state, f.conn.GetState())
			stop, err := f.client.ServeCredentials(t.Context(), rejectCallbacks{})
			require.Equal(t, codes.Unauthenticated, status.Code(err))
			require.Nil(t, stop)
		})
	}
}

// An interruption during the wait fails the bind closed, leaves no goroutine in the wait, and a
// Ready published afterwards publishes nothing.
func TestBindInterruptedWhileWaitingForReadyFailsClosed(t *testing.T) {
	for _, mode := range []string{"host cancels", "plugin retires its binding", "primary connection closes"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			f, g, ch := forcedGap(ctx, t)
			inWait, r := untilWaitOrReturn(t, ch, pluginWaits)
			if !inWait {
				t.Fatalf("bind returned without waiting: code=%s", status.Code(r.err))
			}
			switch mode {
			case "host cancels":
				cancel()
			case "plugin retires its binding":
				_ = f.manager.binding.close()
			default:
				_ = f.conn.Close()
			}
			r = awaitValue(t, ch, "bind result")
			untilWaitLeft(t)
			untilClosed(t, &f.manager.binding)
			g.open() // Ready is published only now, after the interruption.
			awaitSignal(t, g.published, "late Ready publication")
			f.manager.binding.mu.RLock()
			closed, kept := f.manager.binding.closed, f.manager.binding.conn != nil
			f.manager.binding.mu.RUnlock()
			if r.err == nil || r.stop != nil || f.manager.callbackClient() != nil || !closed || kept {
				t.Fatal("an interrupted wait published or kept a binding")
			}
			if mode != "primary connection closes" {
				_, again := f.client.ServeCredentials(t.Context(), rejectCallbacks{})
				if status.Code(again) != codes.FailedPrecondition {
					t.Fatalf("a second bind was not refused as terminal: %v", again)
				}
			}
		})
	}
}
