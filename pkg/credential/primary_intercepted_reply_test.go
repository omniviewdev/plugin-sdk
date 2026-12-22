package credential //nolint:testpackage // Inspect the authenticated sender independently of typed receipt.

import (
	"context"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	cw "github.com/omniviewdev/plugin-sdk/internal/credentialwire"
	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	"github.com/omniviewdev/plugin-sdk/pkg/utils/timeutil"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/credential"
)

const (
	fixedPrimaryIssuer   = "fixed"
	renewalPrimaryIssuer = "bearer-renewal"
	otherPrimaryType     = "registry.other/v1"
	primaryOverflowSecs  = 1 + int64(time.Duration(1<<63-1)/time.Second)
)

type primaryReplyEndpoint struct {
	*brokerFixture
	method      string
	attempt     atomic.Pointer[ownershipAttempt]
	validations atomic.Uint32
	material    Material
	state, poll []byte
	revision    uint64
}

func newPrimaryReplyEndpoint(t *testing.T, method string) *primaryReplyEndpoint {
	t.Helper()
	e := &primaryReplyEndpoint{method: method, material: testMaterial(),
		state: []byte("state-" + canary), poll: []byte("continuation-" + canary)}
	clock := timeutil.NewFakeClock()
	opts := leaseOutputOpts(clock, true, func(op string) IssueResult {
		if op == "pending" {
			return Pending{Handle: e.poll, RetryAfter: time.Second}
		}
		r := Issued(e.material, Until(clock.Now().Add(time.Minute)))
		r.IssuerPrivateState = e.state
		return r
	})
	validate := opts.Types[0].Validate
	opts.Types[0].Validate = func(ctx context.Context, m Material) error {
		e.validations.Add(1)
		return validate(ctx, m)
	}
	opts.Types[0].Import = func(context.Context, ImportRequest) (ImportResult, error) {
		// A healthy import may use a canonical type different from the importer.
		return ImportResult{Credentials: []CredentialDraft{{Key: "draft", Material: e.material,
			Metadata: Metadata{Type: TypeBearer, IdentityLabel: "robot"}}}, Connections: []ConnectionDraft{{
			Plugin: "images", Label: "registry", Slots: map[string]string{"registry": "draft"}}}}, nil
	}
	opts.Types = append(opts.Types, Type{ID: otherPrimaryType, Extends: TypeBearer, Validate: opts.Types[0].Validate,
		Describe: func(context.Context, Material) (Metadata, error) {
			return Metadata{Type: otherPrimaryType, IdentityLabel: "other"}, nil
		}})
	fixed := opts.Issuers[0]
	fixed.ID, fixed.Produces, fixed.Revocation = fixedPrimaryIssuer, TypeBearer, TTLBound
	fixed.Discover = OneCandidate("selected", Metadata{Type: TypeBearer, IdentityLabel: "fixed"})
	fixed.Renew, fixed.Revoke, fixed.Observe = nil, nil, nil
	renewing := fixed
	renewing.ID, renewing.Renew = renewalPrimaryIssuer, opts.Issuers[0].Renew
	opts.Issuers = append(opts.Issuers, fixed, renewing)
	intercept := func(ctx context.Context, in any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
		if a := e.attempt.Load(); a != nil && info.FullMethod == method {
			return a.apply(ctx, in, next)
		}
		return next(ctx, in)
	}
	cfg := brokerConfig{fixtureConfig: fixtureConfig{interceptor: intercept}, stats: ownershipStats{method, &e.attempt}}
	e.brokerFixture = configuredBrokerFixture(t, clock, opts, cfg)
	if method == pb.CredentialPlugin_AttachSources_FullMethodName {
		(&Plugin{Impl: e.manager}).bindCredentialSources(sourceController(t, func(context.Context) (*nativeConsumer, error) {
			return &nativeConsumer{}, nil
		}, nil))
	}
	handshake(t, e.client)
	stop, err := e.client.ServeCredentials(t.Context(), rejectCallbacks{})
	require.NoError(t, err)
	t.Cleanup(stop)
	return e
}

