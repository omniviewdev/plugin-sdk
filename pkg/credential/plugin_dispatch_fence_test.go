package credential //nolint:testpackage // Observe native entry independently of the final reply fence.

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	"github.com/omniviewdev/plugin-sdk/pkg/utils/timeutil"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/credential"
)

// Stop the real callback server. Keep the plugin's retirement watcher parked
// until the test has observed dispatch reach the lock. The proven socket is
// already gone, but cancellation of the joined RPC cannot mask a missing check.
func holdStoppedPluginGeneration(t *testing.T, g *bindGeneration, stop func()) func() {
	t.Helper()
	g.mu.Lock()
	unlock := sync.OnceFunc(g.mu.Unlock)
	t.Cleanup(unlock)
	socket := g.outgoing
	stop()
	awaitSignal(t, socket.Done(), "plugin observed the original callback transport end")
	require.NoError(t, g.lifetime.Err())
	return unlock
}

func TestPrimaryDispatchChecksOriginalBindBeforeNativeEntry(t *testing.T) {
	clock := timeutil.NewFakeClock()
	opts := testOpts(clock)
	var calls atomic.Int32
	native := func() error { calls.Add(1); return classError(codes.Aborted) }
	typ, issuer := &opts.Types[0], &opts.Issuers[0]
	typ.Validate = func(context.Context, Material) error { return native() }
	typ.Describe = func(context.Context, Material) (Metadata, error) { return Metadata{}, native() }
	typ.Import = func(context.Context, ImportRequest) (ImportResult, error) { return ImportResult{}, native() }
	issuer.Issue = func(context.Context, IssueRequest) (IssueResult, error) { return nil, native() }
	issuer.Renew = func(context.Context, LeaseOperation) (IssueResult, error) { return nil, native() }
	issuer.Revoke = func(context.Context, LeaseOperation) (Observation, error) { return Observation{}, native() }
	issuer.Observe = issuer.Revoke

	material := &pb.TypedMaterial{Version: contract.CredentialWire, TypeId: fixtureType,
		Material: &pb.Material{Fields: testMaterial()}}
	op := toOperation(testOperation())
	cases := []serverRefusalCase{
		{method: pb.CredentialPlugin_Validate_FullMethodName, request: material},
		{method: pb.CredentialPlugin_Describe_FullMethodName, request: material},
		{method: pb.CredentialPlugin_Import_FullMethodName, request: &pb.ImportRequest{Version: contract.CredentialWire,
			TypeId: fixtureType, Document: []byte(canary)}},
		{method: pb.CredentialPlugin_Issue_FullMethodName, request: &pb.IssueRequest{Version: contract.CredentialWire,
			IssuerId: fixtureIssuer, CandidateKey: "candidate", OperationId: "issue"}},
		{method: pb.CredentialPlugin_Renew_FullMethodName, request: op},
		{method: pb.CredentialPlugin_Revoke_FullMethodName, request: op},
		{method: pb.CredentialPlugin_Observe_FullMethodName, request: op},
	}
	var pause atomic.Bool
	entered, resume := make(chan struct{}, len(cases)), make(chan struct{})
	release := sync.OnceFunc(func() { close(resume) })
	defer release()
	wait := workerSignals(t)
	replace := func(ctx context.Context, in any, _ *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
		switch in.(type) {
		case *pb.TypedMaterial, *pb.ImportRequest, *pb.IssueRequest, *pb.LeaseOperation:
			if pause.Load() {
				entered <- struct{}{}
				if err := wait(resume, "allow middleware to call the native handler"); err != nil {
					return nil, err
				}
			}
			return next(context.Background(), in)
		default:
			return next(ctx, in)
		}
	}
	f := configuredBrokerFixture(t, clock, opts, brokerConfig{fixtureConfig: fixtureConfig{interceptor: replace}})
	handshake(t, f.client)
	stop, err := f.client.ServeCredentials(t.Context(), rejectCallbacks{})
	require.NoError(t, err)
	t.Cleanup(stop)
	g := f.manager.callbackClient().generation
	for _, c := range cases {
		c.raw(t.Context(), f.conn).check(t, codes.Aborted) // Only the native hook produces this class.
	}
	liveCalls := calls.Load()
	require.Equal(t, int32(len(cases)), liveCalls)

	pause.Store(true)
	done := make(chan refusalWireResult, len(cases))
	for _, c := range cases {
		go func() { done <- c.raw(t.Context(), f.conn) }()
	}
	for range cases {
		awaitSignal(t, entered, "protected primary admitted to middleware")
	}
	unlock := holdStoppedPluginGeneration(t, g, stop)
	release()
	for _, c := range cases {
		name := strings.TrimPrefix(c.method, "/"+credentialService)
		awaitDeliveryMutex(t, "credential.(*bindGeneration).result(", "_CredentialPlugin_"+name+"_Handler(")
	}
	// A reply-only fence also takes this lock, but only after author side effects.
	require.Equal(t, liveCalls, calls.Load())
	unlock()
	for range cases {
		awaitValue(t, done, "stale raw primary result").check(t, codes.Unauthenticated)
	}
	require.Equal(t, liveCalls, calls.Load())
	items, err := f.wire.Discover(t.Context(),
		&pb.DiscoveryRequest{Version: contract.CredentialWire, IssuerId: fixtureIssuer})
	require.NoError(t, err)
	require.NotEmpty(t, items.GetCandidates(), "the original primary still serves public discovery")
}

