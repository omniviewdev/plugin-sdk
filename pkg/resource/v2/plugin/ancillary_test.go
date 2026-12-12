package plugin

import (
	"context"
	"fmt"
	"io"
	"testing"
	"time"

	"google.golang.org/grpc"

	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
)

type streamProvider struct {
	qualifiedProvider

	mode   string
	joined chan struct{}
}

func (p *streamProvider) Catalog(ctx context.Context, in resourcev2.CatalogRequest) (resourcev2.Catalog, error) {
	c, err := p.qualifiedProvider.Catalog(ctx, in)
	c.Types[0].Capabilities = append(
		c.Types[0].Capabilities,
		resourcev2.Capability{Operation: resourcev2.OperationAction, Scope: resourcev2.QueryScope{}},
	)
	return c, err
}

func (p *streamProvider) GetActions(
	context.Context,
	resourcev2.AccessRoute,
	string,
) ([]sdkaction.Descriptor, error) {
	return []sdkaction.Descriptor{{ID: "test", Scope: sdkaction.ScopeInstance, Effect: sdkaction.EffectRead, Streaming: true}}, nil
}

func (p *streamProvider) StreamAction(
	ctx context.Context,
	_ resourcev2.ActionRequest,
	out chan<- sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation],
) error {
	if p.joined != nil {
		defer close(p.joined)
	}
	switch p.mode {
	case "noReady":
		return nil
	case "failed":
		return resourcev2.NewError("UNAVAILABLE", "native establishment failed")
	case "earlyData":
		out <- sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation]{Type: "progress", Data: &resourcev2.Value{Kind: "string", String: "x"}}
		return nil
	}
	select {
	case out <- sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation]{Type: "ready"}:
	case <-ctx.Done():
		return ctx.Err()
	}
	if p.mode == "duplicate" {
		select {
		case out <- sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation]{Type: "ready"}:
		case <-ctx.Done():
			return ctx.Err()
		}
		return nil
	}
	if p.mode == "wait" {
		<-ctx.Done()
		return ctx.Err()
	}
	select {
	case out <- sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation]{Type: "complete", Data: &resourcev2.Value{Kind: "int64", Int: "9223372036854775807"}}:
	case <-ctx.Done():
		return ctx.Err()
	}
	return nil
}

func actionInput() resourcev2.ActionRequest {
	r := testGet()
	return resourcev2.ActionRequest{
		Route:     r.Route,
		Reference: r.Reference,
		Action:    "test",
		Input:     resourcev2.Value{Kind: "map", Map: map[string]resourcev2.Value{}},
	}
}

func TestActualGRPCActionReadiness(t *testing.T) {
	for _, tc := range []struct{ mode, code string }{{"valid", ""}, {"noReady", "INVALID_REQUEST"}, {"duplicate", "INVALID_REQUEST"}, {"earlyData", "INVALID_REQUEST"}, {"failed", "UNAVAILABLE"}} {
		t.Run(tc.mode, func(t *testing.T) {
			p := &streamProvider{mode: tc.mode}
			s := grpc.NewServer()
			RegisterServer(s, p)
			c := NewClient(pipe(t, s))
			out := make(chan sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation], 8)
			err := c.StreamAction(
				acceptedCatalogContext(context.Background(), t, c, actionInput().Route),
				actionInput(),
				out,
			)
			if resourcev2.ErrorCode(err) != tc.code {
				t.Fatalf("class %s want %s: %v", resourcev2.ErrorCode(err), tc.code, err)
			}
			if tc.mode == "valid" {
				assertValidActionEvents(t, out)
			}
			select {
			case _, ok := <-out:
				if !ok {
					t.Fatal("transport closed caller channel")
				}
			default:
			}
			out <- sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation]{Type: "caller-still-owns-channel"}
		})
	}
}

