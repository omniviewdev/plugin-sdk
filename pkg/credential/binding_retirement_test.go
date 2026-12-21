package credential //nolint:testpackage // Capture the exact accepted channel at the uncertain bind boundary.

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/protocol"
	"github.com/omniviewdev/plugin-sdk/pkg/utils/timeutil"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/credential"
)

func ambiguousBindInterceptor(
	wait workerWait, mode string, manager *atomic.Pointer[Manager], accepted chan<- *hostClient, cancel context.CancelFunc,
) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, in any, method *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
		if method.FullMethod != pb.CredentialBinding_Bind_FullMethodName {
			return next(ctx, in)
		}
		if mode == "no-dual-channel-proof" {
			return versionFrame(), nil // Even the exact echoed version alone cannot open the host gate.
		}
		out, err := next(ctx, in)
		if err != nil {
			return nil, err
		}
		callback := manager.Load().callbackClient()
		// The plugin has accepted, but the host has not received Bind's
		// positive reply. Even the exact broker socket is still closed.
		_, gateErr := pb.NewCredentialHostClient(callback.conn).Get(ctx, &pb.SourceRequest{})
		if status.Code(gateErr) != codes.Unauthenticated {
			return nil, classError(codes.Internal)
		}
		accepted <- callback
		switch mode {
		case "lost-receipt":
			return nil, status.Error(codes.Aborted, canary)
		case "wrong-echo":
			return &pb.Version{Version: contract.CredentialWire + 1}, nil
		default:
			cancel()
			if err = wait(ctx.Done(), "canceled Bind"); err != nil {
				return nil, err
			}
			return out, ctx.Err()
		}
	}
}

func TestAmbiguousBindIsTerminalAndStopsCallbackServer(t *testing.T) {
	clock := timeutil.NewFakeClock()
	for _, mode := range []string{"lost-receipt", "wrong-echo", "no-dual-channel-proof", "canceled-after-acceptance"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			t.Cleanup(cancel)
			accepted := make(chan *hostClient, 1)
			var manager atomic.Pointer[Manager]
			intercept := ambiguousBindInterceptor(workerSignals(t), mode, &manager, accepted, cancel)
			cfg := brokerConfig{fixtureConfig: fixtureConfig{interceptor: intercept}}
			f := configuredBrokerFixture(t, clock, testOpts(clock), cfg)
			manager.Store(f.manager)
			handshake(t, f.client)
			stop, err := f.client.ServeCredentials(ctx, rejectCallbacks{})
			require.Nil(t, stop)
			// The SDK sender refuses its middleware's wrong echo before gRPC can emit a frame.
			want := map[string]codes.Code{"lost-receipt": codes.Aborted, "wrong-echo": codes.Internal,
				"no-dual-channel-proof": codes.FailedPrecondition, "canceled-after-acceptance": codes.Canceled}
			require.Equal(t, want[mode], status.Code(err))
			require.EqualError(t, err, want[mode].String())
			requireBindRefusal(t, f.client, rejectCallbacks{}, codes.FailedPrecondition)
			require.Equal(t, codes.Unauthenticated, status.Code(f.client.Validate(t.Context(), fixtureType, testMaterial())))
			if mode != "no-dual-channel-proof" {
				waitCallbackClosed(t, awaitValue(t, accepted, "accepted callback"))
				_, err = pb.NewCredentialBindingClient(f.conn).Bind(t.Context(), validBind(1))
				require.Equal(t, codes.FailedPrecondition, status.Code(err), "plugin must not accept a second offer")
			}
			require.Nil(t, f.manager.callbackClient())
		})
	}
}

func TestForeignWrongBindEchoRetiresHostAfterValidChannelProof(t *testing.T) {
	middleware := func(ctx context.Context, req any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
		out, err := next(ctx, req)
		if err == nil && info.FullMethod == pb.CredentialBinding_Bind_FullMethodName {
			return &pb.Version{Version: contract.CredentialWire + 1}, nil
		}
		return out, err
	}
	f, foreign := independentPairFixture(t, nil, brokerConfig{fixtureConfig: fixtureConfig{interceptor: middleware}})
	stop, err := f.client.ServeCredentials(t.Context(), rejectCallbacks{})
	require.Nil(t, stop)
	wantFailure{code: codes.DataLoss}.host(t, err)
	awaitValue(t, foreign.callback, "foreign plugin completed the real callback proof")
	requireBindRefusal(t, f.client, rejectCallbacks{}, codes.FailedPrecondition)
	wantFailure{code: codes.Unauthenticated}.host(t, f.client.Validate(t.Context(), fixtureType, testMaterial()))
}

// Observe the SDK guard's decision after the native handler returns. A raw
// client's transport may have failed long before that decision is made.
type retiredGetEnd struct {
	class      int64
	actionable bool
}

type retiredGetExporter chan retiredGetEnd

func (e retiredGetExporter) ExportSpans(_ context.Context, spans []sdktrace.ReadOnlySpan) error {
	for _, span := range spans {
		if span.InstrumentationScope().Name != credentialScope || span.SpanKind() != trace.SpanKindServer ||
			span.Name() != strings.TrimPrefix(pb.CredentialHost_Get_FullMethodName, "/") {
			continue
		}
		end := retiredGetEnd{class: -1}
		for _, a := range span.Attributes() {
			switch a.Key {
			case codeAttribute:
				if a.Value.Type() == attribute.INT64 {
					end.class = a.Value.AsInt64()
				}
			case failureAttribute:
				end.actionable = true
			}
		}
		e <- end
	}
	return nil
}

