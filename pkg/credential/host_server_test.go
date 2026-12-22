package credential //nolint:testpackage // Exercise the private transport gate, scope index and stream send queue.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/encoding"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	"github.com/omniviewdev/plugin-sdk/pkg/utils/timeutil"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/credential"
)

type callbackTestHost struct {
	get        func(context.Context, []byte) (Lease, error)
	invalidate func(context.Context, []byte, []byte, uint64, RejectionReason) error
	watch      func(context.Context, []byte) (Replacement, ReplacementStream, error)
	prompt     func(context.Context, string, Prompt) (PromptDisposition, error)
}

func (h *callbackTestHost) Get(ctx context.Context, ref []byte, _ []Claim) (Lease, error) {
	return h.get(ctx, ref)
}
func (h *callbackTestHost) Invalidate(ctx context.Context, ref, handle []byte, rev uint64,
	reason RejectionReason,
) error {
	return h.invalidate(ctx, ref, handle, rev, reason)
}
func (h *callbackTestHost) Watch(ctx context.Context, ref []byte, _ []Claim) (Replacement, ReplacementStream, error) {
	return h.watch(ctx, ref)
}
func (h *callbackTestHost) Prompt(ctx context.Context, op string, p Prompt) (PromptDisposition, error) {
	return h.prompt(ctx, op, p)
}

type callbackTestUpdates struct {
	recv  func() (Replacement, error)
	close func() error
}

func (u callbackTestUpdates) Recv() (Replacement, error) { return u.recv() }
func (u callbackTestUpdates) Close() error               { return u.close() }

func callbackTestRPC(t *testing.T, h HostService, scope *callbackScopes,
	opts ...grpc.ServerOption,
) pb.CredentialHostClient {
	t.Helper()
	wire, _ := gatedCallbackTestRPC(t, h, scope, func(context.Context) bool { return true }, opts...)
	return wire
}

func gatedCallbackTestRPC(t *testing.T, h HostService, scope *callbackScopes, gate func(context.Context) bool,
	opts ...grpc.ServerOption,
) (pb.CredentialHostClient, *bindGeneration) {
	t.Helper()
	clock := timeutil.NewFakeClock()
	m, err := NewManager(fixtureOwner, testOpts(clock))
	require.NoError(t, err)
	transport := testTLS(t, clock)
	s := grpc.NewServer(append(opts, grpc.Creds(transport))...)
	g := testCallbackGeneration(t)
	registerHostServer(s, h, gate, scope, m, clock, g)
	return pb.NewCredentialHostClient(connectFixture(t, s, transport, nil)), g
}

func TestRetiredHostGateDropsLateSnapshotAndLease(t *testing.T) {
	var scope callbackScopes
	src, _ := callbackTestSource(t, &scope)
	var live atomic.Bool
	h := &callbackTestHost{
		get: func(context.Context, []byte) (Lease, error) {
			live.Store(false)
			return callbackTestLease(), nil
		},
		watch: func(context.Context, []byte) (Replacement, ReplacementStream, error) {
			live.Store(false)
			return Replacement{Revision: 1, Status: StatusActive}, callbackTestUpdates{
				recv: func() (Replacement, error) { return Replacement{}, io.EOF }, close: func() error { return nil },
			}, nil
		},
	}
	client, _ := gatedCallbackTestRPC(t, h, &scope, func(context.Context) bool { return live.Load() })
	live.Store(true)
	lease, err := client.Get(t.Context(), src)
	require.Nil(t, lease)
	require.Equal(t, codes.Unauthenticated, status.Code(err))
	live.Store(true)
	stream, err := client.Watch(t.Context(), src)
	require.NoError(t, err)
	first, err := stream.Recv()
	require.Nil(t, first)
	require.Equal(t, codes.Unauthenticated, status.Code(err))
}

