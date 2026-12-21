package credential //nolint:testpackage // Exercise the plugin's private bound client against an independent peer.

import (
	"context"
	"io"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	cw "github.com/omniviewdev/plugin-sdk/internal/credentialwire"
	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	"github.com/omniviewdev/plugin-sdk/pkg/utils/timeutil"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/credential"
)

// Do not use the SDK HostService adapter: it would reject hostile outputs
// before putting them on the wire. Use the real descriptors and mTLS. The
// unary interceptor can return a foreign protobuf shape for frame-cap tests.
type hostClientPeer struct {
	pb.UnimplementedCredentialHostServer
	unary      func(context.Context, string, any) (any, error)
	watch      func(*pb.SourceRequest, pb.CredentialHost_WatchServer) error
	serverOpts []grpc.ServerOption
}

func (p hostClientPeer) Watch(r *pb.SourceRequest, s pb.CredentialHost_WatchServer) error {
	if p.watch == nil {
		return p.UnimplementedCredentialHostServer.Watch(r, s)
	}
	return p.watch(r, s)
}

func (p hostClientPeer) client(t *testing.T, clock timeutil.Clock, m *Manager, dial ...grpc.DialOption) *hostClient {
	t.Helper()
	transport := testTLS(t, clock)
	opts := append([]grpc.ServerOption{grpc.Creds(transport)}, p.serverOpts...)
	if p.unary != nil {
		opts = append(opts, grpc.UnaryInterceptor(func(
			ctx context.Context, in any, info *grpc.UnaryServerInfo, _ grpc.UnaryHandler,
		) (any, error) {
			return p.unary(ctx, info.FullMethod, in)
		}))
	}
	server := grpc.NewServer(opts...)
	pb.RegisterCredentialHostServer(server, p)
	conn := connectFixture(t, server, transport, dial)
	auth := channelCheck(func(tlsChannel) (map[string]string, error) {
		return nil, nil //nolint:nilnil // Verify mTLS without adding any metadata.
	})
	return newHostClient(conn, m, clock, auth, testCallbackGeneration(t))
}

// Independent mTLS peers do not run the broker handshake. Require an explicit
// local generation even in this fixture; a missing generation must deny calls.
func testCallbackGeneration(t *testing.T) *bindGeneration {
	t.Helper()
	g := newBindGeneration(t.Context())
	g.incoming, g.outgoing = t.Context(), t.Context()
	t.Cleanup(g.retire)
	return g
}

// An isolated typed receiver has no native generation or issuer operation to
// clean up. It still uses the real socket admission and original bind fence.
func (h *hostClient) boundHandoff(ctx context.Context) callbackHandoff {
	return callbackHandoff{generation: h.generation, ends: [4]<-chan struct{}{ctx.Done()},
		cause: func() error { return ProviderError(ctx.Err()) }}
}

func (h *hostClient) get(ctx context.Context, c *sourceCursor) (Lease, error) {
	return h.getLease(ctx, c, h.boundHandoff(ctx))
}

func (h *hostClient) watch(ctx context.Context, c *sourceCursor) (ReplacementStream, error) {
	return h.openWatch(ctx, c, h.boundHandoff(ctx))
}

func (h *hostClient) prompt(ctx context.Context, id string, p Prompt, inputs []*pb.Slot) (PromptDisposition, error) {
	return h.sendPrompt(ctx, id, p, inputs, h.boundHandoff(ctx))
}

func (h *hostClient) invalidate(ctx context.Context, c *sourceCursor, lease Lease, reason RejectionReason) error {
	if err := h.generation.check(); err != nil {
		return err
	}
	if _, err := c.rejectionKey(lease, reason); err != nil {
		return err
	}
	return h.reportRejection(ctx, c, lease.Handle, lease.Revision, reason, h.boundHandoff(ctx))
}

func hostClientManager(t *testing.T, accepts ...string) *Manager {
	t.Helper()
	m, err := NewManager(fixtureOwner, PluginOpts{Slots: []Slot{{Name: "api", Accepts: accepts}}})
	require.NoError(t, err)
	return m
}

