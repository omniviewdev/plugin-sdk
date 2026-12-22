package credential //nolint:testpackage // Use the real broker and verify private generation fences.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/protocol"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/sdk"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
	"github.com/omniviewdev/plugin-sdk/pkg/utils/timeutil"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/credential"
)

type sourceObservation struct {
	ref     string
	limited bool
}

type sourceSubscription struct {
	sourceObservation
	done    <-chan struct{}
	updates chan Replacement
}

type sourceRejectionLifetime struct {
	done     <-chan struct{}
	deadline time.Time
}

type sourceScenario struct {
	mu              sync.Mutex
	getGate         <-chan struct{}
	rejectGate      <-chan struct{}
	rejectLifetimes chan<- sourceRejectionLifetime
	failure         error
	handle          string // Empty selects the normal scoped lease handle.
	revision        atomic.Uint64
	gets            chan sourceObservation
	rejections      chan uint64
	streams         chan sourceSubscription
}

func (h *sourceScenario) setGet(gate <-chan struct{}, failure error) {
	h.mu.Lock()
	h.getGate, h.failure = gate, failure
	h.mu.Unlock()
}

func (h *sourceScenario) get(ctx context.Context, ref []byte) (Lease, error) {
	h.mu.Lock()
	gate, failure, handle := h.getGate, h.failure, h.handle
	h.mu.Unlock()
	rev := h.revision.Load()
	_, limited := ctx.Deadline()
	h.gets <- sourceObservation{ref: string(ref), limited: limited}
	if gate != nil {
		// Simulate an upstream service that still returns a late success. A
		// host scope cancellation can precede the plugin's registry commit;
		// this test deliberately withholds its result until after that commit.
		<-gate
	}
	if failure != nil {
		return Lease{}, fmt.Errorf("%s: %w", canary, failure)
	}
	lease := callbackTestLease()
	lease.Handle = append([]byte("lease/"), ref...)
	if handle != "" {
		lease.Handle = []byte(handle)
	}
	lease.Revision = rev
	return lease, nil
}

func (h *sourceScenario) invalidate(ctx context.Context, ref, handle []byte, rev uint64, reason RejectionReason) error {
	if !bytes.Equal(handle, append([]byte("lease/"), ref...)) || reason != TargetRejected {
		return classError(codes.InvalidArgument)
	}
	h.mu.Lock()
	gate, lifetimes := h.rejectGate, h.rejectLifetimes
	h.mu.Unlock()
	h.rejections <- rev
	if lifetimes != nil {
		d, _ := ctx.Deadline()
		lifetimes <- sourceRejectionLifetime{ctx.Done(), d}
	}
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	// The host, not the SDK, decides whether a genuine late report should rotate.
	h.revision.CompareAndSwap(rev, rev+1)
	return nil
}

func (h *sourceScenario) watch(ctx context.Context, ref []byte) (Replacement, ReplacementStream, error) {
	watch, cancel := context.WithCancel(ctx)
	_, limited := ctx.Deadline()
	sub := sourceSubscription{
		sourceObservation: sourceObservation{ref: string(ref), limited: limited},
		done:              watch.Done(),
		updates:           make(chan Replacement, 1),
	}
	h.streams <- sub
	return Replacement{Revision: h.revision.Load(), Status: StatusActive}, callbackTestUpdates{
		recv: func() (Replacement, error) {
			select {
			case item := <-sub.updates:
				return item, nil
			case <-watch.Done():
				return Replacement{}, watch.Err()
			}
		},
		close: func() error { cancel(); return nil },
	}, nil
}

type generationFixture struct {
	*brokerFixture
	controller *resourcev2.Controller[nativeConsumer]
	host       *sourceScenario
	stop       func()
}

func newGenerationFixture(t *testing.T) *generationFixture {
	t.Helper()
	return generationFixtureWithHook(t, nil)
}