func TestHostPresentsOnlyTheFourAdmittedChallenges(t *testing.T) {
	var scopes callbackScopes
	issuer := &pb.Issuer{InteractionKinds: []string{
		string(KindDeviceCode), string(KindOpenURL), string(KindFormMFA), string(KindApprovalPending),
	}}
	done, err := scopes.beginOperation(t.Context(), "present", issuer, nil, false)
	require.NoError(t, err)
	defer done()
	seen := make(chan Prompt, 1)
	h := &callbackTestHost{prompt: func(_ context.Context, id string, challenge Prompt) (PromptDisposition, error) {
		if id != "present" {
			return "", classError(codes.PermissionDenied)
		}
		seen <- challenge
		return PromptPresented, nil
	}}
	client := callbackTestRPC(t, h, &scopes)
	for _, challenge := range []Prompt{
		DeviceCodePrompt{VerificationURI: "https://sign.example", UserCode: canary},
		OpenURLPrompt{AuthorizationURI: "https://sign.example/auth", LoopbackSession: canary},
		FormPrompt{Fields: []Field{{Name: "otp", Required: true, Secret: true}}},
		ApprovalPendingPrompt{},
	} {
		reply, callErr := client.Prompt(t.Context(), promptFrame("present", challenge))
		require.NoError(t, callErr)
		require.Equal(t, string(PromptPresented), reply.GetDisposition())
		require.Equal(t, challenge, awaitValue(t, seen, "host presentation"))
	}
	_, err = client.Prompt(t.Context(), promptFrame("present", OpenURLPrompt{
		AuthorizationURI: "file:///untrusted", LoopbackSession: canary,
	}))
	require.Equal(t, codes.InvalidArgument, status.Code(err))
	require.Empty(t, seen)
}

func setCallbackTestRefs(t *testing.T, scopes *callbackScopes, revision uint64, refs []SourceRef, slots []*pb.Slot) {
	t.Helper()
	publish, err := scopes.stageSources("profile", revision, refs, slots)
	require.NoError(t, err)
	publish(true)
}

func callbackTestSource(t *testing.T, scopes *callbackScopes) (*pb.SourceRequest, []*pb.Slot) {
	t.Helper()
	r := &pb.SourceRequest{Version: contract.CredentialWire, SourceRef: []byte(canary)}
	slots := []*pb.Slot{{Name: "api", Accepts: []string{TypeBearer}}}
	setCallbackTestRefs(t, scopes, 1, []SourceRef{{Slot: "api", Ref: r.GetSourceRef()}}, slots)
	return r, slots
}

func callbackTestLease() Lease {
	return Lease{Type: TypeBearer, Issuer: IssuerRef{Plugin: fixtureOwner, Issuer: fixtureIssuer},
		Handle: []byte("lease-" + canary), Revision: 1, Revocation: TTLBound, Material: testMaterial(), Expiry: Static()}
}

// A hostile plugin may bypass its typed client. The host must refuse extra
// fields before serialization; a consumer's honest client rejecting them
// after transmission would be too late.
func TestHostRefusesUndeclaredMaterialBeforeDelivery(t *testing.T) {
	var scope callbackScopes
	src, _ := callbackTestSource(t, &scope)
	host := &callbackTestHost{get: func(context.Context, []byte) (Lease, error) {
		lease := callbackTestLease()
		lease.Material["another_secret"] = []byte(canary)
		return lease, nil
	}}
	client := callbackTestRPC(t, host, &scope)
	reply, err := client.Get(t.Context(), src)
	require.Nil(t, reply)
	require.Equal(t, codes.Internal, status.Code(err))
	require.Empty(t, status.Convert(err).Message())
}

func TestIssuerInputDoesNotAuthorizeConsumerMethods(t *testing.T) {
	var scope callbackScopes
	input := SourceRef{Slot: "upstream", Ref: []byte(canary)}
	issuer := &pb.Issuer{Requires: []*pb.Slot{{Name: input.Slot, Accepts: []string{TypeBearer}}}}
	done, err := scope.beginOperation(t.Context(), "attempt", issuer, []SourceRef{input}, true)
	require.NoError(t, err)
	defer done()
	host := &callbackTestHost{get: func(context.Context, []byte) (Lease, error) { return callbackTestLease(), nil }}
	client := callbackTestRPC(t, host, &scope)
	src := &pb.SourceRequest{Version: contract.CredentialWire, SourceRef: input.Ref}
	_, err = client.Get(t.Context(), src)
	require.NoError(t, err)
	_, err = client.Invalidate(t.Context(), &pb.Rejection{Version: contract.CredentialWire, SourceRef: input.Ref,
		LeaseHandle: []byte("lease"), Revision: 1, Reason: string(TargetRejected)})
	require.Equal(t, codes.PermissionDenied, status.Code(err))
	stream, err := client.Watch(t.Context(), src)
	require.NoError(t, err)
	_, err = stream.Recv()
	require.Equal(t, codes.PermissionDenied, status.Code(err))
}

