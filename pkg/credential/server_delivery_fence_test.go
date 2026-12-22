package credential //nolint:testpackage // Exercise the actual sender, independently of typed receipt.

import (
	"bytes"
	"context"
	"runtime"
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
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/tap"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/durationpb"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	"github.com/omniviewdev/plugin-sdk/pkg/utils/timeutil"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/credential"
)

func TestHostGetSeparatesAllLiveReferencesFromHandles(t *testing.T) {
	var value atomic.Pointer[Lease]
	host := &callbackTestHost{get: func(context.Context, []byte) (Lease, error) { return *value.Load(), nil }}
	f, raw := serverCallbackFixture(t, timeutil.NewFakeClock(), host, nil)
	refs := &f.client.scopes
	op := &pb.Issuer{Requires: []*pb.Slot{{Name: "input", Accepts: []string{TypeBearer}}}}
	begin := func(id, ref string) (func(), error) {
		return refs.beginOperation(t.Context(), id, op, []SourceRef{{Slot: "input", Ref: []byte(ref)}}, true)
	}
	stop, opErr := begin("independent-issuer", "issuer-ref")
	require.NoError(t, opErr)
	defer stop()
	withdraw, opErr := begin("withdrawn-issuer", "old-ref")
	require.NoError(t, opErr)
	withdraw()
	for _, tc := range []struct {
		name, handle string
		parents      []string
		ok           bool
	}{
		{"current-as-primary", "current", nil, false},
		{"current-as-parent", "lease", []string{"parent", "current"}, false},
		{"sibling-as-primary", "current-mirror", nil, false},
		{"sibling-as-parent", "lease", []string{"parent", "current-mirror"}, false},
		{"issuer-input-as-primary", "issuer-ref", nil, false},
		{"issuer-input-as-parent", "lease", []string{"parent", "issuer-ref"}, false},
		{"primary-as-parent", "lease", []string{"parent", "lease"}, false},
		{"independent", "lease", []string{"parent", "other-parent"}, true},
		{"withdrawn-as-primary", "old-ref", []string{"parent"}, true},
		{"withdrawn-as-parent", "lease", []string{"old-ref"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := callbackTestLease()
			l.Handle = []byte(tc.handle)
			l.ParentLeases = convertList(tc.parents, func(s string) []byte { return []byte(s) })
			value.Store(&l)
			ctx, cancel := context.WithTimeout(t.Context(), testWatchdog)
			defer cancel()
			var trailer metadata.MD
			r, err := raw.Get(ctx, serverSourceRequest(), grpc.Trailer(&trailer))
			if tc.ok {
				require.NoError(t, err)
				require.Equal(t, l.Handle, r.GetEnvelope().GetLeaseHandle())
				require.Equal(t, l.ParentLeases, r.GetEnvelope().GetParentLeases())
			} else {
				require.Nil(t, r)
				wantFailure{code: codes.Internal}.wire(t, err, trailer)
			}
			require.Equal(t, []byte(canary), l.Material["token"], "the host owns the original material")
		})
	}
	for _, part := range []string{"primary", "parent"} {
		t.Run("new-ref-during-export/"+part, func(t *testing.T) {
			l := callbackTestLease()
			l.Handle, l.ParentLeases = []byte("lease"), [][]byte{[]byte("parent"), []byte("later")}
			value.Store(&l)
			ref := string(l.Handle)
			if part == "parent" {
				ref = string(l.ParentLeases[1])
			}
			type install struct {
				end func()
				err error
			}
			installed := make(chan install, 1)
			onCredentialSpanEnd(t, trace.SpanKindServer, pb.CredentialHost_Get_FullMethodName, func() {
				end, err := begin("during-export", ref)
				installed <- install{end: end, err: err}
			})
			ctx, cancel := context.WithTimeout(t.Context(), testWatchdog)
			defer cancel()
			var trailer metadata.MD
			r, err := raw.Get(ctx, serverSourceRequest(), grpc.Trailer(&trailer))
			a := awaitValue(t, installed, "distinct operation installed during export")
			require.NoError(t, a.err)
			defer a.end()
			require.Nil(t, r)
			wantFailure{code: codes.Internal}.wire(t, err, trailer)
		})
	}
}

