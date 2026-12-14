package credential //nolint:testpackage // Order the host fence against the SDK's private final checks.

import (
	"context"
	"io"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/stats"
	"google.golang.org/grpc/tap"

	"github.com/omniviewdev/plugin-sdk/pkg/utils/timeutil"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/credential"
)

// Order barrier for Fence: it is synchronous, so the channel is already closed
// when it returns, not merely soon.
func requireBindClosed(t *testing.T, done <-chan struct{}) {
	t.Helper()
	select {
	case <-done:
	default:
		t.Fatal("BindDone was still open when Fence returned")
	}
}

// fenceReturns runs Fence on its own goroutine so that a Fence which waited for
// something the test releases only afterwards fails by watchdog, not by hanging.
func fenceReturns(t *testing.T, p *PluginClient, event string) {
	t.Helper()
	returned := make(chan struct{})
	go func() {
		p.Fence()
		close(returned)
	}()
	awaitSignal(t, returned, event)
}

// Fence retires the generation first, then closes BindDone, and returns only
// after both. The test holds the generation's lock, so the retirement cannot
// finish: Fence has to be parked in it, with BindDone still open. A Fence that
// closed BindDone first, or that retired in the background and returned, would
// not be parked there.
func TestFenceRetiresTheGenerationBeforeBindDoneClosesAndBeforeItReturns(t *testing.T) {
	clock := timeutil.NewFakeClock()
	f := newBrokerFixture(t, clock, testOpts(clock))
	handshake(t, f.client)
	stop, err := f.client.ServeCredentials(t.Context(), rejectCallbacks{})
	require.NoError(t, err)
	t.Cleanup(stop)
	g, done := f.client.currentBind(), f.client.BindDone()
	require.NotNil(t, g)

	g.mu.Lock()
	unlock := sync.OnceFunc(g.mu.Unlock)
	t.Cleanup(unlock)
	fenced := make(chan struct{})
	go func() {
		f.client.Fence()
		close(fenced)
	}()
	awaitDeliveryMutex(t, "credential.(*bindGeneration).retire(", "credential.(*PluginClient).Fence(")
	select {
	case <-done:
		t.Fatal("BindDone was closed before the generation was retired")
	default:
	}
	select {
	case <-fenced:
		t.Fatal("Fence returned before the generation was retired")
	default:
	}
	unlock()
	awaitSignal(t, fenced, "Fence returned once the generation could be retired")
	requireBindClosed(t, done)
	require.Error(t, g.lifetime.Err(), "the generation is retired when Fence returns")
}

// The measured window: a HostService handler has returned its lease and the
// reply has not yet passed the SDK's final check. A barrier in the synchronous
// telemetry that precedes that check holds the adapter there. Without a fence
// the same reply is delivered; with one it is refused, and the SDK's copy wiped.
func TestFenceRefusesAReplyTheHostHandlerAlreadyReturned(t *testing.T) {
	for _, tc := range []struct {
		name              string
		middleware, fence bool
	}{
		{"without-a-fence-the-same-reply-is-delivered", false, false},
		{"fenced", false, true},
		{"without-a-fence-through-middleware", true, false},
		{"fenced-through-middleware", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) { checkFenceBeforePublication(t, tc.middleware, tc.fence) })
	}
}

