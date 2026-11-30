package credential //nolint:testpackage // Inspect the private typed receiver independently of the sending adapter.

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"

	"github.com/omniviewdev/plugin-sdk/pkg/credential/protocol"
	"github.com/omniviewdev/plugin-sdk/pkg/utils/timeutil"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/credential"
)

func callbackReceiptPeer(t *testing.T, outcome string) hostClientPeer {
	t.Helper()
	detail := foreignStatus(t, FailureError{Kind: ErrAccessRequired, Slot: "api"})
	return hostClientPeer{
		unary: func(_ context.Context, method string, _ any) (any, error) {
			if method == pb.CredentialHost_Get_FullMethodName && outcome != "get-detail" {
				return hostClientLeaseFrame(TypeBearer, 1), nil
			}
			if method == pb.CredentialHost_Prompt_FullMethodName {
				disposition := PromptPresented
				if outcome == "prompt-denied" {
					disposition = PromptDenied
				}
				return &pb.PromptReply{Version: protocol.Version, Disposition: string(disposition)}, nil
			}
			return nil, detail
		},
		watch: func(_ *pb.SourceRequest, stream pb.CredentialHost_WatchServer) error {
			if err := stream.Send(watchFrame(1)); err != nil {
				return err
			}
			return detail
		},
	}
}

func TestIssuerCallbackReceiptChecksShortenedMiddlewareLifetime(t *testing.T) {
	for _, method := range []string{pb.CredentialHost_Get_FullMethodName, pb.CredentialHost_Prompt_FullMethodName} {
		t.Run(method, func(t *testing.T) {
			ctx := t.Context()
			m := hostClientManager(t, TypeBearer)
			h := callbackReceiptPeer(t, "").client(t, timeutil.NewFakeClock(), m)
			shorter, cancel := context.WithCancel(ctx)
			defer cancel()
			// Keep the joined child live independently of the shorter parent.
			// The RPC reply is real; its client exporter ends the parent only.
			o := &issuerCallbacks{parent: protectedDispatchLifetime{
				Context: ctx, original: ctx, shorter: shorter, generation: h.generation,
			}, life: ctx, client: h, id: "issuer", issuer: &pb.Issuer{
				Requires: m.inventory.GetSlots(), InteractionKinds: []string{string(KindApprovalPending)},
			}, inputs: []sourceCursor{{slot: m.inventory.GetSlots()[0], ref: []byte("scope")}}}
			onCredentialSpanEnd(t, trace.SpanKindClient, method, cancel)
			var err error
			if method == pb.CredentialHost_Get_FullMethodName {
				var lease Lease
				lease, err = o.input(ctx, o.inputs[0].slot.GetName())
				defer lease.Wipe()
				require.Zero(t, lease)
			} else {
				var disposition PromptDisposition
				disposition, err = o.prompt(ctx, ApprovalPendingPrompt{})
				require.Empty(t, disposition)
			}
			require.NoError(t, ctx.Err())
			require.ErrorIs(t, shorter.Err(), context.Canceled)
			wantFailure{code: codes.Canceled}.host(t, err)
		})
	}
}