func TestRawHostGetValidatesFinalInterceptedLease(t *testing.T) {
	for _, change := range []string{
		"healthy", "version", "reserved-empty-tenant", "nested-unknown", "hidden-material", "ttl", "replacement-ttl",
	} {
		for _, during := range []bool{false, true} {
			if during && (change == "healthy" || change == "replacement-ttl") {
				continue // Check the live control once; replacements are detached before export.
			}
			phase := "before-export"
			if during {
				phase = "during-export"
			}
			t.Run(change+"/"+phase, func(t *testing.T) { checkInterceptedHostGet(t, change, during) })
		}
	}
}

type interceptedGetFrame struct {
	reply    *pb.LeaseReply
	detached [][]byte
}

func checkInterceptedHostGet(t *testing.T, change string, during bool) {
	t.Helper()
	const method = pb.CredentialHost_Get_FullMethodName
	clock := timeutil.NewFakeClock()
	cache := callbackTestLease()
	cache.ParentLeases = [][]byte{[]byte("parent-" + canary)}
	middlewareBytes := []byte("middleware-" + canary)
	held := make(chan interceptedGetFrame, 1)
	edit := func(r *pb.LeaseReply) {
		switch change {
		case "version":
			r.Version++
		case "reserved-empty-tenant":
			r.Envelope.Tenant = proto.String("")
		case "nested-unknown":
			// Encode another, otherwise valid parent invisible to GetParentLeases.
			r.GetEnvelope().ProtoReflect().SetUnknown(extraHostField(10, serverSourceRequest().GetSourceRef()))
		case "hidden-material":
			// A valid encoded map entry need not be visible to GetFields.
			entry := append(extraHostField(1, []byte("extra")), extraHostField(2, []byte(canary))...)
			r.GetMaterial().ProtoReflect().SetUnknown(extraHostField(1, entry))
		case "ttl", "replacement-ttl":
			r.Envelope.Expiry = toExpiry(Until(clock.Now().Add(time.Hour)))
			r.Envelope.MaxTtl = duration(time.Second)
		}
	}
	intercept := func(ctx context.Context, in any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
		out, err := next(ctx, in)
		if err != nil || info.FullMethod != method {
			return out, err
		}
		r, ok := out.(*pb.LeaseReply)
		if !ok || r == nil {
			return nil, classError(codes.Internal)
		}
		detached := ownershipBytes(r)
		if change == "replacement-ttl" {
			r = proto.CloneOf(r)
			r.Material.Fields["token"] = middlewareBytes
		}
		if !during {
			edit(r)
		}
		held <- interceptedGetFrame{reply: r, detached: detached}
		return r, nil
	}
	host := &callbackTestHost{get: func(context.Context, []byte) (Lease, error) { return cache, nil }}
	var current atomic.Pointer[ownershipAttempt]
	f, _ := serverCallbackFixture(t, clock, host, intercept, grpc.StatsHandler(ownershipStats{method, &current}))
	attempt := &ownershipAttempt{done: make(chan struct{})}
	current.Store(attempt)
	entered, release := holdServerRefusal(t, method)
	defer release()
	done := make(chan refusalWireResult, 1)
	c := serverRefusalCase{method: method, request: serverSourceRequest()}
	go func() { done <- c.raw(t.Context(), f.manager.callbackClient().conn) }()
	span := awaitValue(t, entered, "Get reached the synchronous server exporter")
	frame := awaitValue(t, held, "intercepted Get returned its lease")
	want := codes.DataLoss
	if change == "healthy" {
		want = codes.OK
	}
	atExport := want
	if during {
		atExport = codes.OK
	}
	require.Equal(t, []attribute.KeyValue{attribute.Int(codeAttribute, int(atExport))}, span.Attributes())
	if during {
		edit(frame.reply)
	}
	release()
	wire := awaitValue(t, done, "actual raw Get frame or refusal")
	awaitSignal(t, attempt.done, "matching Get handler completed")
	if want == codes.OK {
		require.True(t, wire.frame)
		require.Same(t, frame.reply, attempt.sent, "an unchanged intercepted lease needs no second clone")
		for i, b := range ownershipBytes(frame.reply) {
			require.Same(t, &frame.detached[i][0], &b[0])
		}
	} else {
		wire.check(t, want)
		require.True(t, erasedServerBytes(frame.detached), "abandoned SDK bytes survived final refusal")
	}
	require.Equal(t, testMaterial(), cache.Material, "the host still owns its original material")
	require.Equal(t, []byte("lease-"+canary), cache.Handle)
	require.Equal(t, []byte("parent-"+canary), cache.ParentLeases[0])
	require.Equal(t, []byte("middleware-"+canary), middlewareBytes)
}

