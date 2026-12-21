package credential //nolint:testpackage // Independent primary and callback wire checks need the private broker fixture.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/tap"

	cw "github.com/omniviewdev/plugin-sdk/internal/credentialwire"
	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	"github.com/omniviewdev/plugin-sdk/pkg/utils/timeutil"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/credential"
)

// Inspect the exact instant before the generated RPC. No lock needed by a
// reentrant handler may still be held; fail immediately rather than timing a
// deadlock. The RPC itself and all callbacks still use real mTLS connections.
type issuerRPCProbe struct {
	pb.CredentialPluginClient
	before func(issuerCallFrame) error
}

func (p issuerRPCProbe) Issue(ctx context.Context, r *pb.IssueRequest,
	opts ...grpc.CallOption,
) (*pb.IssueResult, error) {
	if err := p.before(r); err != nil {
		return nil, err
	}
	return p.CredentialPluginClient.Issue(ctx, r, opts...)
}

func (p issuerRPCProbe) Renew(ctx context.Context, r *pb.LeaseOperation,
	opts ...grpc.CallOption,
) (*pb.IssueResult, error) {
	if err := p.before(r); err != nil {
		return nil, err
	}
	return p.CredentialPluginClient.Renew(ctx, r, opts...)
}

func requirePublishedIssuer(p *PluginClient) func(issuerCallFrame) error {
	return func(r issuerCallFrame) error {
		if !p.mu.TryLock() {
			return classError(codes.Aborted)
		}
		p.mu.Unlock()
		if !p.scopes.mu.TryLock() {
			return classError(codes.Aborted)
		}
		op := p.scopes.operations[r.GetOperationId()]
		p.scopes.mu.Unlock()
		if op == nil || op.silent != r.GetSilent() {
			return classError(codes.FailedPrecondition)
		}
		for _, ref := range r.GetInputs() {
			if pin := p.scopes.forSource(ref.GetSourceRef()); len(pin) != 1 || pin[0].GetName() != ref.GetSlot() {
				return classError(codes.FailedPrecondition)
			}
		}
		return nil
	}
}

