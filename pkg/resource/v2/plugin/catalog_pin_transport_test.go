package plugin

import (
	"context"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"

	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
)

func TestCatalogPinSessionRoundTrip(t *testing.T) {
	ctx := resourcev2.WithCatalogRevision(context.Background(), "catalog/日本語\x00revision")
	outgoing, err := outgoingSession(ctx)
	if err != nil {
		t.Fatal(err)
	}
	md, _ := metadata.FromOutgoingContext(outgoing)
	incoming, err := incomingSession(metadata.NewIncomingContext(context.Background(), md), nil)
	if err != nil {
		t.Fatal(err)
	}
	got, ok := resourcev2.CatalogRevisionFromContext(incoming)
	if !ok || got != "catalog/日本語\x00revision" {
		t.Fatalf("pin lost: %q", got)
	}
}

func TestCatalogPinTypedDuplicateFailsClosed(t *testing.T) {
	ctx := metadata.NewOutgoingContext(context.Background(), metadata.Pairs(catalogRevisionMetadata, "same"))
	ctx = resourcev2.WithCatalogRevision(ctx, "same")
	if _, err := outgoingSession(ctx); resourcev2.ErrorCode(err) != "RESET_REQUIRED" {
		t.Fatalf("duplicate: %v", err)
	}
}

func TestCatalogPinRawMalformedAndMissingFailClosed(t *testing.T) {
	for _, values := range [][]string{nil, {"same", "same"}, {""}, {string([]byte{255})}, {strings.Repeat("x", 4097)}} {
		p := &qualifiedProvider{allowed: true}
		s := grpc.NewServer()
		RegisterServer(s, p)
		conn := pipe(t, s)
		ctx := metadata.NewOutgoingContext(context.Background(), metadata.MD{catalogRevisionMetadata: values})
		var out resourcepb.Response
		err := conn.Invoke(
			ctx,
			resourcepb.ResourceProvider_Call_FullMethodName,
			&resourcepb.Request{Version: contract.ResourceWire, Operation: &resourcepb.Request_Get{
				Get: &resourcepb.GetInput{Route: &resourcepb.AccessRoute{Connection: "explicit"}},
			}},
			&out,
		)
		if resourcev2.ErrorCode(domainError(err)) != "RESET_REQUIRED" {
			t.Fatalf("metadata %q: %v", values, err)
		}
		if p.calls.Load() != 0 {
			t.Fatal("invalid pin dispatched native resource Get")
		}
	}
}

func TestCatalogDiscoveryDoesNotRequirePin(t *testing.T) {
	p := &countProvider{}
	s := grpc.NewServer()
	RegisterServer(s, p)
	_, err := NewClient(
		pipe(t, s),
	).Catalog(context.Background(), resourcev2.CatalogRequest{Route: resourcev2.AccessRoute{Connection: "explicit"}})
	if err != nil {
		t.Fatal(err)
	}
}

type changingCatalogProvider struct {
	qualifiedProvider

	revision string
}

func (p *changingCatalogProvider) Catalog(
	ctx context.Context,
	in resourcev2.CatalogRequest,
) (resourcev2.Catalog, error) {
	catalog, err := p.qualifiedProvider.Catalog(ctx, in)
	catalog.Revision = p.revision
	return catalog, err
}

func (p *changingCatalogProvider) Get(ctx context.Context, in resourcev2.GetRequest) (resourcev2.Record, error) {
	result, err := p.qualifiedProvider.Get(ctx, in)
	p.revision = "changed"
	return result, err
}

func TestDirectProviderCatalogChangeRejectsResult(t *testing.T) {
	p := &changingCatalogProvider{qualifiedProvider: qualifiedProvider{allowed: true}, revision: "accepted"}
	s := grpc.NewServer()
	RegisterServer(s, p)
	c := NewClient(pipe(t, s))
	ctx := acceptedCatalogContext(context.Background(), t, c, testGet().Route)
	_, err := c.Get(ctx, testGet())
	if resourcev2.ErrorCode(err) != "RESET_REQUIRED" {
		t.Fatalf("changed catalog result escaped: %v", err)
	}
	if p.calls.Load() != 1 {
		t.Fatal("finite operation did not run exactly once")
	}
}

