package plugin

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
)

// A provider is never shown a target its pinned catalog does not hold, even when the route and the type name an
// action list the provider can answer.
func TestActionAccessAdmitsTheTargetBeforeTheProviderIsCalled(t *testing.T) {
	for name, mutate := range map[string]func(*resourcev2.ActionAccessRequest){
		"a provider the catalog does not hold": func(r *resourcev2.ActionAccessRequest) {
			r.Reference.Address.Provider = "elsewhere"
		},
		"a dimension the type does not declare": func(r *resourcev2.ActionAccessRequest) {
			r.Reference.Address.Scope = []resourcev2.ScopeEntry{{Dimension: "zone", Value: "north"}}
		},
		"a type the catalog does not hold": func(r *resourcev2.ActionAccessRequest) {
			r.Reference.Address.Type = "elsewhere"
		},
	} {
		t.Run(name, func(t *testing.T) {
			p := &accessProvider{answer: func(resourcev2.ActionAccessRequest) []resourcev2.ActionAccess {
				t.Error("the provider was asked")
				return nil
			}}
			c := NewClient(pipe(t, serverOf(p)))
			ctx := acceptedCatalogContext(t.Context(), t, c, testGet().Route)
			request := instanceAccessRequest("drop")
			mutate(&request)
			if _, err := c.ActionAccess(ctx, request); err == nil {
				t.Fatal("a target outside the catalog was answered")
			}
			if p.asked.Load() != 0 {
				t.Fatalf("the provider was asked %d times", p.asked.Load())
			}
		})
	}
}

// An actionAccess request is its route and its body: a second target, or any other member, is refused.
func TestActionAccessRefusesFieldsBesideItsBody(t *testing.T) {
	p := &accessProvider{answer: func(resourcev2.ActionAccessRequest) []resourcev2.ActionAccess {
		t.Error("the provider was asked")
		return nil
	}}
	conn := pipe(t, serverOf(p))
	ctx := acceptedCatalogContext(t.Context(), t, NewClient(conn), testGet().Route)
	body, err := resourcev2.EncodeActionAccessRequest(connectionAccessRequest("sync"))
	if err != nil {
		t.Fatal(err)
	}
	route, err := resourcev2.ToProtoAccessRoute(testGet().Route)
	if err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(*resourcepb.AncillaryRequest){
		"a type": func(r *resourcepb.AncillaryRequest) { r.Type = "opaque/type" },
		"an id":  func(r *resourcepb.AncillaryRequest) { r.Id = "x" },
		"an unknown field": func(r *resourcepb.AncillaryRequest) {
			r.ProtoReflect().SetUnknown([]byte{0xf8, 0x06, 0x01}) // Field 111, varint 1.
		},
		"a limit":           func(r *resourcepb.AncillaryRequest) { r.Limit = 1 },
		"a second target":   func(r *resourcepb.AncillaryRequest) { r.Get = &resourcepb.GetInput{} },
		"a connection body": func(r *resourcepb.AncillaryRequest) { r.ConnectionJson = []byte(`{}`) },
	} {
		request := &resourcepb.AncillaryRequest{
			Version: contract.ResourceWire, Operation: ancillaryActionAccess, Route: route, AccessJson: body,
		}
		mutate(request)
		callCtx, outErr := outgoingSession(announceFeatureExtensions(ctx))
		if outErr != nil {
			t.Fatal(outErr)
		}
		e := &envelope{message: &resourcepb.AncillaryResponse{}}
		err = conn.Invoke(callCtx, resourcepb.ResourceAncillary_Call_FullMethodName, request, e,
			grpc.MaxCallRecvMsgSize(MaxWireBytes), grpc.MaxCallSendMsgSize(MaxWireBytes))
		if err == nil {
			err = e.err
		}
		// The wire admission refuses an unknown field before the handler runs, with its own code.
		if err == nil || (name != "an unknown field" && resourcev2.ErrorCode(domainErrorOrNil(err)) != "INVALID_REQUEST") {
			t.Errorf("%s: %v", name, err)
		}
	}
	if p.asked.Load() != 0 {
		t.Fatalf("the provider was asked %d times", p.asked.Load())
	}
}

