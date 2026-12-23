package credential //nolint:testpackage // Retain aliases at the authenticated server/middleware boundary.

import (
	"bytes"
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/stats"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	cw "github.com/omniviewdev/plugin-sdk/internal/credentialwire"
	"github.com/omniviewdev/plugin-sdk/internal/credentialwire/channel"
	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/protocol"
	"github.com/omniviewdev/plugin-sdk/pkg/utils/timeutil"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/credential"
)

// ServeCredentials ordinarily installs no callback middleware. For this case
// only, supply the server option ourselves. Use the actual SDK proof, frame
// admission, socket observers and host gate; never mark a pretend socket live.
func serveCallbackWithInterceptor(
	t *testing.T, f *brokerFixture, host HostService,
	interceptor grpc.UnaryServerInterceptor, options ...grpc.ServerOption,
) {
	t.Helper()
	p := f.client
	id := p.broker.NextId()
	ln, err := p.broker.Accept(id)
	require.NoError(t, err)
	s := grpc.NewServer(append(options, grpc.Creds(credentials.NewTLS(f.hostTLS)),
		grpc.StatsHandler(channel.ConnectionObserver{}), grpc.UnaryInterceptor(interceptor))...)
	p.mu.Lock()
	b := &hostBinding{owner: p, manager: p.manager, generation: p.generation, gen: newBindGeneration(p.lifetime),
		server: s, done: make(chan struct{})}
	p.binding = b
	p.mu.Unlock()
	b.registerProbe(s)
	registerHostServer(s, host, p.admitsCallback, &p.scopes, b.manager, p.clock, b.gen)
	done := make(chan struct{})
	go func() { defer close(done); _ = s.Serve(ln) }()
	t.Cleanup(func() { b.stop(); awaitSignal(t, done, "callback server shutdown") })
	ctx, cancel := context.WithTimeout(t.Context(), testWatchdog)
	defer cancel()
	reply, err := p.bindRPC.Bind(ctx, validBind(id))
	require.NoError(t, err)
	require.Equal(t, contract.CredentialWire, reply.GetVersion())
	// As ServeCredentials does: the Bind RPC can finish before the primary publishes Ready, which observe asks for.
	p.observer.awaitReady(ctx, p.primary)
	p.mu.Lock()
	live := b.gen.observe(b.callback, p.observer.original(), p.primary)
	b.live = live
	p.mu.Unlock()
	require.True(t, live, "both proven sockets must still be the originals")
}

func serverCallbackFixture(
	t *testing.T, clock timeutil.Clock, host HostService,
	interceptor grpc.UnaryServerInterceptor, options ...grpc.ServerOption,
) (*brokerFixture, pb.CredentialHostClient) {
	t.Helper()
	opts := testOpts(clock)
	opts.Slots = append(opts.Slots, Slot{Name: "mirror", Accepts: []string{TypeBearer}})
	f := newBrokerFixture(t, clock, opts)
	(&Plugin{Impl: f.manager}).bindCredentialSources(sourceController(t, func(context.Context) (*nativeConsumer, error) {
		return &nativeConsumer{}, nil
	}, nil))
	handshake(t, f.client)
	if interceptor == nil && len(options) == 0 {
		stop, err := f.client.ServeCredentials(t.Context(), host)
		require.NoError(t, err)
		t.Cleanup(stop)
	} else {
		serveCallbackWithInterceptor(t, f, host, interceptor, options...)
	}
	require.NoError(t, f.client.AttachSources(t.Context(), sourceConnection, 1, fixtureSourceRefs("current")))
	return f, pb.NewCredentialHostClient(f.manager.callbackClient().conn)
}

func serverSourceRequest() *pb.SourceRequest {
	return &pb.SourceRequest{Version: contract.CredentialWire, SourceRef: []byte("current")}
}

type serverOwnershipCall func(context.Context, ...grpc.CallOption) (proto.Message, error)

type ownershipAction func(context.Context, any, grpc.UnaryHandler) (any, error)

type ownershipAttempt struct {
	apply ownershipAction
	done  chan struct{}
	sent  proto.Message
}

type ownershipAttemptKey struct{}

type ownershipStats struct {
	method  string
	current *atomic.Pointer[ownershipAttempt]
}

func (s ownershipStats) TagRPC(ctx context.Context, info *stats.RPCTagInfo) context.Context {
	if a := s.current.Load(); info.FullMethodName == s.method && a != nil {
		return context.WithValue(ctx, ownershipAttemptKey{}, a)
	}
	return ctx
}