func TestRawHostAdmitsInterceptedAcknowledgements(t *testing.T) {
	for _, method := range []string{pb.CredentialHost_Invalidate_FullMethodName, pb.CredentialHost_Prompt_FullMethodName} {
		for _, phase := range []string{"healthy", "before-export", "during-export", "wrong-message"} {
			t.Run(method+"/"+phase, func(t *testing.T) { checkHostAcknowledgement(t, method, phase) })
		}
	}
}

func checkHostAcknowledgement(t *testing.T, method, phase string) {
	t.Helper()
	held := make(chan proto.Message, 1)
	mutate := func(msg proto.Message) {
		switch r := msg.(type) {
		case *pb.Version:
			r.Version++
		case *pb.PromptReply:
			r.Disposition = canary
		}
	}
	intercept := func(ctx context.Context, in any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
		out, err := next(ctx, in)
		if err != nil || info.FullMethod != method {
			return out, err
		}
		msg, ok := out.(proto.Message)
		if !ok {
			return nil, classError(codes.Internal)
		}
		switch phase {
		case "wrong-message":
			msg = &pb.Features{Version: contract.CredentialWire} // Wire-compatible with a Version, but not this RPC's reply.
		case "before-export":
			mutate(msg)
		}
		held <- msg
		return msg, nil
	}
	host := &callbackTestHost{
		invalidate: func(context.Context, []byte, []byte, uint64, RejectionReason) error { return nil },
		prompt:     func(context.Context, string, Prompt) (PromptDisposition, error) { return PromptPresented, nil },
	}
	f, _ := serverCallbackFixture(t, timeutil.NewFakeClock(), host, intercept)
	req := serverRefusalCase{method: method, request: &pb.Rejection{Version: contract.CredentialWire,
		SourceRef: serverSourceRequest().GetSourceRef(), LeaseHandle: []byte("lease"),
		Revision: 1, Reason: string(TargetRejected)}}
	if method == pb.CredentialHost_Prompt_FullMethodName {
		issuer := &pb.Issuer{InteractionKinds: []string{string(KindApprovalPending)}}
		end, err := f.client.scopes.beginOperation(t.Context(), "acknowledge", issuer, nil, false)
		require.NoError(t, err)
		defer end()
		req.request = promptFrame("acknowledge", ApprovalPendingPrompt{})
	}
	entered, resume := holdServerRefusal(t, method)
	defer resume()
	result := make(chan refusalWireResult, 1)
	go func() { result <- req.raw(t.Context(), f.manager.callbackClient().conn) }()
	span := awaitValue(t, entered, "acknowledgement reached its server span")
	msg := awaitValue(t, held, "middleware supplied the outgoing acknowledgement")
	before := codes.OK
	if phase == "before-export" || phase == "wrong-message" {
		before = codes.DataLoss
	}
	require.Equal(t, []attribute.KeyValue{attribute.Int(codeAttribute, int(before))}, span.Attributes())
	if phase == "during-export" {
		mutate(msg)
	}
	resume()
	wire := awaitValue(t, result, "raw callback acknowledgement")
	if phase == "healthy" {
		require.True(t, wire.frame)
	} else {
		wire.check(t, codes.DataLoss)
	}
}