func TestHostGatePrecedesEveryRequestDecoder(t *testing.T) {
	for _, tc := range []struct {
		name              string
		plaintext, admits bool
		code              codes.Code
		decodes           int32
	}{
		{"unbound-mTLS", false, false, codes.Unauthenticated, 0},
		{"true-without-mTLS", true, true, codes.Unauthenticated, 0},
		{"bound-mTLS-strict-bytes", false, true, codes.InvalidArgument, 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			transport := insecure.NewCredentials()
			if !tc.plaintext {
				transport = testTLS(t, timeutil.NewFakeClock())
			}
			var decodes atomic.Int32
			codec := countingCodec{encoding.GetCodecV2("proto"), &decodes}
			s := grpc.NewServer(grpc.Creds(transport), grpc.ForceServerCodecV2(codec))
			var scope callbackScopes
			src, _ := callbackTestSource(t, &scope)
			registerHostServer(s, &callbackTestHost{}, func(context.Context) bool { return tc.admits },
				&scope, nil, nil, testCallbackGeneration(t))
			cc := connectFixture(t, s, transport, nil)
			wire := pb.NewCredentialHostClient(cc)
			rejection := &pb.Rejection{Version: contract.CredentialWire, SourceRef: src.GetSourceRef(),
				LeaseHandle: []byte(canary), Revision: 1, Reason: string(TargetRejected)}
			prompt := promptFrame("op", DeviceCodePrompt{VerificationURI: "https://example.test", UserCode: canary})
			// A generated protobuf decoder accepts a duplicate version. Force the
			// real gRPC wire to carry both tags, without installing a test codec.
			for _, m := range []proto.Message{src, rejection, prompt} {
				m.ProtoReflect().SetUnknown([]byte{0x08, 0x01})
			}
			_, getErr := wire.Get(t.Context(), src)
			_, invalidateErr := wire.Invalidate(t.Context(), rejection)
			_, promptErr := wire.Prompt(t.Context(), prompt)
			stream, err := cc.NewStream(t.Context(), &pb.CredentialHost_ServiceDesc.Streams[0],
				pb.CredentialHost_Watch_FullMethodName)
			require.NoError(t, err)
			if err = stream.SendMsg(src); err == nil {
				require.NoError(t, stream.CloseSend())
			} else {
				require.ErrorIs(t, err, io.EOF)
			}
			watchErr := stream.RecvMsg(new(pb.Replacement))
			for _, err := range []error{getErr, invalidateErr, promptErr, watchErr} {
				require.Equal(t, tc.code, status.Code(err))
				require.Empty(t, status.Convert(err).Message())
				require.Empty(t, status.Convert(err).Proto().GetDetails())
			}
			require.Equal(t, tc.decodes, decodes.Load())
		})
	}
}

