package credential //nolint:testpackage // Exercise the private host adapter's ownership of the lease a host returns.

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/omniviewdev/plugin-sdk/pkg/credential/protocol"
	"github.com/omniviewdev/plugin-sdk/pkg/utils/timeutil"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/credential"
)

// releasingHost is a HostService that also implements LeaseReleaser. It counts
// releases and lets a test run host code inside the hook.
type releasingHost struct {
	callbackTestHost
	releases  atomic.Int32
	onRelease func(Lease)
}

func (h *releasingHost) ReleaseLease(l Lease) {
	h.releases.Add(1)
	if h.onRelease != nil {
		h.onRelease(l)
	}
}

// privateLease returns a lease with its own backing arrays: what a host that
// serves a fresh copy per call, rather than bytes it caches, would return.
func privateLease(l Lease) Lease {
	l.Handle = bytes.Clone(l.Handle)
	l.ParentLeases = convertList(l.ParentLeases, bytes.Clone)
	l.Material = cloneLeaseMaterial(l.Material)
	return l
}

// leaseBytes aliases the secret slices of a host lease that has one parent, in
// the order ownershipBytes reports them for the SDK's reply. The aliases stay
// observable after a wipe, which also removes the Material map entries.
func leaseBytes(l Lease) [][]byte {
	return [][]byte{l.Material["token"], l.Handle, l.ParentLeases[0]}
}

func requireDeliveredLease(t *testing.T, reply *pb.LeaseReply) {
	t.Helper()
	require.NotNil(t, reply, "the plugin must receive the lease")
	require.Equal(t, []byte(canary), reply.GetMaterial().GetFields()["token"])
	require.Equal(t, []byte("lease-"+canary), reply.GetEnvelope().GetLeaseHandle())
	require.Equal(t, [][]byte{[]byte("parent-" + canary)}, reply.GetEnvelope().GetParentLeases())
}

type rawLeaseResult struct {
	reply   *pb.LeaseReply
	err     error
	trailer metadata.MD
}

// rawLeaseGet calls Get on the plugin's callback connection as a raw
// server-streaming call, so a data frame sent ahead of a refusal cannot be
// hidden by a generated unary client. A refused call delivers no reply.
func rawLeaseGet(ctx context.Context, conn grpc.ClientConnInterface, ref []byte) rawLeaseResult {
	ctx, cancel := context.WithTimeout(ctx, testWatchdog)
	defer cancel()
	s, err := conn.NewStream(ctx, &grpc.StreamDesc{ServerStreams: true}, pb.CredentialHost_Get_FullMethodName)
	if err != nil {
		return rawLeaseResult{err: err}
	}
	if err = s.SendMsg(&pb.SourceRequest{Version: protocol.Version, SourceRef: ref}); err == nil {
		err = s.CloseSend()
	}
	if err != nil && !errors.Is(err, io.EOF) {
		return rawLeaseResult{err: err}
	}
	reply := new(pb.LeaseReply)
	if err = s.RecvMsg(reply); err != nil {
		return rawLeaseResult{err: err, trailer: s.Trailer()}
	}
	return rawLeaseResult{reply: reply}
}

// heldCallbackFixture serves host on the real broker pair and SDK callback
// server, but leaves the bind's teardown to the test and makes Stop on that
// server wait for its handlers, as a slow teardown would. A live
// ServeCredentials bind also tears itself down in the background once it is
// fenced, and that races the refusal on the wire; this fixture keeps the
// connection up so the refusal status can be asserted exactly. Options add to
// the callback server's own.
func heldCallbackFixture(
	t *testing.T, clock timeutil.Clock, host HostService, middleware grpc.UnaryServerInterceptor,
	options ...grpc.ServerOption,
) *brokerFixture {
	t.Helper()
	options = append([]grpc.ServerOption{grpc.WaitForHandlers(true)}, options...)
	f, _ := serverCallbackFixture(t, clock, host, middleware, options...)
	f.client.mu.RLock()
	b := f.client.binding
	f.client.mu.RUnlock()
	f.client.bound.Store(b) // Publish the bind as ServeCredentials does, so BindDone is observable.
	return f
}