func TestRawServersRefuseLeaseAtLocalDeliveryExpiry(t *testing.T) {
	for _, method := range []string{pb.CredentialHost_Get_FullMethodName, pb.CredentialPlugin_Issue_FullMethodName,
		pb.CredentialPlugin_Renew_FullMethodName} {
		t.Run(method, func(t *testing.T) {
			clock := timeutil.NewFakeClock()
			expires := Until(clock.Now().Add(time.Minute))
			var call serverOwnershipCall
			var original []byte
			if method == pb.CredentialHost_Get_FullMethodName {
				l := callbackTestLease()
				l.Expiry = expires
				original = l.Material["token"]
				_, raw := serverCallbackFixture(t, clock, &callbackTestHost{get: func(context.Context, []byte) (Lease, error) {
					return l, nil
				}}, nil)
				call = func(ctx context.Context, opts ...grpc.CallOption) (proto.Message, error) {
					return raw.Get(ctx, serverSourceRequest(), opts...)
				}
			} else {
				opts := testOpts(clock)
				issued := Issued(testMaterial(), expires)
				original = issued.Material["token"]
				opts.Issuers[0].Issue = func(context.Context, IssueRequest) (IssueResult, error) { return issued, nil }
				opts.Issuers[0].Renew = func(context.Context, LeaseOperation) (IssueResult, error) { return issued, nil }
				f := newFixture(t, clock, opts, fixtureConfig{bound: true})
				call = func(ctx context.Context, opts ...grpc.CallOption) (proto.Message, error) {
					if method == pb.CredentialPlugin_Renew_FullMethodName {
						return f.wire.Renew(ctx, toOperation(testOperation()), opts...)
					}
					return f.wire.Issue(ctx, &pb.IssueRequest{Version: contract.CredentialWire, IssuerId: fixtureIssuer,
						CandidateKey: "candidate", OperationId: "expiry"}, opts...)
				}
			}
			ctx, cancel := context.WithTimeout(t.Context(), testWatchdog)
			defer cancel()
			first, err := call(ctx)
			require.NoError(t, err)
			require.NotNil(t, first)
			exported := make(chan struct{}, 1)
			onCredentialSpanEnd(t, trace.SpanKindServer, method, func() { clock.Advance(time.Minute); exported <- struct{}{} })
			var trailer metadata.MD
			late, err := call(ctx, grpc.Trailer(&trailer))
			awaitSignal(t, exported, "clock advanced to exact lease expiry")
			require.Nil(t, late)
			wantFailure{code: codes.DataLoss}.wire(t, err, trailer)
			require.Equal(t, []byte(canary), original)
		})
	}
}

// Delay only the asynchronous cancellation callback. Sample the real lifetime
// and replace its actual SourceSet just after that sample. The pinned context
// is now stale even though the native child has not observed cancellation yet.
type beforeWatchDispatch struct {
	context.Context
	armed    atomic.Bool
	withdraw func()
	release  <-chan struct{}
}

func (*beforeWatchDispatch) Value(any) any { return nil } // Do not unwrap the parent's AfterFunc implementation.

func (p *beforeWatchDispatch) AfterFunc(f func()) func() bool {
	p.armed.Store(true)
	return context.AfterFunc(p.Context, func() { <-p.release; f() })
}

func (p *beforeWatchDispatch) Err() error {
	err := p.Context.Err()
	if p.armed.Swap(false) {
		p.withdraw()
	}
	return err
}

func TestHostWatchRefusesRetiredPinBeforeNativeEntry(t *testing.T) {
	var calls atomic.Int32
	host := &callbackTestHost{watch: func(context.Context, []byte) (Replacement, ReplacementStream, error) {
		calls.Add(1)
		return Replacement{}, nil, ErrAccessRequired
	}}
	f, raw := serverCallbackFixture(t, timeutil.NewFakeClock(), host, nil)
	ctx, cancel := context.WithTimeout(t.Context(), testWatchdog)
	defer cancel()
	req := serverSourceRequest()
	first, err := raw.Watch(ctx, req)
	require.NoError(t, err)
	_, err = recvBoundWatch(t, first, "live native Watch refusal")
	wantFailure{code: codes.PermissionDenied, kind: ErrAccessRequired}.wire(t, err, first.Trailer())
	require.Equal(t, int32(1), calls.Load())

	release := make(chan struct{})
	defer close(release)
	withdrawn := make(chan error, 1)
	pin := f.client.scopes.lookup(req.GetSourceRef(), true)
	require.NotNil(t, pin)
	f.client.scopes.mu.Lock()
	pin.life = &beforeWatchDispatch{Context: pin.life, release: release, withdraw: func() {
		withdrawn <- f.client.AttachSources(ctx, sourceConnection, 2, nil)
	}}
	f.client.scopes.mu.Unlock()
	w, err := raw.Watch(ctx, req)
	require.NoError(t, err)
	item, err := recvBoundWatch(t, w, "stale Watch without native dispatch")
	require.NoError(t, awaitValue(t, withdrawn, "replacement after Watch pinned its source"))
	require.Nil(t, item)
	wantFailure{code: codes.PermissionDenied}.wire(t, err, w.Trailer())
	require.Equal(t, int32(1), calls.Load(), "the asynchronous child cancellation is not the installation fence")
}