func (ownershipStats) HandleRPC(ctx context.Context, event stats.RPCStats) {
	a, ok := ctx.Value(ownershipAttemptKey{}).(*ownershipAttempt)
	if !ok || event.IsClient() {
		return
	}
	switch e := event.(type) {
	case *stats.OutPayload:
		a.sent, _ = e.Payload.(proto.Message)
	case *stats.End:
		close(a.done) // Unlike ctx.Done, server End follows the handler and its final status.
	}
}

func (ownershipStats) TagConn(ctx context.Context, _ *stats.ConnTagInfo) context.Context { return ctx }

func (ownershipStats) HandleConn(context.Context, stats.ConnStats) {}

func ownershipFixture(
	t *testing.T, method string, current *atomic.Pointer[ownershipAttempt], invoked *atomic.Uint32,
) (serverOwnershipCall, [][]byte, func() error) {
	t.Helper()
	intercept := func(ctx context.Context, in any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
		if a := current.Load(); info.FullMethod == method && a != nil {
			return a.apply(ctx, in, next)
		}
		return next(ctx, in)
	}
	// A real socket does not synchronize test aliases in Go's memory model.
	// Pin this attempt when the server tags its RPC; End publishes the final
	// handoff and wipe even when the client context was canceled separately.
	observed := ownershipStats{method: method, current: current}
	clock := timeutil.NewFakeClock()
	if method == pb.CredentialHost_Get_FullMethodName {
		lease := callbackTestLease()
		lease.ParentLeases = [][]byte{[]byte("upstream-" + canary)}
		host := &callbackTestHost{get: func(context.Context, []byte) (Lease, error) {
			invoked.Add(1)
			return lease, nil
		}}
		f, raw := serverCallbackFixture(t, clock, host, intercept, grpc.StatsHandler(observed))
		call := func(ctx context.Context, opts ...grpc.CallOption) (proto.Message, error) {
			return raw.Get(ctx, serverSourceRequest(), opts...)
		}
		retire := func() error {
			ctx, cancel := context.WithTimeout(t.Context(), testWatchdog)
			defer cancel()
			return f.client.AttachSources(ctx, sourceConnection, 2, nil)
		}
		return call, [][]byte{lease.Material["token"], lease.Handle, lease.ParentLeases[0]}, retire
	}
	opts := testOpts(clock)
	issued := Issued(testMaterial(), Static())
	issued.IssuerPrivateState, issued.RevocationHandle = []byte("state-"+canary), []byte("handle-"+handleCanary)
	opts.Issuers[0].Issue = func(context.Context, IssueRequest) (IssueResult, error) {
		invoked.Add(1)
		return issued, nil
	}
	config := brokerConfig{fixtureConfig: fixtureConfig{interceptor: intercept}, stats: observed}
	f := configuredBrokerFixture(t, clock, opts, config)
	agreed, err := f.client.Negotiate(t.Context(), append(testRoles(), protocol.FeatureRevocationHandle))
	require.NoError(t, err)
	require.Contains(t, agreed, protocol.FeatureRevocationHandle)
	_, err = f.client.Declarations(t.Context(), fixtureOwner)
	require.NoError(t, err)
	stop, err := f.client.ServeCredentials(t.Context(), rejectCallbacks{})
	require.NoError(t, err)
	t.Cleanup(stop)
	g := f.manager.callbackClient().generation
	call := func(ctx context.Context, opts ...grpc.CallOption) (proto.Message, error) {
		return f.wire.Issue(ctx, &pb.IssueRequest{Version: contract.CredentialWire, IssuerId: fixtureIssuer,
			OperationId: "ownership", CandidateKey: "candidate"}, opts...)
	}
	original := [][]byte{issued.Material["token"], issued.IssuerPrivateState, issued.RevocationHandle}
	return call, original, func() error { g.retire(); return nil }
}

// Keep byte aliases, not protobufs or maps that a reset could make look empty.
func ownershipBytes(out proto.Message) [][]byte {
	switch r := out.(type) {
	case *pb.IssueResult:
		i := r.GetIssued()
		return [][]byte{i.GetMaterial().GetFields()["token"], i.GetIssuerPrivateState(), i.GetRevocationHandle()}
	case *pb.LeaseReply:
		e := r.GetEnvelope()
		return [][]byte{r.GetMaterial().GetFields()["token"], e.GetLeaseHandle(), e.GetParentLeases()[0]}
	default:
		panic("unexpected ownership fixture reply")
	}
}

func replaceOwnershipBytes(out proto.Message, parts [][]byte) {
	switch r := out.(type) {
	case *pb.IssueResult:
		i := r.GetIssued()
		i.Material.Fields["token"], i.IssuerPrivateState, i.RevocationHandle = parts[0], parts[1], parts[2]
	case *pb.LeaseReply:
		e := r.GetEnvelope()
		r.Material.Fields["token"], e.LeaseHandle, e.ParentLeases[0] = parts[0], parts[1], parts[2]
	}
}