// A way the host's lease can fail after the SDK has read it, or a way the bind
// can end while the host's handler runs.
type releaseCase struct {
	name string
	code codes.Code // OK delivers the lease.
	// edit changes the host's lease; it may use the clock the fixture runs on.
	edit func(l *Lease, clock *timeutil.FakeClock)
	// during runs inside the host's handler, before it returns the lease.
	during func(f *brokerFixture) error
	// afterRelease runs inside ReleaseLease, after the SDK handed the value back.
	afterRelease func(f *brokerFixture)
}

func releaseCases() []releaseCase {
	withdraw := func(f *brokerFixture) error {
		finish, err := f.client.scopes.stageSources(sourceConnection, 2, nil, f.manager.inventory.GetSlots())
		if err == nil {
			finish(true)
		}
		return err
	}
	return []releaseCase{
		{name: "delivered", code: codes.OK},
		{name: "handle-equals-a-live-source-ref", code: codes.Internal,
			edit: func(l *Lease, _ *timeutil.FakeClock) { l.Handle = []byte("current") }},
		{name: "undeclared-material-field", code: codes.Internal,
			edit: func(l *Lease, _ *timeutil.FakeClock) { l.Material["another_secret"] = []byte(canary) }},
		{name: "type-the-slot-does-not-accept", code: codes.Internal,
			edit: func(l *Lease, _ *timeutil.FakeClock) { l.Type = TypeBasic }},
		{name: "already-expired", code: codes.Internal,
			edit: func(l *Lease, c *timeutil.FakeClock) { l.Expiry = Until(c.Now()) }},
		{name: "unrepresentable-timing", code: codes.Internal,
			edit: func(l *Lease, c *timeutil.FakeClock) {
				l.Expiry, l.RenewAfter = Until(c.Now().Add(time.Minute)), c.Now().Add(time.Hour)
			}},
		{name: "source-withdrawn-while-the-handler-ran", code: codes.PermissionDenied, during: withdraw},
		{name: "bind-fenced-while-the-handler-ran", code: codes.Unauthenticated,
			during: func(f *brokerFixture) error { f.client.Fence(); return nil }},
		{name: "bind-fenced-by-the-release-hook", code: codes.Unauthenticated,
			afterRelease: func(f *brokerFixture) { f.client.Fence() }},
	}
}

// The host owns what Get returns. Whatever the SDK then does with the call, the
// host gets its value back exactly once, by identity, and nothing the host
// serves from a cache is wiped by the SDK.
func TestLeaseReleaserRunsExactlyOnceForEveryLeaseTheHostReturned(t *testing.T) {
	for _, tc := range releaseCases() {
		for _, cached := range []bool{true, false} {
			mode := "private-copy"
			if cached {
				mode = "cached"
			}
			t.Run(tc.name+"/"+mode, func(t *testing.T) { checkLeaseRelease(t, tc, cached) })
		}
	}
}

