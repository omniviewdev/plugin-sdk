package credential //nolint:testpackage // Same-call trailers and receipts are private transport boundaries.

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/encoding"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	cw "github.com/omniviewdev/plugin-sdk/internal/credentialwire"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/protocol"
	"github.com/omniviewdev/plugin-sdk/pkg/sdk"
	"github.com/omniviewdev/plugin-sdk/pkg/utils/timeutil"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/credential"
)

type callbackSpan struct {
	method string
	code   codes.Code
	reason string
}

// Assert the complete span attributes: method is the span name; only reviewed
// classes and actionable codes are eligible. Generic gRPC telemetry would see
// the hostile status before the SDK's terminal admission and must stay filtered.
func requireCallbackSpans(t *testing.T, obs rpcRecorder, parent trace.SpanID, want ...callbackSpan) {
	t.Helper()
	var found []callbackSpan
	for _, s := range obs.spans.GetSpans() {
		require.NotContains(t, fmt.Sprint(s.Name, s.Attributes, s.Status, s.Events), canary)
		method, ok := strings.CutPrefix(s.Name, cw.Namespace+".CredentialHost/")
		if !ok {
			continue
		}
		require.Equal(t, credentialScope, s.InstrumentationScope.Name)
		require.Equal(t, trace.SpanKindClient, s.SpanKind)
		require.Empty(t, s.Events)
		require.Empty(t, s.Status.Description)
		require.Empty(t, s.Parent.TraceState().String())
		if parent.IsValid() {
			require.Equal(t, parent, s.Parent.SpanID())
		}
		attrs := attribute.NewSet(s.Attributes...)
		v, has := attrs.Value(attribute.Key(codeAttribute))
		require.True(t, has)
		r := callbackSpan{method: method, code: codes.Code(v.AsInt64())} // #nosec G115 -- bounded test telemetry.
		if value, hasReason := attrs.Value(attribute.Key(failureAttribute)); hasReason {
			r.reason = value.AsString()
			require.Len(t, s.Attributes, 2)
		} else {
			require.Len(t, s.Attributes, 1)
		}
		found = append(found, r)
	}
	require.ElementsMatch(t, want, found)
	require.Empty(t, obs.metrics.snapshot())
	records := obs.sink.Records()
	require.NotContains(t, fmt.Sprint(records), canary)
	for _, record := range records {
		for _, field := range record.Fields {
			if e, ok := field.Value.(error); ok {
				require.NotContains(t, status.Convert(e).Proto().String(), canary)
			}
		}
	}
}

func callbackWatchError(ctx context.Context, client *hostClient, c *sourceCursor) error {
	s, err := client.watch(ctx, c)
	if err != nil {
		return err
	}
	defer s.Close()
	if _, err = s.Recv(); err != nil {
		return err
	}
	_, err = s.Recv()
	return err
}

func requireCallbackMetadata(t *testing.T, md metadata.MD) {
	t.Helper()
	for _, key := range []string{
		applicationHeader, "baggage", "tracestate", sdk.MDKeyRequestID, sdk.MDKeyRequesterID,
		sdk.MDKeyConnectionID, sdk.MDKeyConnectionData, sdk.MDKeyResourceKey, sdk.MDKeyProtocolVersion,
	} {
		require.Empty(t, md.Get(key), key)
	}
	require.Len(t, md.Get(traceparent), 1)
	require.NotContains(t, fmt.Sprint(md), canary)
}