func TestHostServerPinsFailureSlotsBeforeMiddleware(t *testing.T) {
	var scope callbackScopes
	src, slots := callbackTestSource(t, &scope)
	issuer := &pb.Issuer{Requires: slots, InteractionKinds: []string{string(KindDeviceCode)}}
	end, err := scope.beginOperation(t.Context(), "interactive", issuer, nil, false)
	require.NoError(t, err)
	defer end()
	root := &pb.Issuer{InteractionKinds: issuer.GetInteractionKinds()}
	endRoot, err := scope.beginOperation(t.Context(), "root", root, nil, false)
	require.NoError(t, err)
	defer endRoot()
	silent, err := scope.beginOperation(t.Context(), "silent", issuer, nil, true)
	require.NoError(t, err)
	defer silent()

	var gets, prompts atomic.Int32
	h := &callbackTestHost{
		get: func(context.Context, []byte) (Lease, error) {
			gets.Add(1)
			return Lease{}, fmt.Errorf("%s: %w", canary, &FailureError{Kind: ErrAccessRequired, Slot: "other"})
		},
		invalidate: func(context.Context, []byte, []byte, uint64, RejectionReason) error { panic(canary) },
		prompt: func(_ context.Context, id string, _ Prompt) (PromptDisposition, error) {
			prompts.Add(1)
			if id == "root" {
				return "", fmt.Errorf("%s: %w", canary, ErrInteractionRequired)
			}
			return "", fmt.Errorf("%s: %w", canary, &FailureError{Kind: ErrCredentialRequired, Slot: "api"})
		},
	}
	observed := make(chan error, 4)
	intercept := func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
		out, callErr := next(ctx, req)
		observed <- callErr
		return out, callErr
	}
	wire := callbackTestRPC(t, h, &scope, grpc.UnaryInterceptor(intercept))
	var trailer metadata.MD
	_, err = wire.Get(t.Context(), src, grpc.Trailer(&trailer))
	wantFailure{code: codes.PermissionDenied}.wire(t, err, trailer)
	_, err = wire.Invalidate(t.Context(), &pb.Rejection{Version: contract.CredentialWire, SourceRef: src.GetSourceRef(),
		LeaseHandle: []byte(canary), Revision: 1, Reason: string(TargetRejected)}, grpc.Trailer(&trailer))
	wantFailure{code: codes.Internal}.wire(t, err, trailer)
	device := DeviceCodePrompt{VerificationURI: "https://example.test", UserCode: canary}
	for _, tc := range []struct {
		id   string
		want wantFailure
	}{
		{"interactive", wantFailure{code: codes.Unauthenticated, kind: ErrCredentialRequired, slot: "api"}},
		{"root", wantFailure{code: codes.Unauthenticated, kind: ErrInteractionRequired}},
	} {
		_, err = wire.Prompt(t.Context(), promptFrame(tc.id, device), grpc.Trailer(&trailer))
		tc.want.wire(t, err, trailer)
	}
	for range 4 {
		err = awaitValue(t, observed, "scoped callback completion")
		require.Error(t, err)
		require.NotContains(t, err.Error(), canary)
		require.NotContains(t, status.Convert(err).Proto().String(), canary)
	}

	_, err = wire.Get(t.Context(), &pb.SourceRequest{Version: contract.CredentialWire, SourceRef: []byte("unknown")},
		grpc.Trailer(&trailer))
	wantFailure{code: codes.PermissionDenied}.wire(t, err, trailer)
	for _, req := range []*pb.PromptRequest{promptFrame("silent", device), promptFrame("unknown", device),
		promptFrame("interactive", ApprovalPendingPrompt{})} {
		_, err = wire.Prompt(t.Context(), req, grpc.Trailer(&trailer))
		wantFailure{code: codes.PermissionDenied}.wire(t, err, trailer)
	}
	require.Equal(t, int32(1), gets.Load())
	require.Equal(t, int32(2), prompts.Load())
	require.Empty(t, observed, "unscoped calls must not reach dispatch or middleware")
}

func TestHostServerFencesCallbacksAcrossRetirement(t *testing.T) {
	for _, method := range []string{"Get", "Invalidate", "Prompt"} {
		t.Run(method, func(t *testing.T) {
			var scope callbackScopes
			src, slots := callbackTestSource(t, &scope)
			issuer := &pb.Issuer{InteractionKinds: []string{string(KindApprovalPending)}}
			end, err := scope.beginOperation(t.Context(), "attempt", issuer, nil, false)
			require.NoError(t, err)
			defer end()
			entered, resume := make(chan bool, 1), make(chan struct{})
			release := sync.OnceFunc(func() { close(resume) })
			defer release()
			wait := workerSignals(t)
			// Fail without depending on a deadlock timeout if dispatch entered
			// host code still holding the index lock needed by an outbound RPC.
			hold := func() error {
				unlocked := scope.mu.TryLock()
				if unlocked {
					scope.mu.Unlock()
				}
				entered <- unlocked
				return wait(resume, "callback release")
			}
			h := &callbackTestHost{
				get:        func(context.Context, []byte) (Lease, error) { return callbackTestLease(), hold() },
				invalidate: func(context.Context, []byte, []byte, uint64, RejectionReason) error { return hold() },
				prompt: func(context.Context, string, Prompt) (PromptDisposition, error) {
					return PromptPresented, hold()
				},
			}
			wire := callbackTestRPC(t, h, &scope)
			terminal := make(chan error, 1)
			go func() {
				var callErr error
				switch method {
				case "Get":
					_, callErr = wire.Get(t.Context(), src)
				case "Invalidate":
					_, callErr = wire.Invalidate(t.Context(), &pb.Rejection{Version: contract.CredentialWire,
						SourceRef: src.GetSourceRef(), LeaseHandle: []byte(canary), Revision: 1, Reason: string(TargetRejected)})
				case "Prompt":
					_, callErr = wire.Prompt(t.Context(), promptFrame("attempt", ApprovalPendingPrompt{}))
				}
				terminal <- callErr
			}()
			select {
			case unlocked := <-entered:
				require.True(t, unlocked, "SDK held its authority lock during a host callback")
			case early := <-terminal:
				t.Fatalf("%s returned before the host handler started: %s", method, status.Code(early))
			case <-time.After(testWatchdog):
				t.Fatalf("timed out waiting for %s host handler", method)
			}
			if method == "Prompt" {
				end()
				next, beginErr := scope.beginOperation(t.Context(), "attempt", issuer, nil, false)
				require.NoError(t, beginErr)
				defer next()
			} else {
				setCallbackTestRefs(t, &scope, 2, nil, slots)
				setCallbackTestRefs(t, &scope, 3, []SourceRef{{Slot: "api", Ref: src.GetSourceRef()}}, slots)
			}
			release()
			require.Equal(t, codes.PermissionDenied, status.Code(awaitValue(t, terminal, "retired callback result")),
				"a new installation must not authorize the old result")
		})
	}
}

