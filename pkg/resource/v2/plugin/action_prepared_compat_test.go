package plugin

import (
	"context"
	"slices"
	"sync/atomic"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"

	"github.com/omniviewdev/plugin-sdk/internal/actionoutcome"
	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
)

func TestPreparedActionFeatureRequiresAnnouncement(t *testing.T) {
	s := grpc.NewServer()
	RegisterServer(s, &countProvider{})
	conn := pipe(t, s)
	old := rawFeatures(t, conn, v037Announces)
	if !slices.Contains(old, resourcev2.FeatureActionCancellation) || slices.Contains(old, resourcev2.FeaturePreparedActions) {
		t.Fatalf("v0.37 announcement received %v", old)
	}
	if current := rawFeatures(t, conn, thisSDKAnnounces); !slices.Contains(current, resourcev2.FeaturePreparedActions) {
		t.Fatalf("current announcement received %v, want prepared support", current)
	}
}

func TestPreparedActionsRefuseV037PeerWithoutDispatch(t *testing.T) {
	testPreparedLanes(t, func(t *testing.T, streaming bool) {
		p := &preparedActionProvider{descriptor: preparedDescriptor(sdkaction.ScopePlugin, streaming)}
		var calls preparedRPCs
		s := calls.server(func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
			if in, ok := req.(*resourcepb.Request); ok && in.GetFeatures() != nil {
				// A v0.37 peer ignores the new extension and negotiates its existing traits.
				md, _ := metadata.FromIncomingContext(ctx)
				md = md.Copy()
				md.Set(featureExtensionsMetadata, v037Announces)
				ctx = metadata.NewIncomingContext(ctx, md)
			}
			return next(ctx, req)
		})
		RegisterServer(s, p)
		c := NewClient(pipe(t, s))
		ctx, cancel := context.WithTimeout(t.Context(), scopeWatchGuard)
		defer cancel()
		in, key := preparedRequest(p.descriptor)
		actions, err := c.GetActions(ctx, in.Route, key)
		if err != nil || len(actions) != 1 {
			t.Fatalf("discovery = %v, %v", actions, err)
		}
		calls.assertCalls(t, preparedCalls{unary: 1})
		in.ExpectedDescriptor = &actions[0]
		assertRefused := func() {
			t.Helper()
			got := runPreparedAction(ctx, c, in, resourcev2.ResourceType{}, streaming)
			if resourcev2.ErrorCode(got.err) != "UNSUPPORTED" || actionoutcome.IsUnknown(got.err) || p.executions.Load() != 0 {
				t.Fatalf("unnegotiated dispatch reached its peer: %v; executions=%d", got.err, p.executions.Load())
			}
			calls.assertCalls(t, preparedCalls{})
		}
		assertRefused()
		features, err := c.Features(ctx)
		if err != nil || !features.Has(resourcev2.FeatureActionCancellation) || features.Has(resourcev2.FeaturePreparedActions) {
			t.Fatalf("negotiated v0.37 traits = %v, %v", features, err)
		}
		calls.assertCalls(t, preparedCalls{unary: 1, features: 1})
		assertRefused()

		if streaming {
			err = c.StreamAction(ctx, in, make(chan preparedTestEvent, 4))
		} else {
			_, err = c.Action(ctx, in)
		}
		if err != nil || p.executions.Load() != 1 {
			t.Fatalf("cold action on v0.37: err=%v, executions=%d", err, p.executions.Load())
		}
	})
}

func TestActionDiscoveryDoesNotMaskFeatureNegotiationErrors(t *testing.T) {
	p := &preparedActionProvider{descriptor: preparedDescriptor(sdkaction.ScopeInstance, false)}
	var calls preparedRPCs
	s := calls.server(func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
		if in, ok := req.(*resourcepb.Request); ok && in.GetFeatures() != nil {
			return nil, rpcError(unsupported("feature negotiation unavailable"))
		}
		return next(ctx, req)
	})
	RegisterServer(s, p)
	c := NewClient(pipe(t, s))
	in, _ := preparedRequest(p.descriptor)
	ctx, cancel := context.WithTimeout(t.Context(), scopeWatchGuard)
	defer cancel()
	ctx = acceptedCatalogContext(ctx, t, p, in.Route)
	if _, err := c.Features(ctx); resourcev2.ErrorCode(err) != "UNSUPPORTED" {
		t.Fatalf("feature negotiation error = %v", err)
	}
	d, err := resourcev2.ResolveActionDescriptor(ctx, c, in, false)
	if err != nil || d == nil || d.ID != in.Action || d.ParamsSchema == nil {
		t.Fatalf("failed feature negotiation hid a valid descriptor: %v, %v", d, err)
	}
	calls.assertCalls(t, preparedCalls{unary: 2, features: 1})
}

func preparedRegion(region string) resourcev2.QueryScope {
	regions := []string{region}
	return resourcev2.QueryScope{{Dimension: "region", Match: resourcev2.ScopeOneOf, Values: &regions}}
}

type preparedScopedProvider struct {
	*resourcev2.Controller[string]
	advertised sdkaction.Descriptor
	retainPin  atomic.Bool
}

func (p *preparedScopedProvider) GetActions(ctx context.Context, route resourcev2.AccessRoute, key string) ([]sdkaction.Descriptor, error) {
	if p.retainPin.Load() {
		return []sdkaction.Descriptor{p.advertised}, nil
	}
	return p.Controller.GetActions(ctx, route, key)
}