func generationFixtureWithHook(t *testing.T, hook func(context.Context, Source) error) *generationFixture {
	t.Helper()
	f := newBrokerFixture(t, timeutil.NewFakeClock(), PluginOpts{Slots: []Slot{
		{Name: "registry", Accepts: []string{TypeBearer}}, {Name: "mirror", Accepts: []string{TypeBearer}},
	}})
	h := &sourceScenario{
		gets:       make(chan sourceObservation, 32),
		rejections: make(chan uint64, 16),
		streams:    make(chan sourceSubscription, 8),
	}
	h.revision.Store(1)
	c := sourceController(t, func(ctx context.Context) (*nativeConsumer, error) {
		s, err := SourceFor(ctx, "registry")
		if err != nil {
			return nil, fmt.Errorf("%s: %w", canary, err)
		}
		// Even an independent caller cannot shed the acquisition deadline.
		lease, err := s.Get(context.Background())
		if err != nil {
			return nil, fmt.Errorf("%s: %w", canary, err)
		}
		lease.Wipe()
		other, err := SourceFor(ctx, "mirror")
		if err != nil {
			return nil, err
		}
		if hook != nil {
			if err = hook(ctx, s); err != nil {
				return nil, err
			}
		}
		watch, err := s.Watch(ctx)
		if err != nil {
			return nil, err
		}
		return &nativeConsumer{hook: ctx, source: s, other: other, watch: watch}, nil
	}, func(ctx context.Context, n *nativeConsumer) error {
		s, err := SourceFor(ctx, "registry")
		if err != nil {
			return err
		}
		if s != n.source {
			return errors.New("OnStart did not receive CreateClient's source")
		}
		return nil
	})
	p := &sdk.Plugin{}
	p.RegisterCapability(PluginID, &Plugin{Impl: f.manager})
	sdk.RegisterResourcePlugin(p, c)
	features := []protocol.Feature{protocol.FeatureMaterial, protocol.FeatureSlots, protocol.FeatureHostCallback}
	agreed, err := f.client.Negotiate(t.Context(), features)
	require.NoError(t, err)
	require.ElementsMatch(t, features, agreed)
	_, err = f.client.Declarations(t.Context(), fixtureOwner)
	require.NoError(t, err)
	err = f.client.AttachSources(t.Context(), sourceConnection, 1, nil)
	require.Equal(t, codes.Unauthenticated, status.Code(err), "negotiation and pin do not bind")
	host := &callbackTestHost{get: h.get, invalidate: h.invalidate, watch: h.watch}
	stop, err := f.client.ServeCredentials(t.Context(), host)
	require.NoError(t, err)
	t.Cleanup(stop)
	return &generationFixture{brokerFixture: f, controller: c, host: h, stop: stop}
}

func fixtureSourceRefs(key string) []SourceRef {
	return []SourceRef{{Slot: "registry", Ref: []byte(key)}, {Slot: "mirror", Ref: []byte(key + "-mirror")}}
}

func (f *generationFixture) start(t *testing.T, key string) (*nativeConsumer, sourceSubscription) {
	t.Helper()
	err := awaitSourceOperation(t, "native start and construction Get", func() error {
		_, err := f.controller.StartConnection(t.Context(), sourceConnection)
		return err
	})
	require.NoError(t, err)
	var n *nativeConsumer
	route := resourcev2.AccessRoute{Connection: sourceConnection}
	err = f.controller.WithClient(t.Context(), route, func(_ context.Context, c *nativeConsumer) error {
		n = c
		return nil
	})
	require.NoError(t, err)
	current, err := nextSourceReplacement(t, n.watch)
	require.NoError(t, err)
	want := Replacement{Revision: f.host.revision.Load(), Status: StatusActive}
	require.Equal(t, want, current, "current notification first")
	require.Equal(t, sourceObservation{ref: key, limited: true}, awaitValue(t, f.host.gets, "construction Get"),
		"construction Get is bounded on the wire")
	sub := awaitValue(t, f.host.streams, "construction Watch")
	require.Equal(t, sourceObservation{ref: key}, sub.sourceObservation,
		"construction Watch has no acquisition deadline on the wire")
	return n, sub
}

func awaitSourceOperation(t *testing.T, event string, run func() error) error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- run() }()
	return awaitValue(t, done, event)
}

func nextSourceReplacement(t *testing.T, stream ReplacementStream) (Replacement, error) {
	t.Helper()
	type received struct {
		item Replacement
		err  error
	}
	done := make(chan received, 1)
	go func() {
		item, err := stream.Recv()
		done <- received{item, err}
	}()
	r := awaitValue(t, done, "Watch item or terminal error")
	return r.item, r.err
}