func TestHostWatchSnapshotUpdatesAndTerminal(t *testing.T) {
	for _, tc := range []struct {
		name     string
		final    error
		want     wantFailure
		panicked bool
	}{
		{"clean", io.EOF, wantFailure{}, false},
		{"declared-slot", &FailureError{Kind: ErrCredentialRequired, Slot: "api"},
			wantFailure{code: codes.Unauthenticated, kind: ErrCredentialRequired, slot: "api"}, false},
		{"undeclared-slot", &FailureError{Kind: ErrInteractionRequired, Slot: "other"},
			wantFailure{code: codes.Unauthenticated}, false},
		{"not-clean-eof", errors.Join(io.EOF, status.Error(codes.Unavailable, canary)),
			wantFailure{code: codes.Unavailable}, false},
		{"panic", nil, wantFailure{code: codes.Internal}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var scope callbackScopes
			src, _ := callbackTestSource(t, &scope)
			closed := make(chan struct{})
			h := &callbackTestHost{watch: func(context.Context, []byte) (Replacement, ReplacementStream, error) {
				i := 0
				updates := callbackTestUpdates{recv: func() (Replacement, error) {
					i++
					if i == 1 {
						return Replacement{Revision: 13, Status: StatusRefreshing}, nil
					}
					if tc.panicked {
						panic(canary)
					}
					return Replacement{}, tc.final
				}, close: func() error { close(closed); return nil }}
				return Replacement{Revision: 12, Status: StatusActive}, updates, nil
			}}
			wire := callbackTestRPC(t, h, &scope)
			ctx, cancel := context.WithTimeout(t.Context(), testWatchdog)
			defer cancel()
			stream, err := wire.Watch(ctx, src)
			require.NoError(t, err)
			for _, expected := range []Replacement{
				{Revision: 12, Status: StatusActive}, {Revision: 13, Status: StatusRefreshing},
			} {
				r, recvErr := stream.Recv()
				require.NoError(t, recvErr)
				require.Equal(t, contract.CredentialWire, r.GetVersion())
				require.Equal(t, expected, Replacement{Revision: r.GetRevision(), Status: ReplacementStatus(r.GetStatus())})
			}
			last, err := stream.Recv()
			require.Nil(t, last)
			if tc.want.code == codes.OK {
				require.ErrorIs(t, err, io.EOF)
			} else {
				tc.want.wire(t, err, stream.Trailer())
			}
			awaitSignal(t, closed, "host update stream close")
		})
	}
}

// Hold only one explicitly selected send. All other operations use gRPC's
// actual stream and transport. Channels, not socket timing, decide the test.
type callbackSendBarrier struct {
	grpc.ServerStream
	revision uint64
	entered  chan struct{}
	release  chan struct{}
}

func (s callbackSendBarrier) SendMsg(m any) error {
	if r, ok := m.(*pb.Replacement); ok && r.GetRevision() == s.revision {
		close(s.entered)
		select {
		case <-s.release:
		case <-s.Context().Done():
			return s.Context().Err()
		}
	}
	return s.ServerStream.SendMsg(m)
}