func TestRawIssuerReplyKeepsOriginalTTLWindow(t *testing.T) {
	methods := []string{pb.CredentialPlugin_Issue_FullMethodName, pb.CredentialPlugin_Renew_FullMethodName}
	for _, method := range methods {
		for _, change := range []string{"healthy", "request-limit", "reply-limit", "unchanged-at-expiry"} {
			name := method[strings.LastIndexByte(method, '/')+1:]
			t.Run(name+"/"+change, func(t *testing.T) { checkRawIssuerWindow(t, method, change) })
		}
	}
}

func delayIssuerReply(clock *timeutil.FakeClock, start time.Time, method, change string) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, in any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
		if info.FullMethod != method {
			return next(ctx, in)
		}
		if change == "request-limit" {
			// Mutate the same decoded duration, not just the pointer to it.
			req, ok := in.(interface{ GetMaxTtl() *durationpb.Duration })
			if !ok || req.GetMaxTtl() == nil {
				return nil, classError(codes.Internal)
			}
			req.GetMaxTtl().Seconds = 120
		}
		out, err := next(ctx, in)
		if err != nil {
			return nil, err
		}
		r, ok := out.(*pb.IssueResult)
		if !ok {
			return nil, classError(codes.Internal)
		}
		issued := r.GetIssued()
		if !proto.Equal(issued.GetExpiry(), toExpiry(Until(start.Add(time.Minute)))) {
			return nil, classError(codes.Internal)
		}
		if change == "unchanged-at-expiry" {
			clock.Advance(time.Minute)
		} else {
			clock.Advance(10 * time.Second)
			if change != "healthy" {
				// 55 seconds remain, but expiry exceeds the original 60-second horizon.
				issued.Expiry = toExpiry(Until(start.Add(65 * time.Second)))
			}
		}
		return out, nil
	}
}

func checkRawIssuerWindow(t *testing.T, method, change string) {
	t.Helper()
	clock := timeutil.NewFakeClock()
	start := clock.Now()
	opts := leaseOutputOpts(clock, true, func(string) IssueResult {
		lease := Issued(testMaterial(), Until(start.Add(time.Minute)))
		if change == "reply-limit" {
			lease.MaxTTL = time.Minute
		}
		return lease
	})
	cfg := fixtureConfig{bound: true, interceptor: delayIssuerReply(clock, start, method, change)}
	f := newFixture(t, clock, opts, cfg)
	recorder := installRPCRecorder(t)
	ctx, cancel := context.WithTimeout(t.Context(), testWatchdog)
	defer cancel()
	ttl := time.Minute
	if change == "reply-limit" {
		ttl *= 2 // Only the reply's own MaxTTL constrains this return.
	}
	var reply *pb.IssueResult
	var trailer metadata.MD
	var err error
	if method == pb.CredentialPlugin_Issue_FullMethodName {
		req := &pb.IssueRequest{Version: contract.CredentialWire, IssuerId: fixtureIssuer,
			CandidateKey: "candidate", OperationId: "attempt", MaxTtl: duration(ttl)}
		reply, err = f.wire.Issue(ctx, req, grpc.Trailer(&trailer))
	} else {
		req := toOperation(testOperation())
		req.MaxTtl = duration(ttl)
		reply, err = f.wire.Renew(ctx, req, grpc.Trailer(&trailer))
	}
	want := codes.DataLoss
	if change == "healthy" {
		require.NoError(t, err)
		require.Equal(t, testMaterial(), Material(reply.GetIssued().GetMaterial().GetFields()))
		require.True(t, proto.Equal(toExpiry(Until(start.Add(time.Minute))), reply.GetIssued().GetExpiry()))
		want = codes.OK
	} else {
		require.Nil(t, reply)
		wantFailure{code: want}.wire(t, err, trailer)
	}
	// A post-export-only check can fix the wire but not the span already exported.
	count := 0
	for _, span := range recorder.spans.GetSpans() {
		if span.Name == method[1:] && span.SpanKind == trace.SpanKindServer {
			require.Equal(t, credentialScope, span.InstrumentationScope.Name)
			require.Equal(t, []attribute.KeyValue{attribute.Int(codeAttribute, int(want))}, span.Attributes)
			count++
		}
	}
	require.Equal(t, 1, count)
}