// endingAccessProvider ends the call's context from inside its handler, then returns what it was told to.
type endingAccessProvider struct {
	accessProvider

	end    context.CancelFunc
	result error
}

func (p *endingAccessProvider) ActionAccess(
	context.Context, resourcev2.ActionAccessRequest,
) ([]resourcev2.ActionAccess, error) {
	p.end()
	if p.result != nil {
		return nil, p.result
	}
	return []resourcev2.ActionAccess{{Action: "drop", State: resourcev2.AccessAllowed}}, nil
}

// A provider that returns after the call's context ended, with an answer or with an error, has timed out: nothing it
// said is an answer. The call is made on the server directly, so that the context ends without a timer.
func TestActionAccessAfterTheContextEndedIsNotAnAnswer(t *testing.T) {
	for name, result := range map[string]error{"an answer": nil, "an error": resourcev2.NewError("INTERNAL", "late")} {
		t.Run(name, func(t *testing.T) {
			p := &endingAccessProvider{result: result}
			base := acceptedCatalogContext(t.Context(), t, p, testGet().Route)
			ctx, cancel := context.WithCancel(metadata.NewIncomingContext(
				base, metadata.Pairs(featureExtensionsMetadata, thisSDKAnnounces)))
			defer cancel()
			p.end = cancel
			body, err := resourcev2.EncodeActionAccessRequest(instanceAccessRequest("drop"))
			if err != nil {
				t.Fatal(err)
			}
			route, err := resourcev2.ToProtoAccessRoute(testGet().Route)
			if err != nil {
				t.Fatal(err)
			}
			s := &ancillaryServer{owner: &server{impl: p}}
			out, err := s.actionAccessCall(ctx, &resourcepb.AncillaryRequest{
				Version: contract.ResourceWire, Operation: ancillaryActionAccess, Route: route, AccessJson: body,
			}, testGet().Route)
			if out != nil || !errors.Is(err, context.Canceled) {
				t.Fatalf("answered %v, %v after the context ended", out, err)
			}
		})
	}
}

// deadlineProvider records the deadline of the context its handler got.
type deadlineProvider struct {
	accessProvider

	deadline atomic.Pointer[time.Time]
}

func (p *deadlineProvider) ActionAccess(
	ctx context.Context, r resourcev2.ActionAccessRequest,
) ([]resourcev2.ActionAccess, error) {
	if at, ok := ctx.Deadline(); ok {
		p.deadline.Store(&at)
	}
	return p.accessProvider.ActionAccess(ctx, r)
}

// The call is bounded without any help from the caller, and a caller's shorter deadline wins. Nothing here waits.
func TestActionAccessIsBoundedByAFiniteTimeout(t *testing.T) {
	answer := func(resourcev2.ActionAccessRequest) []resourcev2.ActionAccess { return nil }
	p := &deadlineProvider{accessProvider: accessProvider{answer: answer}}
	c := NewClient(pipe(t, serverOf(p)))
	ctx := acceptedCatalogContext(t.Context(), t, c, testGet().Route)

	started := time.Now()
	if _, err := c.ActionAccess(ctx, instanceAccessRequest("drop")); err != nil {
		t.Fatal(err)
	}
	at := p.deadline.Load()
	if at == nil || at.After(started.Add(actionAccessTimeout+time.Second)) {
		t.Fatalf("the provider's deadline was %v for a call that began at %v", at, started)
	}

	short, cancel := context.WithTimeout(ctx, actionAccessTimeout/10)
	defer cancel()
	callerDeadline, _ := short.Deadline()
	p.deadline.Store(nil)
	if _, err := c.ActionAccess(short, instanceAccessRequest("drop")); err != nil {
		t.Fatal(err)
	}
	if at = p.deadline.Load(); at == nil || at.After(callerDeadline.Add(time.Second/10)) {
		t.Fatalf("the provider's deadline was %v, past the caller's %v", at, callerDeadline)
	}
}