func TestPrimaryDispatchKeepsEnteredHookLifetime(t *testing.T) {
	for _, event := range []string{"rpc-cancel", "host-stop"} {
		t.Run(event, func(t *testing.T) {
			clock := timeutil.NewFakeClock()
			opts := testOpts(clock)
			entered, resume := make(chan context.Context, 1), make(chan struct{})
			release := sync.OnceFunc(func() { close(resume) })
			defer release()
			wait := workerSignals(t)
			opts.Types[0].Import = func(ctx context.Context, _ ImportRequest) (ImportResult, error) {
				entered <- ctx
				if err := wait(resume, "return from the non-issuing hook"); err != nil {
					return ImportResult{}, err
				}
				return ImportResult{}, ctx.Err()
			}
			original := make(chan time.Time, 1)
			replace := func(ctx context.Context, in any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
				if info.FullMethod == pb.CredentialPlugin_Import_FullMethodName {
					at, _ := ctx.Deadline()
					original <- at
					return next(context.Background(), in)
				}
				return next(ctx, in)
			}
			f := configuredBrokerFixture(t, clock, opts, brokerConfig{fixtureConfig: fixtureConfig{interceptor: replace}})
			handshake(t, f.client)
			stop, err := f.client.ServeCredentials(t.Context(), rejectCallbacks{})
			require.NoError(t, err)
			t.Cleanup(stop)
			ctx, cancel := context.WithTimeout(t.Context(), time.Hour)
			defer cancel()
			var trailer metadata.MD
			done := make(chan error, 1)
			go func() {
				_, callErr := f.wire.Import(ctx, &pb.ImportRequest{Version: contract.CredentialWire, TypeId: fixtureType,
					Document: []byte(canary)}, grpc.Trailer(&trailer))
				done <- callErr
			}()
			native := awaitValue(t, entered, "non-issuing hook with replacement context")
			at, limited := native.Deadline()
			require.True(t, limited)
			require.Equal(t, awaitValue(t, original, "actual primary deadline"), at)
			if event == "rpc-cancel" {
				cancel()
			} else {
				stop()
			}
			awaitSignal(t, native.Done(), "original lifetime canceled the running hook")
			require.ErrorIs(t, native.Err(), context.Canceled)
			release()
			err = awaitValue(t, done, "interrupted Import")
			if event == "rpc-cancel" {
				require.Equal(t, codes.Canceled, status.Code(err)) // The caller can leave before the server returns.
			} else {
				wantFailure{code: codes.Unauthenticated}.wire(t, err, trailer)
			}
		})
	}
}