func TestIssuerAdmitsInputsAndProtectedAnswerBeforeUse(t *testing.T) {
	clock := timeutil.NewFakeClock()
	opts := testOpts(clock)
	var calls atomic.Int32
	accept := func(in []byte) (IssueResult, error) {
		calls.Add(1)
		if !bytes.Equal(in, []byte(canary)) {
			return nil, ErrInvalidMaterial
		}
		return Issued(testMaterial(), Static()), nil
	}
	issuer := &opts.Issuers[0]
	issuer.Requires = []Slot{{Name: "cloud", Accepts: []string{TypeBearer}},
		{Name: "second", Accepts: []string{TypeBasic}}}
	issuer.Interaction = []PromptKind{KindOpenURL}
	issuer.Issue = func(_ context.Context, r IssueRequest) (IssueResult, error) { return accept(r.ProtectedPromptAnswer) }
	issuer.Renew = func(_ context.Context, r LeaseOperation) (IssueResult, error) {
		return accept(r.ProtectedPromptAnswer)
	}
	poll := *issuer
	poll.ID, poll.Interaction = "poll", []PromptKind{KindApprovalPending, KindDeviceCode}
	opts.Issuers = append(opts.Issuers, poll)
	f := bindIssuerCallbacks(t, clock, opts, &callbackTestHost{}, true)
	ctx := t.Context()
	ticket, answer := []byte("ticket"), []byte(canary)
	good := SourceRef{Slot: "cloud", Ref: []byte("authorized")}
	original := f.client.rpc
	f.client.rpc = issuerRPCProbe{original, func(issuerCallFrame) error { return classError(codes.Aborted) }}
	for _, tc := range []struct {
		name, id, operation string
		refs                []SourceRef
		silent              bool
		handle, answer      []byte
	}{
		{"consumer-slot-not-an-input", fixtureIssuer, "one", []SourceRef{{Slot: "registry", Ref: good.Ref}}, false, nil, nil},
		{"duplicate-reference", fixtureIssuer, "one", []SourceRef{good, {Slot: "second", Ref: good.Ref}}, false, nil, nil},
		{"duplicate-input", fixtureIssuer, "one", []SourceRef{good, {Slot: "cloud", Ref: []byte("other")}}, false, nil, nil},
		{"empty-reference", fixtureIssuer, "one", []SourceRef{{Slot: "cloud"}}, false, nil, nil},
		{"empty-operation", fixtureIssuer, "", []SourceRef{good}, false, nil, nil},
		{"invalid-operation", fixtureIssuer, "control\n", []SourceRef{good}, false, nil, nil},
		{"answer-without-resume", fixtureIssuer, "one", nil, false, nil, answer},
		{"silent-answer", fixtureIssuer, "one", nil, true, ticket, answer},
		{"answer-to-polling-or-approval", "poll", "one", nil, false, ticket, answer},
		{"oversized-answer", fixtureIssuer, "one", nil, false, ticket, make([]byte, cw.MaxPromptAnswerBytes+1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := IssueRequest{IssuerID: tc.id, CandidateKey: "candidate", OperationID: tc.operation, Inputs: tc.refs,
				Silent: tc.silent, PendingHandle: tc.handle, ProtectedPromptAnswer: tc.answer}
			op := testOperation()
			op.IssuerID, op.OperationID, op.Inputs, op.Silent = tc.id, tc.operation, tc.refs, tc.silent
			op.PendingHandle, op.ProtectedPromptAnswer = tc.handle, tc.answer
			_, err := f.client.Issue(ctx, r)
			require.Equal(t, codes.InvalidArgument, status.Code(err)) // No scope or dispatch before validation.
			_, err = f.client.Renew(ctx, op)
			require.Equal(t, codes.InvalidArgument, status.Code(err))
			require.Nil(t, f.client.scopes.forPrompt(tc.operation, KindOpenURL))
			require.Nil(t, f.client.scopes.forSource(good.Ref))

			// Bypass host admission: the receiving plugin must independently
			// refuse the actual bytes before calling either native handler.
			issue := &pb.IssueRequest{Version: contract.CredentialWire, IssuerId: tc.id, CandidateKey: r.CandidateKey,
				OperationId: tc.operation, Inputs: sourceFrames(tc.refs), Silent: tc.silent,
				PendingHandle: tc.handle, ProtectedPromptAnswer: tc.answer}
			renew := toOperation(op)
			renew.Inputs, renew.ProtectedPromptAnswer = issue.GetInputs(), tc.answer
			_, err = f.wire.Issue(ctx, issue)
			require.Equal(t, codes.InvalidArgument, status.Code(err))
			_, err = f.wire.Renew(ctx, renew)
			require.Equal(t, codes.InvalidArgument, status.Code(err))
			require.Zero(t, calls.Load())
		})
	}
	f.client.rpc = original
	// A host-bound loopback response, like a form answer, may be delivered
	// only on an authorized interactive resume, never through PromptReply.
	r := IssueRequest{IssuerID: fixtureIssuer, CandidateKey: "candidate", OperationID: "resume",
		PendingHandle: ticket, ProtectedPromptAnswer: answer}
	_, err := f.client.Issue(ctx, r)
	require.NoError(t, err)
	op := testOperation()
	op.Silent, op.MaxTTL, op.PendingHandle, op.ProtectedPromptAnswer = false, 0, ticket, answer
	_, err = f.client.Renew(ctx, op)
	require.NoError(t, err)
	require.Equal(t, int32(2), calls.Load())
	for _, op := range []LeaseOperation{op, {
		IssuerID: fixtureIssuer, LeaseHandle: []byte("lease"), Revision: 1, OperationID: "observe", Inputs: []SourceRef{good},
	}} {
		wire := toOperation(op)
		wire.Inputs, wire.ProtectedPromptAnswer = sourceFrames(op.Inputs), op.ProtectedPromptAnswer
		_, err = f.client.Observe(ctx, op)
		require.Equal(t, codes.InvalidArgument, status.Code(err))
		_, err = f.client.Revoke(ctx, op)
		require.Equal(t, codes.InvalidArgument, status.Code(err))
		_, err = f.wire.Observe(ctx, wire)
		require.Equal(t, codes.InvalidArgument, status.Code(err))
		_, err = f.wire.Revoke(ctx, wire)
		require.Equal(t, codes.InvalidArgument, status.Code(err))
	}
}