func requireRetiredSource(t *testing.T, n *nativeConsumer) {
	t.Helper()
	_, err := SourceFor(n.hook, "registry")
	require.ErrorIs(t, err, ErrSourceRetired)
	_, err = n.source.Get(t.Context())
	require.ErrorIs(t, err, ErrSourceRetired)
	err = n.source.Invalidate(t.Context(), Lease{}, TargetRejected)
	require.ErrorIs(t, err, ErrSourceRetired)
	_, err = n.source.Watch(t.Context())
	require.ErrorIs(t, err, ErrSourceRetired)
	_, err = nextSourceReplacement(t, n.watch)
	require.ErrorIs(t, err, ErrSourceRetired)
	require.NoError(t, n.watch.Close())
}

func TestAttachSourcesRequiresBothAgreedRoles(t *testing.T) {
	for _, role := range []protocol.Feature{protocol.FeatureSlots, protocol.FeatureHostCallback} {
		t.Run(string(role), func(t *testing.T) {
			opts := PluginOpts{Slots: []Slot{{Name: "api", Accepts: []string{TypeBearer}}}}
			f := newBrokerFixture(t, timeutil.NewFakeClock(), opts)
			ctx := t.Context()
			_, err := f.client.Negotiate(ctx, []protocol.Feature{protocol.FeatureMaterial, role})
			require.NoError(t, err)
			_, err = f.client.Declarations(ctx, fixtureOwner)
			require.NoError(t, err)
			if role == protocol.FeatureHostCallback {
				stop, bindErr := f.client.ServeCredentials(ctx, &callbackTestHost{})
				require.NoError(t, bindErr)
				t.Cleanup(stop)
				// A fully bound channel without the slots role must refuse before
				// decoding even a malformed SourceSet.
				err = f.conn.Invoke(ctx, pb.CredentialPlugin_AttachSources_FullMethodName, &pb.Version{}, &pb.Version{})
				require.Equal(t, codes.FailedPrecondition, status.Code(err))
			}
			err = f.client.AttachSources(ctx, sourceConnection, 1, nil)
			require.Equal(t, codes.FailedPrecondition, status.Code(err))
		})
	}
}

func TestAttachSourcesRejectsInvalidSetsOnBothSides(t *testing.T) {
	f := newGenerationFixture(t)
	ctx := t.Context()
	good := fixtureSourceRefs("first")
	require.NoError(t, f.client.AttachSources(ctx, sourceConnection, 3, good))
	for _, tc := range []struct {
		name, connection string
		revision         uint64
		refs             []SourceRef
		code             codes.Code
	}{
		{"unknown-connection", "absent", 1, nil, codes.NotFound},
		{"missing-connection", "", 1, nil, codes.InvalidArgument},
		{"zero-revision", sourceConnection, 0, nil, codes.InvalidArgument},
		{"older", sourceConnection, 2, nil, codes.FailedPrecondition},
		{"equal", sourceConnection, 3, nil, codes.FailedPrecondition},
		{"undeclared", sourceConnection, 4, []SourceRef{{Slot: "other", Ref: []byte(canary)}}, codes.InvalidArgument},
		{"duplicate-slot", sourceConnection, 4, []SourceRef{
			{Slot: "registry", Ref: []byte("x")}, {Slot: "registry", Ref: []byte("y")},
		}, codes.InvalidArgument},
		{"duplicate-reference", sourceConnection, 4, []SourceRef{
			{Slot: "registry", Ref: []byte("x")}, {Slot: "mirror", Ref: []byte("x")},
		}, codes.InvalidArgument},
		{"empty-reference", sourceConnection, 4, []SourceRef{{Slot: "registry"}}, codes.InvalidArgument},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := f.client.AttachSources(ctx, tc.connection, tc.revision, tc.refs)
			require.Equal(t, tc.code, status.Code(err))
			require.NotContains(t, err.Error(), canary)
			_, err = f.wire.AttachSources(ctx, &pb.SourceSet{Version: contract.CredentialWire, ConnectionId: tc.connection,
				BindingRevision: tc.revision, Slots: sourceFrames(tc.refs)})
			require.Equal(t, tc.code, status.Code(err), "bypass the typed host to test plugin admission")
			require.Empty(t, status.Convert(err).Message())
		})
	}
	// Failed validation did not replace the original binding. The attachment
	// never retained caller-owned reference bytes.
	clear(good[0].Ref)
	n, _ := f.start(t, "first")
	require.NoError(t, f.client.AttachSources(ctx, sourceConnection, 4, nil))
	requireRetiredSource(t, n)
	_, err := f.controller.StopConnection(ctx, sourceConnection)
	require.NoError(t, err)
	_, err = f.controller.StartConnection(ctx, sourceConnection)
	requireNativeCredentialClass(t, err, "UNAUTHORIZED")
}