// An interceptor may race two next calls. Exactly one may invoke the native
// operation; keep its result so the live control must still cross the wire.
func parallelNativeDispatch(ctx context.Context, in any, next grpc.UnaryHandler) (any, error) {
	type result struct {
		value any
		err   error
	}
	replies := make(chan result, 2)
	start := make(chan struct{})
	var workers sync.WaitGroup
	defer workers.Wait() // Server End must also publish both native exits on every refusal.
	for range 2 {
		workers.Go(func() {
			<-start
			out, err := next(ctx, in)
			replies <- result{out, err}
		})
	}
	close(start)
	var winner any
	var refused bool
	for range 2 {
		select {
		case r := <-replies:
			switch {
			case r.err == nil && winner == nil:
				winner = r.value
			case status.Code(r.err) == codes.FailedPrecondition && r.value == nil:
				refused = true
			default:
				return nil, classError(codes.Internal)
			}
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if winner == nil || !refused {
		return nil, classError(codes.Internal)
	}
	return winner, nil
}

func TestParallelNativeDispatchJoinsOnEarlyReturn(t *testing.T) {
	for _, why := range []string{"cancel", "unexpected-result"} {
		t.Run(why, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				release := make(chan struct{})
				resume := sync.OnceFunc(func() { close(release) })
				defer resume()
				var calls atomic.Int32
				done := make(chan error, 1)
				go func() {
					_, err := parallelNativeDispatch(ctx, nil, func(context.Context, any) (any, error) {
						if calls.Add(1) == 1 && why == "unexpected-result" {
							return nil, classError(codes.Unknown)
						}
						<-release
						return struct{}{}, nil
					})
					done <- err
				}()
				synctest.Wait()
				require.Equal(t, int32(2), calls.Load())
				want := codes.Internal
				if why == "cancel" {
					cancel()
					want = codes.Canceled
				}
				synctest.Wait()
				select {
				case premature := <-done:
					t.Fatalf("RPC attempt finished before both dispatch workers: %v", errorClass(premature))
				default:
				}
				resume()
				require.Equal(t, want, errorClass(<-done))
			})
		})
	}
}

func erasedServerBytes(parts [][]byte) bool {
	for _, b := range parts {
		if len(b) == 0 || !bytes.Equal(b, make([]byte, len(b))) {
			return false
		}
	}
	return len(parts) != 0
}

type ownershipCase struct {
	name, shape string
	code        codes.Code
}

type ownershipProbe struct {
	ownershipCase
	method                       string
	borrowed, expected, retained [][]byte
	dispatched                   proto.Message
}

// Construct a middleware-owned success or failure without ever invoking the native handler.
func (p *ownershipProbe) bypass() (any, error) {
	var out proto.Message
	if p.method == pb.CredentialHost_Get_FullMethodName {
		l := callbackTestLease()
		l.ParentLeases = [][]byte{p.borrowed[2]}
		out = leaseFrame(l)
	} else {
		out = issuedFrame(Issued(testMaterial(), Static()))
	}
	replaceOwnershipBytes(out, p.borrowed)
	p.expected = convertList(ownershipBytes(out), bytes.Clone)
	if p.shape == "bypass-error" {
		return out, status.Error(codes.PermissionDenied, canary)
	}
	return out, nil
}

func (p *ownershipProbe) intercept(ctx context.Context, in any, next grpc.UnaryHandler) (any, error) {
	switch p.shape {
	case "bypass-success", "bypass-error":
		return p.bypass()
	case "duplicate":
		once := next
		next = func(ctx context.Context, in any) (any, error) { return parallelNativeDispatch(ctx, in, once) }
	}
	frame, err := next(ctx, in)
	if err != nil {
		return nil, err
	}
	out, ok := frame.(proto.Message)
	if !ok {
		return nil, classError(codes.Internal)
	}
	p.retained = ownershipBytes(out)
	p.dispatched = out
	switch p.shape {
	case "different", "oversized", "malformed":
		out = proto.Clone(out)
	case "wrong":
		return versionFrame(), nil
	}
	if p.shape != "unchanged" && p.shape != "duplicate" {
		p.replace(out)
	}
	p.expected = convertList(ownershipBytes(out), bytes.Clone)
	if p.shape == "reset" {
		switch r := out.(type) {
		case *pb.IssueResult:
			proto.Reset(r.GetIssued())
		case *pb.LeaseReply:
			proto.Reset(r.GetEnvelope())
			proto.Reset(r.GetMaterial())
		}
		panic(canary)
	}
	if p.code == codes.PermissionDenied {
		return out, status.Error(codes.PermissionDenied, canary)
	}
	return out, nil
}