// Inspect a positive lock wait on the specified delivery path. Elapsed time
// is only a watchdog; it never establishes that the publisher reached the lock.
func awaitDeliveryMutex(t *testing.T, lock, path string) {
	t.Helper()
	watchdog := time.After(testWatchdog)
	buf := make([]byte, 64<<10)
	for {
		n := runtime.Stack(buf, true)
		if n == len(buf) {
			buf = make([]byte, 2*len(buf))
		} else {
			for _, stack := range bytes.Split(buf[:n], []byte("\n\n")) {
				parked := bytes.Contains(stack, []byte("runtime_SemacquireRWMutexR(")) ||
					bytes.Contains(stack, []byte("sync.(*Mutex).lockSlow("))
				if parked && bytes.Contains(stack, []byte(lock)) && bytes.Contains(stack, []byte(path)) {
					return
				}
			}
		}
		select {
		case <-watchdog:
			t.Fatalf("%s did not block on %s", path, lock)
		default:
			runtime.Gosched()
		}
	}
}

func TestRawHostGetChecksExpiryAfterNamespaceContention(t *testing.T) {
	clock := timeutil.NewFakeClock()
	l := callbackTestLease()
	l.Expiry = Until(clock.Now().Add(time.Minute))
	host := &callbackTestHost{get: func(context.Context, []byte) (Lease, error) { return l, nil }}
	f, raw := serverCallbackFixture(t, clock, host, nil)
	ctx, cancel := context.WithTimeout(t.Context(), testWatchdog)
	defer cancel()
	control, err := raw.Get(ctx, serverSourceRequest())
	require.NoError(t, err)
	require.Equal(t, l.Material, Material(control.GetMaterial().GetFields()))
	wipeProtectedMessage(control)

	held, resume := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(resume) })
	defer release()
	wait := workerSignals(t)
	onCredentialSpanEnd(t, trace.SpanKindServer, pb.CredentialHost_Get_FullMethodName, func() {
		close(held)
		_ = wait(resume, "release successful Get export before namespace check")
	})
	done := make(chan error, 1)
	var reply *pb.LeaseReply
	var trailer metadata.MD
	go func() {
		var recvErr error
		reply, recvErr = raw.Get(ctx, serverSourceRequest(), grpc.Trailer(&trailer))
		done <- recvErr
	}()
	awaitSignal(t, held, "Get reached export with a live lease")
	f.client.scopes.mu.Lock()
	unlock := sync.OnceFunc(f.client.scopes.mu.Unlock)
	defer unlock()
	release()
	awaitDeliveryMutex(t, "sync.(*RWMutex).RLock(", "credential.(*hostServer).deliveryError(")
	clock.Advance(time.Minute)
	unlock()
	err = awaitValue(t, done, "raw Get after namespace contention at exact expiry")
	require.Nil(t, reply)
	wantFailure{code: codes.DataLoss}.wire(t, err, trailer)
	require.Equal(t, testMaterial(), l.Material)
}

type publicationScopeProbe struct {
	context.Context
	afterExport atomic.Bool
	pause       func()
}

func (p *publicationScopeProbe) Err() error {
	if p.afterExport.Swap(false) {
		p.pause()
	}
	return p.Context.Err()
}

