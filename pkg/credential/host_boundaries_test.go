package credential //nolint:testpackage // Delay real wire calls on either side of the private dispatch boundary.

import (
	"context"
	"io"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/tap"

	"github.com/omniviewdev/plugin-sdk/pkg/credential/protocol"
	"github.com/omniviewdev/plugin-sdk/pkg/utils/timeutil"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/credential"
)

func TestCallbackRetirementBeforeNativeDispatch(t *testing.T) {
	for _, method := range []string{"Get", "Invalidate", "Prompt"} {
		t.Run(method, func(t *testing.T) {
			clock := timeutil.NewFakeClock()
			g := testCallbackGeneration(t)
			var scope callbackScopes
			src, _ := callbackTestSource(t, &scope)
			end, err := scope.beginOperation(t.Context(), "attempt",
				&pb.Issuer{InteractionKinds: []string{string(KindApprovalPending)}}, nil, false)
			require.NoError(t, err)
			defer end()
			m, err := NewManager(fixtureOwner, testOpts(clock))
			require.NoError(t, err)
			transport := testTLS(t, clock)
			server := grpc.NewServer(grpc.Creds(transport), grpc.UnaryInterceptor(func(
				_ context.Context, in any, _ *grpc.UnaryServerInfo, next grpc.UnaryHandler,
			) (any, error) {
				g.retire() // The source scope is live; the replacement context is deliberately not canceled.
				return next(context.Background(), in)
			}))
			h := telemetryHost{contexts: make(chan context.Context, 1)}
			registerHostServer(server, h, func(context.Context) bool { return true }, &scope, m, clock, g)
			raw := pb.NewCredentialHostClient(connectFixture(t, server, transport, nil))
			ctx, stop := context.WithTimeout(t.Context(), testWatchdog)
			defer stop()
			var trailer metadata.MD
			switch method {
			case "Get":
				_, err = raw.Get(ctx, src, grpc.Trailer(&trailer))
			case "Invalidate":
				_, err = raw.Invalidate(ctx, &pb.Rejection{Version: protocol.Version, SourceRef: src.GetSourceRef(),
					LeaseHandle: []byte("handle"), Revision: 1, Reason: string(TargetRejected)}, grpc.Trailer(&trailer))
			case "Prompt":
				_, err = raw.Prompt(ctx, promptFrame("attempt", ApprovalPendingPrompt{}), grpc.Trailer(&trailer))
			}
			wantFailure{code: codes.Unauthenticated}.wire(t, err, trailer)
			require.Empty(t, h.contexts, "a final reply veto cannot undo a native side effect")
		})
	}
}

func TestDelayedPromptCannotReachResumedAttempt(t *testing.T) {
	var scopes callbackScopes
	issuer := &pb.Issuer{InteractionKinds: []string{string(KindApprovalPending)}}
	end, err := scopes.beginOperation(t.Context(), "first-attempt", issuer, nil, false)
	require.NoError(t, err)
	defer end()
	wait := workerSignals(t)
	arrived, release := make(chan struct{}), make(chan struct{})
	resume := sync.OnceFunc(func() { close(release) })
	defer resume()
	var first atomic.Bool
	gate := grpc.InTapHandle(func(ctx context.Context, _ *tap.Info) (context.Context, error) {
		if first.CompareAndSwap(false, true) {
			close(arrived)
			return ctx, wait(release, "release old Prompt before host pins its attempt")
		}
		return ctx, nil
	})
	presented := make(chan string, 1)
	host := &callbackTestHost{prompt: func(_ context.Context, id string, _ Prompt) (PromptDisposition, error) {
		presented <- id
		return PromptPresented, nil
	}}
	raw := callbackTestRPC(t, host, &scopes, gate)
	ctx, cancel := context.WithTimeout(t.Context(), testWatchdog)
	defer cancel()
	type terminal struct {
		reply   *pb.PromptReply
		err     error
		trailer metadata.MD
	}
	out := make(chan terminal, 1)
	go func() {
		var v terminal
		v.reply, v.err = raw.Prompt(ctx, promptFrame("first-attempt", ApprovalPendingPrompt{}), grpc.Trailer(&v.trailer))
		out <- v
	}()
	awaitSignal(t, arrived, "first attempt's prompt reached the transport")
	end()
	stop, err := scopes.beginOperation(ctx, "resumed-attempt", issuer, nil, false)
	require.NoError(t, err)
	defer stop()
	resume()
	v := awaitValue(t, out, "delayed Prompt refused with new attempt live")
	require.Nil(t, v.reply)
	wantFailure{code: codes.PermissionDenied}.wire(t, v.err, v.trailer)
	require.Empty(t, presented)
	reply, err := raw.Prompt(ctx, promptFrame("resumed-attempt", ApprovalPendingPrompt{}))
	require.NoError(t, err)
	require.Equal(t, string(PromptPresented), reply.GetDisposition())
	require.Equal(t, "resumed-attempt", awaitValue(t, presented, "legitimate resumed prompt"))
}

func TestWithdrawalClosesNativeWatchDuringStalledSend(t *testing.T) {
	var scopes callbackScopes
	src, slots := callbackTestSource(t, &scopes)
	stalled, release, closed := make(chan struct{}), make(chan struct{}), make(chan struct{})
	reading, readerDone := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	var closes atomic.Int32
	host := &callbackTestHost{watch: func(context.Context, []byte) (Replacement, ReplacementStream, error) {
		return Replacement{Revision: 1, Status: StatusActive}, callbackTestUpdates{
			recv: func() (Replacement, error) {
				close(reading)
				<-closed
				close(readerDone)
				return Replacement{}, io.EOF
			}, close: func() error {
				if closes.Add(1) == 1 {
					close(closed)
				}
				return nil
			}}, nil
	}}
	raw := callbackTestRPC(t, host, &scopes, callbackSlowSend(1, stalled, release))
	ctx, cancel := context.WithTimeout(t.Context(), testWatchdog)
	defer cancel()
	stream, err := raw.Watch(ctx, src)
	require.NoError(t, err)
	awaitSignal(t, stalled, "snapshot stalled on transport")
	awaitSignal(t, reading, "native reader subscribed")
	setCallbackTestRefs(t, &scopes, 2, nil, slots)
	awaitSignal(t, closed, "native subscription closed without a transport read")
	unblock()
	// An already in-flight revision notification is material-free and may complete.
	_, err = stream.Recv()
	if err == nil {
		_, err = stream.Recv()
	}
	wantFailure{code: codes.PermissionDenied}.wire(t, err, stream.Trailer())
	awaitSignal(t, readerDone, "native reader exited")
	require.Equal(t, int32(1), closes.Load(), "handler cleanup must not repeat Close")
}