func TestPrimaryDispatchCanceledAttachmentLeavesRevisionAvailable(t *testing.T) {
	var first atomic.Bool
	entered, resume := make(chan context.Context, 1), make(chan struct{})
	release := sync.OnceFunc(func() { close(resume) })
	defer release()
	server := make(chan error, 1)
	wait := workerSignals(t)
	replace := func(ctx context.Context, in any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
		if info.FullMethod != pb.CredentialPlugin_AttachSources_FullMethodName || !first.CompareAndSwap(false, true) {
			return next(ctx, in)
		}
		entered <- ctx
		if err := wait(resume, "dispatch the canceled attachment"); err != nil {
			return nil, err
		}
		out, err := next(context.Background(), in)
		server <- err
		return out, err
	}
	clock := timeutil.NewFakeClock()
	cfg := brokerConfig{fixtureConfig: fixtureConfig{interceptor: replace}}
	f := configuredBrokerFixture(t, clock, testOpts(clock), cfg)
	(&Plugin{Impl: f.manager}).bindCredentialSources(sourceController(t, func(context.Context) (*nativeConsumer, error) {
		return &nativeConsumer{}, nil
	}, nil))
	handshake(t, f.client)
	stop, err := f.client.ServeCredentials(t.Context(), rejectCallbacks{})
	require.NoError(t, err)
	t.Cleanup(stop)
	set := &pb.SourceSet{Version: contract.CredentialWire, ConnectionId: sourceConnection, BindingRevision: 1,
		Slots: []*pb.Source{{Slot: "registry", SourceRef: []byte("attached")}}}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { _, callErr := f.wire.AttachSources(ctx, set); done <- callErr }()
	original := awaitValue(t, entered, "AttachSources admitted before middleware")
	cancel()
	awaitSignal(t, original.Done(), "actual attachment RPC ended on the server")
	release()
	wantFailure{code: codes.Canceled}.host(t, awaitValue(t, server, "attachment dispatch after cancellation"))
	require.Equal(t, codes.Canceled, status.Code(awaitValue(t, done, "raw canceled attachment")))
	_, err = f.wire.AttachSources(t.Context(), set)
	require.NoError(t, err, "a canceled attachment must not consume the revision or register its references")
}

func TestPrimaryDispatchRetiresBetweenInheritedValidators(t *testing.T) {
	const leaf = "registry.derived/v1"
	clock := timeutil.NewFakeClock()
	opts := testOpts(clock)
	var holdParent atomic.Bool
	var parents, children atomic.Int32
	entered, resume := make(chan context.Context, 1), make(chan struct{})
	release := sync.OnceFunc(func() { close(resume) })
	defer release()
	wait := workerSignals(t)
	opts.Types[0].Validate = func(ctx context.Context, _ Material) error {
		parents.Add(1)
		if holdParent.Load() {
			entered <- ctx
			return wait(resume, "return success from the base validator")
		}
		return nil
	}
	opts.Types = append(opts.Types, Type{ID: leaf, Extends: fixtureType, Validate: func(context.Context, Material) error {
		children.Add(1)
		return classError(codes.Aborted)
	}})
	f := newBrokerFixture(t, clock, opts)
	handshake(t, f.client)
	stop, err := f.client.ServeCredentials(t.Context(), rejectCallbacks{})
	require.NoError(t, err)
	t.Cleanup(stop)
	g := f.manager.callbackClient().generation
	call := serverRefusalCase{method: pb.CredentialPlugin_Validate_FullMethodName,
		request: &pb.TypedMaterial{
			Version: contract.CredentialWire, TypeId: leaf, Material: &pb.Material{Fields: testMaterial()},
		}}
	call.raw(t.Context(), f.conn).check(t, codes.Aborted)
	require.Equal(t, int32(1), parents.Load())
	require.Equal(t, int32(1), children.Load())

	holdParent.Store(true)
	done := make(chan refusalWireResult, 1)
	go func() { done <- call.raw(t.Context(), f.conn) }()
	parent := awaitValue(t, entered, "base validator inside the second Validate")
	unlock := holdStoppedPluginGeneration(t, g, stop)
	require.NoError(t, parent.Err(), "the joined child has not observed retirement")
	release()
	awaitDeliveryMutex(t, "credential.(*bindGeneration).result(", "_CredentialPlugin_Validate_Handler(")
	require.Equal(t, int32(1), children.Load(), "checking only at Validate RPC entry still invokes the leaf")
	unlock()
	awaitValue(t, done, "retired Validate result").check(t, codes.Unauthenticated)
	require.Equal(t, int32(2), parents.Load())
	require.Equal(t, int32(1), children.Load())
}