func TestActionCancellationJoinsProducer(t *testing.T) {
	p := &streamProvider{mode: "wait", joined: make(chan struct{})}
	s := grpc.NewServer()
	RegisterServer(s, p)
	c := NewClient(pipe(t, s))
	ctx, cancel := context.WithCancel(acceptedCatalogContext(context.Background(), t, c, actionInput().Route))
	out := make(chan sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation], 1)
	done := make(chan error, 1)
	go func() { done <- c.StreamAction(ctx, actionInput(), out) }()
	select {
	case v := <-out:
		if v.Type != "ready" {
			t.Fatal("missing readiness")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("readiness timeout")
	}
	cancel()
	select {
	case err := <-done:
		if testErrorClass(err) != "CANCELLED" {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("client did not stop")
	}
	select {
	case <-p.joined:
	case <-time.After(5 * time.Second):
		t.Fatal("native producer did not join")
	}
}

type browserProvider struct{ qualifiedProvider }

func (*browserProvider) ListConnections(context.Context) ([]types.Connection, error) {
	return []types.Connection{}, nil
}

func (*browserProvider) ScopeValues(context.Context, resourcev2.AccessRoute, string) ([]string, error) {
	return []string{"one", "two"}, nil
}

func (*browserProvider) UpdateConnection(_ context.Context, in types.Connection) (types.Connection, error) {
	return in, nil
}
func (*browserProvider) DeleteConnection(context.Context, string) error { return nil }
func (*browserProvider) WatchConnections(ctx context.Context, out chan<- []types.Connection) error {
	select {
	case out <- []types.Connection{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	return nil
}

func TestActualGRPCConnectionBrowser(t *testing.T) {
	s := grpc.NewServer()
	RegisterServer(s, &browserProvider{})
	c := NewClient(pipe(t, s))
	if _, err := c.ListConnections(context.Background()); err != nil {
		t.Fatal(err)
	}
	values, err := c.ScopeValues(
		acceptedCatalogContext(context.Background(), t, c, resourcev2.AccessRoute{Connection: "explicit"}),
		resourcev2.AccessRoute{Connection: "explicit"},
		"dimension",
	)
	if err != nil || len(values) != 2 {
		t.Fatalf("scope values: %v %v", values, err)
	}
	if _, err = c.UpdateConnection(context.Background(), types.Connection{}); err != nil {
		t.Fatal(err)
	}
	if err = c.DeleteConnection(context.Background(), "explicit"); err != nil {
		t.Fatal(err)
	}
	out := make(chan []types.Connection, 1)
	if err = c.WatchConnections(context.Background(), out); err != nil {
		t.Fatal(err)
	}
	if len(out) != 1 {
		t.Fatal("connection event missing")
	}
	<-out
	select {
	case _, ok := <-out:
		if !ok {
			t.Fatal("transport closed caller channel")
		}
	default:
	}
}

func assertValidActionEvents(t *testing.T, out <-chan sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation]) {
	t.Helper()
	if len(out) != 2 {
		t.Fatal("missing action events")
	}
	if (<-out).Type != "ready" {
		t.Fatal("first event not ready")
	}
	if (<-out).Data.Int != "9223372036854775807" {
		t.Fatal("exact action value lost")
	}
}

type eofClientConn struct {
	grpc.ClientConnInterface

	receiveErr error
}

func (c eofClientConn) NewStream(
	context.Context,
	*grpc.StreamDesc,
	string,
	...grpc.CallOption,
) (grpc.ClientStream, error) {
	return eofClientStream{receiveErr: c.receiveErr}, nil
}

type eofClientStream struct {
	grpc.ClientStream

	receiveErr error
}

func (eofClientStream) SendMsg(any) error { return nil }

func (eofClientStream) CloseSend() error { return nil }

func (s eofClientStream) RecvMsg(any) error { return s.receiveErr }

func TestWatchConnectionsWrappedEOF(t *testing.T) {
	client := NewClient(eofClientConn{receiveErr: fmt.Errorf("stream completed: %w", io.EOF)})
	out := make(chan []types.Connection, 1)
	if err := client.WatchConnections(context.Background(), out); err != nil {
		t.Fatalf("wrapped EOF must complete successfully: %v", err)
	}
	if len(out) != 0 {
		t.Fatal("EOF produced a connection event")
	}
	out <- []types.Connection{}
}