type rejectionWaiter struct {
	context.Context
	joined chan<- struct{}
	once   sync.Once
}

// Done is consulted by the select that joins an in-flight identical rejection.
// Do not unblock the host until all joiners have actually reached that point.
func (w *rejectionWaiter) Done() <-chan struct{} {
	w.once.Do(func() { w.joined <- struct{}{} })
	return w.Context.Done()
}

func TestConcurrentSourceGetsAndExactRejections(t *testing.T) {
	f := newGenerationFixture(t)
	ctx := t.Context()
	require.NoError(t, f.client.AttachSources(ctx, sourceConnection, 1, fixtureSourceRefs("ref")))
	n, sub := f.start(t, "ref")
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	_, err := n.source.Get(canceled)
	require.ErrorIs(t, err, context.Canceled)
	require.Empty(t, f.host.gets, "an already canceled read does not reach the host")
	const concurrent = 10
	gets := make(chan error, concurrent)
	gate := make(chan struct{})
	releaseGets := sync.OnceFunc(func() { close(gate) })
	defer releaseGets()
	f.host.setGet(gate, nil)
	for range concurrent {
		go func() {
			lease, getErr := n.source.Get(context.Background())
			lease.Wipe()
			gets <- getErr
		}()
	}
	for range concurrent {
		select {
		case seen := <-f.host.gets:
			require.Equal(t, sourceObservation{ref: "ref"}, seen,
				"each caller reaches host; no acquisition deadline after start")
		case getErr := <-gets:
			t.Fatalf("Get ended before host release: %v", getErr)
		case <-time.After(testWatchdog):
			t.Fatal("timed out waiting for concurrent Get")
		}
	}
	releaseGets()
	for range concurrent {
		require.NoError(t, awaitValue(t, gets, "concurrent Get result"))
	}
	f.host.setGet(nil, nil)
	used, err := n.source.Get(ctx)
	require.NoError(t, err)
	defer used.Wipe()
	require.Equal(t, uint64(1), used.Revision)
	awaitValue(t, f.host.gets, "receipt Get")
	forged := used
	forged.Revision++
	require.Equal(t, codes.InvalidArgument, status.Code(n.source.Invalidate(ctx, forged, TargetRejected)))
	forged = used
	forged.Handle = []byte("substitute")
	require.Equal(t, codes.InvalidArgument, status.Code(n.source.Invalidate(ctx, forged, TargetRejected)))
	require.Equal(t, codes.InvalidArgument, status.Code(n.other.Invalidate(ctx, used, TargetRejected)))
	require.Equal(t, codes.InvalidArgument, status.Code(n.source.Invalidate(ctx, used, RejectionReason(canary))))
	require.Empty(t, f.host.rejections)

	rejected := make(chan error, concurrent)
	release := make(chan struct{})
	releaseReports := sync.OnceFunc(func() { close(release) })
	defer releaseReports()
	f.host.mu.Lock()
	f.host.rejectGate = release
	f.host.mu.Unlock()
	go func() { rejected <- n.source.Invalidate(ctx, used, TargetRejected) }()
	require.Equal(t, uint64(1), awaitValue(t, f.host.rejections, "first rejection"))
	joined := make(chan struct{}, concurrent-1)
	for i := 1; i < concurrent; i++ {
		go func() {
			rejected <- n.source.Invalidate(&rejectionWaiter{Context: ctx, joined: joined}, used, TargetRejected)
		}()
	}
	for i := 1; i < concurrent; i++ {
		awaitSignal(t, joined, "rejection waiter")
	}
	waiter, leave := context.WithCancel(ctx)
	left := make(chan error, 1)
	go func() {
		left <- n.source.Invalidate(&rejectionWaiter{Context: waiter, joined: joined}, used, TargetRejected)
	}()
	awaitSignal(t, joined, "cancelable waiter")
	leave()
	require.ErrorIs(t, awaitValue(t, left, "waiter departure"), context.Canceled,
		"a waiter leaves without canceling the shared RPC")
	releaseReports()
	for range concurrent {
		require.NoError(t, awaitValue(t, rejected, "coalesced rejection"))
	}
	require.Empty(t, f.host.rejections, "one host request for identical simultaneous reports")
	require.Equal(t, uint64(2), f.host.revision.Load())
	sub.updates <- Replacement{Revision: 2, Status: StatusActive}
	update, err := nextSourceReplacement(t, n.watch)
	require.NoError(t, err)
	require.Equal(t, uint64(2), update.Revision)
	next, err := n.source.Get(ctx)
	require.NoError(t, err)
	defer next.Wipe()
	require.Equal(t, uint64(2), next.Revision)
	require.NoError(t, n.source.Invalidate(ctx, used, TargetRejected))
	require.Equal(t, uint64(1), awaitValue(t, f.host.rejections, "late rejection"),
		"late report names only the actual older revision")
	require.Equal(t, uint64(2), f.host.revision.Load(), "late rejection did not evict the replacement")
}

