package credential //nolint:testpackage // Observe authority on the real bound callbacks, not just an error class.

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	"github.com/omniviewdev/plugin-sdk/pkg/utils/timeutil"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/credential"
)

// Observe only the matching endpoint. In particular, synchronous application
// observers may reenter other RPCs: never serialize unrelated span endings.
type terminalBarrier struct {
	kind   trace.SpanKind
	method string
	run    func()
}

func (terminalBarrier) OnStart(context.Context, sdktrace.ReadWriteSpan) {}
func (b terminalBarrier) OnEnd(span sdktrace.ReadOnlySpan) {
	if span.SpanKind() == b.kind && span.InstrumentationScope().Name == credentialScope &&
		span.Name() == strings.TrimPrefix(b.method, "/") {
		b.run()
	}
}
func (terminalBarrier) Shutdown(context.Context) error   { return nil }
func (terminalBarrier) ForceFlush(context.Context) error { return nil }

func onCredentialSpanEnd(t *testing.T, kind trace.SpanKind, method string, run func()) {
	t.Helper()
	prev := otel.GetTracerProvider()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(terminalBarrier{kind, method, run}))
	otel.SetTracerProvider(tp)
	t.Cleanup(func() {
		otel.SetTracerProvider(prev)
		require.NoError(t, tp.Shutdown(context.Background()))
	})
}

func holdCredentialReceipt(t *testing.T, method string) (<-chan struct{}, func()) {
	t.Helper()
	entered, release := make(chan struct{}), make(chan struct{})
	wait := workerSignals(t)
	onCredentialSpanEnd(t, trace.SpanKindClient, method, func() {
		close(entered)
		_ = wait(release, "release terminal credential observer") // workerSignals reports to test cleanup
	})
	resume := sync.OnceFunc(func() { close(release) })
	t.Cleanup(resume)
	return entered, resume
}

func TestIssuerCompletionRevokesCallbacksBeforeTelemetry(t *testing.T) {
	for _, method := range []string{pb.CredentialPlugin_Issue_FullMethodName, pb.CredentialPlugin_Renew_FullMethodName} {
		for _, outcome := range []string{"issued", "pending", "failure", "canceled-before-receipt", "expired-at-delivery"} {
			t.Run(method[strings.LastIndexByte(method, '/')+1:]+"/"+outcome, func(t *testing.T) {
				checkIssuerCompletion(t, method, outcome)
			})
		}
	}
}

func checkIssuerCompletion(t *testing.T, method, outcome string) {
	t.Helper()
	clock := timeutil.NewFakeClock()
	wait := workerSignals(t)
	entered := make(chan struct{})
	var callbacks atomic.Int32
	host := &callbackTestHost{
		get: func(context.Context, []byte) (Lease, error) { callbacks.Add(1); return issuerParentLease(1), nil },
		prompt: func(context.Context, string, Prompt) (PromptDisposition, error) {
			callbacks.Add(1)
			return PromptPresented, nil
		},
	}
	original := testMaterial()
	provider := func(ctx context.Context) (IssueResult, error) {
		close(entered)
		switch outcome {
		case "canceled-before-receipt":
			if err := wait(ctx.Done(), "native issuer observed caller cancellation"); err != nil {
				return nil, err
			}
			return nil, ctx.Err()
		case "pending":
			return Pending{Handle: original["token"], RetryAfter: time.Second}, nil
		case "failure":
			return nil, &FailureError{Kind: ErrCredentialRequired, Slot: "cloud"}
		default:
			r := Issued(original, Until(clock.Now().Add(time.Minute)))
			r.IssuerPrivateState = original["token"]
			return r, nil
		}
	}
	opts := testOpts(clock)
	opts.Issuers[0].Requires = []Slot{{Name: "cloud", Accepts: []string{TypeBearer}}}
	opts.Issuers[0].Interaction = []PromptKind{KindApprovalPending}
	opts.Issuers[0].Issue = func(ctx context.Context, _ IssueRequest) (IssueResult, error) { return provider(ctx) }
	opts.Issuers[0].Renew = func(ctx context.Context, _ LeaseOperation) (IssueResult, error) { return provider(ctx) }
	f := bindIssuerCallbacks(t, clock, opts, host, true)
	ref := SourceRef{Slot: "cloud", Ref: []byte("scoped-input")}
	raw := pb.NewCredentialHostClient(f.manager.callbackClient().conn)
	held, release := holdCredentialReceipt(t, method)
	defer release()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	type result struct {
		value IssueResult
		err   error
	}
	ended := make(chan result, 1)
	go func() {
		var v IssueResult
		var err error
		if method == pb.CredentialPlugin_Issue_FullMethodName {
			r := testIssue()
			r.Inputs, r.Silent = []SourceRef{ref}, false
			v, err = f.client.Issue(ctx, r)
		} else {
			r := testOperation()
			r.Inputs, r.Silent = []SourceRef{ref}, false
			v, err = f.client.Renew(ctx, r)
		}
		ended <- result{v, err}
	}()
	awaitSignal(t, entered, "native issuer entered")
	if outcome == "canceled-before-receipt" {
		require.NotNil(t, f.client.scopes.lookup(ref.Ref, false))
		require.NotNil(t, f.client.scopes.forPrompt("attempt", KindApprovalPending))
		cancel()
		require.Nil(t, f.client.scopes.lookup(ref.Ref, false), "revoked even before the RPC returns")
		require.Nil(t, f.client.scopes.forPrompt("attempt", KindApprovalPending))
	}
	awaitSignal(t, held, "issuer transport finished and observer still blocked")
	// Even a foreign plugin bypassing its own client cannot start fresh work.
	call, stop := context.WithTimeout(t.Context(), testWatchdog)
	defer stop()
	lease, err := raw.Get(call, &pb.SourceRequest{Version: contract.CredentialWire, SourceRef: ref.Ref})
	require.Nil(t, lease)
	require.Equal(t, codes.PermissionDenied, status.Code(err))
	prompt, err := raw.Prompt(call, promptFrame("attempt", ApprovalPendingPrompt{}))
	require.Nil(t, prompt)
	require.Equal(t, codes.PermissionDenied, status.Code(err))
	require.Zero(t, callbacks.Load())
	if outcome == "expired-at-delivery" {
		clock.Advance(time.Minute)
	}
	cancel() // A completed, unexpired success or failure wins late caller cancellation.
	release()
	got := awaitValue(t, ended, "original caller receives exactly one outcome")
	switch outcome {
	case "issued":
		require.NoError(t, got.err)
		r, ok := got.value.(IssuedLease)
		require.True(t, ok)
		require.Equal(t, []byte(canary), r.Material["token"])
		require.Equal(t, []byte(canary), r.IssuerPrivateState)
		r.Material.Wipe()
		clear(r.IssuerPrivateState)
	case "pending":
		require.NoError(t, got.err)
		r, ok := got.value.(Pending)
		require.True(t, ok)
		require.Equal(t, []byte(canary), r.Handle)
		clear(r.Handle)
	case "failure":
		require.Nil(t, got.value)
		wantFailure{code: codes.Unauthenticated, kind: ErrCredentialRequired, slot: "cloud"}.host(t, got.err)
	case "expired-at-delivery":
		require.Nil(t, got.value)
		require.ErrorIs(t, got.err, ErrLeaseExpired)
	default:
		require.Nil(t, got.value)
		wantFailure{code: codes.Canceled}.host(t, got.err)
	}
	require.Equal(t, []byte(canary), original["token"], "caller may not erase issuer storage")
}