func TestRawHostGetRechecksBindAfterTransportAdmission(t *testing.T) {
	lease := callbackTestLease()
	host := &callbackTestHost{get: func(context.Context, []byte) (Lease, error) { return lease, nil }}
	// Keep the real broker socket open until cleanup: its administrative
	// shutdown must not mask the handler's own status with Unavailable.
	native := make(chan error, 1)
	observe := func(ctx context.Context, in any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
		out, err := next(ctx, in)
		if info.FullMethod == pb.CredentialHost_Get_FullMethodName {
			native <- err
		}
		return out, err
	}
	f, raw := serverCallbackFixture(t, timeutil.NewFakeClock(), host, observe)
	req := serverSourceRequest()
	g := f.client.currentBind()
	require.NotNil(t, g)
	pin := f.client.scopes.lookup(req.GetSourceRef(), false)
	require.NotNil(t, pin)
	reached, release := make(chan struct{}), make(chan struct{})
	resume := sync.OnceFunc(func() { close(release) })
	defer resume()
	wait := workerSignals(t)
	probe := &publicationScopeProbe{Context: pin.life, pause: func() {
		close(reached)
		_ = wait(release, "allow host publication to take the bind lock")
	}}
	f.client.scopes.mu.Lock()
	pin.life = probe
	f.client.scopes.mu.Unlock()
	// The last deliveryError checks the actual channel first. Its next read
	// of this live scope is inside publish, just before it locks the bind.
	onCredentialSpanEnd(t, trace.SpanKindServer, pb.CredentialHost_Get_FullMethodName, func() {
		probe.afterExport.Store(true)
	})
	var reply *pb.LeaseReply
	var trailer metadata.MD
	done := make(chan error, 1)
	go func() {
		var err error
		reply, err = raw.Get(t.Context(), req, grpc.Trailer(&trailer))
		done <- err
	}()
	awaitSignal(t, reached, "last transport admission passed for the live Get")
	require.NoError(t, awaitValue(t, native, "successful native Get"))
	g.retire()
	resume()
	err := awaitValue(t, done, "raw Get fenced at locked publication")
	require.Nil(t, reply)
	wantFailure{code: codes.Unauthenticated}.wire(t, err, trailer)
	require.Equal(t, testMaterial(), lease.Material, "the host retains its original material")
}

func TestProtectedSendersRefuseOriginalRPCCanceledDuringExport(t *testing.T) {
	for _, method := range []string{pb.CredentialPlugin_Validate_FullMethodName, pb.CredentialHost_Get_FullMethodName} {
		t.Run(method, func(t *testing.T) {
			clock := timeutil.NewFakeClock()
			ends := make(chan context.CancelFunc, 1)
			interrupt := func(ctx context.Context, info *tap.Info) (context.Context, error) {
				if info.FullMethodName == method {
					call, cancel := context.WithCancel(ctx)
					ends <- cancel
					return call, nil
				}
				return ctx, nil
			}
			var rpc func() (proto.Message, error)
			var trailer metadata.MD
			if method == pb.CredentialPlugin_Validate_FullMethodName {
				f := configuredBrokerFixture(t, clock, testOpts(clock), brokerConfig{tap: interrupt})
				handshake(t, f.client)
				stop, err := f.client.ServeCredentials(t.Context(), rejectCallbacks{})
				require.NoError(t, err)
				defer stop()
				rpc = func() (proto.Message, error) {
					return f.wire.Validate(t.Context(), &pb.TypedMaterial{Version: contract.CredentialWire, TypeId: fixtureType,
						Material: &pb.Material{Fields: testMaterial()}}, grpc.Trailer(&trailer))
				}
			} else {
				host := &callbackTestHost{get: func(context.Context, []byte) (Lease, error) { return callbackTestLease(), nil }}
				_, raw := serverCallbackFixture(t, clock, host, nil, grpc.InTapHandle(interrupt))
				rpc = func() (proto.Message, error) {
					return raw.Get(t.Context(), serverSourceRequest(), grpc.Trailer(&trailer))
				}
			}
			reply, err := rpc()
			require.NoError(t, err)
			require.NotNil(t, reply)
			wipeProtectedMessage(reply)
			awaitValue(t, ends, "healthy original RPC")()
			// Only the server-side original RPC ends. The raw client, both
			// sockets, its bind, and its installation stay live.
			onCredentialSpanEnd(t, trace.SpanKindServer, method, func() { (<-ends)() })
			reply, err = rpc()
			require.Nil(t, reply)
			wantFailure{code: codes.Canceled}.wire(t, err, trailer)
		})
	}
}