func (p *ownershipProbe) replace(out proto.Message) {
	parts := append([][]byte(nil), p.borrowed[:len(p.retained)]...)
	switch p.shape {
	case "oversized":
		parts[0] = make([]byte, cw.MaxFrameBytes+1)
	case "malformed":
		out.ProtoReflect().SetUnknown([]byte{0})
	}
	if p.code == codes.OK {
		parts[0] = p.retained[0][1:] // The replacement still borrows the abandoned SDK allocation.
	}
	replaceOwnershipBytes(out, parts)
}

func (p *ownershipProbe) checkReply(t *testing.T, out proto.Message, err error, trailer metadata.MD,
	native [][]byte, sent proto.Message,
) {
	t.Helper()
	if p.code == codes.OK {
		require.NoError(t, err)
		require.Equal(t, p.expected, ownershipBytes(out), "wire reply must survive wiping abandoned SDK backing")
	} else {
		code := p.code
		if p.shape == "retired" && p.method == pb.CredentialHost_Get_FullMethodName {
			code = codes.PermissionDenied
		}
		require.Nil(t, out)
		wantFailure{code: code}.wire(t, err, trailer)
	}
	switch {
	case p.shape == "duplicate" || p.name == "unchanged-success":
		require.Same(t, p.dispatched, sent, "gRPC must send the original SDK reply without cloning it")
		for i, b := range ownershipBytes(sent) {
			require.Same(t, &p.retained[i][0], &b[0], "gRPC must send the original SDK backing")
		}
		require.Equal(t, native, p.retained, "an unchanged live reply needs no second material clone")
	case p.shape == "bypass-success" || p.shape == "bypass-error":
		require.Nil(t, p.retained)
	default:
		require.True(t, erasedServerBytes(p.retained), "detached native backing survived abandonment")
	}
}

func (c ownershipCase) nativeCalls() uint32 {
	if c.shape == "bypass-success" || c.shape == "bypass-error" {
		return 0
	}
	return 1
}

type ownershipEndpoint struct {
	method   string
	current  atomic.Pointer[ownershipAttempt]
	invoked  atomic.Uint32
	call     serverOwnershipCall
	original [][]byte
	before   [][]byte
	retire   func() error
}

func (e *ownershipEndpoint) exercise(t *testing.T, tc ownershipCase, joined *bool) {
	t.Helper()
	p := ownershipProbe{ownershipCase: tc, method: e.method,
		borrowed: [][]byte{[]byte("cached-" + canary), []byte("sealed-" + canary), []byte("parent-" + handleCanary)}}
	before := convertList(p.borrowed, bytes.Clone)
	type exportResult struct {
		erased bool
		change error
	}
	observe := make(chan exportResult, 1)
	onCredentialSpanEnd(t, trace.SpanKindServer, e.method, func() {
		var changeErr error
		if tc.shape == "retired" {
			changeErr = e.retire()
		}
		observe <- exportResult{erasedServerBytes(p.retained), changeErr}
	})
	attempt := &ownershipAttempt{apply: p.intercept, done: make(chan struct{})}
	e.current.Store(attempt)
	ctx, cancel := context.WithTimeout(t.Context(), testWatchdog)
	defer cancel()
	var trailer metadata.MD
	beforeCalls := e.invoked.Load()
	out, err := e.call(ctx, grpc.Trailer(&trailer))
	atExport := awaitValue(t, observe, "server export after middleware")
	awaitSignal(t, attempt.done, "matched server RPC End")
	*joined = true
	require.NoError(t, atExport.change)
	require.Equal(t, beforeCalls+tc.nativeCalls(), e.invoked.Load(), "count native executions")
	if tc.code == codes.PermissionDenied && tc.shape != "bypass-error" || tc.shape == "reset" {
		require.True(t, atExport.erased, "failed replies must already be wiped when telemetry starts")
	}
	p.checkReply(t, out, err, trailer, e.before, attempt.sent)
	require.Equal(t, before, p.borrowed, "middleware storage changed")
	require.Equal(t, e.before, e.original, "native cache changed")
}