func TestSlowIssuerObserverCannotMoveReceiptTTLBound(t *testing.T) {
	pluginClock, hostClock := timeutil.NewFakeClock(), timeutil.NewFakeClock()
	pluginClock.Advance(time.Minute)
	f := newBrokerFixture(t, pluginClock, testOpts(pluginClock))
	handshake(t, f.client)
	f.client.clock = hostClock
	stop, err := f.client.ServeCredentials(t.Context(), rejectCallbacks{})
	require.NoError(t, err)
	defer stop()
	onCredentialSpanEnd(t, trace.SpanKindClient, pb.CredentialPlugin_Issue_FullMethodName, func() {
		hostClock.Advance(time.Minute)
	})
	r := testIssue()
	r.MaxTTL = time.Minute
	// At receipt, the peer's expiry is two minutes ahead. A synchronous
	// observer takes one minute: measuring the TTL only after it would admit
	// this overlong lease, even though expiry itself remains in the future.
	v, err := f.client.Issue(t.Context(), r)
	require.Nil(t, v)
	wantFailure{code: codes.DataLoss}.host(t, err)
}

func TestCallerCancellationRevokesPinsIndependentlyOfTransportReturn(t *testing.T) {
	clock := timeutil.NewFakeClock()
	opts := testOpts(clock)
	opts.Issuers[0].Requires = []Slot{{Name: "cloud", Accepts: []string{TypeBearer}}}
	opts.Issuers[0].Interaction = []PromptKind{KindApprovalPending}
	host := &callbackTestHost{
		get:    func(context.Context, []byte) (Lease, error) { return issuerParentLease(1), nil },
		prompt: func(context.Context, string, Prompt) (PromptDisposition, error) { return PromptPresented, nil },
	}
	f := bindIssuerCallbacks(t, clock, opts, host, true)
	entered, release := make(chan struct{}), make(chan struct{})
	resume := sync.OnceFunc(func() { close(release) })
	defer resume()
	wait := workerSignals(t)
	f.client.rpc = issuerRPCProbe{f.client.rpc, func(issuerCallFrame) error {
		close(entered)
		return wait(release, "complete the primary call after synchronous revocation")
	}}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	r := testIssue()
	r.Silent, r.Inputs = false, []SourceRef{{Slot: "cloud", Ref: []byte("live-input")}}
	result := make(chan error, 1)
	go func() {
		_, err := f.client.Issue(ctx, r)
		result <- err
	}()
	awaitSignal(t, entered, "attempt published but primary not allowed to finish")
	raw := pb.NewCredentialHostClient(f.manager.callbackClient().conn)
	bounded, done := context.WithTimeout(t.Context(), testWatchdog)
	defer done()
	req := &pb.SourceRequest{Version: contract.CredentialWire, SourceRef: r.Inputs[0].Ref}
	prompt := promptFrame(r.OperationID, ApprovalPendingPrompt{})
	live, err := raw.Get(bounded, req)
	require.NoError(t, err)
	wipeProtectedMessage(live)
	_, err = raw.Prompt(bounded, prompt)
	require.NoError(t, err)
	cancel()
	lease, err := raw.Get(bounded, req)
	require.Nil(t, lease)
	require.Equal(t, codes.PermissionDenied, status.Code(err))
	presented, err := raw.Prompt(bounded, prompt)
	require.Nil(t, presented)
	require.Equal(t, codes.PermissionDenied, status.Code(err))
	resume()
	wantFailure{code: codes.Canceled}.host(t, awaitValue(t, result, "canceled primary result"))
}