func checkLeaseRelease(t *testing.T, tc releaseCase, cached bool) {
	t.Helper()
	clock := timeutil.NewFakeClock()
	master := callbackTestLease()
	master.ParentLeases = [][]byte{[]byte("parent-" + canary)}
	if tc.edit != nil {
		tc.edit(&master, clock)
	}
	want := privateLease(master)
	var f *brokerFixture
	wait := workerSignals(t)
	var sentHandle, releasedHandle atomic.Pointer[byte]
	wiped := make(chan struct{})
	markWiped := sync.OnceFunc(func() { close(wiped) })
	var sentBytes atomic.Pointer[[][]byte]
	var duringErr atomic.Pointer[error]
	host := &releasingHost{}
	host.get = func(context.Context, []byte) (Lease, error) {
		if tc.during != nil {
			err := tc.during(f)
			duringErr.Store(&err)
		}
		l := master
		if !cached {
			l = privateLease(master)
		}
		sentHandle.Store(&l.Handle[0])
		parts := leaseBytes(l)
		sentBytes.Store(&parts)
		return l, nil
	}
	host.onRelease = func(l Lease) {
		releasedHandle.Store(&l.Handle[0])
		if !cached {
			l.Wipe() // The host served a copy of its own, and the SDK has said it is done with it.
		}
		markWiped()
		if tc.afterRelease != nil {
			// Off this goroutine: a lock that the SDK held across the hook would block
			// the call for good. The wait turns that into a failure, not a hang.
			returned := make(chan struct{})
			go func() {
				tc.afterRelease(f)
				close(returned)
			}()
			_ = wait(returned, "host code called from inside ReleaseLease returned")
		}
	}
	f = heldCallbackFixture(t, clock, host, nil)
	got := rawLeaseGet(t.Context(), f.manager.callbackClient().conn, serverSourceRequest().GetSourceRef())

	require.Equal(t, int32(1), host.releases.Load(), "released exactly once")
	if p := duringErr.Load(); p != nil {
		require.NoError(t, *p)
	}
	require.Same(t, sentHandle.Load(), releasedHandle.Load(), "ReleaseLease receives the value Get returned")
	if tc.code == codes.OK {
		require.NoError(t, got.err)
		requireDeliveredLease(t, got.reply) // Still intact although the host wiped its copy on release.
	} else {
		require.Nil(t, got.reply, "no material reaches the plugin")
		wantFailure{code: tc.code}.wire(t, got.err, got.trailer)
	}
	if cached {
		require.Equal(t, want.Material, master.Material, "the SDK never wipes bytes a host serves from a cache")
		require.Equal(t, want.Handle, master.Handle)
		require.Equal(t, want.ParentLeases, master.ParentLeases)
		return
	}
	// A real socket does not order the hook's wipe before this goroutine's reads.
	awaitSignal(t, wiped, "the hook finished wiping the host's copy")
	require.True(t, erasedServerBytes(*sentBytes.Load()), "the host wiped its copy when it was released")
	require.Equal(t, want.Material, master.Material, "wiping a copy leaves the host's own storage alone")
}

// A host that serves one cached lease and implements no LeaseReleaser keeps
// serving it: the SDK wipes only its own copies, even when it refuses a reply.
func TestHostCacheServesRepeatedGetsWithoutAReleaser(t *testing.T) {
	master := callbackTestLease()
	master.ParentLeases = [][]byte{[]byte("parent-" + canary)}
	want := privateLease(master)
	host := &callbackTestHost{get: func(context.Context, []byte) (Lease, error) { return master, nil }}
	f := heldCallbackFixture(t, timeutil.NewFakeClock(), host, nil)
	conn, ref := f.manager.callbackClient().conn, serverSourceRequest().GetSourceRef()
	for range 3 {
		got := rawLeaseGet(t.Context(), conn, ref)
		require.NoError(t, got.err)
		requireDeliveredLease(t, got.reply)
		require.Equal(t, want.Material, master.Material)
	}
	f.client.Fence()
	got := rawLeaseGet(t.Context(), conn, ref)
	require.Nil(t, got.reply)
	wantFailure{code: codes.Unauthenticated}.wire(t, got.err, got.trailer)
	require.Equal(t, want.Material, master.Material)
	require.Equal(t, want.Handle, master.Handle)
	require.Equal(t, want.ParentLeases, master.ParentLeases)
}

// Nothing was handed over, so nothing is released: an error return carries no
// value the SDK reads, and a callback refused earlier never reaches the host.
func TestLeaseReleaserIsNotCalledWhenTheHostHandedOverNoLease(t *testing.T) {
	for _, tc := range []struct {
		name  string
		ref   string
		get   func(context.Context, []byte) (Lease, error)
		code  codes.Code
		calls int32
	}{
		{"error-returned-with-a-lease", "current", func(context.Context, []byte) (Lease, error) {
			l := callbackTestLease()
			l.ParentLeases = [][]byte{[]byte("parent-" + canary)}
			return l, classError(codes.PermissionDenied)
		}, codes.PermissionDenied, 1},
		{"host-panics", "current", func(context.Context, []byte) (Lease, error) { panic(canary) }, codes.Internal, 1},
		{"refused-before-the-host-is-reached", "unknown-ref", nil, codes.PermissionDenied, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			host := &releasingHost{}
			host.get = func(ctx context.Context, ref []byte) (Lease, error) {
				calls.Add(1)
				return tc.get(ctx, ref)
			}
			f := heldCallbackFixture(t, timeutil.NewFakeClock(), host, nil)
			got := rawLeaseGet(t.Context(), f.manager.callbackClient().conn, []byte(tc.ref))
			require.Nil(t, got.reply)
			wantFailure{code: tc.code}.wire(t, got.err, got.trailer)
			require.Equal(t, tc.calls, calls.Load(), "host callbacks")
			require.Zero(t, host.releases.Load(), "no lease was handed to the SDK")
		})
	}
}

