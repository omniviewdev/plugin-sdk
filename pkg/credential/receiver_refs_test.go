package credential //nolint:testpackage // Separate the sender's knowledge from the receiver's on a real bound pair.

import (
	"context"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/protobuf/proto"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
	"github.com/omniviewdev/plugin-sdk/pkg/utils/timeutil"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/credential"
)

// Give the plugin an additional declared ref on the actual primary RPC. The
// host legitimately authorizes Get of the original ref but cannot filter lease
// handles against refs its own sender did not publish. Neither endpoint's wire
// decoder, callback client, exact-channel check or receipt fence is replaced.
type extraReceiverRef struct{ pb.CredentialPluginClient }

func (p extraReceiverRef) AttachSources(
	ctx context.Context, in *pb.SourceSet, opts ...grpc.CallOption,
) (*pb.Version, error) {
	if in.GetConnectionId() == sourceConnection {
		in = proto.CloneOf(in)
		in.Slots = append(in.Slots, &pb.Source{Slot: "mirror", SourceRef: []byte("consumer-sibling")})
	}
	return p.CredentialPluginClient.AttachSources(ctx, in, opts...)
}

func (p extraReceiverRef) Issue(
	ctx context.Context, in *pb.IssueRequest, opts ...grpc.CallOption,
) (*pb.IssueResult, error) {
	in = proto.CloneOf(in)
	in.Inputs = append(in.Inputs, &pb.Source{Slot: "second", SourceRef: []byte("input-sibling")})
	return p.CredentialPluginClient.Issue(ctx, in, opts...)
}

type receiverAttempt struct {
	request IssueRequest
	finish  chan struct{}
	caller  <-chan struct{}
	exited  <-chan struct{}
}

type receiptFixture struct {
	*brokerFixture
	controller *resourcev2.Controller[nativeConsumer]
	visits     chan receiverAttempt
	lease      atomic.Pointer[Lease]
	source     Source
}