func checkFenceBeforePublication(t *testing.T, withMiddleware, fence bool) {
	t.Helper()
	master := callbackTestLease()
	master.ParentLeases = [][]byte{[]byte("parent-" + canary)}
	var returned, held atomic.Pointer[[][]byte]
	host := &releasingHost{}
	host.get = func(context.Context, []byte) (Lease, error) {
		l := privateLease(master) // A copy per call, wiped as soon as the SDK releases it.
		parts := leaseBytes(l)
		returned.Store(&parts)
		return l, nil
	}
	host.onRelease = func(l Lease) { l.Wipe() }
	var middleware grpc.UnaryServerInterceptor
	if withMiddleware {
		// Middleware sees the SDK's reply and can keep aliases of its bytes.
		middleware = func(ctx context.Context, in any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
			out, err := next(ctx, in)
			if r, ok := out.(*pb.LeaseReply); ok && err == nil && info.FullMethod == pb.CredentialHost_Get_FullMethodName {
				parts := ownershipBytes(r)
				held.Store(&parts)
			}
			return out, err
		}
	}
	var current atomic.Pointer[ownershipAttempt]
	call := &ownershipAttempt{done: make(chan struct{})}
	current.Store(call)
	observed := grpc.StatsHandler(ownershipStats{method: pb.CredentialHost_Get_FullMethodName, current: &current})
	f := heldCallbackFixture(t, timeutil.NewFakeClock(), host, middleware, observed)
	bind := f.client.BindDone()
	entered, release := holdServerRefusal(t, pb.CredentialHost_Get_FullMethodName)
	defer release()
	result := make(chan rawLeaseResult, 1)
	go func() {
		result <- rawLeaseGet(t.Context(), f.manager.callbackClient().conn, serverSourceRequest().GetSourceRef())
	}()

	span := awaitValue(t, entered, "the reply reached the synchronous telemetry that precedes publication")
	require.Equal(t, []attribute.KeyValue{attribute.Int(codeAttribute, int(codes.OK))}, span.Attributes(),
		"the first check passed: the reply is inside the window that the fence closes")
	require.Equal(t, int32(1), host.releases.Load(), "the SDK was already done with the host's value")
	require.True(t, erasedServerBytes(*returned.Load()), "the host wiped its copy when released")
	if withMiddleware {
		want := [][]byte{[]byte(canary), []byte("lease-" + canary), []byte("parent-" + canary)}
		require.Equal(t, want, *held.Load(), "the SDK's reply shares nothing with the host's wiped copy")
	}
	requireBindOpen(t, bind)
	if fence {
		f.client.Fence()
		requireBindClosed(t, bind)
		require.Nil(t, f.client.currentBind(), "no new protected call is admitted")
	}
	release()
	got := awaitValue(t, result, "raw Get outcome")

	require.Equal(t, int32(1), host.releases.Load(), "released once, however the call ended")
	require.Equal(t, testMaterial(), master.Material, "the host's own storage is untouched")
	if !fence {
		require.NoError(t, got.err)
		requireDeliveredLease(t, got.reply)
		requireBindOpen(t, bind)
		return
	}
	require.Nil(t, got.reply, "no material reaches the plugin")
	wantFailure{code: codes.Unauthenticated}.wire(t, got.err, got.trailer)
	if withMiddleware {
		// A real socket does not order the SDK's wipe before this goroutine's reads.
		// The server's End does: it follows the handler and its final status.
		awaitSignal(t, call.done, "the server finished the call")
		require.True(t, erasedServerBytes(*held.Load()), "the SDK's copy of the reply was wiped")
	}
}

// Captures the host client's own copy of an issuer reply, at the point where
// gRPC hands it to the SDK and before any later check can wipe it.
type replyCapture struct {
	grpc.ClientConnInterface
	replies chan [][]byte
}

func (c replyCapture) Invoke(ctx context.Context, method string, args, reply any, opts ...grpc.CallOption) error {
	err := c.ClientConnInterface.Invoke(ctx, method, args, reply, opts...)
	if r, ok := reply.(*pb.IssueResult); ok && err == nil {
		c.replies <- ownershipBytes(r)[:2] // The token and the state: this fixture negotiates no revocation handle.
	}
	return err
}

// The other direction: the plugin's issuer reply has been received by the host
// client and has not yet passed the SDK's final check on its way to the host's
// caller.
func TestFenceRefusesAnIssuerResultTheHostClientAlreadyReceived(t *testing.T) {
	for _, fence := range []bool{false, true} {
		name := "without-a-fence-the-same-result-is-delivered"
		if fence {
			name = "fenced"
		}
		t.Run(name, func(t *testing.T) { checkFenceBeforeIssuerResult(t, fence) })
	}
}