func TestDirectProviderStaleCatalogDoesNotDispatch(t *testing.T) {
	p := &changingCatalogProvider{qualifiedProvider: qualifiedProvider{allowed: true}, revision: "accepted"}
	s := grpc.NewServer()
	RegisterServer(s, p)
	c := NewClient(pipe(t, s))
	ctx := acceptedCatalogContext(context.Background(), t, c, testGet().Route)
	p.revision = "changed"
	_, err := c.Get(ctx, testGet())
	if resourcev2.ErrorCode(err) != "RESET_REQUIRED" {
		t.Fatalf("stale catalog dispatched: %v", err)
	}
	if p.calls.Load() != 0 {
		t.Fatal("stale finite operation dispatched")
	}
}

// movingCatalogActions is a provider whose catalog moves to another revision while its action runs.
type movingCatalogActions struct {
	scriptedActions

	moved atomic.Bool
}

func (p *movingCatalogActions) Catalog(ctx context.Context, in resourcev2.CatalogRequest) (resourcev2.Catalog, error) {
	catalog, err := p.scriptedActions.Catalog(ctx, in)
	if p.moved.Load() {
		catalog.Revision += "-moved"
	}
	return catalog, err
}

// The catalog admits an action before its producer runs. One that moves later says nothing of the work, which may have
// written before it is ready: its readiness, its events and its outcome still arrive.
func TestACatalogThatMovesDoesNotEndAStream(t *testing.T) {
	for _, tc := range []struct {
		name        string
		beforeReady bool
		returned    error
		want        []sdkaction.EventType
		code        string
	}{
		{
			"before ready", true, nil,
			[]sdkaction.EventType{sdkaction.EventReady, sdkaction.EventProgress, sdkaction.EventComplete}, "",
		},
		{
			"after ready, it succeeds", false, nil,
			[]sdkaction.EventType{sdkaction.EventReady, sdkaction.EventProgress, sdkaction.EventComplete}, "",
		},
		{
			"after ready, it fails", false, resourcev2.NewError("UNAVAILABLE", "The backend is unreachable."),
			[]sdkaction.EventType{sdkaction.EventReady, sdkaction.EventProgress, sdkaction.EventUnknown}, "",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &movingCatalogActions{}
			move := make(chan struct{})
			p.descriptors = []sdkaction.Descriptor{scriptedStreaming()}
			p.stream = func(
				ctx context.Context, _ resourcev2.ActionRequest,
				out chan<- sdkaction.Event[
					resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation,
				],
			) error {
				if tc.beforeReady {
					p.moved.Store(true)
				}
				if err := emit(ctx, out, readyEvent()); err != nil {
					return err
				}
				<-move
				p.moved.Store(true)
				if err := emit(ctx, out, progressEvent("working")); err != nil {
					return err
				}
				return tc.returned
			}
			s := grpc.NewServer()
			RegisterServer(s, p)
			l := startStream(t, NewClient(pipe(t, s)), scriptedRequest("stream", ""))
			var got []sdkaction.EventType
			if !tc.beforeReady {
				got = append(got, l.next(t).Type) // The host has the ready event before the catalog moves.
			}
			close(move)
			rest, err := l.finish(t)
			got = append(got, eventTypes(rest)...)
			if resourcev2.ErrorCode(err) != tc.code || !slices.Equal(got, tc.want) {
				t.Fatalf("events %v, err %v; want %v, code %q", got, err, tc.want, tc.code)
			}
			requireLastError(t, rest, tc.returned)
		})
	}
}

// requireLastError checks that the last event carries the producer's own error,
// when the producer returned one.
func requireLastError(
	t *testing.T,
	events []sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation],
	returned error,
) {
	t.Helper()
	if returned == nil {
		return
	}
	if len(events) == 0 || events[len(events)-1].Error == nil {
		t.Fatalf("events %v have no error at the end, want %v", events, returned)
	}
	if last := events[len(events)-1].Error; last.Code != resourcev2.ErrorCode(returned) {
		t.Fatalf("the stream ended with %v, want the producer's own %v", last, returned)
	}
}