// Invalid original requests here are still strict v1 frames. Middleware repairs
// the same decoded object before invoking a genuine, successful native handler.
func redirectedPrimaryRequest(method, fault string, good proto.Message) proto.Message {
	bad := proto.Clone(good)
	switch r := bad.(type) {
	case *pb.TypedMaterial:
		if method == pb.CredentialPlugin_Validate_FullMethodName {
			r.Material.Fields = Material{"other": []byte(canary)}
		} else {
			r.TypeId = TypeBearer // No plugin-owned Describe handler.
		}
	case *pb.ImportRequest:
		r.TypeId = otherPrimaryType // Declared, but has no importer.
	case *pb.IssueRequest:
		if fault == "redirect-input" {
			r.Inputs = []*pb.Source{{Slot: "undeclared", SourceRef: []byte(canary)}}
		} else {
			r.IssuerId = "unknown"
		}
	case *pb.LeaseOperation:
		switch fault {
		case "redirect-ttl":
			r.MaxTtl = &durationpb.Duration{Seconds: primaryOverflowSecs}
		case "redirect-answer":
			r.ProtectedPromptAnswer = []byte(canary)
		default:
			r.IssuerId = fixedPrimaryIssuer // Does not renew, revoke or observe.
		}
	case *pb.SourceSet:
		r.Slots = []*pb.Source{{Slot: "undeclared", SourceRef: []byte(canary)}}
	}
	return bad
}

type interceptedPrimaryFrame struct {
	request, reply proto.Message
	owned          [][]byte // Keep byte aliases, not containers that the SDK may reset.
}

func primaryReplyBytes(reply proto.Message) [][]byte {
	switch r := reply.(type) {
	case *pb.IssueResult:
		if p := r.GetPending(); p != nil {
			return [][]byte{p.GetHandle()}
		}
		return ownershipBytes(r)[:2] // The token and the state: this endpoint negotiates no revocation handle.
	case *pb.ImportDrafts:
		return [][]byte{r.GetCredentials()[0].GetMaterial().GetFields()["token"]}
	default:
		return nil
	}
}

func (f interceptedPrimaryFrame) change(fault string) {
	if fault == "version" {
		m := f.reply.ProtoReflect()
		m.Set(m.Descriptor().Fields().ByName("version"), protoreflect.ValueOfUint32(contract.CredentialWire+1))
		return
	}
	switch r := f.reply.(type) {
	case *pb.Description:
		if q, ok := f.request.(*pb.TypedMaterial); ok {
			q.TypeId = otherPrimaryType // Both handlers exist. Only the original pin distinguishes them.
		}
		r.GetMetadata().TypeId = otherPrimaryType
	case *pb.Observation:
		if fault == "zero-time" {
			r.ObservedAt = timestamppb.New(time.Time{}) // Valid timestamp, not an observation.
		} else {
			r.Outcome = canary
		}
	case *pb.ImportDrafts:
		d := r.GetCredentials()[0]
		switch fault {
		case "draft-schema":
			d.GetMetadata().TypeId = TypeBasic // Same untouched bearer material, wrong schema.
		case "draft-binding":
			r.GetConnections()[0].GetSlotDraftKeys()["registry"] = "missing"
		case "frame-limit":
			// Individually legal fields, unique keys. Only the aggregate frame is oversized.
			m := &pb.Material{Fields: Material{"token": make([]byte, cw.MaxMaterialBytes)}}
			for i := range cw.MaxFrameBytes / cw.MaxMaterialBytes {
				r.Credentials = append(r.Credentials, &pb.CredentialDraft{LocalKey: strconv.Itoa(i),
					Metadata: d.GetMetadata(), Material: m})
			}
		}
	case *pb.IssueResult:
		switch fault {
		case "renewability":
			if q, ok := f.request.(*pb.IssueRequest); ok {
				q.IssuerId = fixtureIssuer // Only the replacement declaration implements Renew.
			}
			r.GetIssued().Renewable = true
		case "original-schema":
			switch q := f.request.(type) {
			case *pb.IssueRequest:
				q.IssuerId = fixtureIssuer
			case *pb.LeaseOperation:
				q.IssuerId = fixtureIssuer
			}
			// Legal for fixtureIssuer's declared subtype, not the original bearer producer.
			r.GetIssued().GetMaterial().GetFields()["payload"] = []byte(canary)
		case "hidden-material":
			// Wire-valid additional entry, invisible to the getters used for schema admission.
			entry := append(extraHostField(1, []byte("extra")), extraHostField(2, []byte(canary))...)
			r.GetIssued().GetMaterial().ProtoReflect().SetUnknown(extraHostField(1, entry))
		case "nil-oneof":
			r.Outcome = (*pb.IssueResult_Pending)(nil)
		case "retry-overflow":
			// Valid protobuf duration, not representable by the Go client.
			r.GetPending().RetryAfter = &durationpb.Duration{Seconds: primaryOverflowSecs}
		}
	}
}