func hostClientCursor(m *Manager, ref string) *sourceCursor {
	return &sourceCursor{slot: m.inventory.GetSlots()[0], ref: []byte(ref)}
}

func hostClientLeaseFrame(id string, rev uint64) *pb.LeaseReply {
	return &pb.LeaseReply{Version: contract.CredentialWire, Envelope: &pb.Envelope{
		TypeId: id, Issuer: &pb.IssuerRef{Plugin: "foreign", Issuer: "login"}, LeaseHandle: []byte("lease:" + canary),
		Revision: rev, Expiry: toExpiry(Static()), RevocationClass: string(TTLBound), DeliveryMode: "material",
		ParentLeases: [][]byte{[]byte("parent:" + canary)},
	}, Material: &pb.Material{Fields: testMaterial()}}
}

func watchFrame(rev uint64) *pb.Replacement {
	return &pb.Replacement{Version: contract.CredentialWire, Revision: rev, Status: string(StatusActive)}
}

func extraHostField(n protowire.Number, value []byte) []byte {
	return protowire.AppendBytes(protowire.AppendTag(nil, n, protowire.BytesType), value)
}

func requireNoClientLease(t *testing.T, lease Lease, err error) {
	t.Helper()
	wantFailure{code: codes.DataLoss}.host(t, err)
	require.Zero(t, lease)
}