func TestSourceFencesReattachmentRetirementAndRollback(t *testing.T) {
	f := newGenerationFixture(t)
	ctx := t.Context()
	require.NoError(t, f.client.AttachSources(ctx, sourceConnection, 1, fixtureSourceRefs("A")))
	a, first := f.start(t, "A")
	gate := make(chan struct{})
	releaseGet := sync.OnceFunc(func() { close(gate) })
	defer releaseGet()
	f.host.setGet(gate, nil)
	type outcome struct {
		lease Lease
		err   error
	}
	result := make(chan outcome, 1)
	go func() {
		lease, err := a.source.Get(ctx)
		result <- outcome{lease: lease, err: err}
	}()
	select {
	case <-f.host.gets: // Host is inside Get while AttachSources replaces its authority.
	case early := <-result:
		t.Fatalf("Get ended before replacement: %v", early.err)
	case <-time.After(testWatchdog):
		t.Fatal("timed out waiting for Get before replacement")
	}
	require.NoError(t, awaitSourceOperation(t, "replacement while host Get is suspended", func() error {
		return f.client.AttachSources(ctx, sourceConnection, 2, fixtureSourceRefs("B"))
	}))
	releaseGet()
	late := awaitValue(t, result, "retired Get")
	require.ErrorIs(t, late.err, ErrSourceRetired)
	require.Empty(t, late.lease)
	requireRetiredSource(t, a)
	awaitSignal(t, first.done, "first idle watch cancellation")
	f.host.setGet(nil, nil)
	_, err := f.controller.StopConnection(ctx, sourceConnection)
	require.NoError(t, err)
	f.host.revision.Store(7)
	b, second := f.start(t, "B")
	old, err := b.source.Get(ctx)
	require.NoError(t, err)
	defer old.Wipe()
	awaitValue(t, f.host.gets, "second receipt")
	_, err = f.controller.StopConnection(ctx, sourceConnection)
	require.NoError(t, err)
	requireRetiredSource(t, b)
	awaitSignal(t, second.done, "second idle watch cancellation")
	f.host.revision.Store(6)
	_, err = f.controller.StartConnection(ctx, sourceConnection)
	require.Equal(t, codes.DataLoss, status.Code(err),
		"the same attached reference cannot roll back across a native restart")
	awaitValue(t, f.host.gets, "replayed revision")
	f.host.revision.Store(8)
	freshB, _ := f.start(t, "B")
	err = freshB.source.Invalidate(ctx, old, TargetRejected)
	require.Equal(t, codes.InvalidArgument, status.Code(err), "receipt still belongs to its original generation")
	require.NoError(t, f.client.AttachSources(ctx, sourceConnection, 3, fixtureSourceRefs("new-A")))
	_, err = f.controller.StopConnection(ctx, sourceConnection)
	require.NoError(t, err)
	freshA, _ := f.start(t, "new-A")
	requireRetiredSource(t, a)
	requireRetiredSource(t, freshB)
	// The same native ID reappearing must not restore its previous attachment.
	require.NoError(t, f.controller.ApplyConnections(ctx, nil))
	requireRetiredSource(t, freshA)
	require.NoError(t, f.controller.ApplyConnections(ctx, []types.Connection{{ID: sourceConnection}}))
	_, err = f.wire.AttachSources(ctx, &pb.SourceSet{Version: contract.CredentialWire, ConnectionId: sourceConnection,
		BindingRevision: 3, Slots: sourceFrames(fixtureSourceRefs("replayed"))})
	require.Equal(t, codes.FailedPrecondition, status.Code(err))
	_, err = f.controller.StartConnection(ctx, sourceConnection)
	requireNativeCredentialClass(t, err, "UNAUTHORIZED")
}

