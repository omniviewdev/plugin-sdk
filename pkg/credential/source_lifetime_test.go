package credential //nolint:testpackage // Race the last local delivery boundary on a real authenticated pair.

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"

	"github.com/omniviewdev/plugin-sdk/pkg/utils/timeutil"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/credential"
)

// The callback receiver consults its clock only after its real RPC returned
// and its raw reply passed wire admission. The peer has finished sending.
type pauseAtSourceReceipt struct {
	timeutil.Clock
	arrived chan struct{}
	release <-chan struct{}
}

func (c pauseAtSourceReceipt) Now() time.Time {
	close(c.arrived)
	<-c.release
	return c.Clock.Now()
}

func TestPublicSourceWithholdsDecodedGetAfterLocalBindClose(t *testing.T) {
	f := newGenerationFixture(t)
	ctx := t.Context()
	require.NoError(t, f.client.AttachSources(ctx, sourceConnection, 1, fixtureSourceRefs("ref")))
	n, sub := f.start(t, "ref")
	h := f.manager.callbackClient()
	require.NotNil(t, h)
	arrived, gate := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(gate) })
	defer release()
	h.clock = pauseAtSourceReceipt{h.clock, arrived, gate}
	type result struct {
		lease Lease
		err   error
	}
	finished := make(chan result, 1)
	go func() {
		l, err := n.source.Get(ctx)
		finished <- result{l, err}
	}()
	select {
	case <-arrived:
	case early := <-finished:
		t.Fatalf("Get ended before callback receipt: %v", early.err)
	case <-time.After(testWatchdog):
		t.Fatal("timed out waiting for decoded callback reply")
	}
	require.NoError(t, awaitSourceOperation(t, "close while callback receipt is paused", func() error {
		return (&Plugin{Impl: f.manager}).Close()
	}))
	require.Nil(t, f.manager.callbackClient())
	release()
	r := awaitValue(t, finished, "last local Source.Get delivery")
	refused := wantFailure{code: codes.Unauthenticated}
	refused.host(t, r.err)
	require.Zero(t, r.lease)
	awaitSignal(t, sub.done, "idle Watch after local binding retirement")
	item, err := nextSourceReplacement(t, n.watch)
	refused.host(t, err)
	require.Zero(t, item)
	_, err = SourceFor(n.hook, "registry")
	refused.host(t, err)
	refused.host(t, n.source.Invalidate(ctx, Lease{}, TargetRejected))
	w, err := n.source.Watch(ctx)
	refused.host(t, err)
	require.Nil(t, w)
}

type constructionWatch struct {
	mode   string
	caller context.Context
	cancel context.CancelFunc
	source Source
	stream ReplacementStream
}

func (w *constructionWatch) open(hook context.Context, s Source) error {
	d, limited := hook.Deadline()
	if !limited {
		return errors.New("missing native acquisition deadline")
	}
	w.source = s
	switch w.mode {
	case "equal-independent":
		w.caller, w.cancel = context.WithDeadline(context.WithoutCancel(hook), d)
	case "earlier-independent":
		w.caller, w.cancel = context.WithDeadline(context.WithoutCancel(hook), d.Add(-time.Until(d)/2))
	case "cancelable-leaf":
		w.caller, w.cancel = context.WithCancel(hook)
	default:
		w.caller = context.WithValue(hook, struct{ marker bool }{}, true)
	}
	var err error
	w.stream, err = s.Watch(w.caller)
	if err != nil {
		return err
	}
	// Order the two subscriptions by actual receipt, not goroutine scheduling.
	_, err = w.stream.Recv()
	return err
}

func TestSourceWatchNeverSendsDeadlineAndStillPropagatesCancellation(t *testing.T) {
	for _, mode := range []string{"equal-independent", "earlier-independent", "inherited-value", "cancelable-leaf"} {
		t.Run(mode, func(t *testing.T) {
			w := constructionWatch{mode: mode}
			f := generationFixtureWithHook(t, w.open)
			ctx := t.Context()
			require.NoError(t, f.client.AttachSources(ctx, sourceConnection, 1, fixtureSourceRefs("ref")))
			require.NoError(t, awaitSourceOperation(t, "native start and first Watch snapshot", func() error {
				_, err := f.controller.StartConnection(ctx, sourceConnection)
				return err
			}))
			defer w.stream.Close()
			if w.cancel != nil {
				defer w.cancel()
			}
			during := awaitValue(t, f.host.streams, "explicit construction Watch")
			require.False(t, during.limited, "no caller or acquisition deadline on construction Watch")
			normal := awaitValue(t, f.host.streams, "ordinary construction Watch")
			require.False(t, normal.limited, "normal Watch never pins the acquisition deadline on its server")

			after, err := w.source.Watch(w.caller)
			require.NoError(t, err)
			defer after.Close()
			_, err = nextSourceReplacement(t, after)
			require.NoError(t, err)
			later := awaitValue(t, f.host.streams, "post-start Watch")
			require.False(t, later.limited, "no caller deadline on the post-start Watch")
			if w.cancel != nil {
				w.cancel()
				awaitSignal(t, during.done, "construction Watch caller cancellation")
				awaitSignal(t, later.done, "post-start Watch caller cancellation")
				_, err = nextSourceReplacement(t, w.stream)
				require.ErrorIs(t, err, context.Canceled)
				select {
				case <-normal.done:
					t.Fatal("canceling the caller also canceled the generation's normal watch")
				default:
				}
			}
		})
	}
}

