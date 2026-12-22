package credential //nolint:testpackage // Observe native callbacks separately from their final wire replies.

import (
	"context"
	"io"
	"path"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	"github.com/omniviewdev/plugin-sdk/pkg/utils/timeutil"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/credential"
)

// Only Context is replaced. RecvMsg, SendMsg and the final status still use
// the real, mutually authenticated broker transport.
type hostDispatchStream struct {
	grpc.ServerStream
	call context.Context
}

func (s hostDispatchStream) Context() context.Context { return s.call }

type hostDispatchMiddleware func(context.Context, string) (context.Context, func(error))

func (m hostDispatchMiddleware) unary(ctx context.Context, in any, info *grpc.UnaryServerInfo,
	next grpc.UnaryHandler,
) (any, error) {
	call, after := m(ctx, info.FullMethod)
	out, err := next(call, in)
	if after != nil {
		after(err)
	}
	return out, err
}

func (m hostDispatchMiddleware) stream(srv any, raw grpc.ServerStream, info *grpc.StreamServerInfo,
	next grpc.StreamHandler,
) error {
	call, after := m(raw.Context(), info.FullMethod)
	err := next(srv, hostDispatchStream{ServerStream: raw, call: call})
	if after != nil {
		after(err)
	}
	return err
}

func detachedHostCall(original context.Context, method string) context.Context {
	if method == pb.CredentialHost_Watch_FullMethodName {
		return context.WithoutCancel(original) // Preserve the transport handle, not its deadline or Done.
	}
	return context.Background()
}

func hostDispatchCallbacks(enter func(context.Context, string) error) *callbackTestHost {
	return &callbackTestHost{
		get: func(ctx context.Context, _ []byte) (Lease, error) {
			return Lease{}, enter(ctx, pb.CredentialHost_Get_FullMethodName)
		},
		invalidate: func(ctx context.Context, _, _ []byte, _ uint64, _ RejectionReason) error {
			return enter(ctx, pb.CredentialHost_Invalidate_FullMethodName)
		},
		prompt: func(ctx context.Context, _ string, _ Prompt) (PromptDisposition, error) {
			return "", enter(ctx, pb.CredentialHost_Prompt_FullMethodName)
		},
		watch: func(ctx context.Context, _ []byte) (Replacement, ReplacementStream, error) {
			return Replacement{}, nil, enter(ctx, pb.CredentialHost_Watch_FullMethodName)
		},
	}
}

func hostDispatchFixture(t *testing.T, host HostService, m hostDispatchMiddleware,
) (*brokerFixture, []serverRefusalCase, func()) {
	t.Helper()
	f, _ := serverCallbackFixture(t, timeutil.NewFakeClock(), host, m.unary, grpc.StreamInterceptor(m.stream))
	src := serverSourceRequest()
	end, err := f.client.scopes.beginOperation(t.Context(), "attempt",
		&pb.Issuer{InteractionKinds: []string{string(KindApprovalPending)}}, nil, false)
	require.NoError(t, err)
	t.Cleanup(end)
	return f, []serverRefusalCase{
		{method: pb.CredentialHost_Get_FullMethodName, request: src},
		{method: pb.CredentialHost_Invalidate_FullMethodName, request: &pb.Rejection{Version: contract.CredentialWire,
			SourceRef: src.GetSourceRef(), LeaseHandle: []byte("lease"), Revision: 1, Reason: string(TargetRejected)}},
		{method: pb.CredentialHost_Prompt_FullMethodName, request: promptFrame("attempt", ApprovalPendingPrompt{})},
		{method: pb.CredentialHost_Watch_FullMethodName, request: src},
	}, end
}

// The replacement's real Done is closed. Hold the first Err read, made by
// context propagation, before it can cancel the joined child. A native entry
// fence must inspect the middleware lifetime independently of that goroutine.
type parkedHostCancellation struct {
	context.Context
	first   atomic.Bool
	entered chan struct{}
	release <-chan struct{}
	wait    workerWait
}

func (c *parkedHostCancellation) Err() error {
	err := c.Context.Err()
	if err != nil && c.first.CompareAndSwap(false, true) {
		close(c.entered)
		_ = c.wait(c.release, "allow cancellation to propagate to the joined callback")
	}
	return err
}

func TestHostNativeDispatchRechecksAfterScopeWait(t *testing.T) {
	for _, event := range []string{"rpc-cancel", "shorter-cancel", "retire"} {
		t.Run(event, func(t *testing.T) { checkHostDispatchAfterScopeWait(t, event) })
	}
}