func TestHostCredentialFailuresLeaveNativeStartAsReviewedClassesOnly(t *testing.T) {
	f := newGenerationFixture(t)
	ctx := t.Context()
	require.NoError(t, f.client.AttachSources(ctx, sourceConnection, 1, fixtureSourceRefs("ref")))
	for _, tc := range []struct {
		failure *FailureError
		code    string
	}{
		{&FailureError{Kind: ErrCredentialRequired, Slot: "registry"}, "UNAUTHORIZED"},
		{&FailureError{Kind: ErrInteractionRequired}, "UNAUTHORIZED"},
		{&FailureError{Kind: ErrAccessRequired, Slot: "registry"}, "FORBIDDEN"},
		{&FailureError{Kind: ErrAccessRequired, Slot: "mirror"}, "FORBIDDEN"}, // Not this call's slot: class only.
	} {
		f.host.setGet(nil, tc.failure)
		_, err := f.controller.StartConnection(ctx, sourceConnection)
		requireNativeCredentialClass(t, err, tc.code)
		readiness, err := f.controller.GetConnectionStatus(ctx, sourceConnection)
		require.NoError(t, err)
		require.Equal(t, types.ConnectionStatusFailed, readiness.Status)
	}
}

func TestSourceWatchSurvivesGetOvertakingQueuedRevision(t *testing.T) {
	f := newGenerationFixture(t)
	ctx := t.Context()
	require.NoError(t, f.client.AttachSources(ctx, sourceConnection, 1, fixtureSourceRefs("watch")))
	queued, release := make(chan struct{}), make(chan struct{})
	resume := sync.OnceFunc(func() { close(release) })
	defer resume()
	wait := workerSignals(t)
	var decoded atomic.Int32
	h := f.manager.callbackClient()
	h.conn = afterWatchReceive{h.conn, func() {
		if decoded.Add(1) == 2 { // Hold the decoded second notification, not the initial snapshot.
			close(queued)
			_ = wait(release, "commit Get(3) before publishing the queued Watch(2)")
		}
	}}
	n, sub := f.start(t, "watch")
	f.host.revision.Store(2)
	sub.updates <- Replacement{Revision: 2, Status: StatusRevoked}
	var got Replacement
	done := make(chan error, 1)
	go func() {
		var err error
		got, err = n.watch.Recv()
		done <- err
	}()
	awaitSignal(t, queued, "Watch(2) arrived in order on the bound stream")
	f.host.revision.Store(3)
	lease, err := n.source.Get(ctx)
	require.NoError(t, err)
	require.Equal(t, uint64(3), lease.Revision)
	lease.Wipe()
	sub.updates <- Replacement{Revision: 3, Status: StatusActive}
	resume()
	require.NoError(t, awaitValue(t, done, "same Recv skips Watch(2) and delivers Watch(3)"))
	require.Equal(t, Replacement{Revision: 3, Status: StatusActive}, got)
	f.host.revision.Store(4)
	sub.updates <- Replacement{Revision: 4, Status: StatusRefreshing}
	next, err := nextSourceReplacement(t, n.watch)
	require.NoError(t, err)
	require.Equal(t, Replacement{Revision: 4, Status: StatusRefreshing}, next)
	require.Equal(t, int32(4), decoded.Load(), "one stream consumed each notification exactly once")
}