func TestProtectedServerOwnsOnlyDetachedNativeBytes(t *testing.T) {
	for _, method := range []string{pb.CredentialPlugin_Issue_FullMethodName, pb.CredentialHost_Get_FullMethodName} {
		t.Run(method, func(t *testing.T) {
			e := ownershipEndpoint{method: method}
			e.call, e.original, e.retire = ownershipFixture(t, method, &e.current, &e.invoked)
			e.before = convertList(e.original, bytes.Clone)
			for _, tc := range []ownershipCase{
				{"unchanged-success", "unchanged", codes.OK},
				{"concurrent-double-dispatch", "duplicate", codes.OK},
				{"unchanged-with-error", "unchanged", codes.PermissionDenied},
				{"same-object-with-error", "same", codes.PermissionDenied},
				{"different-object-with-error", "different", codes.PermissionDenied},
				{"middleware-only-with-error", "bypass-error", codes.PermissionDenied},
				{"middleware-only-success", "bypass-success", codes.OK},
				{"nested-reset-with-panic", "reset", codes.Internal},
				{"same-object-success", "same", codes.OK},
				{"different-object-success", "different", codes.OK},
				{"replaced-type", "wrong", codes.DataLoss},
				{"malformed-replacement", "malformed", codes.DataLoss},
				{"oversized-replacement", "oversized", codes.ResourceExhausted},
				{"retired-in-exporter", "retired", codes.Unauthenticated}, // Run last: the original installation is gone.
			} {
				joined := false
				if !t.Run(tc.name, func(t *testing.T) {
					e.exercise(t, tc, &joined)
				}) && !joined {
					return // A late handler must not see a subsequent case's middleware or aliases.
				}
			}
		})
	}
}

func TestFailureExportCannotRestoreAbandonedPrimaryState(t *testing.T) {
	for _, method := range []string{pb.CredentialPlugin_Issue_FullMethodName, pb.CredentialPlugin_Import_FullMethodName} {
		t.Run(method, func(t *testing.T) {
			clock := timeutil.NewFakeClock()
			opts := testOpts(clock)
			cache := []byte("author-" + canary)
			replacement := []byte("middleware-" + canary)
			var retained [][]byte
			opts.Issuers[0].Issue = func(context.Context, IssueRequest) (IssueResult, error) {
				return Pending{Handle: cache, RetryAfter: time.Second}, nil
			}
			importDrafts := opts.Types[0].Import
			opts.Types[0].Import = func(ctx context.Context, req ImportRequest) (ImportResult, error) {
				r, err := importDrafts(ctx, req)
				r.Credentials[0].Material = Bearer(cache)
				d := r.Credentials[0]
				d.Key = "second"
				r.Credentials = append(r.Credentials, d)
				return r, err
			}
			intercept := func(ctx context.Context, in any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
				out, err := next(ctx, in)
				if err != nil || info.FullMethod != method {
					return out, err
				}
				switch r := out.(type) {
				case *pb.IssueResult:
					retained = append(retained, r.GetPending().GetHandle())
					r.GetPending().Handle = replacement
				case *pb.ImportDrafts:
					for _, d := range r.GetCredentials() {
						retained = append(retained, d.GetMaterial().GetFields()["token"])
						d.Material.Fields["token"] = replacement
					}
					r.Credentials = nil
				}
				return out, ErrAccessRequired // The bind must fence even an already classified failure.
			}
			f := configuredBrokerFixture(t, clock, opts, brokerConfig{fixtureConfig: fixtureConfig{interceptor: intercept}})
			handshake(t, f.client)
			stop, err := f.client.ServeCredentials(t.Context(), rejectCallbacks{})
			require.NoError(t, err)
			t.Cleanup(stop)
			g := f.manager.callbackClient().generation
			wiped := make(chan bool, 1)
			onCredentialSpanEnd(t, trace.SpanKindServer, method, func() {
				wiped <- erasedServerBytes(retained)
				g.retire()
			})
			ctx, cancel := context.WithTimeout(t.Context(), testWatchdog)
			defer cancel()
			var trailer metadata.MD
			var reply proto.Message
			if method == pb.CredentialPlugin_Issue_FullMethodName {
				reply, err = f.wire.Issue(ctx, &pb.IssueRequest{Version: contract.CredentialWire, IssuerId: fixtureIssuer,
					OperationId: "ticket", CandidateKey: "candidate"}, grpc.Trailer(&trailer))
			} else {
				reply, err = f.wire.Import(ctx, &pb.ImportRequest{Version: contract.CredentialWire, TypeId: fixtureType,
					Document: []byte("document")}, grpc.Trailer(&trailer))
			}
			require.True(t, awaitValue(t, wiped, "abandoned replies wiped before export"))
			require.Nil(t, reply)
			wantFailure{code: codes.Unauthenticated}.wire(t, err, trailer)
			require.Equal(t, []byte("author-"+canary), cache)
			require.Equal(t, []byte("middleware-"+canary), replacement)
		})
	}
}