func (e *primaryReplyEndpoint) exercise(t *testing.T, good proto.Message, fault string, during bool) {
	t.Helper()
	if r, ok := good.(*pb.SourceSet); ok {
		e.revision++ // Every genuine native attachment consumes its revision, even on a late refusal.
		r.BindingRevision = e.revision
	}
	wireReq := good
	redirect := strings.HasPrefix(fault, "redirect")
	if redirect {
		wireReq = redirectedPrimaryRequest(e.method, fault, good)
	}
	held := make(chan interceptedPrimaryFrame, 1)
	a := &ownershipAttempt{done: make(chan struct{}), apply: primaryIntercept(good, fault, during, redirect, held)}
	calls := e.validations.Load()
	e.attempt.Store(a)
	defer e.attempt.Store(nil)
	entered, release := holdServerRefusal(t, e.method)
	defer release()
	done := make(chan refusalWireResult, 1)
	c := serverRefusalCase{method: e.method, request: wireReq}
	go func() { done <- c.raw(t.Context(), e.conn) }()
	span := awaitValue(t, entered, "protected reply reached the synchronous server exporter")
	frame := awaitValue(t, held, "middleware returned its primary reply")
	want := codes.DataLoss
	switch fault {
	case "healthy":
		want = codes.OK
	case "frame-limit":
		want = codes.ResourceExhausted
	}
	atExport := want
	if during {
		atExport = codes.OK
		frame.change(fault)
	}
	release()
	wire := awaitValue(t, done, "raw primary DATA or terminal refusal")
	awaitSignal(t, a.done, "server completed this primary RPC")
	require.Equal(t, []attribute.KeyValue{attribute.Int(codeAttribute, int(atExport))}, span.Attributes())
	require.Empty(t, span.Events())
	require.Empty(t, span.Status().Description)
	if want == codes.OK {
		require.True(t, wire.frame)
		require.Same(t, frame.reply, a.sent, "healthy intercepted reply must not be cloned")
		for i, b := range primaryReplyBytes(a.sent) {
			require.True(t, sameBacking(b, frame.owned[i]), "healthy SDK backing changed")
		}
	} else {
		wire.check(t, want)
		if len(frame.owned) != 0 {
			require.True(t, erasedServerBytes(frame.owned), "abandoned native bytes survived refusal")
		}
	}
	if e.method == pb.CredentialPlugin_Validate_FullMethodName && fault != "wrong-type" {
		calls++ // Only the genuine Validate operation may invoke the author validator.
	}
	require.Equal(t, calls, e.validations.Load())
	require.Equal(t, testMaterial(), e.material)
	require.Equal(t, []byte("state-"+canary), e.state)
	require.Equal(t, []byte("continuation-"+canary), e.poll)
}