func TestIssuerReceiptTimePrecedesContendedScopeCleanup(t *testing.T) {
	for _, method := range []string{"issue", "renew"} {
		for _, tc := range []struct {
			name string
			skew time.Duration
		}{{"healthy", 0}, {"overlong-at-receipt", 5 * time.Second}} {
			t.Run(method+"/"+tc.name, func(t *testing.T) { checkContendedIssuerReceipt(t, method, tc.skew) })
		}
	}
}

func checkContendedIssuerReceipt(t *testing.T, method string, skew time.Duration) {
	t.Helper()
	pluginClock, hostClock := timeutil.NewFakeClock(), timeutil.NewFakeClock()
	arrival := hostClock.Now()
	pluginClock.Advance(skew)
	entered, resume := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(resume) })
	defer release()
	wait := workerSignals(t)
	native := func() (IssueResult, error) {
		close(entered)
		if err := wait(resume, "return native lease to contended host"); err != nil {
			return nil, err
		}
		return Issued(testMaterial(), Until(pluginClock.Now().Add(time.Minute))), nil
	}
	opts := testOpts(pluginClock)
	opts.Issuers[0].Requires = []Slot{{Name: "cloud", Accepts: []string{TypeBearer}}}
	opts.Issuers[0].Issue = func(context.Context, IssueRequest) (IssueResult, error) { return native() }
	opts.Issuers[0].Renew = func(context.Context, LeaseOperation) (IssueResult, error) { return native() }
	f := bindIssuerCallbacks(t, pluginClock, opts, rejectCallbacks{}, false)
	type sample struct {
		at      time.Time
		revoked bool
	}
	sampled := make(chan sample, 1)
	var pin atomic.Pointer[scopedRef]
	var first atomic.Bool
	f.client.clock = issuerReceiptClock{hostClock, func(at time.Time) {
		if first.CompareAndSwap(false, true) {
			p := pin.Load()
			sampled <- sample{at, p != nil && !scopeActive(p.life)}
		}
	}}
	ctx, cancel := context.WithTimeout(t.Context(), testWatchdog)
	defer cancel()
	refs := []SourceRef{{Slot: "cloud", Ref: []byte("receipt-input")}}
	done := make(chan error, 1)
	var result IssueResult
	go func() {
		var err error
		if method == "issue" {
			r := testIssue()
			r.Inputs, r.MaxTTL = refs, time.Minute
			result, err = f.client.Issue(ctx, r)
		} else {
			r := testOperation()
			r.Inputs, r.MaxTTL = refs, time.Minute
			result, err = f.client.Renew(ctx, r)
		}
		done <- err
	}()
	awaitSignal(t, entered, "native issuer holding a valid finite reply")
	p := f.client.scopes.lookup(refs[0].Ref, false)
	require.NotNil(t, p)
	pin.Store(p)
	f.client.scopes.mu.Lock()
	unlock := sync.OnceFunc(f.client.scopes.mu.Unlock)
	defer unlock()
	op := f.client.scopes.operations["attempt"]
	require.NotNil(t, op)
	require.Same(t, op.life, p.life)
	require.True(t, scopeActive(op.life))
	release()
	got := awaitValue(t, sampled, "receipt while cleanup cannot acquire the index")
	require.Equal(t, sample{arrival, true}, got)
	// Both replies now appear within a newly sampled one-minute window.
	// Only the one that met the original bound may be published.
	hostClock.Advance(10 * time.Second)
	unlock()
	err := awaitValue(t, done, "issuer receipt after delayed scope cleanup")
	if skew == 0 {
		require.NoError(t, err)
		lease, ok := result.(IssuedLease)
		require.True(t, ok)
		require.Equal(t, testMaterial(), lease.Material)
		require.Equal(t, Until(arrival.Add(time.Minute)), lease.Expiry)
		lease.Material.Wipe()
	} else {
		require.Nil(t, result)
		wantFailure{code: codes.DataLoss}.host(t, err)
	}
	require.Nil(t, f.client.scopes.lookup(refs[0].Ref, false))
}