func checkFenceBeforeIssuerResult(t *testing.T, fence bool) {
	t.Helper()
	clock := timeutil.NewFakeClock()
	f := newBrokerFixture(t, clock, testOpts(clock))
	handshake(t, f.client)
	stop, err := f.client.ServeCredentials(t.Context(), rejectCallbacks{})
	require.NoError(t, err)
	t.Cleanup(stop)
	replies := make(chan [][]byte, 1)
	f.client.rpc = pb.NewCredentialPluginClient(&credentialConn{
		ClientConnInterface: replyCapture{f.conn, replies}, client: f.client,
	})
	entered, resume := holdCredentialReceipt(t, pb.CredentialPlugin_Issue_FullMethodName)
	defer resume()
	type outcome struct {
		result IssueResult
		err    error
	}
	done := make(chan outcome, 1)
	go func() {
		v, issueErr := f.client.Issue(t.Context(), testIssue())
		done <- outcome{v, issueErr}
	}()

	awaitSignal(t, entered, "the issuer's reply reached the host's terminal telemetry")
	held := awaitValue(t, replies, "the host client's copy of the issuer reply")
	require.Equal(t, [][]byte{[]byte(canary), []byte(canary)}, held, "intact inside the window")
	bind := f.client.BindDone()
	requireBindOpen(t, bind)
	if fence {
		f.client.Fence()
		requireBindClosed(t, bind)
	}
	resume()
	got := awaitValue(t, done, "Issue outcome")

	if !fence {
		require.NoError(t, got.err)
		lease, ok := got.result.(IssuedLease)
		require.True(t, ok, "expected an issued lease, got %T", got.result)
		require.Equal(t, testMaterial(), lease.Material)
		lease.Material.Wipe()
		return
	}
	require.Nil(t, got.result, "no result is published to the host's caller")
	wantFailure{code: codes.Unauthenticated}.host(t, got.err)
	require.True(t, erasedServerBytes(held), "the SDK's copy of the reply was wiped")
}

// A host handler that ignores its context, a Watch subscription and an in-flight
// plugin call are all outstanding when the host fences. Fence waits for none of
// them: each is released only after Fence has returned, so a Fence that waited
// would hang until the watchdog. Stop on this callback server does wait for its
// handlers; that is the slow teardown Fence is separate from.
func TestFenceDoesNotWaitForInFlightHostHandlers(t *testing.T) {
	wait := workerSignals(t)
	master := callbackTestLease()
	master.ParentLeases = [][]byte{[]byte("parent-" + canary)}
	entered, canceled, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	subscribed, unsubscribed := make(chan struct{}), make(chan struct{})
	var gets atomic.Int32
	host := &releasingHost{}
	host.get = func(ctx context.Context, _ []byte) (Lease, error) {
		gets.Add(1)
		close(entered)
		if err := wait(ctx.Done(), "the fence cancels the parked handler's context"); err != nil {
			return Lease{}, err
		}
		close(canceled)
		// A handler the SDK cannot stop: it runs on until the test releases it.
		if err := wait(release, "the test releases the parked handler"); err != nil {
			return Lease{}, err
		}
		return privateLease(master), nil
	}
	closeWatch := sync.OnceFunc(func() { close(unsubscribed) })
	host.watch = func(context.Context, []byte) (Replacement, ReplacementStream, error) {
		close(subscribed)
		return Replacement{Revision: 1, Status: StatusActive}, callbackTestUpdates{
			recv: func() (Replacement, error) {
				if err := wait(unsubscribed, "the SDK closes the host's subscription"); err != nil {
					return Replacement{}, err
				}
				return Replacement{}, io.EOF
			},
			close: func() error { closeWatch(); return nil },
		}, nil
	}
	f := heldCallbackFixture(t, timeutil.NewFakeClock(), host, nil)
	conn, ref := f.manager.callbackClient().conn, serverSourceRequest().GetSourceRef()
	f.client.mu.RLock()
	stop := f.client.binding.stop
	f.client.mu.RUnlock()
	watch, err := pb.NewCredentialHostClient(conn).Watch(t.Context(), serverSourceRequest())
	require.NoError(t, err)
	snapshot, err := recvBoundWatch(t, watch, "the Watch snapshot")
	require.NoError(t, err)
	require.Equal(t, uint64(1), snapshot.GetRevision())
	awaitSignal(t, subscribed, "the host subscribed")
	parked := make(chan rawLeaseResult, 1)
	go func() { parked <- rawLeaseGet(t.Context(), conn, ref) }()
	awaitSignal(t, entered, "the host handler is parked")
	bind := f.client.BindDone()
	requireBindOpen(t, bind)

	fenceReturns(t, f.client, "Fence returned while a host handler and a subscription were outstanding")
	requireBindClosed(t, bind)
	awaitSignal(t, canceled, "the fence canceled the parked handler's context")
	awaitSignal(t, unsubscribed, "the fence ended the host's Watch subscription")
	item, err := recvBoundWatch(t, watch, "the Watch stream after the fence")
	require.Nil(t, item)
	wantFailure{code: codes.Unauthenticated}.wire(t, err, watch.Trailer())
	late := rawLeaseGet(t.Context(), conn, ref)
	require.Nil(t, late.reply)
	wantFailure{code: codes.Unauthenticated}.wire(t, late.err, late.trailer)
	require.Equal(t, int32(1), gets.Load(), "a callback after the fence never reaches the host")
	require.Zero(t, host.releases.Load(), "the parked handler has not returned a lease yet")

	close(release)
	first := awaitValue(t, parked, "the parked Get after its handler returned")
	require.Nil(t, first.reply, "its reply is refused although the handler returned a lease")
	wantFailure{code: codes.Unauthenticated}.wire(t, first.err, first.trailer)
	require.Equal(t, int32(1), host.releases.Load())
	stopped := make(chan struct{})
	go func() {
		stop()
		stop()
		close(stopped)
	}()
	awaitSignal(t, stopped, "the idempotent stop after the fence")
}

