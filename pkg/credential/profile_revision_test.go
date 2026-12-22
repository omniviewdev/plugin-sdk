package credential //nolint:testpackage // Drive independent host grants and native generations over the real broker.

import (
	"context"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
	"github.com/omniviewdev/plugin-sdk/pkg/utils/timeutil"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/credential"
)

// A fresh reference denotes a fresh host grant, even for the same configured
// profile ID. The host never authorizes a callback from that ID or a slot name.
type profileGrant struct {
	ref      string
	revision uint64
	changed  chan struct{}
}

func (g *profileGrant) snapshot() Replacement {
	return Replacement{Revision: g.revision, Status: StatusActive}
}

type profileGrantHost struct {
	rejectCallbacks
	mu      sync.Mutex
	current *profileGrant
	calls   []string
}

func (h *profileGrantHost) replace(ref string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.current != nil {
		close(h.current.changed)
		h.current = nil
	}
	if ref != "" {
		h.current = &profileGrant{ref: ref, revision: 1, changed: make(chan struct{})}
	}
}

// Called under mu. Keep transport visits separate from material deliveries.
func (h *profileGrantHost) lookup(method string, ref []byte) *profileGrant {
	h.calls = append(h.calls, method+"/"+string(ref))
	if g := h.current; g != nil && g.ref == string(ref) {
		return g
	}
	return nil
}

func (h *profileGrantHost) takeCalls() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	calls := h.calls
	h.calls = nil
	return calls
}

func (h *profileGrantHost) Get(_ context.Context, ref []byte, _ []Claim) (Lease, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	g := h.lookup("Get", ref)
	if g == nil {
		return Lease{}, classError(codes.Unauthenticated)
	}
	return Lease{Type: TypeBearer, Issuer: IssuerRef{Plugin: fixtureOwner, Issuer: fixtureIssuer},
		Handle: []byte("lease/" + g.ref), Revision: g.revision, Revocation: TTLBound, Expiry: Static(),
		Material: Bearer([]byte(g.ref + "/" + canary))}, nil
}

func (h *profileGrantHost) Invalidate(_ context.Context, ref, handle []byte, revision uint64,
	reason RejectionReason,
) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	g := h.lookup("Invalidate", ref)
	if g == nil {
		return classError(codes.Unauthenticated)
	}
	if string(handle) != "lease/"+g.ref || revision != g.revision || reason != TargetRejected {
		return classError(codes.FailedPrecondition)
	}
	g.revision++
	close(g.changed)
	g.changed = make(chan struct{})
	return nil
}

func (h *profileGrantHost) Watch(ctx context.Context, ref []byte, _ []Claim) (Replacement, ReplacementStream, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	g := h.lookup("Watch", ref)
	if g == nil {
		return Replacement{}, nil, classError(codes.Unauthenticated)
	}
	sub, cancel := context.WithCancel(ctx)
	changed := g.changed
	return g.snapshot(), callbackTestUpdates{recv: func() (Replacement, error) {
		select {
		case <-sub.Done():
			return Replacement{}, sub.Err()
		case <-changed:
		}
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.current != g {
			return Replacement{}, classError(codes.Unauthenticated)
		}
		changed = g.changed
		return g.snapshot(), nil
	}, close: func() error { cancel(); return nil }}, nil
}

type profileAcquisition struct {
	source Source
	lease  Lease
	err    error
}

type profileAttachReply struct {
	version *pb.Version
	err     error
	trailer metadata.MD
}

func TestRecreatedProfileRequiresFreshHostGrant(t *testing.T) {
	for _, order := range []string{"earlier-first", "replacement-first"} {
		t.Run(order, func(t *testing.T) { checkRecreatedProfileGrant(t, order == "replacement-first") })
	}
}