type pauseRejectionSend struct {
	grpc.ClientConnInterface
	entered chan struct{}
	release <-chan struct{}
	once    sync.Once
}

func (p *pauseRejectionSend) Invoke(ctx context.Context, method string, in, out any, opts ...grpc.CallOption) error {
	if method == pb.CredentialHost_Invalidate_FullMethodName {
		p.once.Do(func() { close(p.entered) })
		select {
		case <-p.release:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return p.ClientConnInterface.Invoke(ctx, method, in, out, opts...)
}

func TestIdenticalRejectionsHaveIndependentWaiterLifetimes(t *testing.T) {
	f := newGenerationFixture(t)
	ctx := t.Context()
	require.NoError(t, f.client.AttachSources(ctx, sourceConnection, 1, fixtureSourceRefs("scope")))
	n, _ := f.start(t, "scope")
	firstLease, err := n.source.Get(ctx)
	require.NoError(t, err)
	secondLease, err := n.source.Get(ctx)
	require.NoError(t, err)
	defer secondLease.Wipe()
	// Stop the real client immediately before gRPC marshals the rejection.
	// The transport must not borrow the first caller's now-wipeable handle.
	h := f.manager.callbackClient()
	send := make(chan struct{})
	sendNow := sync.OnceFunc(func() { close(send) })
	defer sendNow()
	paused := &pauseRejectionSend{ClientConnInterface: h.conn, entered: make(chan struct{}), release: send}
	h.conn = paused

	gate := make(chan struct{})
	release := sync.OnceFunc(func() { close(gate) })
	defer release()
	calls := make(chan sourceRejectionLifetime, 4)
	f.host.mu.Lock()
	f.host.rejectGate, f.host.rejectLifetimes = gate, calls
	f.host.mu.Unlock()
	leader, leave := context.WithCancel(ctx)
	defer leave()
	leadResult := make(chan error, 1)
	go func() { leadResult <- n.source.Invalidate(leader, firstLease, TargetRejected) }()
	awaitSignal(t, paused.entered, "first typed Invalidate prepared")
	joined := make(chan struct{}, 1)
	followResult := make(chan error, 1)
	go func() {
		followResult <- n.source.Invalidate(&rejectionWaiter{Context: ctx, joined: joined}, secondLease, TargetRejected)
	}()
	awaitSignal(t, joined, "healthy waiter joined the first receipt")
	leave()
	require.ErrorIs(t, awaitValue(t, leadResult, "leader cancellation before host release"), context.Canceled)
	firstLease.Wipe()
	sendNow()
	var native sourceRejectionLifetime
	select {
	case native = <-calls:
	case early := <-followResult:
		t.Fatalf("healthy waiter ended before native Invalidate: %v", early)
	case <-time.After(testWatchdog):
		t.Fatal("timed out waiting for native Invalidate after original lease wipe")
	}
	select {
	case <-native.done:
		t.Fatal("canceling one waiter canceled the remaining waiter's RPC")
	default:
	}
	release()
	require.NoError(t, awaitValue(t, followResult, "healthy follower's native result"))
	require.Equal(t, uint64(1), awaitValue(t, f.host.rejections, "original reported revision"))
	require.Empty(t, calls, "never retried an already reported rejection")

	last, err := n.source.Get(ctx)
	require.NoError(t, err)
	defer last.Wipe()
	quiet := make(chan struct{})
	defer close(quiet)
	f.host.mu.Lock()
	f.host.rejectGate = quiet
	f.host.mu.Unlock()
	solo, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() { leadResult <- n.source.Invalidate(solo, last, TargetRejected) }()
	native = awaitValue(t, calls, "sole waiter's native Invalidate")
	live, ok := n.source.(*liveSource)
	require.True(t, ok, "observe the actual source's in-flight rejection")
	live.mu.Lock()
	pending := live.rejections[last.receipt]
	live.mu.Unlock()
	require.NotNil(t, pending)
	cancel()
	require.ErrorIs(t, awaitValue(t, leadResult, "last waiter departure"), context.Canceled)
	awaitSignal(t, native.done, "last departure canceled native RPC")
	awaitSignal(t, pending.done, "abandoned rejection worker exit")
	live.mu.Lock()
	count := len(live.rejections)
	live.mu.Unlock()
	require.Zero(t, count, "no retained receipt after all waiters leave")
}

type afterSourceAttach struct {
	pb.CredentialPluginClient
	after func()
}

func (p afterSourceAttach) AttachSources(
	ctx context.Context, in *pb.SourceSet, opts ...grpc.CallOption,
) (*pb.Version, error) {
	r, err := p.CredentialPluginClient.AttachSources(ctx, in, opts...)
	if err == nil {
		p.after()
	}
	return r, err
}

func TestRetiredAttachDoesNotPublishEitherEndpoint(t *testing.T) {
	t.Run("host-after-positive-rpc", func(t *testing.T) {
		f := newGenerationFixture(t)
		ctx := t.Context()
		require.NoError(t, f.client.AttachSources(ctx, sourceConnection, 1, fixtureSourceRefs("initial")))
		f.client.rpc = afterSourceAttach{f.client.rpc, f.stop}
		err := awaitSourceOperation(t, "host attachment after retirement", func() error {
			return f.client.AttachSources(ctx, sourceConnection, 2, fixtureSourceRefs("new"))
		})
		wantFailure{code: codes.Unauthenticated}.host(t, err)
		require.Nil(t, f.client.scopes.forSource([]byte("initial")))
		require.Nil(t, f.client.scopes.forSource([]byte("new")))
	})
	t.Run("plugin-before-registry-publication", func(t *testing.T) {
		f := newGenerationFixture(t)
		store := f.manager.sources
		publish := store.publish
		completed := make(chan struct{}, 1)
		store.publish = func(id string, apply func()) bool {
			// No native or RPC lock may prevent retirement at the registry boundary.
			_ = (&Plugin{Impl: f.manager}).Close()
			ok := publish(id, apply)
			completed <- struct{}{}
			return ok
		}
		err := awaitSourceOperation(t, "retired plugin attachment", func() error {
			return f.client.AttachSources(t.Context(), sourceConnection, 1, fixtureSourceRefs("stale"))
		})
		wantFailure{code: codes.Unauthenticated}.host(t, err)
		awaitSignal(t, completed, "retired plugin publication attempt")
		require.True(t, publish(sourceConnection, func() { require.Empty(t, store.entries) }))
	})
}

// Wrap only the existing attachment lifetime, without changing its deadline,
// cancellation or bind identity. The optional AfterFunc API exposes actual
// removal of cancellation links without timing or process goroutine counts.
type observedAttachmentLinks struct {
	context.Context
	registered chan (<-chan struct{})
	onRemove   func()
}

func (*observedAttachmentLinks) Value(any) any { return nil }

func (l *observedAttachmentLinks) AfterFunc(f func()) func() bool {
	removed := make(chan struct{})
	l.registered <- removed
	stop := context.AfterFunc(l.Context, func() { close(removed); f() })
	return func() bool {
		if !stop() {
			return false
		}
		close(removed)
		if l.onRemove != nil {
			l.onRemove()
		}
		return true
	}
}

func TestSourceWatchReleasesAttachmentLinksEvenWithoutRecv(t *testing.T) {
	f := newGenerationFixture(t)
	ctx := t.Context()
	require.NoError(t, f.client.AttachSources(ctx, sourceConnection, 1, fixtureSourceRefs("scope")))
	store := f.manager.sources
	registered := make(chan (<-chan struct{}), 8)
	require.True(t, store.publish(sourceConnection, func() {
		set := store.entries[sourceConnection].set
		set.ctx = &observedAttachmentLinks{Context: set.ctx, registered: registered}
	}))
	n, normal := f.start(t, "scope")
	getLink := awaitValue(t, registered, "construction Get lifetime link")
	awaitSignal(t, getLink, "finished Get link removal")
	normalLink := awaitValue(t, registered, "normal Watch lifetime link")
	caller, cancel := context.WithCancel(n.hook)
	defer cancel()
	w, err := n.source.Watch(caller)
	require.NoError(t, err)
	defer w.Close()
	leaf := awaitValue(t, registered, "independent caller's Watch link")
	sub := awaitValue(t, f.host.streams, "independent caller's idle Watch")
	cancel()
	awaitSignal(t, sub.done, "idle Watch transport cancellation")
	awaitSignal(t, leaf, "idle Watch caller link removal without Recv or Close")
	select {
	case <-normalLink:
		t.Fatal("unrelated caller removed the normal generation's Watch link")
	default:
	}
	require.NoError(t, n.watch.Close())
	awaitSignal(t, normalLink, "normal Watch link removal on Close")
	awaitSignal(t, normal.done, "normal Watch transport cancellation")
}

func TestSourceChecksItsBindAfterReturningFromCallbackClient(t *testing.T) {
	f := newGenerationFixture(t)
	ctx := t.Context()
	require.NoError(t, f.client.AttachSources(ctx, sourceConnection, 1, fixtureSourceRefs("scope")))
	var armed atomic.Bool
	stopped := make(chan error, 1)
	store := f.manager.sources
	require.True(t, store.publish(sourceConnection, func() {
		set := store.entries[sourceConnection].set
		set.ctx = &observedAttachmentLinks{
			Context: set.ctx, registered: make(chan (<-chan struct{}), 8),
			onRemove: func() {
				if armed.CompareAndSwap(true, false) {
					stopped <- (&Plugin{Impl: f.manager}).Close()
				}
			},
		}
	}))
	n, _ := f.start(t, "scope")
	// The real callback RPC has completed. Retire at the release of its
	// attachment link, before telemetry and the final public delivery check.
	armed.Store(true)
	var lease Lease
	err := awaitSourceOperation(t, "Get interrupted at its public delivery boundary", func() error {
		var err error
		lease, err = n.source.Get(ctx)
		return err
	})
	wantFailure{code: codes.Unauthenticated}.host(t, err)
	require.Zero(t, lease)
	require.NoError(t, awaitValue(t, stopped, "local bind close after successful callback"))
}

type sourceUnaryDeadline struct {
	method   string
	deadline time.Time
}

type observeSourceUnaryDeadline struct {
	grpc.ClientConnInterface
	sent chan<- sourceUnaryDeadline
}

func (p observeSourceUnaryDeadline) Invoke(
	ctx context.Context, method string, in, out any, opts ...grpc.CallOption,
) error {
	d, _ := ctx.Deadline()
	p.sent <- sourceUnaryDeadline{method, d}
	return p.ClientConnInterface.Invoke(ctx, method, in, out, opts...)
}

func TestSourceUnariesSendCallerDeadlineDuringAndAfterAcquisition(t *testing.T) {
	use := func(parent context.Context, s Source, deadline time.Time) error {
		ctx, cancel := context.WithDeadline(parent, deadline)
		defer cancel()
		lease, err := s.Get(ctx)
		if err != nil {
			return err
		}
		defer lease.Wipe()
		return s.Invalidate(ctx, lease, TargetRejected)
	}
	var during time.Time
	f := generationFixtureWithHook(t, func(hook context.Context, s Source) error {
		d, ok := hook.Deadline()
		if !ok {
			return errors.New("missing acquisition deadline")
		}
		during = d.Add(-time.Until(d) / 2) // Deliberately earlier than acquisition.
		return use(hook, s, during)
	})
	ctx := t.Context()
	require.NoError(t, f.client.AttachSources(ctx, sourceConnection, 1, fixtureSourceRefs("scope")))
	sent := make(chan sourceUnaryDeadline, 5)
	h := f.manager.callbackClient()
	h.conn = observeSourceUnaryDeadline{h.conn, sent}
	rejected := make(chan sourceRejectionLifetime, 2)
	f.host.mu.Lock()
	f.host.rejectLifetimes = rejected
	f.host.mu.Unlock()
	n, _ := f.start(t, "scope")
	after := time.Now().Add(time.Minute)
	require.NoError(t, awaitSourceOperation(t, "post-start deadline Get and Invalidate", func() error {
		return use(ctx, n.source, after)
	}))

	// Compare exact deadlines immediately before gRPC's timeout encoding,
	// then independently require an actual deadline at both native methods.
	// No assertion depends on elapsed time or gRPC's timeout rounding.
	bootstrap := awaitValue(t, sent, "ordinary construction Get")
	require.Equal(t, pb.CredentialHost_Get_FullMethodName, bootstrap.method)
	require.True(t, bootstrap.deadline.After(during))
	for _, d := range []time.Time{during, after} {
		for _, method := range []string{pb.CredentialHost_Get_FullMethodName, pb.CredentialHost_Invalidate_FullMethodName} {
			observed := awaitValue(t, sent, "outbound "+method)
			require.Equal(t, method, observed.method)
			require.True(t, d.Equal(observed.deadline), "the first caller's exact deadline reaches the transport")
		}
		require.True(t, awaitValue(t, f.host.gets, "Get received by host").limited)
		require.False(t, awaitValue(t, rejected, "Invalidate received by host").deadline.IsZero())
	}
	require.Empty(t, f.host.gets, "start helper drained the bootstrap; both bounded Gets were checked")
}