func checkHostDispatchAfterScopeWait(t *testing.T, event string) {
	t.Helper()
	var armed atomic.Bool
	type admission struct {
		original    context.Context
		shorten     context.CancelFunc
		propagating <-chan struct{}
	}
	entered, resume := make(chan admission, 4), make(chan struct{})
	release := sync.OnceFunc(func() { close(resume) })
	defer release()
	propagate := make(chan struct{})
	defer close(propagate)
	wait := workerSignals(t)
	server := make(chan error, 4)
	middleware := func(ctx context.Context, method string) (context.Context, func(error)) {
		call := detachedHostCall(ctx, method)
		if !armed.Load() {
			return call, nil
		}
		call, shorten := context.WithCancel(call)
		a := admission{original: ctx, shorten: shorten}
		if event == "shorter-cancel" {
			c := &parkedHostCancellation{Context: call, entered: make(chan struct{}), release: propagate, wait: wait}
			call, a.propagating = c, c.entered
		}
		entered <- a
		_ = wait(resume, "dispatch a replacement context to the scoped callback")
		return call, func(err error) { shorten(); server <- err }
	}
	var calls atomic.Int32
	host := hostDispatchCallbacks(func(context.Context, string) error {
		calls.Add(1)
		return classError(codes.Aborted) // Only a live native callback produces this result.
	})
	f, cases, _ := hostDispatchFixture(t, host, middleware)
	conn := f.manager.callbackClient().conn
	g := f.client.currentBind()
	for _, c := range cases {
		c.raw(t.Context(), conn).check(t, codes.Aborted)
	}
	require.Equal(t, int32(len(cases)), calls.Load())
	armed.Store(true)
	call, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan refusalWireResult, len(cases))
	for _, c := range cases {
		go func() { done <- c.raw(call, conn) }()
	}
	var admissions []admission
	for range cases {
		admissions = append(admissions, awaitValue(t, entered, "callback entered real middleware"))
	}
	f.client.scopes.mu.Lock()
	unlock := sync.OnceFunc(f.client.scopes.mu.Unlock)
	defer unlock()
	release()
	awaitHostScopeLookup(t, cases)
	code := codes.Canceled
	switch event {
	case "rpc-cancel":
		cancel()
		for _, a := range admissions {
			awaitSignal(t, a.original.Done(), "original callback RPC canceled on the server")
		}
	case "shorter-cancel":
		for _, a := range admissions {
			a.shorten()
			require.NoError(t, a.original.Err())
			awaitSignal(t, a.propagating, "joined child has not yet received middleware cancellation")
		}
	case "retire":
		// Hold the still-live bind past the index wait. A reply-only
		// fence reaches this same mutex, but only after host side effects.
		g.mu.Lock()
		unlockBind := sync.OnceFunc(g.mu.Unlock)
		defer unlockBind()
		unlock()
		for _, c := range cases {
			awaitDeliveryMutex(t, "credential.(*bindGeneration).result(",
				"_CredentialHost_"+path.Base(c.method)+"_Handler(")
		}
		require.Equal(t, int32(len(cases)), calls.Load())
		g.cancel() // Retire the real generation under its lock; leave the wire open.
		unlockBind()
		code = codes.Unauthenticated
	}
	unlock()
	for range cases {
		wantFailure{code: code}.wire(t, awaitValue(t, server, "callback dispatch result"), nil)
		r := awaitValue(t, done, "raw callback terminal status")
		checkDispatchedWireResult(t, event, code, r)
	}
	require.Equal(t, int32(len(cases)), calls.Load(), "a final refusal cannot undo a native side effect")
}

func awaitHostScopeLookup(t *testing.T, cases []serverRefusalCase) {
	t.Helper()
	for _, c := range cases {
		lookup := "lookup"
		if c.method == pb.CredentialHost_Prompt_FullMethodName {
			lookup = "forPrompt"
		}
		awaitDeliveryMutex(t, "credential.(*callbackScopes)."+lookup+"(",
			"_CredentialHost_"+path.Base(c.method)+"_Handler(")
	}
}

func checkDispatchedWireResult(t *testing.T, event string, code codes.Code, r refusalWireResult) {
	t.Helper()
	if event == "rpc-cancel" {
		require.False(t, r.frame)
		require.Equal(t, code, status.Code(r.err)) // The client may leave before the handler returns.
	} else {
		r.check(t, code)
	}
}

func TestHostEnteredCallbacksKeepJoinedLifetimes(t *testing.T) {
	for _, event := range []string{"rpc-cancel", "shorter-cancel", "withdraw", "retire"} {
		t.Run(event, func(t *testing.T) { checkHostRunningDispatch(t, event) })
	}
}