func TestEachTypedCallbackWithholdsRetiredResultsAndDetails(t *testing.T) {
	for _, tc := range []struct{ name, method string }{
		{"get", pb.CredentialHost_Get_FullMethodName},
		{"get-detail", pb.CredentialHost_Get_FullMethodName},
		{"invalidate-detail", pb.CredentialHost_Invalidate_FullMethodName},
		{"prompt", pb.CredentialHost_Prompt_FullMethodName},
		{"prompt-denied", pb.CredentialHost_Prompt_FullMethodName},
		{"watch-detail", pb.CredentialHost_Watch_FullMethodName},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clock := timeutil.NewFakeClock()
			m := hostClientManager(t, TypeBearer)
			h := callbackReceiptPeer(t, tc.name).client(t, clock, m)
			c := hostClientCursor(m, "scope")
			ctx := t.Context()
			var lease Lease
			var err error
			if tc.name == "invalidate-detail" {
				lease, err = h.get(ctx, c)
				require.NoError(t, err)
				defer lease.Wipe()
			}
			var retired atomic.Bool
			onCredentialSpanEnd(t, trace.SpanKindClient, tc.method, func() { retired.Store(true); h.generation.retire() })
			switch tc.method {
			case pb.CredentialHost_Get_FullMethodName:
				lease, err = h.get(ctx, c)
				require.Zero(t, lease)
			case pb.CredentialHost_Invalidate_FullMethodName:
				err = h.invalidate(ctx, c, lease, TargetRejected)
			case pb.CredentialHost_Prompt_FullMethodName:
				var disposition PromptDisposition
				disposition, err = h.prompt(ctx, "operation", ApprovalPendingPrompt{}, m.inventory.GetSlots())
				require.Empty(t, disposition)
			case pb.CredentialHost_Watch_FullMethodName:
				w, openErr := h.watch(ctx, c)
				require.NoError(t, openErr)
				defer w.Close()
				item, firstErr := nextSourceReplacement(t, w)
				require.NoError(t, firstErr)
				require.Equal(t, Replacement{Revision: 1, Status: StatusActive}, item)
				item, err = nextSourceReplacement(t, w)
				require.Zero(t, item)
			}
			require.True(t, retired.Load(), "the receiver reached typed or error-detail admission")
			wantFailure{code: codes.Unauthenticated}.host(t, err)
		})
	}
}

func TestStaleCallbackWipesAllDetachedReplyBytes(t *testing.T) {
	clock := timeutil.NewFakeClock()
	m := hostClientManager(t, TypeBearer)
	frame := hostClientLeaseFrame(TypeBearer, 1)
	h := (hostClientPeer{unary: func(context.Context, string, any) (any, error) { return frame, nil }}).client(t, clock, m)
	c := hostClientCursor(m, "scope")
	var reply pb.LeaseReply
	var token, handle, parent []byte
	retireAfterReceipt := func() error {
		token = reply.GetMaterial().GetFields()["token"]
		handle = reply.GetEnvelope().GetLeaseHandle()
		parent = reply.GetEnvelope().GetParentLeases()[0]
		require.Equal(t, []byte(canary), token)
		require.NotEmpty(t, handle)
		require.NotEmpty(t, parent)
		h.generation.retire()
		return nil
	}
	err := h.unary(t.Context(), pb.CredentialHost_Get_FullMethodName, c.request(), &reply, []*pb.Slot{c.slot},
		h.boundHandoff(t.Context()), retireAfterReceipt)
	wantFailure{code: codes.Unauthenticated}.host(t, err)
	for _, alias := range [][]byte{token, handle, parent} {
		require.Equal(t, make([]byte, len(alias)), alias, "wipe the original decoded storage, not a copy")
	}
	require.Empty(t, reply.GetMaterial().GetFields())
	require.Nil(t, reply.GetEnvelope(), "the detached reply retains no revision or identifier")
	require.Equal(t, []byte(canary), frame.GetMaterial().GetFields()["token"], "sender retains its own storage")
}

func TestUnboundCallbackClientCannotSendAnyMethod(t *testing.T) {
	clock := timeutil.NewFakeClock()
	m := hostClientManager(t, TypeBearer)
	var dispatch atomic.Int32
	h := (hostClientPeer{
		unary: func(context.Context, string, any) (any, error) {
			dispatch.Add(1)
			return hostClientLeaseFrame(TypeBearer, 1), nil
		},
		watch: func(*pb.SourceRequest, pb.CredentialHost_WatchServer) error { dispatch.Add(1); return nil },
	}).client(t, clock, m)
	c := hostClientCursor(m, "scope")
	ctx := t.Context()
	lease, err := h.get(ctx, c)
	require.NoError(t, err)
	defer lease.Wipe()
	unbound := newHostClient(h.conn, m, clock, h.auth, nil)
	refused := wantFailure{code: codes.Unauthenticated}
	l, err := unbound.get(ctx, c)
	refused.host(t, err)
	require.Zero(t, l)
	refused.host(t, unbound.invalidate(ctx, c, lease, TargetRejected))
	disposition, err := unbound.prompt(ctx, "operation", ApprovalPendingPrompt{}, nil)
	refused.host(t, err)
	require.Empty(t, disposition)
	w, err := unbound.watch(ctx, c)
	refused.host(t, err)
	require.Nil(t, w)
	require.Equal(t, int32(1), dispatch.Load(), "only the positive control reached the independent peer")
}