func TestRootSilentIssuerKeepsOriginalModeWithoutCallbackClient(t *testing.T) {
	clock := timeutil.NewFakeClock()
	opts := testOpts(clock)
	opts.Issuers[0].Issue = func(ctx context.Context, r IssueRequest) (IssueResult, error) {
		r.Silent = false
		_, err := r.Prompt(ctx, ApprovalPendingPrompt{})
		return nil, err
	}
	opts.Issuers[0].Renew = func(ctx context.Context, r LeaseOperation) (IssueResult, error) {
		r.Silent = false
		_, err := r.Prompt(ctx, ApprovalPendingPrompt{})
		return nil, err
	}
	s := uncheckedPeer(t, clock, opts)
	_, err := s.Issue(t.Context(), &pb.IssueRequest{Version: contract.CredentialWire, IssuerId: fixtureIssuer,
		CandidateKey: "candidate", OperationId: "root", Silent: true})
	require.ErrorIs(t, err, ErrInteractionRequired)
	_, err = s.Renew(t.Context(), toOperation(testOperation()))
	require.ErrorIs(t, err, ErrInteractionRequired)
	_, err = testOperation().Prompt(t.Context(), ApprovalPendingPrompt{}) // Not an invocation of Renew.
	require.Equal(t, codes.FailedPrecondition, status.Code(err))
}

func TestIssuerInputRejectsRevisionRollbackAndCannotOutliveRPC(t *testing.T) {
	clock := timeutil.NewFakeClock()
	opts := testOpts(clock)
	opts.Issuers[0].Requires = []Slot{{Name: "cloud", Accepts: []string{TypeBearer}}}
	var n atomic.Int32
	entered := make(chan context.Context, 1)
	ended := make(chan error, 1)
	wait := workerSignals(t)
	host := &callbackTestHost{get: func(ctx context.Context, ref []byte) (Lease, error) {
		if bytes.Equal(ref, []byte("rollback")) {
			if n.Add(1) == 1 {
				return issuerParentLease(2), nil
			}
			return issuerParentLease(1), nil
		}
		entered <- ctx
		if err := wait(ctx.Done(), "host Get cancellation"); err != nil {
			ended <- err
			return Lease{}, err
		}
		ended <- ctx.Err()
		return Lease{}, ctx.Err()
	}}
	author := make(chan error, 1)
	opts.Issuers[0].Issue = func(_ context.Context, r IssueRequest) (IssueResult, error) {
		lease, err := r.Input(context.Background(), "cloud")
		defer lease.Wipe()
		if r.OperationID == "rollback" && err == nil {
			var second Lease
			second, err = r.Input(context.Background(), "cloud")
			defer second.Wipe()
		}
		author <- err
		return nil, err
	}
	p := bindIssuerCallbacks(t, clock, opts, host, false).client
	p.rpc = issuerRPCProbe{p.rpc, requirePublishedIssuer(p)}
	r := testIssue()
	r.OperationID, r.Inputs = "rollback", []SourceRef{{Slot: "cloud", Ref: []byte("rollback")}}
	out, err := p.Issue(t.Context(), r)
	require.Nil(t, out)
	require.Equal(t, codes.DataLoss, status.Code(err))
	require.Len(t, author, 1)
	require.Equal(t, codes.DataLoss, status.Code(awaitValue(t, author, "issuer rollback verdict")))
	require.Equal(t, int32(2), n.Load())

	// Only deadline presence and explicit cancellation are under test. No
	// scheduling interval or real-time timeout decides either assertion.
	ctx, cancel := context.WithDeadline(t.Context(), time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC))
	defer cancel()
	r.OperationID, r.Inputs = "cancel", []SourceRef{{Slot: "cloud", Ref: []byte("cancel")}}
	primary := make(chan error, 1)
	go func() { _, callErr := p.Issue(ctx, r); primary <- callErr }()
	select {
	case call := <-entered:
		_, hasDeadline := call.Deadline()
		require.True(t, hasDeadline, "detached author context stripped the primary deadline")
	case early := <-primary:
		t.Fatalf("issuer returned before reentrant Get: %s", status.Code(early))
	case <-time.After(testWatchdog):
		t.Fatal("timed out waiting for the reentrant host Get")
	}
	cancel()
	require.ErrorIs(t, awaitValue(t, primary, "primary Issue cancellation"), context.Canceled)
	require.ErrorIs(t, awaitValue(t, author, "issuer Input cancellation"), context.Canceled)
	require.ErrorIs(t, awaitValue(t, ended, "host Get exit"), context.Canceled)
	require.Nil(t, p.scopes.forSource(r.Inputs[0].Ref))
}