func checkRecreatedProfileGrant(t *testing.T, replacementFirst bool) {
	t.Helper()
	const oldRef, newRef = "original-ref", "replacement-ref"
	held, gate := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(gate) })
	defer release()
	wait := workerSignals(t)
	holdFirst := func(call context.Context, in any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
		if r, ok := in.(*pb.SourceSet); ok && info.FullMethod == pb.CredentialPlugin_AttachSources_FullMethodName &&
			r.GetConnectionId() == sourceConnection && r.GetBindingRevision() == 1 {
			close(held)
			if err := wait(gate, "release first profile attachment"); err != nil {
				return nil, err
			}
		}
		return next(call, in)
	}
	clock := timeutil.NewFakeClock()
	cfg := brokerConfig{fixtureConfig: fixtureConfig{interceptor: holdFirst}}
	f := configuredBrokerFixture(t, clock, testOpts(clock), cfg)
	acquired := make(chan profileAcquisition, 4)
	controller := sourceController(t, func(ctx context.Context) (*nativeConsumer, error) {
		var a profileAcquisition
		a.source, a.err = SourceFor(ctx, "registry")
		if a.err == nil {
			a.lease, a.err = a.source.Get(ctx) // The constructor actually needs material to start.
		}
		acquired <- a
		if a.err != nil {
			return nil, a.err
		}
		return &nativeConsumer{source: a.source}, nil
	}, nil)
	(&Plugin{Impl: f.manager}).bindCredentialSources(controller)
	handshake(t, f.client)
	host := &profileGrantHost{}
	stop, err := f.client.ServeCredentials(t.Context(), host)
	require.NoError(t, err)
	t.Cleanup(stop)
	callback := f.manager.callbackClient()
	raw := pb.NewCredentialHostClient(callback.conn)
	probe := &replyDecodeProbe{ClientConnInterface: callback.conn}
	callback.conn = probe // Count actual Get response bodies before native receipt validation.

	// Raw primary RPCs don't stage typed host scopes. Keep both callback
	// decoder scopes active: only the host grant may reject the revoked ref.
	for _, ref := range []string{oldRef, newRef} {
		publish, scopeErr := f.client.scopes.stageSources(ref, 1, []SourceRef{{Slot: "registry", Ref: []byte(ref)}},
			f.manager.inventory.GetSlots())
		require.NoError(t, scopeErr)
		publish(true)
	}
	ctx, cancel := context.WithTimeout(t.Context(), testWatchdog)
	defer cancel()
	host.replace(oldRef)
	require.NoError(t, controller.ApplyConnections(ctx, []types.Connection{{ID: sourceConnection, Name: "original"}}))
	req := &pb.SourceRequest{Version: contract.CredentialWire, SourceRef: []byte(oldRef)}
	control, err := raw.Get(ctx, req)
	require.NoError(t, err)
	require.Equal(t, []byte(oldRef+"/"+canary), control.GetMaterial().GetFields()["token"])
	wipeProtectedMessage(control)
	require.Equal(t, []string{"Get/" + oldRef}, host.takeCalls())

	attach := func(ref string, revision uint64) profileAttachReply {
		var r profileAttachReply
		set := &pb.SourceSet{Version: contract.CredentialWire, ConnectionId: sourceConnection, BindingRevision: revision,
			Slots: []*pb.Source{{Slot: "registry", SourceRef: []byte(ref)}}}
		r.version, r.err = f.wire.AttachSources(ctx, set, grpc.Trailer(&r.trailer))
		return r
	}
	ack := func(r profileAttachReply) {
		t.Helper()
		require.NoError(t, r.err)
		require.Equal(t, contract.CredentialWire, r.version.GetVersion())
	}
	first := make(chan profileAttachReply, 1)
	go func() { first <- attach(oldRef, 1) }()
	awaitSignal(t, held, "original profile's first raw attachment admitted but not applied")

	host.replace("") // Withdraw authority before the original inventory entry disappears.
	var trailer metadata.MD
	refused, err := raw.Get(ctx, req, grpc.Trailer(&trailer))
	require.Nil(t, refused)
	wantFailure{code: codes.Unauthenticated}.wire(t, err, trailer)
	require.Equal(t, []string{"Get/" + oldRef}, host.takeCalls(), "the host, not the SDK scope gate, refused it")
	require.NoError(t, controller.ApplyConnections(ctx, nil))
	_, err = controller.GetConnection(ctx, sourceConnection)
	require.Equal(t, "NOT_FOUND", resourcev2.ErrorCode(err))
	require.NoError(t, controller.ApplyConnections(ctx, []types.Connection{{ID: sourceConnection, Name: "replacement"}}))

	// WithClient only borrows. An automatic start scheduled by the host uses
	// StartConnection, just like a user-initiated start; there is no SDK auto-start path.
	route := resourcev2.AccessRoute{Connection: sourceConnection}
	borrowed := false
	err = controller.WithClient(ctx, route, func(context.Context, *nativeConsumer) error { borrowed = true; return nil })
	require.Equal(t, "INVALID_REQUEST", resourcev2.ErrorCode(err))
	require.False(t, borrowed)
	require.Empty(t, acquired)
	_, err = controller.StartConnection(ctx, sourceConnection)
	requireNativeCredentialClass(t, err, "UNAUTHORIZED")
	absent := awaitValue(t, acquired, "host-scheduled native start before any attachment")
	require.ErrorIs(t, absent.err, ErrCredentialRequired)
	require.Nil(t, absent.source)
	require.Zero(t, absent.lease)
	require.Empty(t, host.takeCalls(), "an absent reference must not reach Get")
	require.Zero(t, probe.decodes.Load())

	host.replace(newRef)
	if replacementFirst {
		ack(attach(newRef, 2))
		release()
		late := awaitValue(t, first, "revision one refused after revision two")
		require.Nil(t, late.version)
		wantFailure{code: codes.FailedPrecondition}.wire(t, late.err, late.trailer)
	} else {
		release()
		ack(awaitValue(t, first, "revision one applied before revision two"))
		_, err = controller.StartConnection(ctx, sourceConnection)
		requireNativeCredentialClass(t, err, "UNAUTHORIZED")
		stale := awaitValue(t, acquired, "constructor asked the host about the revoked reference")
		require.NotNil(t, stale.source, "SourceFor found the delayed revision's reference")
		wantFailure{code: codes.Unauthenticated}.host(t, stale.err)
		require.Equal(t, []string{"Get/" + oldRef}, host.takeCalls())
		require.Zero(t, stale.lease)
		require.Zero(t, probe.decodes.Load(), "no response material crossed the callback transport")
		ack(attach(newRef, 2))
		l, getErr := stale.source.Get(ctx)
		require.ErrorIs(t, getErr, ErrSourceRetired)
		require.Zero(t, l)
		require.ErrorIs(t, stale.source.Invalidate(ctx, Lease{}, TargetRejected), ErrSourceRetired)
		w, watchErr := stale.source.Watch(ctx)
		require.Nil(t, w)
		require.ErrorIs(t, watchErr, ErrSourceRetired)
		require.Empty(t, host.takeCalls(), "the retained source cannot borrow the new grant")
	}

	status, err := controller.StartConnection(ctx, sourceConnection)
	require.NoError(t, err)
	require.Equal(t, types.ConnectionStatusConnected, status.Status)
	require.Equal(t, "replacement", status.Connection.Name)
	fresh := awaitValue(t, acquired, "native construction using the acknowledged replacement")
	require.NoError(t, fresh.err)
	require.Equal(t, []string{"Get/" + newRef}, host.takeCalls())
	require.Equal(t, int32(1), probe.decodes.Load(), "positive control: exactly one material reply reached construction")
	defer fresh.lease.Wipe()
	require.Equal(t, []byte(newRef+"/"+canary), fresh.lease.Material["token"])
	require.Equal(t, []byte("lease/"+newRef), fresh.lease.Handle)
	require.NoError(t, controller.WithClient(ctx, route, func(_ context.Context, n *nativeConsumer) error {
		borrowed = n.source == fresh.source
		return nil
	}))
	require.True(t, borrowed, "the connected native client owns the successful constructor's source")
	w, err := fresh.source.Watch(ctx)
	require.NoError(t, err)
	defer w.Close()
	current, err := nextSourceReplacement(t, w)
	require.NoError(t, err)
	require.Equal(t, Replacement{Revision: fresh.lease.Revision, Status: StatusActive}, current)
	require.NoError(t, fresh.source.Invalidate(ctx, fresh.lease, TargetRejected))
	next, err := nextSourceReplacement(t, w)
	require.NoError(t, err)
	require.Equal(t, Replacement{Revision: current.Revision + 1, Status: StatusActive}, next)
	require.Equal(t, []string{"Watch/" + newRef, "Invalidate/" + newRef}, host.takeCalls())
}