func TestBindRetirementCancelsInflightCallbacksAndIdleWatch(t *testing.T) {
	clock := timeutil.NewFakeClock()
	m := hostClientManager(t, TypeBearer)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	arrived, stopped := make(chan string, 4), make(chan string, 4)
	block := func(ctx context.Context, method string) error {
		arrived <- method
		<-ctx.Done()
		stopped <- method
		return ctx.Err()
	}
	h := (hostClientPeer{
		unary: func(ctx context.Context, method string, in any) (any, error) {
			if src, ok := in.(*pb.SourceRequest); ok && string(src.GetSourceRef()) == "bootstrap" {
				return hostClientLeaseFrame(TypeBearer, 1), nil
			}
			return nil, block(ctx, method)
		},
		watch: func(_ *pb.SourceRequest, s pb.CredentialHost_WatchServer) error {
			return block(s.Context(), pb.CredentialHost_Watch_FullMethodName)
		},
	}).client(t, clock, m)
	c := hostClientCursor(m, "bootstrap")
	lease, err := h.get(ctx, c)
	require.NoError(t, err)
	defer lease.Wipe()
	watch, err := h.watch(ctx, c)
	require.NoError(t, err)
	defer watch.Close()
	done := make(chan error, 3)
	go func() { _, getErr := h.get(ctx, hostClientCursor(m, "quiet")); done <- getErr }()
	go func() { done <- h.invalidate(ctx, c, lease, TargetRejected) }()
	go func() { _, promptErr := h.prompt(ctx, "operation", ApprovalPendingPrompt{}, nil); done <- promptErr }()
	var calls []string
	for range 4 {
		select {
		case method := <-arrived:
			calls = append(calls, method)
		case early := <-done:
			t.Fatalf("callback ended before retirement: %v", early)
		case <-time.After(testWatchdog):
			t.Fatal("timed out waiting for in-flight callbacks")
		}
	}
	h.generation.retire() // Leave the mTLS transport and caller context intact.
	var canceled []string
	for range 4 {
		canceled = append(canceled, awaitValue(t, stopped, "peer callback canceled by bind retirement"))
	}
	require.ElementsMatch(t, calls, canceled)
	refused := wantFailure{code: codes.Unauthenticated}
	for range 3 {
		refused.host(t, awaitValue(t, done, "retired unary callback result"))
	}
	item, err := nextSourceReplacement(t, watch)
	refused.host(t, err)
	require.Zero(t, item)
}

type afterWatchReceive struct {
	grpc.ClientConnInterface
	after func()
}

func (c afterWatchReceive) NewStream(
	ctx context.Context, desc *grpc.StreamDesc, method string, opts ...grpc.CallOption,
) (grpc.ClientStream, error) {
	stream, err := c.ClientConnInterface.NewStream(ctx, desc, method, opts...)
	if err != nil {
		return nil, err
	}
	return afterWatchMessage{stream, c.after}, nil
}

type afterWatchMessage struct {
	grpc.ClientStream
	after func()
}

func (s afterWatchMessage) RecvMsg(out any) error {
	if err := s.ClientStream.RecvMsg(out); err != nil {
		return err
	}
	s.after()
	return nil
}

func TestWatchWithholdsAdmittedSnapshotAfterReceiverRetires(t *testing.T) {
	m := hostClientManager(t, TypeBearer)
	h := (hostClientPeer{watch: func(_ *pb.SourceRequest, stream pb.CredentialHost_WatchServer) error {
		return stream.Send(watchFrame(1))
	}}).client(t, timeutil.NewFakeClock(), m)
	var decoded atomic.Bool
	h.conn = afterWatchReceive{h.conn, func() { decoded.Store(true); h.generation.retire() }}
	watch, err := h.watch(t.Context(), hostClientCursor(m, "scope"))
	require.NoError(t, err)
	defer watch.Close()
	item, err := nextSourceReplacement(t, watch)
	require.True(t, decoded.Load())
	wantFailure{code: codes.Unauthenticated}.host(t, err)
	require.Zero(t, item)
}