func TestFenceDoesNotWaitForAnInFlightPluginCall(t *testing.T) {
	clock := timeutil.NewFakeClock()
	wait := workerSignals(t)
	entered, release := make(chan struct{}), make(chan struct{})
	opts := testOpts(clock)
	opts.Issuers[0].Issue = func(context.Context, IssueRequest) (IssueResult, error) {
		close(entered)
		if err := wait(release, "the test releases the parked issuer"); err != nil {
			return nil, err
		}
		return Issued(testMaterial(), Static()), nil
	}
	f := newBrokerFixture(t, clock, opts)
	handshake(t, f.client)
	stop, err := f.client.ServeCredentials(t.Context(), rejectCallbacks{})
	require.NoError(t, err)
	t.Cleanup(stop)
	type outcome struct {
		result IssueResult
		err    error
	}
	done := make(chan outcome, 1)
	go func() {
		v, issueErr := f.client.Issue(t.Context(), testIssue())
		done <- outcome{v, issueErr}
	}()
	awaitSignal(t, entered, "the plugin's issuer is parked")

	fenceReturns(t, f.client, "Fence returned while the plugin's issuer was parked")
	got := awaitValue(t, done, "Issue after the fence, while the plugin's issuer is still parked")
	require.Nil(t, got.result)
	wantFailure{code: codes.Unauthenticated}.host(t, got.err)
	close(release)
}

// A Fence that lands while ServeCredentials is still binding must leave no live
// bind behind, even though the plugin has accepted and holds its callback.
func TestFenceEndsABindThatIsStillBeingEstablished(t *testing.T) {
	clock := timeutil.NewFakeClock()
	wait := workerSignals(t)
	accepted, release := make(chan struct{}), make(chan struct{})
	resume := sync.OnceFunc(func() { close(release) })
	defer resume()
	hold := func(ctx context.Context, in any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
		out, err := next(ctx, in)
		if err != nil || info.FullMethod != pb.CredentialBinding_Bind_FullMethodName {
			return out, err
		}
		close(accepted) // The plugin accepted and proved its callback; the host has no reply yet.
		if err = wait(release, "the test releases the held Bind reply"); err != nil {
			return nil, err
		}
		return out, nil
	}
	f := configuredBrokerFixture(t, clock, testOpts(clock), brokerConfig{fixtureConfig: fixtureConfig{interceptor: hold}})
	handshake(t, f.client)
	type binding struct {
		stop func()
		err  error
	}
	done := make(chan binding, 1)
	go func() {
		stop, err := f.client.ServeCredentials(t.Context(), rejectCallbacks{})
		done <- binding{stop, err}
	}()
	awaitSignal(t, accepted, "the plugin accepted the bind and holds its reply")
	callback := f.manager.callbackClient()
	require.NotNil(t, callback, "the plugin holds a live callback")

	fenceReturns(t, f.client, "Fence returned while the bind was still being established")
	require.Nil(t, f.client.currentBind(), "an attempt that is fenced admits no protected call")
	resume()
	got := awaitValue(t, done, "ServeCredentials after the fence")
	require.Nil(t, got.stop, "no stop for a bind that never went live")
	require.Error(t, got.err)
	require.Nil(t, f.client.BindDone(), "a failed attempt is reported by its error, not as a lost bind")
	require.Nil(t, f.client.currentBind())
	waitCallbackClosed(t, callback)
	require.Nil(t, f.manager.callbackClient())
	requireBindRefusal(t, f.client, rejectCallbacks{}, codes.FailedPrecondition)
}