func newReceiptFixture(
	t *testing.T, clock *timeutil.FakeClock, interceptor grpc.UnaryServerInterceptor,
) *receiptFixture {
	t.Helper()
	f := &receiptFixture{visits: make(chan receiverAttempt, 1)}
	opts := testOpts(clock)
	opts.Slots = append(opts.Slots, Slot{Name: "mirror", Accepts: []string{TypeBearer}})
	opts.Issuers[0].Requires = []Slot{
		{Name: "parent", Accepts: []string{TypeBearer}}, {Name: "second", Accepts: []string{TypeBearer}},
	}
	wait := workerSignals(t)
	opts.Issuers[0].Issue = func(ctx context.Context, r IssueRequest) (IssueResult, error) {
		end := make(chan struct{})
		exited := make(chan struct{})
		defer close(exited)
		select {
		case f.visits <- receiverAttempt{r, end, ctx.Done(), exited}:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		if r.OperationID == "withhold-canceled-attempt" {
			if err := wait(end, "release noncooperative issuer"); err != nil {
				return nil, err
			}
			return nil, ctx.Err()
		}
		select {
		case <-end:
			return Issued(testMaterial(), Static()), nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	config := brokerConfig{fixtureConfig: fixtureConfig{interceptor: interceptor}}
	f.brokerFixture = configuredBrokerFixture(t, clock, opts, config)
	sources := make(chan Source, 1)
	f.controller = sourceController(t, func(ctx context.Context) (*nativeConsumer, error) {
		s, err := SourceFor(ctx, "registry")
		if err != nil {
			return nil, err
		}
		sources <- s
		return &nativeConsumer{source: s}, nil
	}, nil)
	(&Plugin{Impl: f.manager}).bindCredentialSources(f.controller)
	handshake(t, f.client)
	host := &callbackTestHost{get: func(context.Context, []byte) (Lease, error) {
		return *f.lease.Load(), nil
	}}
	stop, err := f.client.ServeCredentials(t.Context(), host)
	require.NoError(t, err)
	t.Cleanup(stop)
	f.client.rpc = extraReceiverRef{f.client.rpc}
	refs := []SourceRef{{Slot: "registry", Ref: []byte("consumer")}}
	require.NoError(t, f.client.AttachSources(t.Context(), sourceConnection, 1, refs))
	_, err = f.controller.StartConnection(t.Context(), sourceConnection)
	require.NoError(t, err)
	f.source = awaitValue(t, sources, "native consumer source")
	return f
}

func (f *receiptFixture) attempt(t *testing.T, id string, raw bool) (IssueRequest, func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	done := make(chan error, 1)
	go func() {
		refs := []SourceRef{{Slot: "parent", Ref: []byte(id)}}
		if raw {
			_, err := f.wire.Issue(ctx, &pb.IssueRequest{Version: contract.CredentialWire, IssuerId: fixtureIssuer,
				CandidateKey: "candidate", OperationId: id, Silent: true, Inputs: sourceFrames(refs)})
			done <- err
			return
		}
		r := testIssue()
		r.OperationID, r.Inputs, r.MaxTTL = id, refs, 0
		_, err := f.client.Issue(ctx, r)
		done <- err
	}()
	var v receiverAttempt
	select {
	case v = <-f.visits:
	case err := <-done:
		t.Fatalf("Issue returned before native issuer entry: %v", err)
	case <-time.After(testWatchdog):
		t.Fatal("timed out waiting for native issuer entry")
	}
	require.Equal(t, id, v.request.OperationID)
	return v.request, sync.OnceFunc(func() {
		close(v.finish)
		require.NoError(t, awaitValue(t, done, "completed native issuer and scope cleanup"))
	})
}

func (f *receiptFixture) attachOther(ctx context.Context, ref string, rev uint64) error {
	_, err := f.wire.AttachSources(ctx, &pb.SourceSet{Version: contract.CredentialWire,
		ConnectionId: "other-connection", BindingRevision: rev,
		Slots: []*pb.Source{{Slot: "registry", SourceRef: []byte(ref)}}})
	return err
}

func TestReceiverLeaseNamespaceIncludesAllActiveSourcesAndInputs(t *testing.T) {
	f := newReceiptFixture(t, timeutil.NewFakeClock(), nil)
	ctx := t.Context()
	connections := []types.Connection{{ID: sourceConnection}, {ID: "other-connection"}}
	require.NoError(t, f.controller.ApplyConnections(ctx, connections))
	require.NoError(t, f.attachOther(ctx, "other-source", 1))
	a, endA := f.attempt(t, "input-a", false)
	_, endB := f.attempt(t, "input-b", true)
	var rev uint64
	check := func(get func(context.Context) (Lease, error), name string, parent, allowed bool) {
		t.Helper()
		rev++
		original := issuerParentLease(rev)
		original.ParentLeases = [][]byte{[]byte("distinct-parent"), []byte("another-parent")}
		if parent {
			original.ParentLeases[1] = []byte(name) // Checking only the first parent is insufficient.
		} else {
			original.Handle = []byte(name)
		}
		f.lease.Store(&original)
		var l Lease
		err := awaitSourceOperation(t, "typed callback Get", func() error {
			var err error
			l, err = get(ctx)
			return err
		})
		if allowed {
			require.NoError(t, err)
			require.Equal(t, original.Material, l.Material)
			require.Equal(t, original.Handle, l.Handle)
			require.Equal(t, original.ParentLeases, l.ParentLeases)
			l.Wipe()
		} else {
			requireNoClientLease(t, l, err) // DataLoss from receiver, not Internal from sending host.
		}
		require.Equal(t, testMaterial(), original.Material)
	}
	input := func(ctx context.Context) (Lease, error) { return a.Input(ctx, "parent") }
	for _, get := range []func(context.Context) (Lease, error){f.source.Get, input} {
		for _, parent := range []bool{false, true} {
			for _, name := range []string{"consumer-sibling", "other-source", "input-sibling", "input-b"} {
				check(get, name, parent, false)
			}
			check(get, "independent-lease", parent, true)
		}
	}
	endB()
	check(input, "input-b", true, true)
	require.NoError(t, f.attachOther(ctx, "new-source", 2))
	check(f.source.Get, "other-source", true, true)
	check(f.source.Get, "new-source", false, false)
	require.NoError(t, f.controller.ApplyConnections(ctx, []types.Connection{{ID: sourceConnection}}))
	check(input, "new-source", false, true)
	endA()
	check(f.source.Get, "input-sibling", true, true)
	require.NoError(t, f.controller.ApplyConnections(ctx, nil))
	r := &f.manager.callbackClient().refs
	r.mu.RLock()
	remaining := len(r.live)
	r.mu.RUnlock()
	require.Zero(t, remaining, "no historical reference index")
}

func TestReceiverForgetsCanceledInputBeforeNoncooperativeIssuerReturns(t *testing.T) {
	requestDeadline := make(chan time.Time, 1)
	drop := func(ctx context.Context, in any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
		if info.FullMethod == pb.CredentialPlugin_Issue_FullMethodName {
			at, _ := ctx.Deadline()
			requestDeadline <- at
			return next(context.Background(), in) // Neither the deadline nor cancellation authority may be discarded.
		}
		return next(ctx, in)
	}
	f := newReceiptFixture(t, timeutil.NewFakeClock(), drop)
	ctx, cancel := context.WithTimeout(t.Context(), time.Hour)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := f.wire.Issue(ctx, &pb.IssueRequest{Version: contract.CredentialWire, IssuerId: fixtureIssuer,
			OperationId: "withhold-canceled-attempt", CandidateKey: "candidate", Silent: true,
			Inputs: []*pb.Source{{Slot: "parent", SourceRef: []byte("temporary-ref")}}})
		done <- err
	}()
	v := awaitValue(t, f.visits, "native issuer with a live input")
	release := sync.OnceFunc(func() { close(v.finish) })
	defer release()
	at := awaitValue(t, requestDeadline, "original wire deadline before middleware dropped its context")
	native, limited := v.request.callbacks.parent.Deadline()
	require.True(t, limited)
	require.False(t, at.IsZero())
	require.Equal(t, at, native)
	l := issuerParentLease(1)
	l.ParentLeases = [][]byte{[]byte("temporary-ref")}
	f.lease.Store(&l)
	rejected, err := f.source.Get(t.Context())
	requireNoClientLease(t, rejected, err)
	cancel()
	awaitSignal(t, v.caller, "original native RPC observed cancellation")
	_, err = v.request.Input(context.Background(), "parent")
	require.ErrorIs(t, err, context.Canceled)
	allowed, err := f.source.Get(t.Context())
	require.NoError(t, err, "a canceled issuer's ref is not a live namespace reservation")
	allowed.Wipe()
	select {
	case <-v.exited:
		t.Fatal("issuer did not stay inside its hook")
	default:
	}
	release()
	awaitSignal(t, v.exited, "canceled native issuer exit")
	require.Equal(t, codes.Canceled, errorClass(awaitValue(t, done, "canceled primary call")))
}

func TestReceiverRechecksNewReferencesAfterSuccessfulGetTelemetry(t *testing.T) {
	for _, role := range []string{"source-primary", "input-parent"} {
		t.Run(role, func(t *testing.T) {
			f := newReceiptFixture(t, timeutil.NewFakeClock(), nil)
			ctx := t.Context()
			profiles := []types.Connection{{ID: sourceConnection}, {ID: "other-connection"}}
			require.NoError(t, f.controller.ApplyConnections(ctx, profiles))
			get := f.source.Get
			original := issuerParentLease(1)
			if role == "input-parent" {
				r, finish := f.attempt(t, "input", false)
				defer finish()
				get = func(ctx context.Context) (Lease, error) { return r.Input(ctx, "parent") }
				original.ParentLeases = [][]byte{[]byte("first-parent"), []byte("arriving-ref")}
			} else {
				original.Handle = []byte("arriving-ref")
			}
			f.lease.Store(&original)
			held, release := holdCredentialReceipt(t, pb.CredentialHost_Get_FullMethodName)
			defer release()
			var lease Lease
			done := make(chan error, 1)
			go func() {
				var err error
				lease, err = get(ctx)
				done <- err
			}()
			awaitSignal(t, held, "Get admitted before the other connection bound the same bytes")
			require.NoError(t, f.attachOther(ctx, "arriving-ref", 1))
			release()
			err := awaitValue(t, done, "local Get delivery after namespace change")
			requireNoClientLease(t, lease, err)
			require.Equal(t, testMaterial(), original.Material)
		})
	}
}

// Retain byte aliases, not copies. The shared transport deliberately hides
// the destination protobuf; inspect only the decoded slices on this one
// returning call. Never substitute a destination, codec or admission result.
type decodedLeaseAliases struct {
	grpc.ClientConnInterface
	seen chan<- [3][]byte
}

func (p decodedLeaseAliases) Invoke(ctx context.Context, method string, in, out any, opts ...grpc.CallOption) error {
	err := p.ClientConnInterface.Invoke(ctx, method, in, out, opts...)
	if err == nil && method == pb.CredentialHost_Get_FullMethodName {
		r := reflect.ValueOf(out).Elem().FieldByName("message").Elem().Elem()
		material := r.FieldByName("Material").Elem().FieldByName("Fields")
		envelope := r.FieldByName("Envelope").Elem()
		p.seen <- [3][]byte{material.MapIndex(reflect.ValueOf("token")).Bytes(), envelope.FieldByName("LeaseHandle").Bytes(),
			envelope.FieldByName("ParentLeases").Index(0).Bytes()}
	}
	return err
}

func TestSourceAndIssuerInputWipeLeaseAtExactLocalExpiry(t *testing.T) {
	for _, role := range []string{"source", "issuer-input"} {
		t.Run(role, func(t *testing.T) {
			clock := timeutil.NewFakeClock()
			f := newReceiptFixture(t, clock, nil)
			get := f.source.Get
			if role == "issuer-input" {
				r, finish := f.attempt(t, "input", false)
				defer finish()
				get = func(ctx context.Context) (Lease, error) { return r.Input(ctx, "parent") }
			}
			original := issuerParentLease(1)
			original.Expiry, original.MaxTTL = Until(clock.Now().Add(time.Minute)), time.Minute
			original.ParentLeases = [][]byte{[]byte("original-parent")}
			f.lease.Store(&original)
			control, err := get(t.Context())
			require.NoError(t, err, "the same finite lease is valid before expiry")
			defer control.Wipe()
			seen := make(chan [3][]byte, 1)
			h := f.manager.callbackClient()
			h.conn = decodedLeaseAliases{h.conn, seen}
			atEnd, unblock := holdCredentialReceipt(t, pb.CredentialHost_Get_FullMethodName)
			defer unblock()
			var got Lease
			done := make(chan error, 1)
			go func() {
				var receiptErr error
				got, receiptErr = get(t.Context())
				done <- receiptErr
			}()
			awaitSignal(t, atEnd, "successful Get held after receipt admission")
			aliases := awaitValue(t, seen, "receiver-owned bytes before presentation")
			for i, want := range [][]byte{original.Material["token"], original.Handle, original.ParentLeases[0]} {
				require.Equal(t, want, aliases[i])
			}
			clock.Advance(time.Minute)
			unblock()
			err = awaitValue(t, done, "typed expiry at final handoff")
			require.ErrorIs(t, err, ErrLeaseExpired)
			wantFailure{code: codes.DataLoss}.host(t, err)
			require.Zero(t, got)
			for _, alias := range aliases {
				require.Equal(t, make([]byte, len(alias)), alias, "wipe decoded backing storage")
			}
			require.Equal(t, testMaterial(), original.Material)
			require.Equal(t, []byte("upstream-lease"), original.Handle)
			require.Equal(t, []byte("original-parent"), original.ParentLeases[0])
			require.Equal(t, original.Material, control.Material, "do not wipe a previous caller's lease")
		})
	}
}

func checkContendedLease(t *testing.T, change string, host Lease, p *sourceProgress, got Lease, err error) {
	t.Helper()
	if change == "healthy" {
		require.NoError(t, err)
		require.Equal(t, host.Handle, got.Handle)
		require.Equal(t, host.ParentLeases, got.ParentLeases)
		require.Equal(t, host.Material, got.Material)
		got.Wipe()
		return
	}
	requireNoClientLease(t, got, err)
	require.Zero(t, p.revision, "a refused lease cannot commit progress")
	if change == "exact-expiry" {
		require.ErrorIs(t, err, ErrLeaseExpired)
	} else {
		require.NotErrorIs(t, err, ErrLeaseExpired)
	}
}

func TestLeasePublicationAfterProgressContention(t *testing.T) {
	for _, role := range []string{"source", "issuer-input"} {
		for _, change := range []string{"healthy", "exact-expiry", "new-primary-ref", "new-parent-ref"} {
			t.Run(role+"/"+change, func(t *testing.T) {
				clock := timeutil.NewFakeClock()
				f := newReceiptFixture(t, clock, nil)
				ctx := t.Context()
				profiles := []types.Connection{{ID: sourceConnection}, {ID: "other-connection"}}
				require.NoError(t, f.controller.ApplyConnections(ctx, profiles))
				get := f.source.Get
				s, ok := f.source.(*liveSource)
				require.True(t, ok)
				cursor := &s.cursor
				if role == "issuer-input" {
					r, finish := f.attempt(t, "input", false)
					defer finish()
					get = func(ctx context.Context) (Lease, error) { return r.Input(ctx, "parent") }
					cursor = &r.callbacks.inputs[0]
				}
				host := issuerParentLease(1)
				host.Expiry, host.MaxTTL = Until(clock.Now().Add(time.Minute)), time.Minute
				host.ParentLeases = [][]byte{[]byte("parent-handle")}
				f.lease.Store(&host)
				seen := make(chan [3][]byte, 1)
				h := f.manager.callbackClient()
				h.conn = decodedLeaseAliases{h.conn, seen}
				held, release := holdCredentialReceipt(t, pb.CredentialHost_Get_FullMethodName)
				defer release()
				done := make(chan error, 1)
				var got Lease
				go func() {
					var err error
					got, err = get(ctx)
					done <- err
				}()
				awaitSignal(t, held, "Get decoded before publication")
				aliases := awaitValue(t, seen, "detached material and handles")
				for i, original := range [][]byte{host.Material["token"], host.Handle, host.ParentLeases[0]} {
					require.Equal(t, original, aliases[i])
				}
				p := cursor.progress()
				p.mu.Lock()
				unlock := sync.OnceFunc(p.mu.Unlock)
				defer unlock()
				release()
				awaitDeliveryMutex(t, "sync.(*Mutex).lockSlow(", "credential.callbackHandoff.publish(")
				ref := "unrelated"
				switch change {
				case "exact-expiry":
					clock.Advance(time.Minute)
				case "new-primary-ref":
					ref = string(host.Handle)
				case "new-parent-ref":
					ref = string(host.ParentLeases[0])
				}
				require.NoError(t, awaitSourceOperation(t, "ordinary AttachSources while Get is parked", func() error {
					return f.client.AttachSources(ctx, "other-connection", 1, []SourceRef{{Slot: "registry", Ref: []byte(ref)}})
				}))
				unlock()
				err := awaitValue(t, done, "Get after progress becomes available")
				checkContendedLease(t, change, host, p, got, err)
				for _, part := range aliases {
					require.Equal(t, make([]byte, len(part)), part)
				}
				require.Equal(t, testMaterial(), host.Material)
				require.Equal(t, []byte("upstream-lease"), host.Handle)
				require.Equal(t, []byte("parent-handle"), host.ParentLeases[0])
			})
		}
	}
}