// A host bug in ReleaseLease fails that one callback closed. The SDK's own
// copy is withheld and wiped, the hook is not retried, and the bind survives.
func TestLeaseReleaserPanicFailsOnlyThatCallback(t *testing.T) {
	var panicking atomic.Bool
	panicking.Store(true)
	host := &releasingHost{}
	host.get = func(context.Context, []byte) (Lease, error) {
		l := privateLease(callbackTestLease())
		l.ParentLeases = [][]byte{[]byte("parent-" + canary)}
		return l, nil
	}
	host.onRelease = func(Lease) {
		if panicking.Load() {
			panic(canary)
		}
	}
	f := heldCallbackFixture(t, timeutil.NewFakeClock(), host, nil)
	conn, ref := f.manager.callbackClient().conn, serverSourceRequest().GetSourceRef()
	got := rawLeaseGet(t.Context(), conn, ref)
	require.Nil(t, got.reply, "a lease whose release failed must not be delivered")
	wantFailure{code: codes.Internal}.wire(t, got.err, got.trailer)
	require.Equal(t, int32(1), host.releases.Load(), "the hook is not retried")
	panicking.Store(false)
	got = rawLeaseGet(t.Context(), conn, ref)
	require.NoError(t, got.err)
	requireDeliveredLease(t, got.reply)
	require.Equal(t, int32(2), host.releases.Load())
	require.NoError(t, f.client.currentBind().check(), "the bind is not retired by a host panic")
}

// The release is registered before the SDK reads anything: a failure inside
// the SDK after the host returned still hands the value back exactly once.
func TestLeaseIsReleasedWhenTheSDKFailsAfterTheHostReturned(t *testing.T) {
	var scope callbackScopes
	src, _ := callbackTestSource(t, &scope)
	clock := timeutil.NewFakeClock()
	m, err := NewManager(fixtureOwner, testOpts(clock))
	require.NoError(t, err)
	host := &releasingHost{}
	host.get = func(context.Context, []byte) (Lease, error) { return privateLease(callbackTestLease()), nil }
	transport := testTLS(t, clock)
	s := grpc.NewServer(grpc.Creds(transport))
	// A server with no clock panics when it first checks the lease's expiry,
	// after the host's handler returned and before the reply is built.
	registerHostServer(s, host, func(context.Context) bool { return true }, &scope, m, nil, testCallbackGeneration(t))
	client := pb.NewCredentialHostClient(connectFixture(t, s, transport, nil))
	reply, err := client.Get(t.Context(), src)
	require.Nil(t, reply)
	require.Equal(t, codes.Internal, status.Code(err))
	require.Equal(t, int32(1), host.releases.Load(), "released once although the SDK panicked")
}

// The SDK copies everything it sends before it hands the value back, and
// never shares storage with it afterwards. Wiping either side leaves the other.
func TestLeaseFrameSharesNoStorageWithTheHostLease(t *testing.T) {
	l := callbackTestLease()
	l.ParentLeases = [][]byte{[]byte("parent-" + canary)}
	want := privateLease(l)
	reply := leaseFrame(l)
	require.NotNil(t, reply)
	host := leaseBytes(l)
	l.Wipe()
	require.True(t, erasedServerBytes(host))
	requireDeliveredLease(t, reply)

	l = privateLease(want)
	reply = leaseFrame(l)
	require.NotNil(t, reply)
	wipeProtectedMessage(reply)
	require.Equal(t, want.Material, l.Material)
	require.Equal(t, want.Handle, l.Handle)
	require.Equal(t, want.ParentLeases, l.ParentLeases)
}