func callbackSlowSend(revision uint64, entered, release chan struct{}) grpc.ServerOption {
	return grpc.StreamInterceptor(func(
		srv any, stream grpc.ServerStream, _ *grpc.StreamServerInfo, next grpc.StreamHandler,
	) error {
		return next(srv, callbackSendBarrier{ServerStream: stream, revision: revision, entered: entered, release: release})
	})
}

func TestHostWatchOverflowStopsUpstreamAndRequiresResubscription(t *testing.T) {
	var scope callbackScopes
	src, _ := callbackTestSource(t, &scope)
	stalled, release, closed := make(chan struct{}), make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	upstream := make(chan context.Context, 1)
	var pulled, subscriptions atomic.Int32
	h := &callbackTestHost{watch: func(ctx context.Context, _ []byte) (Replacement, ReplacementStream, error) {
		if subscriptions.Add(1) != 1 {
			return Replacement{Revision: 50, Status: StatusRevoked}, callbackTestUpdates{
				recv: func() (Replacement, error) { return Replacement{}, io.EOF }, close: func() error { return nil }}, nil
		}
		upstream <- ctx
		return Replacement{Revision: 1, Status: StatusActive}, callbackTestUpdates{
			recv: func() (Replacement, error) {
				select {
				case <-stalled:
				case <-ctx.Done():
					return Replacement{}, ctx.Err()
				}
				return Replacement{Revision: 1 + uint64(pulled.Add(1)), Status: StatusActive}, nil
			}, close: func() error { close(closed); return nil }}, nil
	}}
	wire := callbackTestRPC(t, h, &scope, callbackSlowSend(1, stalled, release))
	call, cancel := context.WithTimeout(t.Context(), testWatchdog)
	defer cancel()
	stream, err := wire.Watch(call, src)
	require.NoError(t, err)
	ctx := awaitValue(t, upstream, "upstream subscription")
	awaitSignal(t, ctx.Done(), "upstream cancellation on overflow")
	awaitSignal(t, closed, "release the native subscription before the stalled send is released")
	require.Equal(t, int32(9), pulled.Load(), "eight waiting updates fit; the ninth must stop the producer")
	unblock()
	first, err := stream.Recv()
	require.NoError(t, err)
	require.Equal(t, uint64(1), first.GetRevision())
	item, err := stream.Recv()
	require.Nil(t, item)
	wantFailure{code: codes.ResourceExhausted}.wire(t, err, stream.Trailer())
	stream, err = wire.Watch(call, src)
	require.NoError(t, err)
	current, err := stream.Recv()
	require.NoError(t, err)
	require.Equal(t, uint64(50), current.GetRevision())
	require.Equal(t, string(StatusRevoked), current.GetStatus())
	_, err = stream.Recv()
	require.ErrorIs(t, err, io.EOF)
}

func TestHostWatchOverflowAtSendAdmission(t *testing.T) {
	for _, tc := range []struct {
		name     string
		revision uint64
	}{{"snapshot", 1}, {"queued-update", 2}} {
		t.Run(tc.name, func(t *testing.T) {
			var scope callbackScopes
			src, _ := callbackTestSource(t, &scope)
			entered, release, closed := make(chan struct{}), make(chan struct{}), make(chan struct{})
			resume := sync.OnceFunc(func() { close(release) })
			defer resume()
			wait := workerSignals(t)
			var subscribed atomic.Bool
			var admissions, pulled atomic.Uint64
			host := &callbackTestHost{watch: func(context.Context, []byte) (Replacement, ReplacementStream, error) {
				subscribed.Store(true)
				return Replacement{Revision: 1, Status: StatusActive}, callbackTestUpdates{
					recv: func() (Replacement, error) {
						revision := 1 + pulled.Add(1)
						if revision > tc.revision {
							if err := wait(entered, "Watch reached the selected send admission"); err != nil {
								return Replacement{}, err
							}
						}
						return Replacement{Revision: revision, Status: StatusActive}, nil
					},
					close: func() error { close(closed); return nil },
				}, nil
			}}
			// This is the actual per-frame channel check, after the source and
			// generation fences. Hold it before gRPC admits the selected SendMsg.
			gate := func(context.Context) bool {
				if subscribed.Load() && admissions.Add(1) == tc.revision {
					close(entered)
					return wait(release, "release channel admission after Watch overflow") == nil
				}
				return true
			}
			wire, _ := gatedCallbackTestRPC(t, host, &scope, gate)
			ctx, cancel := context.WithTimeout(t.Context(), testWatchdog)
			defer cancel()
			stream, err := wire.Watch(ctx, src)
			require.NoError(t, err)
			if tc.revision == 2 {
				first, recvErr := stream.Recv()
				require.NoError(t, recvErr)
				require.Equal(t, uint64(1), first.GetRevision())
			}
			awaitSignal(t, entered, "selected Watch send inside channel admission")
			awaitSignal(t, closed, "overflow stopped the native subscription")
			require.Equal(t, tc.revision+8, pulled.Load(), "the stalled send is not one of the eight waiting updates")
			resume()
			item, err := stream.Recv()
			require.Nil(t, item, "a send not yet admitted at overflow must emit no frame")
			wantFailure{code: codes.ResourceExhausted}.wire(t, err, stream.Trailer())
		})
	}
}

