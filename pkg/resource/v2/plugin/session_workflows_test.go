package plugin

import (
	"context"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"

	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
)

type observedSession struct {
	session      resourcev2.Session
	inconsistent bool
}
type workflowContextProvider struct {
	browserProvider

	mu   sync.Mutex
	seen map[string]observedSession
}

func (p *workflowContextProvider) GetActions(
	context.Context,
	resourcev2.AccessRoute,
	string,
) ([]sdkaction.Descriptor, error) {
	return []sdkaction.Descriptor{{ID: "test", Scope: sdkaction.ScopeInstance, Effect: sdkaction.EffectRead, Streaming: true}}, nil
}

func (p *workflowContextProvider) observe(ctx context.Context, method string) {
	s, _ := resourcev2.SessionFromContext(ctx)
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.seen == nil {
		p.seen = make(map[string]observedSession)
	}
	observation, exists := p.seen[method]
	if !exists {
		observation.session = s
	} else if observation.session.RequestID != s.RequestID || observation.session.RequesterID != s.RequesterID {
		observation.inconsistent = true
	}
	p.seen[method] = observation
}

func TestWorkflowObservationDoesNotAssumeRPCCount(t *testing.T) {
	p := &workflowContextProvider{}
	ctx := resourcev2.WithSession(
		context.Background(),
		resourcev2.Session{RequestID: "request", RequesterID: "requester"},
	)
	for range 64 {
		p.observe(ctx, "catalog")
	}
	p.observe(
		resourcev2.WithSession(
			context.Background(),
			resourcev2.Session{RequestID: "changed", RequesterID: "requester"},
		),
		"catalog",
	)
	p.observe(ctx, "catalog")
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.seen) != 1 || !p.seen["catalog"].inconsistent {
		t.Fatal("repeated observations must retain diagnostic inconsistency without a call-count budget")
	}
}

func (p *workflowContextProvider) Catalog(
	ctx context.Context,
	in resourcev2.CatalogRequest,
) (resourcev2.Catalog, error) {
	p.observe(ctx, "catalog")
	c, err := p.qualifiedProvider.Catalog(ctx, in)
	c.Types[0].Capabilities = append(
		c.Types[0].Capabilities,
		resourcev2.Capability{Operation: resourcev2.OperationAction, Scope: resourcev2.QueryScope{}},
	)
	return c, err
}

func (p *workflowContextProvider) ListConnections(ctx context.Context) ([]types.Connection, error) {
	p.observe(ctx, "browser")
	return []types.Connection{}, nil
}

func (p *workflowContextProvider) WatchConnections(ctx context.Context, _ chan<- []types.Connection) error {
	p.observe(ctx, "connectionStream")
	return nil
}

func (p *workflowContextProvider) LoadConnections(ctx context.Context) ([]types.Connection, error) {
	p.observe(ctx, "lifecycle")
	return []types.Connection{}, nil
}

func (p *workflowContextProvider) GetConnection(context.Context, string) (types.Connection, error) {
	return types.Connection{}, nil
}

func (p *workflowContextProvider) StartConnection(context.Context, string) (types.ConnectionStatus, error) {
	var out types.ConnectionStatus
	return out, nil
}

func (p *workflowContextProvider) StopConnection(context.Context, string) (types.Connection, error) {
	return types.Connection{}, nil
}

func (p *workflowContextProvider) CheckConnection(context.Context, string) (types.ConnectionStatus, error) {
	var out types.ConnectionStatus
	return out, nil
}

func (p *workflowContextProvider) StreamAction(
	ctx context.Context,
	_ resourcev2.ActionRequest,
	out chan<- sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation],
) error {
	p.observe(ctx, "actionStream")
	select {
	case out <- sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation]{Type: "ready"}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (p *workflowContextProvider) GetRelationships(
	context.Context,
	resourcev2.AccessRoute,
	string,
) ([]resourcev2.RelationshipDescriptor, error) {
	return []resourcev2.RelationshipDescriptor{testRelationship()}, nil
}

func (p *workflowContextProvider) ResolveRelationships(
	ctx context.Context,
	_ resourcev2.RelationshipResolutionRequest,
) ([]resourcev2.ResolvedRelationship, error) {
	p.observe(ctx, "relationships")
	return relationshipFixtureResults(), nil
}

func TestDiagnosticsCrossAncillaryLifecycleAndActionStreams(t *testing.T) {
	p := &workflowContextProvider{}
	s := grpc.NewServer()
	RegisterServer(s, p)
	c := NewClient(pipe(t, s))
	ctx := resourcev2.WithSession(
		context.Background(),
		resourcev2.Session{RequestID: "workflow-request", RequesterID: "diagnostic-requester"},
	)
	ctx = acceptedRelationshipContext(ctx, t, c, relationshipFixtureRequest())
	if _, err := c.ListConnections(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := c.LoadConnections(ctx); err != nil {
		t.Fatal(err)
	}
	if err := c.WatchConnections(ctx, make(chan []types.Connection, 1)); err != nil {
		t.Fatal(err)
	}
	if err := c.StreamAction(ctx, actionInput(), make(chan sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation], 2)); err != nil { // ready, then the SDK's complete
		t.Fatal(err)
	}
	if _, err := c.ResolveRelationships(ctx, relationshipFixtureRequest()); err != nil {
		t.Fatal(err)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for method, observation := range p.seen {
		if observation.inconsistent || observation.session.RequestID != "workflow-request" ||
			observation.session.RequesterID != "diagnostic-requester" {
			t.Fatalf("%s lost diagnostics", method)
		}
	}
	for _, method := range []string{"browser", "lifecycle", "connectionStream", "actionStream", "relationships"} {
		if _, found := p.seen[method]; !found {
			t.Fatalf("missing %s invocation", method)
		}
	}
}

func TestDiagnosticsCrossSourceSession(t *testing.T) {
	p := &sourcePinProvider{qualifiedProvider: qualifiedProvider{allowed: true}, seen: make(chan resourcev2.Session, 1)}
	s := grpc.NewServer()
	RegisterServer(s, p)
	c := NewClient(pipe(t, s))
	ctx := resourcev2.WithSession(context.Background(), resourcev2.Session{RequestID: "source-request", RequesterID: "not-a-principal"})
	ctx = acceptedCatalogContext(ctx, t, c, sourcePinRequest().Target.Route)
	stream, err := c.OpenSourceStream(ctx, sourcePinRequest())
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	if _, err = stream.Recv(); err != nil {
		t.Fatal(err)
	}
	select {
	case v := <-p.seen:
		if v.RequestID != "source-request" || v.RequesterID != "not-a-principal" {
			t.Fatal("source session lost diagnostics")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("source callback timeout")
	}
}