// Middleware may invoke the native handler at most once, so the host is called
// once and releases once, even when middleware dispatches twice in parallel.
func TestLeaseReleaserRunsOnceWhenMiddlewareDispatchesTwice(t *testing.T) {
	var gets atomic.Int32
	host := &releasingHost{}
	host.get = func(context.Context, []byte) (Lease, error) {
		gets.Add(1)
		l := privateLease(callbackTestLease())
		l.ParentLeases = [][]byte{[]byte("parent-" + canary)}
		return l, nil
	}
	twice := func(ctx context.Context, in any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
		if info.FullMethod == pb.CredentialHost_Get_FullMethodName {
			return parallelNativeDispatch(ctx, in, next)
		}
		return next(ctx, in)
	}
	f := heldCallbackFixture(t, timeutil.NewFakeClock(), host, twice)
	got := rawLeaseGet(t.Context(), f.manager.callbackClient().conn, serverSourceRequest().GetSourceRef())
	require.NoError(t, got.err)
	requireDeliveredLease(t, got.reply)
	require.Equal(t, int32(1), gets.Load(), "native dispatches")
	require.Equal(t, int32(1), host.releases.Load(), "releases")
}

// ReleaseLease runs host code, and the host may call back into the SDK from it:
// Fence, stop, anything. No lock of the SDK may be held across the hook, or that
// call would wait for the very goroutine it runs on. TryLock probes the three
// locks that the callback path takes, directly and without risking that hang.
func TestReleaseLeaseRunsWithoutTheCallbackPathLocksHeld(t *testing.T) {
	type lockProbe struct {
		name string
		lock interface {
			TryLock() bool
			Unlock()
		}
	}
	var probes atomic.Pointer[[]lockProbe]
	var held atomic.Pointer[[]string]
	host := &releasingHost{}
	host.get = func(context.Context, []byte) (Lease, error) {
		l := privateLease(callbackTestLease())
		l.ParentLeases = [][]byte{[]byte("parent-" + canary)}
		return l, nil
	}
	host.onRelease = func(l Lease) {
		var locks []string
		for _, probe := range *probes.Load() {
			if probe.lock.TryLock() {
				probe.lock.Unlock()
			} else {
				locks = append(locks, probe.name)
			}
		}
		held.Store(&locks)
		l.Wipe()
	}
	f := heldCallbackFixture(t, timeutil.NewFakeClock(), host, nil)
	g := f.client.currentBind()
	require.NotNil(t, g)
	probes.Store(&[]lockProbe{
		{"PluginClient.mu", &f.client.mu}, {"bindGeneration.mu", &g.mu}, {"callbackScopes.mu", &f.client.scopes.mu},
	})
	got := rawLeaseGet(t.Context(), f.manager.callbackClient().conn, serverSourceRequest().GetSourceRef())
	require.NoError(t, got.err)
	requireDeliveredLease(t, got.reply)
	locks := held.Load()
	require.NotNil(t, locks, "ReleaseLease ran")
	require.Empty(t, *locks, "locks of the SDK held while ReleaseLease ran")
}

// maskedSecret keeps a random secret only in masked form, so that a test can look
// for the secret in memory without leaving a plain copy of its own to be found.
type maskedSecret struct{ mask, masked []byte }

func newMaskedSecret(t *testing.T, size int) maskedSecret {
	t.Helper()
	plain, mask, masked := make([]byte, size), make([]byte, size), make([]byte, size)
	_, err := rand.Read(plain)
	require.NoError(t, err)
	_, err = rand.Read(mask)
	require.NoError(t, err)
	for i := range plain {
		plain[i] = "0123456789abcdef"[plain[i]&0x0f] // Printable, like a bearer token.
		masked[i] = plain[i] ^ mask[i]
	}
	clear(plain)
	return maskedSecret{mask: mask, masked: masked}
}

// plain returns a fresh copy of the secret. It is not inlined: a caller that
// drops the copy could otherwise keep it on its stack, where no scan of the
// heap would look.
//
//go:noinline
func (s maskedSecret) plain() []byte {
	out := make([]byte, len(s.mask))
	for i := range out {
		out[i] = s.masked[i] ^ s.mask[i]
	}
	return out
}