func TestHostClientAdmitsOnlyExactSlotProjections(t *testing.T) {
	clock := timeutil.NewFakeClock()
	const external = "core.partner.sign-in/v1" // The owner is core.partner, not the reserved core namespace.
	opts := testOpts(clock)
	opts.Types[0].Fields = []Field{{Name: "scope", Required: true}}
	opts.Types[0].Validate = func(context.Context, Material) error { panic("Get must not run native validators") }
	opts.Slots = []Slot{{Name: "api", Accepts: []string{fixtureType, TypeBasic, external}}}
	m, setupErr := NewManager(fixtureOwner, opts)
	require.NoError(t, setupErr)
	// Basic is neither a declared type, an issuer's output, nor a base of a local type.
	now := clock.Now()
	finite := func(r *pb.LeaseReply) {
		r.Envelope.Expiry, r.Envelope.MaxTtl = toExpiry(Until(now.Add(time.Second))), duration(time.Second)
	}
	cases := []struct {
		name string
		edit func(*pb.LeaseReply)
		ok   bool
	}{
		{"canonical-only-slot", nil, true},
		{"canonical-missing", func(r *pb.LeaseReply) { delete(r.GetMaterial().GetFields(), "password") }, false},
		{"canonical-extra", func(r *pb.LeaseReply) { r.GetMaterial().GetFields()["secret"] = []byte(canary) }, false},
		{"local-missing", func(r *pb.LeaseReply) {
			r.Envelope.TypeId, r.Material.Fields = fixtureType, testMaterial()
		}, false},
		{"local-effective-schema", func(r *pb.LeaseReply) {
			r.Envelope.TypeId, r.Material.Fields = fixtureType, testMaterial()
			r.GetMaterial().GetFields()["scope"] = []byte(canary)
		}, true},
		{"external-exact", func(r *pb.LeaseReply) { r.Envelope.TypeId = external }, true},
		{"external-over-field-limit", func(r *pb.LeaseReply) {
			r.Envelope.TypeId = external
			r.GetMaterial().GetFields()["blob"] = make([]byte, cw.MaxMaterialBytes+1)
		}, false},
		{"wrong-type-no-projection", func(r *pb.LeaseReply) {
			r.Envelope.TypeId, r.Material.Fields = TypeBearer, testMaterial()
		}, false},
		{"missing-mode", func(r *pb.LeaseReply) { r.Envelope.DeliveryMode = "" }, false},
		{"injected", func(r *pb.LeaseReply) { r.Envelope.DeliveryMode = "injected" }, false},
		{"identity", func(r *pb.LeaseReply) { r.Envelope.DeliveryMode = "identity" }, false},
		{"empty-grant-occurrence", func(r *pb.LeaseReply) { r.Envelope.GrantId = proto.String("") }, false},
		{"reserved-chain", func(r *pb.LeaseReply) { r.Envelope.PrincipalChain = []*pb.Principal{{}} }, false},
		{"empty-tenant-occurrence", func(r *pb.LeaseReply) { r.Envelope.Tenant = proto.String("") }, false},
		{"reserved-scope", func(r *pb.LeaseReply) { r.Envelope.Scope = []string{""} }, false},
		{"reserved-holder", func(r *pb.LeaseReply) { r.Envelope.HolderBinding = &pb.HolderBinding{} }, false},
		{"unknown-envelope-tag", func(r *pb.LeaseReply) {
			r.GetEnvelope().ProtoReflect().SetUnknown(extraHostField(27, []byte(canary)))
		}, false},
		{"duplicate-version", func(r *pb.LeaseReply) {
			tag := protowire.AppendTag(nil, 1, protowire.VarintType)
			r.ProtoReflect().SetUnknown(protowire.AppendVarint(tag, uint64(contract.CredentialWire)))
		}, false},
		{"wrong-version", func(r *pb.LeaseReply) { r.Version++ }, false},
		{"missing-handle", func(r *pb.LeaseReply) { r.Envelope.LeaseHandle = nil }, false},
		{"zero-revision", func(r *pb.LeaseReply) { r.Envelope.Revision = 0 }, false},
		{"repeated-parent", func(r *pb.LeaseReply) {
			parent := r.GetEnvelope().GetParentLeases()[0]
			r.Envelope.ParentLeases = [][]byte{parent, parent}
		}, false},
		{"unknown-expiry", func(r *pb.LeaseReply) { r.Envelope.Expiry = toExpiry(UnknownUntilRejected()) }, true},
		{"missing-expiry", func(r *pb.LeaseReply) { r.Envelope.Expiry = nil }, false},
		{"expiry-at-receipt", func(r *pb.LeaseReply) { r.Envelope.Expiry = toExpiry(Until(now)) }, false},
		{"ttl-boundary", finite, true},
		{"past-hint-not-renewable", func(r *pb.LeaseReply) {
			finite(r)
			r.Envelope.RenewAfter = timestamppb.New(now.Add(-time.Second))
		}, true},
		{"overlong", func(r *pb.LeaseReply) {
			finite(r)
			r.Envelope.MaxTtl = duration(time.Second - time.Nanosecond)
		}, false},
		{"unbounded-ttl", func(r *pb.LeaseReply) { r.Envelope.MaxTtl = duration(time.Hour) }, false},
		{"duration-not-representable", func(r *pb.LeaseReply) {
			finite(r)
			r.Envelope.MaxTtl = &durationpb.Duration{Seconds: 10_000_000_000}
		}, false},
		{"hint-after-expiry", func(r *pb.LeaseReply) {
			finite(r)
			r.Envelope.RenewAfter = timestamppb.New(now.Add(2 * time.Second))
		}, false},
	}
	frames := make(map[string]*pb.LeaseReply, len(cases))
	for _, tc := range cases {
		r := hostClientLeaseFrame(TypeBasic, 1)
		r.Material.Fields = Basic([]byte("user"), []byte(canary))
		if tc.edit != nil {
			tc.edit(r)
		}
		frames[tc.name] = r
	}
	client := (hostClientPeer{unary: func(_ context.Context, _ string, in any) (any, error) {
		req, ok := in.(*pb.SourceRequest)
		if !ok {
			return nil, status.Errorf(codes.Internal, "expected source request, got %T", in)
		}
		return frames[string(req.GetSourceRef())], nil
	}}).client(t, clock, m)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := hostClientCursor(m, tc.name)
			lease, err := client.get(t.Context(), c)
			if !tc.ok {
				requireNoClientLease(t, lease, err)
				return
			}
			require.NoError(t, err)
			require.Same(t, c, lease.source)
			r := frames[tc.name]
			require.Equal(t, r.GetEnvelope().GetTypeId(), lease.Type)
			require.Equal(t, Material(r.GetMaterial().GetFields()), lease.Material)
			require.Equal(t, r.GetEnvelope().GetParentLeases(), lease.ParentLeases)
			require.Equal(t, r.GetEnvelope().GetLeaseHandle(), lease.Handle)
			lease.Wipe()
		})
	}
}