// Park the first reader propagating the real transport cancellation into its
// SDK child. The next reader still sees the actual RPC's canceled Err; no
// deadline, Done channel, bind, or registration result is substituted.
type heldRPCCancelRead struct {
	context.Context
	first atomic.Bool
	hold  func()
}

func (p *heldRPCCancelRead) Err() error {
	err := p.Context.Err()
	if err != nil && p.first.CompareAndSwap(false, true) {
		p.hold()
	}
	return err
}

func TestIssuerEntryRechecksAuthorityAfterReferenceRegistration(t *testing.T) {
	for _, method := range []string{"Issue", "Renew"} {
		for _, event := range []string{"healthy", "rpc-cancel", "shorter-cancel", "host-stop"} {
			t.Run(method+"/"+event, func(t *testing.T) { checkIssuerRegistration(t, method, event) })
		}
	}
}

func checkIssuerRegistration(t *testing.T, method, event string) {
	t.Helper()
	clock := timeutil.NewFakeClock()
	opts := testOpts(clock)
	ref := []byte("registration")
	key := sha256.Sum256(ref)
	var calls atomic.Int32
	native := func(o *issuerCallbacks) (IssueResult, error) {
		calls.Add(1)
		index := &o.client.refs
		if !index.mu.TryRLock() {
			return nil, classError(codes.Aborted)
		}
		active := index.activeLocked(key)
		index.mu.RUnlock()
		if !active {
			return nil, classError(codes.FailedPrecondition)
		}
		return Issued(testMaterial(), Until(clock.Now().Add(time.Minute))), nil
	}
	issuer := &opts.Issuers[0]
	issuer.Requires = []Slot{{Name: "parent", Accepts: []string{TypeBearer}}}
	issuer.Issue = func(_ context.Context, r IssueRequest) (IssueResult, error) { return native(r.callbacks) }
	issuer.Renew = func(_ context.Context, r LeaseOperation) (IssueResult, error) { return native(r.callbacks) }

	primary, dispatch := make(chan context.Context, 1), make(chan context.Context, 1)
	propagating, resume := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(resume) })
	defer release()
	wait := workerSignals(t)
	path := "/" + credentialService + method
	actual := func(ctx context.Context, info *tap.Info) (context.Context, error) {
		if info.FullMethodName == path {
			primary <- ctx
			if event == "rpc-cancel" {
				return &heldRPCCancelRead{Context: ctx, hold: func() {
					close(propagating)
					_ = wait(resume, "propagate actual RPC cancellation to its child")
				}}, nil
			}
		}
		return ctx, nil
	}
	shorter, shorten := context.WithCancel(context.Background())
	defer shorten()
	result := make(chan error, 1)
	replace := func(ctx context.Context, in any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
		if info.FullMethod != path {
			return next(ctx, in)
		}
		dispatch <- ctx
		call := context.Background()
		if event == "shorter-cancel" {
			call = &heldRPCCancelRead{Context: shorter, hold: func() {
				close(propagating)
				_ = wait(resume, "propagate middleware cancellation to the joined dispatch")
			}}
		}
		out, err := next(call, in)
		result <- err // The raw caller may already have left; join the actual handler.
		return out, err
	}
	cfg := brokerConfig{fixtureConfig: fixtureConfig{interceptor: replace}, tap: actual}
	f := configuredBrokerFixture(t, clock, opts, cfg)
	handshake(t, f.client)
	stop, err := f.client.ServeCredentials(t.Context(), rejectCallbacks{})
	require.NoError(t, err)
	t.Cleanup(stop)
	h := f.manager.callbackClient()
	index := &h.refs
	index.mu.Lock()
	unlock := sync.OnceFunc(index.mu.Unlock)
	defer unlock()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		inputs := []*pb.Source{{Slot: "parent", SourceRef: ref}}
		var callErr error
		if method == "Issue" {
			_, callErr = f.wire.Issue(ctx, &pb.IssueRequest{Version: contract.CredentialWire, IssuerId: fixtureIssuer,
				CandidateKey: "candidate", OperationId: "attempt", Inputs: inputs})
		} else {
			op := toOperation(testOperation())
			op.Inputs = inputs
			_, callErr = f.wire.Renew(ctx, op)
		}
		done <- callErr
	}()
	original := awaitValue(t, primary, "actual server RPC")
	child := awaitValue(t, dispatch, "retirement-following dispatch")
	awaitDeliveryMutex(t, "sync.(*RWMutex).Lock(", "credential.(*hostClient).sourceLifetime(")
	require.Zero(t, calls.Load())
	want := codes.OK
	switch event {
	case "rpc-cancel":
		cancel()
		awaitSignal(t, original.Done(), "original primary canceled during registration")
		awaitSignal(t, propagating, "asynchronous cancellation propagation parked")
		require.NoError(t, h.generation.check(), "only the original RPC ended")
		want = codes.Canceled
	case "shorter-cancel":
		shorten()
		awaitSignal(t, propagating, "asynchronous middleware cancellation parked")
		require.NoError(t, original.Err(), "the actual RPC remains live")
		want = codes.Canceled
	case "host-stop":
		unlockGen := holdStoppedPluginGeneration(t, h.generation, stop)
		require.NoError(t, original.Err(), "stopping the callback must not cancel this raw primary")
		require.NoError(t, child.Err(), "retirement notification must not decide entry")
		unlock()
		awaitDeliveryMutex(t, "credential.(*bindGeneration).result(", "credential.(*middlewareReply).dispatch(")
		require.Zero(t, calls.Load(), "the post-registration generation check must precede the hook")
		unlockGen()
		want = codes.Unauthenticated
	}
	if event != "host-stop" {
		require.NoError(t, child.Err(), "child cancellation must not decide entry")
	}
	unlock()
	server := awaitValue(t, result, "native admission after reference registration")
	if want == codes.OK {
		require.NoError(t, server)
		require.Equal(t, int32(1), calls.Load(), "the live control entered with its reference installed")
	} else {
		wantFailure{code: want}.host(t, server)
		require.Zero(t, calls.Load())
	}
	index.mu.RLock()
	remaining := len(index.live)
	index.mu.RUnlock()
	require.Zero(t, remaining, "issuer exit must clean registration before cancellation propagation resumes")
	release()
	require.Equal(t, want, status.Code(awaitValue(t, done, "raw issuer completion")))
}