func TestFenceBeforeBindingMeansTheClientNeverBinds(t *testing.T) {
	clock := timeutil.NewFakeClock()
	f := newBrokerFixture(t, clock, testOpts(clock))
	handshake(t, f.client)
	f.client.Fence()
	f.client.Fence()
	requireBindRefusal(t, f.client, rejectCallbacks{}, codes.FailedPrecondition)
	require.Nil(t, f.client.BindDone())
	require.Nil(t, f.manager.callbackClient(), "no bind was offered to the plugin")

	// Metadata calls are not protected calls: a fenced client still answers them.
	_, err := f.client.Discover(t.Context(), fixtureIssuer)
	require.NoError(t, err)

	control := newBrokerFixture(t, clock, testOpts(clock))
	handshake(t, control.client)
	stop, err := control.client.ServeCredentials(t.Context(), rejectCallbacks{})
	require.NoError(t, err, "an identical client that was not fenced binds")
	t.Cleanup(stop)

	var absent *PluginClient
	absent.Fence()
}

// On a real ServeCredentials bind: the fence is in effect when Fence returns,
// the SDK starts the teardown itself, and the host's stop remains correct.
func TestFenceThenStopOnARealBind(t *testing.T) {
	clock := timeutil.NewFakeClock()
	var gets atomic.Int32
	host := &callbackTestHost{get: func(context.Context, []byte) (Lease, error) {
		gets.Add(1)
		return callbackTestLease(), nil
	}}
	f, raw := serverCallbackFixture(t, clock, host, nil)
	callback := f.manager.callbackClient()
	require.NotNil(t, callback)
	done := f.client.BindDone()
	requireBindOpen(t, done)

	f.client.Fence()
	requireBindClosed(t, done)
	requireFencedAfterBindDone(t, f)
	_, err := raw.Get(t.Context(), serverSourceRequest())
	require.Error(t, err)
	require.Zero(t, gets.Load(), "no callback reaches the host after the fence")

	waitCallbackClosed(t, callback) // The SDK tears the bind down by itself.
	f.client.mu.RLock()
	stop := f.client.binding.stop
	f.client.mu.RUnlock()
	stop()
	stop()
	f.client.Fence()
	requireBindClosed(t, done)
	require.Equal(t, done, f.client.BindDone(), "one channel, closed once")
}

// Fence, stop, the SDK's own follow-up teardown and a protected call race: the
// channel must close exactly once and the teardown run to completion.
func TestFenceAndStopAreSafeToRaceAndRepeat(t *testing.T) {
	const callers = 24
	clock := timeutil.NewFakeClock()
	f := newBrokerFixture(t, clock, testOpts(clock))
	handshake(t, f.client)
	stop, err := f.client.ServeCredentials(t.Context(), rejectCallbacks{})
	require.NoError(t, err)
	callback := f.manager.callbackClient()
	require.NotNil(t, callback)
	done := f.client.BindDone()
	start := make(chan struct{})
	var workers sync.WaitGroup
	for i := range callers {
		workers.Go(func() {
			<-start
			switch i % 3 {
			case 0:
				f.client.Fence()
			case 1:
				stop()
			default:
				f.client.Fence()
				stop()
			}
			_ = f.client.Validate(t.Context(), fixtureType, testMaterial()) // A protected call racing the retirement.
		})
	}
	close(start)
	finished := make(chan struct{})
	go func() {
		workers.Wait()
		close(finished)
	}()
	awaitSignal(t, finished, "every caller returned")
	requireBindClosed(t, done)
	waitCallbackClosed(t, callback)
	requireFencedAfterBindDone(t, f)
}

// Parks one call of the named method on the host's client connection at the
// point where gRPC tags it: after the SDK admitted the call, and before gRPC
// has created the call's stream on the connection, where the send check runs.
type holdCall struct {
	method  string
	armed   atomic.Bool
	once    sync.Once
	entered chan struct{}
	release chan struct{}
	wait    workerWait
}

func (h *holdCall) TagRPC(ctx context.Context, info *stats.RPCTagInfo) context.Context {
	if info.FullMethodName == h.method && h.armed.Load() {
		h.once.Do(func() {
			close(h.entered)
			_ = h.wait(h.release, "release the call held before its send check")
		})
	}
	return ctx
}