func TestPreparedActionChecksPublicMembershipAndExactTypedScope(t *testing.T) {
	testPreparedLanes(t, func(t *testing.T, streaming bool) {
		d := preparedDescriptor(sdkaction.ScopeType, streaming)
		var changed atomic.Bool
		var executed atomic.Int32
		registration := func(region string, d sdkaction.Descriptor) resourcev2.Registration[string] {
			return resourcev2.Registration[string]{
				Type: testGet().Reference.Address.Type, Scope: preparedRegion(region), Actions: []sdkaction.Descriptor{d},
				Action: func(context.Context, *string, resourcev2.ActionRequest) (resourcev2.Value, error) {
					executed.Add(1)
					return preparedValue(), nil
				},
				StreamAction: func(ctx context.Context, _ *string, _ resourcev2.ActionRequest, out chan<- preparedTestEvent) error {
					executed.Add(1)
					value := preparedValue()
					return emitAll(ctx, out, readyEvent(), preparedTestEvent{Type: sdkaction.EventComplete, Data: &value})
				},
			}
		}
		base := &streamProvider{}
		controller, err := resourcev2.NewController(resourcev2.Config[string]{
			Catalog: func(ctx context.Context, in resourcev2.CatalogRequest) (resourcev2.Catalog, error) {
				catalog, err := base.Catalog(ctx, in)
				catalog.Types[0].QueryDimensions = []resourcev2.Dimension{{Name: "region"}}
				catalog.Types[0].Capabilities[0].Scope = resourcev2.QueryScope{{Dimension: "region", Match: resourcev2.ScopeAny}}
				return catalog, err
			},
			Registrations: []resourcev2.Registration[string]{registration("west", d)},
			ResolveRegistration: func(context.Context, resourcev2.AccessRoute, string) (resourcev2.Registration[string], error) {
				east := d
				if changed.Load() {
					east.Effect = sdkaction.EffectWrite
				}
				return registration("east", east), nil
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := controller.Close(); err != nil {
				t.Error(err)
			}
		})
		p := &preparedScopedProvider{Controller: controller, advertised: d}
		var calls preparedRPCs
		s := calls.server()
		RegisterServer(s, p)
		c := NewClient(pipe(t, s))
		baseCtx, cancel := context.WithTimeout(t.Context(), scopeWatchGuard)
		defer cancel()
		ctx, in, typ := discoverPreparedAction(t, baseCtx, c, d)
		calls.assertCalls(t, preparedCalls{unary: 3, features: 1})
		in.TypeTarget.Scope = preparedRegion("west")
		if result := runPreparedAction(ctx, c, in, typ, streaming); result.err != nil || executed.Load() != 1 {
			t.Fatalf("initial typed action = %v, executions = %d", result.err, executed.Load())
		}
		calls.assertCalls(t, onePreparedCall(streaming))

		changed.Store(true)
		current, err := controller.Catalog(baseCtx, resourcev2.CatalogRequest{Route: in.Route})
		revision, _ := resourcev2.CatalogRevisionForRouteFromContext(ctx, in.TypeTarget.Provider, in.Route)
		if err != nil || current.Revision != revision {
			t.Fatalf("scope-only descriptor change moved catalog revision: %q, want %q, %v", current.Revision, revision, err)
		}
		assertReset := func(reason string) {
			t.Helper()
			result := runPreparedAction(ctx, c, in, typ, streaming)
			if resourcev2.ErrorCode(result.err) != "RESET_REQUIRED" || actionoutcome.IsUnknown(result.err) || len(result.events) != 0 || executed.Load() != 1 {
				t.Fatalf("%s: err=%v, events=%v, executions=%d", reason, result.err, eventTypes(result.events), executed.Load())
			}
			calls.assertCalls(t, onePreparedCall(streaming))
		}
		assertReset("public discovery omitted the conflicted ID despite an unchanged west registration")
		p.retainPin.Store(true)
		in.TypeTarget.Scope = preparedRegion("east")
		assertReset("the public pin was unchanged but the selected east registration differed")
		p.retainPin.Store(false)

		in.TypeTarget.Scope = preparedRegion("west")
		in.ExpectedDescriptor, in.OperationID = nil, ""
		if streaming {
			err = c.StreamAction(ctx, in, make(chan preparedTestEvent, 4))
		} else {
			_, err = c.Action(ctx, in)
		}
		if err != nil || executed.Load() != 2 {
			t.Fatalf("unpinned cold west action should remain scoped: %v, executions=%d", err, executed.Load())
		}
	})
}

// A stream is held by the catalog until it is ready. What a finite action answered stands.
func TestPreparedActionsOfACatalogThatMovesAfterDispatch(t *testing.T) {
	testPreparedLanes(t, func(t *testing.T, streaming bool) {
		p := &preparedActionProvider{descriptor: preparedDescriptor(sdkaction.ScopeType, streaming), retireOnExecution: true}
		var calls preparedRPCs
		s := calls.server()
		RegisterServer(s, p)
		c := NewClient(pipe(t, s))
		base, cancel := context.WithTimeout(t.Context(), scopeWatchGuard)
		defer cancel()
		ctx, in, typ := discoverPreparedAction(t, base, c, p.descriptor)
		calls.assertCalls(t, preparedCalls{unary: 3, features: 1})
		result := runPreparedAction(ctx, c, in, typ, streaming)
		if !streaming {
			if result.err != nil || result.value.Map["revision"].Int != preparedRevisionValue || p.executions.Load() != 1 {
				t.Fatalf("answered: %+v, err=%v, executions=%d", result.value, result.err, p.executions.Load())
			}
		} else if resourcev2.ErrorCode(result.err) != "RESET_REQUIRED" || !actionoutcome.IsUnknown(result.err) ||
			len(result.events) != 0 || p.executions.Load() != 1 {
			t.Fatalf("post-dispatch reset: err=%v, events=%v, executions=%d; want unknown RESET_REQUIRED", result.err, eventTypes(result.events), p.executions.Load())
		}
		calls.assertCalls(t, onePreparedCall(streaming))
	})
}