// copiesIn counts the copies of the secret in data: it finds the first bytes,
// then checks the rest against the masked form.
func (s maskedSecret) copiesIn(data []byte) int {
	const prefix = 8
	head := make([]byte, prefix)
	for i := range head {
		head[i] = s.masked[i] ^ s.mask[i]
	}
	found := 0
	for from := 0; ; from++ {
		at := bytes.Index(data[from:], head)
		if at < 0 {
			return found
		}
		from += at
		whole := from+len(s.mask) <= len(data)
		for i := prefix; whole && i < len(s.mask); i++ {
			whole = data[from+i]^s.mask[i] == s.masked[i]
		}
		if whole {
			found++
		}
	}
}

// copiesLeftAfter counts, for each secret, the copies of it that are in the
// heap after act: reachable ones, and dead ones that are not yet collected.
// A copy that the SDK drops instead of returning leaves no alias for a test to
// hold, so this is the only way to see whether the SDK erased it. The collector
// is held off while act runs, because collecting a dead copy frees it without
// erasing it and would hide it. act should leave one copy behind on purpose:
// finding that copy is what shows that the scan can see a copy at all.
func copiesLeftAfter(t *testing.T, act func(), secrets ...maskedSecret) []int {
	t.Helper()
	runtime.GC() // Start from a clean heap, so that the dump is small.
	prev := debug.SetGCPercent(-1)
	defer debug.SetGCPercent(prev)
	act()
	file, err := os.Create(filepath.Join(t.TempDir(), "heap"))
	require.NoError(t, err)
	debug.WriteHeapDump(file.Fd())
	require.NoError(t, file.Close())
	dump, err := os.ReadFile(file.Name())
	require.NoError(t, err)
	counts := make([]int, len(secrets))
	for i, secret := range secrets {
		counts[i] = secret.copiesIn(dump)
	}
	return counts
}

// When the SDK withholds a reply it has built, the reply is dropped and no
// alias of it exists outside the SDK, yet it holds the lease's secrets. The SDK
// erases those bytes before it lets go: here when the bind is fenced while the
// host's handler runs, and when the host's ReleaseLease fails.
func TestSDKCopyOfALeaseIsErasedWhenItsReplyIsWithheld(t *testing.T) {
	for _, tc := range []struct {
		name          string
		fence, panics bool
		code          codes.Code
	}{
		{"bind-fenced-while-the-host-handler-ran", true, false, codes.Unauthenticated},
		{"ReleaseLease-panics", false, true, codes.Internal},
	} {
		t.Run(tc.name, func(t *testing.T) {
			token, handle, parent, leaked := newMaskedSecret(t, 32), newMaskedSecret(t, 40), newMaskedSecret(t, 36),
				newMaskedSecret(t, 32)
			var fixture atomic.Pointer[brokerFixture]
			host := &releasingHost{}
			host.get = func(context.Context, []byte) (Lease, error) {
				if tc.fence {
					fixture.Load().client.Fence()
				}
				l := callbackTestLease()
				l.Handle, l.ParentLeases, l.Material = handle.plain(), [][]byte{parent.plain()}, Material{"token": token.plain()}
				return l, nil
			}
			host.onRelease = func(l Lease) {
				l.Wipe() // The host's own copy. It is the SDK's that this test looks for.
				if tc.panics {
					panic("host bug")
				}
			}
			f := heldCallbackFixture(t, timeutil.NewFakeClock(), host, nil)
			fixture.Store(f)
			var got rawLeaseResult
			left := copiesLeftAfter(t, func() {
				got = rawLeaseGet(t.Context(), f.manager.callbackClient().conn, serverSourceRequest().GetSourceRef())
				_ = leaked.plain() // A copy that nobody erases.
			}, token, handle, parent, leaked)

			require.Nil(t, got.reply, "no material reaches the plugin")
			wantFailure{code: tc.code}.wire(t, got.err, got.trailer)
			require.Equal(t, int32(1), host.releases.Load(), "released exactly once")
			require.Positive(t, left[3], "the scan did not find a copy that was left on purpose, so it proves nothing")
			require.Equal(t, []int{0, 0, 0}, left[:3], "copies of token, handle and parent that the SDK left in memory")
		})
	}
}