func TestHostClientPairsEachUnaryAndWatchTerminalWithItsOwnTrailer(t *testing.T) {
	obs := installRPCRecorder(t)
	clock := timeutil.NewFakeClock()
	m := hostClientManager(t, TypeBearer)
	apiErr := foreignStatus(t, FailureError{Kind: ErrAccessRequired, Slot: "api"})
	inputErr := foreignStatus(t, FailureError{Kind: ErrAccessRequired, Slot: "upstream"})
	incomplete, detailsErr := status.New(codes.PermissionDenied, canary).WithDetails(&pb.CredentialFailure{
		Code: cw.AccessRequired, Slot: "api",
	})
	require.NoError(t, detailsErr)
	arrived, release := make(chan metadata.MD, 5), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	barrier := func(ctx context.Context, outcome error) error {
		md, _ := metadata.FromIncomingContext(ctx)
		arrived <- md
		select {
		case <-release:
			return outcome
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	peer := hostClientPeer{
		unary: func(ctx context.Context, method string, in any) (any, error) {
			switch method {
			case pb.CredentialHost_Get_FullMethodName:
				req, ok := in.(*pb.SourceRequest)
				if !ok {
					return nil, status.Errorf(codes.Internal, "expected source request, got %T", in)
				}
				if string(req.GetSourceRef()) == "bootstrap:"+canary {
					return hostClientLeaseFrame(TypeBearer, 1), nil
				}
				return nil, barrier(ctx, apiErr)
			case pb.CredentialHost_Invalidate_FullMethodName:
				return nil, barrier(ctx, incomplete.Err())
			default:
				return nil, barrier(ctx, inputErr)
			}
		},
		watch: func(r *pb.SourceRequest, stream pb.CredentialHost_WatchServer) error {
			if err := stream.Send(watchFrame(1)); err != nil {
				return err
			}
			if string(r.GetSourceRef()) == "undeclared:"+canary {
				return barrier(stream.Context(), inputErr)
			}
			return barrier(stream.Context(), apiErr)
		},
	}
	client := peer.client(t, clock, m, sdk.GRPCDialOptionsWithLogger(obs.log)...)
	ctx, parent := otel.Tracer("test").Start(t.Context(), "host-callback-parent")
	defer parent.End()
	ctx = ambientContext(ctx)
	c := hostClientCursor(m, "bootstrap:"+canary)
	lease, getErr := client.get(ctx, c)
	require.NoError(t, getErr)
	api := wantFailure{code: codes.PermissionDenied, kind: ErrAccessRequired, slot: "api"}
	input := wantFailure{code: codes.PermissionDenied, kind: ErrAccessRequired, slot: "upstream"}
	class := wantFailure{code: codes.PermissionDenied}
	calls := []struct {
		run  func() error
		want wantFailure
	}{
		{func() error { _, err := client.get(ctx, hostClientCursor(m, canary)); return err }, api},
		{func() error { return client.invalidate(ctx, c, lease, TargetRejected) }, class},
		{func() error {
			_, err := client.prompt(ctx, "operation:"+canary, ApprovalPendingPrompt{}, []*pb.Slot{{Name: "upstream"}})
			return err
		}, input},
		{func() error { return callbackWatchError(ctx, client, hostClientCursor(m, "undeclared:"+canary)) }, class},
		{func() error { return callbackWatchError(ctx, client, c) }, api},
	}
	type result struct {
		index int
		err   error
	}
	results := make(chan result, len(calls))
	for i, c := range calls {
		go func() { results <- result{i, c.run()} }()
	}
	for range calls {
		select {
		case md := <-arrived:
			requireCallbackMetadata(t, md)
		case r := <-results:
			t.Fatalf("call %d ended before all calls arrived: %s", r.index, status.Code(r.err))
		case <-time.After(testWatchdog):
			t.Fatal("timed out waiting for callback arrivals")
		}
	}
	unblock()
	for range calls {
		r := awaitValue(t, results, "callback result")
		calls[r.index].want.host(t, r.err)
	}
	requireCallbackSpans(t, obs, parent.SpanContext().SpanID(),
		callbackSpan{"Get", codes.OK, ""}, callbackSpan{"Get", codes.PermissionDenied, cw.AccessRequired},
		callbackSpan{"Invalidate", codes.PermissionDenied, ""},
		callbackSpan{"Prompt", codes.PermissionDenied, cw.AccessRequired},
		callbackSpan{"Watch", codes.PermissionDenied, ""}, callbackSpan{"Watch", codes.PermissionDenied, cw.AccessRequired})
}

func TestHostClientWatchCloseWithoutRecvReleasesTransportAndSpan(t *testing.T) {
	obs := installRPCRecorder(t)
	clock := timeutil.NewFakeClock()
	m := hostClientManager(t, TypeBearer)
	entered, done := make(chan struct{}), make(chan error, 1)
	client := (hostClientPeer{watch: func(_ *pb.SourceRequest, s pb.CredentialHost_WatchServer) error {
		close(entered)
		<-s.Context().Done()
		done <- s.Context().Err()
		return s.Context().Err()
	}}).client(t, clock, m, sdk.GRPCDialOptionsWithLogger(obs.log)...)
	s, err := client.watch(ambientContext(t.Context()), hostClientCursor(m, canary))
	require.NoError(t, err)
	awaitSignal(t, entered, "idle Watch entry")
	require.NoError(t, s.Close())
	require.NoError(t, s.Close())
	require.ErrorIs(t, awaitValue(t, done, "idle Watch cancellation"), context.Canceled)
	_, err = s.Recv()
	wantFailure{code: codes.Canceled}.host(t, err)
	requireCallbackSpans(t, obs, trace.SpanID{}, callbackSpan{"Watch", codes.Canceled, ""})
}

func TestHostClientReceivesExpiryAndTTLAtResponseTime(t *testing.T) {
	clock := timeutil.NewFakeClock()
	m := hostClientManager(t, TypeBearer)
	client := (hostClientPeer{unary: func(_ context.Context, _ string, in any) (any, error) {
		received := clock.Now()
		clock.Advance(time.Second)
		r := hostClientLeaseFrame(TypeBearer, 1)
		r.Envelope.Expiry = toExpiry(Until(received.Add(time.Second)))
		req, ok := in.(*pb.SourceRequest)
		if !ok {
			return nil, status.Errorf(codes.Internal, "expected source request, got %T", in)
		}
		if string(req.GetSourceRef()) == "in-bound-on-return" {
			r.Envelope.Expiry = toExpiry(Until(received.Add(2 * time.Second)))
			r.Envelope.MaxTtl = duration(time.Second)
		}
		return r, nil
	}}).client(t, clock, m)
	l, err := client.get(t.Context(), hostClientCursor(m, "expired-on-return"))
	requireNoClientLease(t, l, err)
	require.ErrorIs(t, err, ErrLeaseExpired)
	l, err = client.get(t.Context(), hostClientCursor(m, "in-bound-on-return"))
	require.NoError(t, err)
	at, finite := l.Expiry.ExpiresAt()
	require.True(t, finite)
	require.Equal(t, time.Second, at.Sub(clock.Now()))
}

func TestHostClientPromptAdmitsDispositionAndScopedErrors(t *testing.T) {
	clock := timeutil.NewFakeClock()
	m := hostClientManager(t, TypeBearer)
	undeclared := foreignStatus(t, FailureError{Kind: ErrInteractionRequired, Slot: "other"})
	slotless := foreignStatus(t, FailureError{Kind: ErrInteractionRequired})
	client := (hostClientPeer{unary: func(_ context.Context, _ string, in any) (any, error) {
		req, ok := in.(*pb.PromptRequest)
		if !ok {
			return nil, status.Errorf(codes.Internal, "expected prompt request, got %T", in)
		}
		id := req.GetOperationId()
		switch id {
		case "undeclared":
			return nil, undeclared
		case "slotless":
			return nil, slotless
		}
		return &pb.PromptReply{Version: protocol.Version, Disposition: id}, nil
	}}).client(t, clock, m)
	for _, tc := range []struct {
		operation string
		dispose   PromptDisposition
		want      wantFailure
	}{
		{"presented", PromptPresented, wantFailure{}},
		{"denied", PromptDenied, wantFailure{code: codes.PermissionDenied}},
		{"cancelled", PromptCancelled, wantFailure{code: codes.Canceled}},
		{canary, "", wantFailure{code: codes.DataLoss}},
		{"undeclared", "", wantFailure{code: codes.Unauthenticated}},
		{"slotless", "", wantFailure{code: codes.Unauthenticated, kind: ErrInteractionRequired}},
	} {
		disposition, err := client.prompt(t.Context(), tc.operation, ApprovalPendingPrompt{}, m.inventory.GetSlots())
		require.Equal(t, tc.dispose, disposition)
		if tc.want.code == codes.OK {
			require.NoError(t, err)
		} else {
			tc.want.host(t, err)
		}
	}
}

// Substitute an already-admitted outbound request or count inbound codec
// calls. This leaves real gRPC framing, the mTLS channel and RPC unchanged.
type hostCapProbe struct {
	grpc.ClientConnInterface
	decodes atomic.Int32
	send    proto.Message
}

func (p *hostCapProbe) count(opts []grpc.CallOption) {
	for i, opt := range opts {
		if forced, ok := opt.(grpc.ForceCodecV2CallOption); ok {
			opts[i] = grpc.ForceCodecV2(countingCodec{forced.CodecV2, &p.decodes})
		}
	}
}

func (p *hostCapProbe) Invoke(ctx context.Context, method string, in, out any, opts ...grpc.CallOption) error {
	p.count(opts)
	if p.send != nil {
		in = p.send
	}
	return p.ClientConnInterface.Invoke(ctx, method, in, out, opts...)
}

func (p *hostCapProbe) NewStream(
	ctx context.Context, desc *grpc.StreamDesc, method string, opts ...grpc.CallOption,
) (grpc.ClientStream, error) {
	p.count(opts)
	s, err := p.ClientConnInterface.NewStream(ctx, desc, method, opts...)
	if err != nil || p.send == nil {
		return s, err
	}
	return hostCapSend{s, p.send}, nil
}

type hostCapSend struct {
	grpc.ClientStream
	frame proto.Message
}

func (s hostCapSend) SendMsg(any) error { return s.ClientStream.SendMsg(s.frame) }

func TestHostClientUsesStockFrameCapsBeforeUnaryAndWatchDecode(t *testing.T) {
	clock := timeutil.NewFakeClock()
	m := hostClientManager(t, TypeBearer)
	data := make([]byte, cw.MaxFrameBytes)
	copy(data, canary)
	at := bytesFrame(t, data, cw.MaxFrameBytes)
	over := bytesFrame(t, data, cw.MaxFrameBytes+1)
	frame := func(r *pb.SourceRequest) proto.Message {
		if string(r.GetSourceRef()) == "at" {
			return at
		}
		return over
	}
	var requestDecodes atomic.Int32
	peer := hostClientPeer{
		unary: func(_ context.Context, _ string, in any) (any, error) {
			req, ok := in.(*pb.SourceRequest)
			if !ok {
				return nil, status.Errorf(codes.Internal, "expected source request, got %T", in)
			}
			return frame(req), nil
		},
		watch: func(r *pb.SourceRequest, s pb.CredentialHost_WatchServer) error { return s.SendMsg(frame(r)) },
		serverOpts: []grpc.ServerOption{
			grpc.ForceServerCodecV2(countingCodec{encoding.GetCodecV2("proto"), &requestDecodes}),
		},
	}
	client := peer.client(t, clock, m)
	probe := &hostCapProbe{ClientConnInterface: client.conn}
	client.conn = probe
	for _, method := range []string{"Get", "Watch"} {
		t.Run(method, func(t *testing.T) {
			call := func(ref string) error {
				c := hostClientCursor(m, ref)
				if method == "Get" {
					_, err := client.get(t.Context(), c)
					return err
				}
				s, err := client.watch(t.Context(), c)
				if err != nil {
					return err
				}
				defer s.Close()
				_, err = s.Recv()
				return err
			}
			probe.send = nil
			wantFailure{code: codes.DataLoss}.host(t, call("at"))
			require.Equal(t, int32(1), probe.decodes.Swap(0), "at limit: strict admission ran")
			wantFailure{code: codes.ResourceExhausted}.host(t, call("over"))
			require.Zero(t, probe.decodes.Swap(0), "over limit: no reply codec saw the frame")
			require.Equal(t, int32(2), requestDecodes.Swap(0))
			probe.send = over
			wantFailure{code: codes.ResourceExhausted}.host(t, call("over"))
			require.Zero(t, requestDecodes.Load(), "oversized substituted request never reached peer decoder")
		})
	}
}

func TestHostClientRequiresSuppliedAuthOnEachActualCall(t *testing.T) {
	clock := timeutil.NewFakeClock()
	m := hostClientManager(t, TypeBearer)
	var dispatch atomic.Int32
	client := (hostClientPeer{
		unary: func(context.Context, string, any) (any, error) {
			dispatch.Add(1)
			return hostClientLeaseFrame(TypeBearer, 1), nil
		},
		watch: func(*pb.SourceRequest, pb.CredentialHost_WatchServer) error { dispatch.Add(1); return nil },
	}).client(t, clock, m)
	c := hostClientCursor(m, canary)
	lease, err := client.get(t.Context(), c)
	require.NoError(t, err)
	var checks atomic.Int32
	client.auth = channelCheck(func(tlsChannel) (map[string]string, error) {
		checks.Add(1)
		return nil, status.Error(codes.Unauthenticated, canary)
	})
	want := wantFailure{code: codes.Unauthenticated}
	_, err = client.get(t.Context(), c)
	want.host(t, err)
	want.host(t, client.invalidate(t.Context(), c, lease, TargetRejected))
	_, err = client.prompt(t.Context(), canary, ApprovalPendingPrompt{}, nil)
	want.host(t, err)
	s, err := client.watch(t.Context(), c)
	if err == nil {
		_, err = s.Recv()
		require.NoError(t, s.Close())
	}
	want.host(t, err)
	require.Equal(t, int32(4), checks.Load())
	require.Equal(t, int32(1), dispatch.Load())
}