func TestHostClientRejectsLateGetWithoutCachingOrCoalescing(t *testing.T) {
	clock := timeutil.NewFakeClock()
	m := hostClientManager(t, TypeBearer)
	entered, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	var gets atomic.Int32
	rejections := make(chan *pb.Rejection, 1)
	client := (hostClientPeer{unary: func(ctx context.Context, method string, in any) (any, error) {
		if method == pb.CredentialHost_Invalidate_FullMethodName {
			rejection, ok := in.(*pb.Rejection)
			if !ok {
				return nil, status.Errorf(codes.Internal, "expected rejection, got %T", in)
			}
			rejections <- rejection
			return versionFrame(), nil
		}
		switch gets.Add(1) {
		case 1:
			return hostClientLeaseFrame(TypeBearer, 1), nil
		case 2:
			close(entered)
			select {
			case <-release:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			return hostClientLeaseFrame(TypeBearer, 2), nil
		default:
			return hostClientLeaseFrame(TypeBearer, 3), nil
		}
	}}).client(t, clock, m)
	c := hostClientCursor(m, "source")
	old, err := client.get(t.Context(), c)
	require.NoError(t, err)
	type result struct {
		lease Lease
		err   error
	}
	late := make(chan result, 1)
	go func() {
		l, getErr := client.get(t.Context(), c)
		late <- result{l, getErr}
	}()
	select {
	case <-entered:
	case early := <-late:
		t.Fatalf("Get ended before entering peer: %v", early.err)
	case <-time.After(testWatchdog):
		t.Fatal("timed out waiting for delayed Get")
	}
	var fresh Lease
	err = awaitSourceOperation(t, "independent fresh Get while the older call is blocked", func() error {
		var getErr error
		fresh, getErr = client.get(t.Context(), c)
		return getErr
	})
	unblock()
	require.NoError(t, err)
	require.Equal(t, uint64(3), fresh.Revision)
	r := awaitValue(t, late, "delayed Get")
	requireNoClientLease(t, r.lease, r.err)
	again, err := client.get(t.Context(), c)
	require.NoError(t, err)
	require.Equal(t, fresh.Revision, again.Revision)
	fresh.Wipe()
	require.Equal(t, testMaterial(), again.Material)
	require.Equal(t, int32(4), gets.Load())

	// A genuine old rejection retains its exact revision, not the high-water mark.
	require.NoError(t, client.invalidate(t.Context(), c, old, TargetRejected))
	rejection := awaitValue(t, rejections, "exact rejection")
	require.Equal(t, old.Revision, rejection.GetRevision())
	require.Equal(t, old.Handle, rejection.GetLeaseHandle())
	require.Equal(t, c.ref, rejection.GetSourceRef())
	require.Equal(t, string(TargetRejected), rejection.GetReason())
	denied := wantFailure{code: codes.InvalidArgument}
	substitute := old
	substitute.Revision = again.Revision
	denied.host(t, client.invalidate(t.Context(), c, substitute, TargetRejected))
	denied.host(t, client.invalidate(t.Context(), hostClientCursor(m, "source"), old, TargetRejected))
	denied.host(t, client.invalidate(t.Context(), c, old, RejectionReason(canary)))
	old.Handle[0] ^= 1
	denied.host(t, client.invalidate(t.Context(), c, old, TargetRejected))
	old.Wipe()
	denied.host(t, client.invalidate(t.Context(), c, old, TargetRejected))
	require.Empty(t, rejections)
}

func TestHostClientAdmitsEveryWatchItemAndSharesRevision(t *testing.T) {
	clock := timeutil.NewFakeClock()
	m := hostClientManager(t, TypeBearer)
	material, wrongVersion, unknownStatus := watchFrame(5), watchFrame(5), watchFrame(5)
	material.ProtoReflect().SetUnknown(extraHostField(4, []byte(canary)))
	wrongVersion.Version++
	unknownStatus.Status = canary
	cases := []struct {
		name string
		last *pb.Replacement
	}{
		{"clean-eof", nil}, {"duplicate", watchFrame(4)}, {"rollback", watchFrame(3)},
		{"material-after-snapshot", material}, {"wrong-version", wrongVersion}, {"unknown-status", unknownStatus},
	}
	lanes := make(map[string]*pb.Replacement, len(cases))
	for _, tc := range cases {
		lanes[tc.name] = tc.last
	}
	client := (hostClientPeer{
		unary: func(context.Context, string, any) (any, error) { return hostClientLeaseFrame(TypeBearer, 3), nil },
		watch: func(r *pb.SourceRequest, stream pb.CredentialHost_WatchServer) error {
			for _, item := range []*pb.Replacement{watchFrame(3), watchFrame(4), lanes[string(r.GetSourceRef())]} {
				if item != nil {
					if err := stream.Send(item); err != nil {
						return err
					}
				}
			}
			return nil
		},
	}).client(t, clock, m)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := hostClientCursor(m, tc.name)
			c.sharedRevision = new(sourceProgress)
			lease, err := client.get(t.Context(), c)
			require.NoError(t, err)
			s, err := client.watch(t.Context(), c)
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, s.Close()) })
			for _, rev := range []uint64{lease.Revision, 4} {
				item, recvErr := s.Recv()
				require.NoError(t, recvErr)
				require.Equal(t, Replacement{Revision: rev, Status: StatusActive}, item)
			}
			item, err := s.Recv()
			require.Zero(t, item)
			if tc.last == nil {
				require.Same(t, io.EOF, err)
			} else {
				wantFailure{code: codes.DataLoss}.host(t, err)
			}
			_, again := s.Recv()
			require.Equal(t, err, again)
			// The restarted stream skips its overtaken snapshot and publishes
			// the compatible current state. Get cannot replay the older lease.
			s2, err := client.watch(t.Context(), c)
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, s2.Close()) })
			item, err = s2.Recv()
			require.NoError(t, err)
			require.Equal(t, Replacement{Revision: 4, Status: StatusActive}, item)
			next := hostClientCursor(m, tc.name)
			next.sharedRevision = c.sharedRevision
			l, err := client.get(t.Context(), next)
			requireNoClientLease(t, l, err)
		})
	}
}

