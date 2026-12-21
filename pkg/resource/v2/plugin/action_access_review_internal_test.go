package plugin

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"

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
		"a type":            func(r *resourcepb.AncillaryRequest) { r.Type = "opaque/type" },
		"an id":             func(r *resourcepb.AncillaryRequest) { r.Id = "x" },
		"a limit":           func(r *resourcepb.AncillaryRequest) { r.Limit = 1 },
		"a second target":   func(r *resourcepb.AncillaryRequest) { r.Get = &resourcepb.GetInput{} },
		"a connection body": func(r *resourcepb.AncillaryRequest) { r.ConnectionJson = []byte(`{}`) },
	} {
		request := &resourcepb.AncillaryRequest{
			Version: resourcev2.WireVersion, Operation: ancillaryActionAccess, Route: route, AccessJson: body,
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
		if resourcev2.ErrorCode(domainErrorOrNil(err)) != "INVALID_REQUEST" {
			t.Errorf("%s: %v", name, err)
		}
	}
	if p.asked.Load() != 0 {
		t.Fatalf("the provider was asked %d times", p.asked.Load())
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