func TestHostWatchFencesQueuedItemAndJoinsReader(t *testing.T) {
	synctest.Test(t, checkHostWatchReaderJoin)
}

func checkHostWatchReaderJoin(t *testing.T) {
	var scope callbackScopes
	src, slots := callbackTestSource(t, &scope)
	stalled, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	queued, readerCanceled, releaseReader := make(chan struct{}), make(chan struct{}), make(chan struct{})
	finishReader := sync.OnceFunc(func() { close(releaseReader) })
	defer finishReader()
	h := &callbackTestHost{watch: func(ctx context.Context, _ []byte) (Replacement, ReplacementStream, error) {
		revision := uint64(1)
		return Replacement{Revision: revision, Status: StatusActive}, callbackTestUpdates{recv: func() (Replacement, error) {
			revision++
			switch revision {
			case 3:
				select {
				case <-stalled: // Revision 2's send was already authorized.
				case <-ctx.Done():
					return Replacement{}, ctx.Err()
				}
			case 4:
				close(queued) // Revision 3 is now waiting behind that send.
				<-ctx.Done()
				close(readerCanceled)
				<-releaseReader // Cancellation and actual completion are distinct events.
				return Replacement{}, ctx.Err()
			}
			return Replacement{Revision: revision, Status: StatusActive}, nil
		}, close: func() error { return nil }}, nil
	}}
	returned := make(chan struct{})
	wire := callbackTestRPC(t, h, &scope, grpc.StreamInterceptor(func(
		srv any, stream grpc.ServerStream, _ *grpc.StreamServerInfo, next grpc.StreamHandler,
	) error {
		defer close(returned)
		return next(srv, callbackSendBarrier{ServerStream: stream, revision: 2, entered: stalled, release: release})
	}))
	call, cancel := context.WithTimeout(t.Context(), testWatchdog)
	defer cancel()
	stream, err := wire.Watch(call, src)
	require.NoError(t, err)
	first, err := stream.Recv()
	require.NoError(t, err)
	require.Equal(t, uint64(1), first.GetRevision())
	awaitSignal(t, queued, "third revision queued behind stalled send")
	setCallbackTestRefs(t, &scope, 2, nil, slots)
	setCallbackTestRefs(t, &scope, 3, []SourceRef{{Slot: "api", Ref: src.GetSourceRef()}}, slots)
	unblock()
	inflight, err := stream.Recv()
	require.NoError(t, err)
	require.Equal(t, uint64(2), inflight.GetRevision())
	awaitSignal(t, readerCanceled, "blocked Recv observed cancellation")
	// The selected transport send has finished. Let all runnable goroutines
	// progress while only the native reader's independent return is withheld.
	synctest.Wait()
	select {
	case <-returned:
		t.Fatal("Watch returned while native Recv was still parked")
	default:
	}
	finishReader()
	item, err := stream.Recv()
	require.Nil(t, item)
	wantFailure{code: codes.PermissionDenied}.wire(t, err, stream.Trailer())
	awaitSignal(t, returned, "Watch joined its released reader")
}