func TestWatchOrdersEvenSupersededFrames(t *testing.T) {
	m := hostClientManager(t, TypeBearer)
	for _, tc := range []struct {
		name string
		next uint64
	}{{"duplicate", 3}, {"decrease", 2}} {
		t.Run(tc.name, func(t *testing.T) {
			h := (hostClientPeer{
				unary: func(context.Context, string, any) (any, error) { return hostClientLeaseFrame(TypeBearer, 4), nil },
				watch: func(_ *pb.SourceRequest, s pb.CredentialHost_WatchServer) error {
					for _, rev := range []uint64{1, 3, tc.next, 4} {
						if err := s.Send(watchFrame(rev)); err != nil {
							return err
						}
					}
					return nil
				},
			}).client(t, timeutil.NewFakeClock(), m)
			cursor := hostClientCursor(m, "slot")
			s, err := h.watch(t.Context(), cursor)
			require.NoError(t, err)
			defer s.Close()
			item, err := s.Recv()
			require.NoError(t, err)
			require.Equal(t, uint64(1), item.Revision)
			lease, err := h.get(t.Context(), cursor)
			require.NoError(t, err)
			require.Equal(t, uint64(4), lease.Revision)
			lease.Wipe()
			item, err = s.Recv()
			wantFailure{code: codes.DataLoss}.host(t, err)
			require.Zero(t, item, "ignore the ordered stale 3, not the subsequent ordering violation")
		})
	}
}