func (*holdCall) HandleRPC(context.Context, stats.RPCStats) {}

func (*holdCall) TagConn(ctx context.Context, _ *stats.ConnTagInfo) context.Context { return ctx }

func (*holdCall) HandleConn(context.Context, stats.ConnStats) {}

// A call to the plugin is checked twice on its way out: when the SDK admits it,
// and when gRPC is about to write its headers on the selected connection, the
// send check. Hold a call between the two. Without a fence it goes on and its
// request arrives; after a fence its request must not reach the plugin, and its
// caller is refused.
func TestFenceKeepsARequestThatHasNotPassedItsSendCheckOffTheWire(t *testing.T) {
	for _, fence := range []bool{false, true} {
		name := "without-a-fence-the-held-request-is-sent"
		if fence {
			name = "fenced"
		}
		t.Run(name, func(t *testing.T) { checkHeldRequest(t, fence) })
	}
}

func checkHeldRequest(t *testing.T, fence bool) {
	t.Helper()
	clock := timeutil.NewFakeClock()
	var arrivals atomic.Int32
	count := func(ctx context.Context, info *tap.Info) (context.Context, error) {
		if info.FullMethodName == pb.CredentialPlugin_Validate_FullMethodName {
			arrivals.Add(1)
		}
		return ctx, nil
	}
	hold := &holdCall{method: pb.CredentialPlugin_Validate_FullMethodName,
		entered: make(chan struct{}), release: make(chan struct{}), wait: workerSignals(t)}
	open := sync.OnceFunc(func() { close(hold.release) })
	cfg := brokerConfig{tap: count, dialOptions: func(host *Plugin) []grpc.DialOption {
		return []grpc.DialOption{host.GRPCDialOption(), grpc.WithStatsHandler(hold)}
	}}
	f := configuredBrokerFixture(t, clock, testOpts(clock), cfg)
	handshake(t, f.client)
	stop, err := f.client.ServeCredentials(t.Context(), rejectCallbacks{})
	require.NoError(t, err)
	t.Cleanup(stop)
	t.Cleanup(open)
	require.NoError(t, f.client.Validate(t.Context(), fixtureType, testMaterial()), "a live bind sends its requests")
	require.Equal(t, int32(1), arrivals.Load())

	hold.armed.Store(true)
	result := make(chan error, 1)
	go func() { result <- f.client.Validate(t.Context(), fixtureType, testMaterial()) }()
	awaitSignal(t, hold.entered, "the call was admitted and is held before its send check")
	if fence {
		f.client.Fence()
	}
	open()
	err = awaitValue(t, result, "the held call")
	if !fence {
		require.NoError(t, err)
		require.Equal(t, int32(2), arrivals.Load(), "the held request is sent when nothing fenced the bind")
		return
	}
	wantFailure{code: codes.Unauthenticated}.host(t, err)
	require.Equal(t, int32(1), arrivals.Load(), "a request that had not passed its send check reached the plugin")
}

// The Bind request has its own send check, capturePrimary, which gRPC runs on
// the selected connection just before it writes the request. A bind attempt
// that was fenced before its request was sent must fail that check, so the
// plugin is never offered a bind that the host has already given up. The
// teardown that the retirement starts cancels the attempt's context too, but
// asynchronously: this check is what makes the refusal synchronous.
func TestFencedBindAttemptFailsTheSendCheckOfItsRequest(t *testing.T) {
	clock := timeutil.NewFakeClock()
	f := newBrokerFixture(t, clock, testOpts(clock))
	handshake(t, f.client)
	p := f.client
	p.mu.Lock() // What ServeCredentials publishes before it sends the Bind request.
	attempt := &hostBinding{owner: p, manager: p.manager, generation: p.generation,
		gen: newBindGeneration(p.lifetime), done: make(chan struct{})}
	p.binding = attempt
	p.mu.Unlock()
	t.Cleanup(attempt.stop)

	selected := tlsChannel{observer: p.observer}
	_, err := p.capturePrimary(selected)
	require.NoError(t, err, "control: the send check admits an attempt that is not fenced")
	p.Fence()
	_, err = p.capturePrimary(selected)
	wantFailure{code: codes.Unauthenticated}.host(t, err)
}