func TestHostWatchDeliversAllEightWaitingUpdates(t *testing.T) {
	var scope callbackScopes
	src, _ := callbackTestSource(t, &scope)
	stalled, release, allQueued := make(chan struct{}), make(chan struct{}), make(chan struct{})
	resume := sync.OnceFunc(func() { close(release) })
	defer resume()
	wait := workerSignals(t)
	host := &callbackTestHost{watch: func(context.Context, []byte) (Replacement, ReplacementStream, error) {
		revision := uint64(1)
		return Replacement{Revision: revision, Status: StatusActive}, callbackTestUpdates{
			recv: func() (Replacement, error) {
				if revision == 1 {
					if err := wait(stalled, "hold the admitted Watch snapshot"); err != nil {
						return Replacement{}, err
					}
				}
				if revision == 9 {
					close(allQueued) // All eight updates are waiting behind the snapshot.
					return Replacement{}, io.EOF
				}
				revision++
				return Replacement{Revision: revision, Status: StatusRefreshing}, nil
			},
			close: func() error { return nil },
		}, nil
	}}
	wire := callbackTestRPC(t, host, &scope, callbackSlowSend(1, stalled, release))
	ctx, cancel := context.WithTimeout(t.Context(), testWatchdog)
	defer cancel()
	w, err := wire.Watch(ctx, src)
	require.NoError(t, err)
	awaitSignal(t, allQueued, "all eight documented waiting updates fit")
	resume()
	for revision := uint64(1); revision <= 9; revision++ {
		item, receiveErr := w.Recv()
		require.NoError(t, receiveErr)
		require.Equal(t, revision, item.GetRevision())
	}
	_, err = w.Recv()
	require.ErrorIs(t, err, io.EOF)
}

func TestHostWatchAuthorityAtSendAdmission(t *testing.T) {
	for _, frame := range []struct {
		name     string
		revision uint64
	}{{"snapshot", 1}, {"queued-update", 2}} {
		for _, event := range []string{"withdraw", "retire"} {
			t.Run(frame.name+"/"+event, func(t *testing.T) { checkHostWatchSendAuthority(t, frame.revision, event) })
		}
	}
}

func checkHostWatchSendAuthority(t *testing.T, revision uint64, event string) {
	t.Helper()
	var scopes callbackScopes
	src, slots := callbackTestSource(t, &scopes)
	entered, release, closed := make(chan struct{}), make(chan struct{}), make(chan struct{})
	resume := sync.OnceFunc(func() { close(release) })
	defer resume()
	wait := workerSignals(t)
	var subscribed atomic.Bool
	host := &callbackTestHost{watch: func(ctx context.Context, _ []byte) (Replacement, ReplacementStream, error) {
		subscribed.Store(true)
		var produced bool
		return Replacement{Revision: 1, Status: StatusActive}, callbackTestUpdates{
			recv: func() (Replacement, error) {
				if produced {
					<-ctx.Done()
					return Replacement{}, ctx.Err()
				}
				produced = true
				return Replacement{Revision: 2, Status: StatusRefreshing}, nil
			},
			close: func() error { close(closed); return nil },
		}, nil
	}}
	// Pin the actual mTLS exporter. Park the selected predicate after
	// sampling its true result; no transport send has been admitted yet.
	var channel tlsChannel
	var sends uint64
	gate := func(ctx context.Context) bool {
		actual, ok := incomingChannel(ctx)
		if !ok {
			return false
		}
		if channel.leaf == nil {
			channel = actual
		}
		admitted := channel.matches(actual)
		if subscribed.Load() {
			sends++
			if sends == revision {
				close(entered)
				return wait(release, "finish the sampled channel predicate") == nil && admitted
			}
		}
		return admitted
	}
	raw, g := gatedCallbackTestRPC(t, host, &scopes, gate)
	ctx, cancel := context.WithTimeout(t.Context(), testWatchdog)
	defer cancel()
	w, err := raw.Watch(ctx, src)
	require.NoError(t, err)
	if revision == 2 {
		first, receiveErr := w.Recv()
		require.NoError(t, receiveErr)
		require.Equal(t, uint64(1), first.GetRevision())
	}
	awaitSignal(t, entered, "selected Watch send inside the channel predicate")
	code := codes.PermissionDenied
	if event == "withdraw" {
		setCallbackTestRefs(t, &scopes, 2, nil, slots)
		setCallbackTestRefs(t, &scopes, 3, []SourceRef{{Slot: "api", Ref: src.GetSourceRef()}}, slots)
	} else {
		g.retire()
		code = codes.Unauthenticated
	}
	awaitSignal(t, closed, "retired subscription closed while channel admission is pending")
	resume()
	item, err := w.Recv()
	require.Nil(t, item, "a stale channel decision must not publish the selected frame")
	wantFailure{code: code}.wire(t, err, w.Trailer())
}