func checkHostRunningDispatch(t *testing.T, event string) {
	t.Helper()
	type admission struct {
		method   string
		original context.Context
		deadline time.Time
		shorten  context.CancelFunc
	}
	type nativeCall struct {
		method string
		ctx    context.Context
	}
	admitted, entered := make(chan admission, 4), make(chan nativeCall, 4)
	server := make(chan error, 4)
	middleware := func(ctx context.Context, method string) (context.Context, func(error)) {
		call := detachedHostCall(ctx, method)
		deadline, _ := ctx.Deadline()
		var shorten context.CancelFunc
		if event == "shorter-cancel" {
			deadline = deadline.Add(-time.Millisecond)
			call, shorten = context.WithDeadline(call, deadline)
		}
		admitted <- admission{method, ctx, deadline, shorten}
		return call, func(err error) {
			if shorten != nil {
				shorten()
			}
			server <- err
		}
	}
	resume := make(chan struct{})
	release := sync.OnceFunc(func() { close(resume) })
	defer release()
	wait := workerSignals(t)
	host := hostDispatchCallbacks(func(ctx context.Context, method string) error {
		entered <- nativeCall{method, ctx}
		if err := wait(resume, "release native host callback"); err != nil {
			return err
		}
		return ctx.Err()
	})
	f, cases, end := hostDispatchFixture(t, host, middleware)
	conn := f.manager.callbackClient().conn
	call, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan refusalWireResult, len(cases))
	for _, c := range cases {
		go func() { done <- c.raw(call, conn) }()
	}
	admissions := make(map[string]admission, len(cases))
	for range cases {
		a := awaitValue(t, admitted, "callback admitted to middleware")
		admissions[a.method] = a
	}
	var running []nativeCall
	for range cases {
		n := awaitValue(t, entered, "native callback entered with the replacement")
		deadline, limited := n.ctx.Deadline()
		require.True(t, limited, n.method)
		require.Equal(t, admissions[n.method].deadline, deadline, n.method)
		require.NoError(t, n.ctx.Err(), n.method)
		running = append(running, n)
	}
	code := codes.Canceled
	switch event {
	case "rpc-cancel":
		cancel()
	case "shorter-cancel":
		for _, a := range admissions {
			a.shorten()
			require.NoError(t, a.original.Err(), a.method)
		}
	case "withdraw":
		require.NoError(t, f.client.AttachSources(t.Context(), sourceConnection, 2, nil))
		end()
		code = codes.PermissionDenied
	case "retire":
		f.client.currentBind().retire()
		code = codes.Unauthenticated
	}
	for _, n := range running {
		awaitSignal(t, n.ctx.Done(), "running "+n.method+" canceled before native return")
		require.ErrorIs(t, n.ctx.Err(), context.Canceled)
	}
	release()
	for range cases {
		wantFailure{code: code}.wire(t, awaitValue(t, server, "server completed the running callback"), nil)
		r := awaitValue(t, done, "entered callback wire result")
		checkDispatchedWireResult(t, event, code, r)
	}
}

func TestHostWatchRequiresOriginalTransportLifetime(t *testing.T) {
	var loseHandle atomic.Bool
	middleware := hostDispatchMiddleware(func(ctx context.Context, _ string) (context.Context, func(error)) {
		if !loseHandle.Load() {
			// Even with the wrapper's peer shadowed, the actual transport has its proof.
			return peer.NewContext(context.WithoutCancel(ctx), &peer.Peer{}), nil
		}
		// A genuinely authenticated peer on an unrelated cancellable context
		// does not attest the lifetime of this Watch. No metadata can restore it.
		p, _ := peer.FromContext(ctx)
		unrelated, cancel := context.WithCancel(context.Background())
		return peer.NewContext(unrelated, p), func(error) { cancel() }
	})
	var calls atomic.Int32
	host := &callbackTestHost{watch: func(context.Context, []byte) (Replacement, ReplacementStream, error) {
		calls.Add(1)
		var sent bool
		return Replacement{Revision: 7, Status: StatusActive}, callbackTestUpdates{
			recv: func() (Replacement, error) {
				if sent {
					return Replacement{}, io.EOF
				}
				sent = true
				return Replacement{Revision: 8, Status: StatusRefreshing}, nil
			},
			close: func() error { return nil },
		}, nil
	}}
	streamOption := grpc.StreamInterceptor(middleware.stream)
	f, raw := serverCallbackFixture(t, timeutil.NewFakeClock(), host, middleware.unary, streamOption)
	conn := f.manager.callbackClient().conn
	src := serverSourceRequest()
	watch := serverRefusalCase{method: pb.CredentialHost_Watch_FullMethodName, request: src}
	ctx, cancel := context.WithTimeout(t.Context(), testWatchdog)
	defer cancel()
	w, err := raw.Watch(ctx, src)
	require.NoError(t, err)
	for _, revision := range []uint64{7, 8} {
		item, receiveErr := w.Recv()
		require.NoError(t, receiveErr)
		require.Equal(t, revision, item.GetRevision())
	}
	_, err = w.Recv()
	require.ErrorIs(t, err, io.EOF)
	unknown := serverRefusalCase{method: watch.method,
		request: &pb.SourceRequest{Version: contract.CredentialWire, SourceRef: []byte("absent")}}
	unknown.raw(t.Context(), conn).check(t, codes.PermissionDenied) // No installation was established.
	obs := installRPCRecorder(t)
	loseHandle.Store(true)
	watch.raw(t.Context(), conn).check(t, codes.Unauthenticated)
	require.Equal(t, int32(1), calls.Load())
	var seen int
	for _, span := range obs.spans.GetSpans() {
		if span.Name == strings.TrimPrefix(watch.method, "/") && span.InstrumentationScope.Name == credentialScope {
			seen++
			require.Equal(t, trace.SpanKindServer, span.SpanKind)
			require.Equal(t, []attribute.KeyValue{attribute.Int(codeAttribute, int(codes.Unauthenticated))}, span.Attributes)
			require.Empty(t, span.Status.Description)
			require.Empty(t, span.Events)
		}
	}
	require.Equal(t, 1, seen, "losing the transport handle must still finish one class-only credential span")
}