func primaryIntercept(good proto.Message, fault string, during, redirect bool, held chan<- interceptedPrimaryFrame,
) ownershipAction {
	return func(ctx context.Context, in any, next grpc.UnaryHandler) (any, error) {
		req, ok := in.(proto.Message)
		if !ok {
			return nil, classError(codes.Internal)
		}
		if fault == "wrong-type" {
			// No native reply to compare against. This encodes the very same bytes as a Version acknowledgement.
			wrong := &pb.Features{Version: contract.CredentialWire}
			held <- interceptedPrimaryFrame{request: req, reply: wrong}
			return wrong, nil
		}
		if redirect {
			proto.Reset(req)
			proto.Merge(req, good)
		}
		out, err := next(ctx, in)
		if err != nil {
			return nil, err
		}
		reply, ok := out.(proto.Message)
		if !ok {
			return nil, classError(codes.Internal)
		}
		frame := interceptedPrimaryFrame{req, reply, primaryReplyBytes(reply)}
		if !during && fault != "healthy" && !redirect {
			frame.change(fault)
		}
		held <- frame
		return reply, nil
	}
}

func TestRawPrimaryInterceptedReplies(t *testing.T) {
	material := &pb.TypedMaterial{Version: contract.CredentialWire, TypeId: fixtureType,
		Material: &pb.Material{Fields: testMaterial()}}
	issue := &pb.IssueRequest{Version: contract.CredentialWire, IssuerId: fixedPrimaryIssuer,
		OperationId: "issue", CandidateKey: "selected"}
	pending := proto.CloneOf(issue)
	pending.OperationId = "pending"
	op := toOperation(testOperation())
	renewal := proto.CloneOf(op)
	renewal.IssuerId = renewalPrimaryIssuer
	for _, tc := range []struct {
		name, method string
		req          proto.Message
		faults       []string
	}{
		{"Validate", pb.CredentialPlugin_Validate_FullMethodName, material, nil},
		{"Describe", pb.CredentialPlugin_Describe_FullMethodName, material, []string{"original-type"}},
		{"Import", pb.CredentialPlugin_Import_FullMethodName,
			&pb.ImportRequest{Version: contract.CredentialWire, TypeId: fixtureType, Document: []byte(canary)},
			[]string{"draft-schema", "draft-binding", "frame-limit"}},
		{"Issue", pb.CredentialPlugin_Issue_FullMethodName, issue,
			[]string{"renewability", "original-schema", "hidden-material", "redirect-input"}},
		{"IssuePending", pb.CredentialPlugin_Issue_FullMethodName, pending, []string{"retry-overflow", "nil-oneof"}},
		{"Renew", pb.CredentialPlugin_Renew_FullMethodName, renewal,
			[]string{"original-schema", "hidden-material", "redirect-answer"}},
		{"Revoke", pb.CredentialPlugin_Revoke_FullMethodName, op, []string{"zero-time", "outcome", "redirect-ttl"}},
		{"Observe", pb.CredentialPlugin_Observe_FullMethodName, op, []string{"zero-time", "outcome", "redirect-answer"}},
		{"AttachSources", pb.CredentialPlugin_AttachSources_FullMethodName,
			&pb.SourceSet{Version: contract.CredentialWire, ConnectionId: sourceConnection}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newPrimaryReplyEndpoint(t, tc.method)
			for _, fault := range append([]string{"healthy", "wrong-type", "redirect", "version"}, tc.faults...) {
				t.Run(fault+"/before-export", func(t *testing.T) { e.exercise(t, tc.req, fault, false) })
				if fault != "healthy" && fault != "wrong-type" && !strings.HasPrefix(fault, "redirect") {
					t.Run(fault+"/during-export", func(t *testing.T) { e.exercise(t, tc.req, fault, true) })
				}
			}
		})
	}
}