func (retiredGetExporter) Shutdown(context.Context) error { return nil }

type retirementHost struct {
	rejectCallbacks
	wait                             workerWait
	late, entered, canceled, release chan struct{}
}

func (h retirementHost) Get(ctx context.Context, _ []byte, _ []Claim) (Lease, error) {
	select {
	case <-h.late:
		close(h.entered)
		if err := h.wait(ctx.Done(), "active Get canceled"); err != nil {
			return Lease{}, err
		}
		close(h.canceled)
		if err := h.wait(h.release, "release late Get"); err != nil {
			return Lease{}, err
		}
	default:
	}
	return callbackTestLease(), nil // Same valid lease before and after retirement.
}

type retirementStream struct {
	wait  workerWait
	ctx   context.Context
	close context.CancelFunc
}

func (s retirementStream) Recv() (Replacement, error) {
	if err := s.wait(s.ctx.Done(), "idle Watch reader canceled"); err != nil {
		return Replacement{}, err
	}
	return Replacement{}, s.ctx.Err()
}

func (s retirementStream) Close() error { s.close(); return nil }

func (h retirementHost) Watch(ctx context.Context, _ []byte, _ []Claim) (Replacement, ReplacementStream, error) {
	ctx, cancel := context.WithCancel(ctx)
	return Replacement{Revision: 1, Status: StatusActive}, retirementStream{h.wait, ctx, cancel}, nil
}

func recvBoundWatch(t *testing.T, watch pb.CredentialHost_WatchClient, event string) (*pb.Replacement, error) {
	t.Helper()
	type outcome struct {
		item *pb.Replacement
		err  error
	}
	done := make(chan outcome, 1)
	go func() {
		item, err := watch.Recv()
		done <- outcome{item, err}
	}()
	got := awaitValue(t, done, event)
	return got.item, got.err
}

func TestRefusedBoundAgreementCutsOffActiveGetAndWatchBeforeRepin(t *testing.T) {
	ended := make(retiredGetExporter, 1)
	prev := otel.GetTracerProvider()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(ended))
	otel.SetTracerProvider(tp)
	t.Cleanup(func() {
		otel.SetTracerProvider(prev)
		require.NoError(t, tp.Shutdown(context.Background()))
	})
	clock := timeutil.NewFakeClock()
	wait := workerSignals(t)
	f := newBrokerFixture(t, clock, testOpts(clock))
	handshake(t, f.client)
	host := retirementHost{wait: wait, late: make(chan struct{}), entered: make(chan struct{}),
		canceled: make(chan struct{}), release: make(chan struct{})}
	release := sync.OnceFunc(func() { close(host.release) })
	defer release()
	stop, err := f.client.ServeCredentials(t.Context(), host)
	require.NoError(t, err)
	t.Cleanup(stop)
	ref := []byte(canary)
	refs := []SourceRef{{Slot: "registry", Ref: ref}}
	publish, err := f.client.scopes.stageSources("profile", 1, refs, f.manager.inventory.GetSlots())
	require.NoError(t, err)
	publish(true)
	callback := f.manager.callbackClient()
	require.NotNil(t, callback)
	raw := pb.NewCredentialHostClient(callback.conn)
	req := &pb.SourceRequest{Version: contract.CredentialWire, SourceRef: ref}
	control, err := raw.Get(t.Context(), req, grpc.PerRPCCredentials(callback.auth))
	require.NoError(t, err)
	require.NotEmpty(t, control.GetMaterial().GetFields())
	wipeProtectedMessage(control)
	require.Equal(t, retiredGetEnd{class: int64(codes.OK)}, awaitValue(t, ended, "live server Get completed"))
	close(host.late)
	watch, err := raw.Watch(t.Context(), req, grpc.PerRPCCredentials(callback.auth))
	require.NoError(t, err)
	first, err := recvBoundWatch(t, watch, "initial Watch snapshot")
	require.NoError(t, err)
	require.Equal(t, uint64(1), first.GetRevision())
	type outcome struct {
		lease *pb.LeaseReply
		err   error
	}
	result := make(chan outcome, 1)
	go func() {
		lease, callErr := raw.Get(t.Context(), req, grpc.PerRPCCredentials(callback.auth))
		result <- outcome{lease, callErr}
	}()
	awaitSignal(t, host.entered, "active Get entered host")
	_, err = f.client.Negotiate(t.Context(), []protocol.Feature{"credential.unknown.v1"})
	require.Equal(t, codes.InvalidArgument, status.Code(err))
	awaitSignal(t, host.canceled, "refusal reached host Get")
	handshake(t, f.client)
	release()
	require.Equal(t, retiredGetEnd{class: int64(codes.Unauthenticated)},
		awaitValue(t, ended, "SDK server withheld the completed late Get"))
	late := awaitValue(t, result, "retired Get result")
	require.Error(t, late.err)
	require.Nil(t, late.lease)
	next, err := recvBoundWatch(t, watch, "terminal Watch after refusal")
	require.Error(t, err)
	require.Nil(t, next)
	requireBindRefusal(t, f.client, host, codes.FailedPrecondition)
	require.Equal(t, codes.Unauthenticated, status.Code(f.client.Validate(t.Context(), fixtureType, testMaterial())))
	waitCallbackClosed(t, callback)
	require.Nil(t, f.manager.callbackClient())
}
