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

func accessArm(reason string) *sdkaction.Availability {
	return &sdkaction.Availability{
		Reason:   reason,
		Provider: &sdkaction.ProviderAccess{Operations: []string{"widgets:Drop"}},
	}
}

func accessDescriptors() map[string][]sdkaction.Descriptor {
	return map[string][]sdkaction.Descriptor{
		"opaque/type": {
			{
				ID: "drop", Scope: sdkaction.ScopeInstance, Effect: sdkaction.EffectWrite,
				Availability: accessArm("You cannot drop widgets."),
			},
			{ID: "look", Scope: sdkaction.ScopeInstance, Effect: sdkaction.EffectRead},
		},
		"": {
			{
				ID: "sync", Scope: sdkaction.ScopeConnection, Effect: sdkaction.EffectWrite,
				Availability: accessArm("You cannot sync."),
			},
		},
	}
}

// accessProvider answers the provider arm by hand, without a Controller, so that a test decides what comes back
// from the provider: an answer for an action nobody asked about, for one.
type accessProvider struct {
	nativeOnlyActionProvider

	asked  atomic.Int32
	runs   atomic.Int32
	answer func(resourcev2.ActionAccessRequest) []resourcev2.ActionAccess
}

func (p *accessProvider) GetActions(
	_ context.Context, route resourcev2.AccessRoute, typ string,
) ([]sdkaction.Descriptor, error) {
	if route.Connection == "" && typ == "" {
		return []sdkaction.Descriptor{}, nil
	}
	return accessDescriptors()[typ], nil
}

func (p *accessProvider) Action(context.Context, resourcev2.ActionRequest) (resourcev2.Value, error) {
	p.runs.Add(1)
	return resourcev2.Value{Kind: "null"}, nil
}

func (p *accessProvider) ActionAccess(
	_ context.Context, r resourcev2.ActionAccessRequest,
) ([]resourcev2.ActionAccess, error) {
	p.asked.Add(1)
	return p.answer(r), nil
}

func connectionAccessRequest(actions ...string) resourcev2.ActionAccessRequest {
	return resourcev2.ActionAccessRequest{Route: testGet().Route, Actions: actions}
}

func instanceAccessRequest(actions ...string) resourcev2.ActionAccessRequest {
	return resourcev2.ActionAccessRequest{
		Route: testGet().Route, Reference: testGet().Reference, Actions: actions,
	}
}

func rawActionAccess(
	ctx context.Context, t *testing.T, conn grpc.ClientConnInterface,
	announced string, route resourcev2.AccessRoute, body []byte,
) error {
	t.Helper()
	p, err := resourcev2.ToProtoAccessRoute(route)
	if err != nil {
		t.Fatal(err)
	}
	if announced != "" {
		ctx = metadata.AppendToOutgoingContext(ctx, featureExtensionsMetadata, announced)
	}
	if ctx, err = outgoingSession(ctx); err != nil {
		t.Fatal(err)
	}
	e := &envelope{message: &resourcepb.AncillaryResponse{}}
	err = conn.Invoke(ctx, resourcepb.ResourceAncillary_Call_FullMethodName,
		&resourcepb.AncillaryRequest{
			Version: contract.ResourceWire, Operation: ancillaryActionAccess, Route: p, AccessJson: body,
		}, e, grpc.MaxCallRecvMsgSize(MaxWireBytes), grpc.MaxCallSendMsgSize(MaxWireBytes))
	if err == nil {
		err = e.err
	}
	return domainErrorOrNil(err)
}

func TestActionAccessAnswersTheNamedActionsAndDropsTheRest(t *testing.T) {
	p := &accessProvider{answer: func(resourcev2.ActionAccessRequest) []resourcev2.ActionAccess {
		return []resourcev2.ActionAccess{
			{Action: "drop", State: resourcev2.AccessDenied, Reason: "Your role cannot delete widgets."},
			{Action: "look", State: resourcev2.AccessAllowed}, // Not asked about: dropped.
		}
	}}
	c := NewClient(pipe(t, serverOf(p)))
	ctx := acceptedCatalogContext(t.Context(), t, c, testGet().Route)

	got, err := c.ActionAccess(ctx, instanceAccessRequest("drop"))
	want := []resourcev2.ActionAccess{
		{Action: "drop", State: resourcev2.AccessDenied, Reason: "Your role cannot delete widgets."},
	}
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("ActionAccess = %+v, %v, want %+v", got, err, want)
	}
	if p.asked.Load() != 1 || p.runs.Load() != 0 {
		t.Fatalf("the provider was asked %d times and ran %d actions, want 1 and 0", p.asked.Load(), p.runs.Load())
	}
}

func TestActionAccessOfAConnectionAction(t *testing.T) {
	p := &accessProvider{answer: func(resourcev2.ActionAccessRequest) []resourcev2.ActionAccess {
		return []resourcev2.ActionAccess{{Action: "sync", State: resourcev2.AccessUnknown}}
	}}
	c := NewClient(pipe(t, serverOf(p)))
	ctx := acceptedCatalogContext(t.Context(), t, c, testGet().Route)
	got, err := c.ActionAccess(ctx, resourcev2.ActionAccessRequest{Route: testGet().Route, Actions: []string{"sync"}})
	if err != nil || len(got) != 1 || got[0].State != resourcev2.AccessUnknown {
		t.Fatalf("ActionAccess = %+v, %v", got, err)
	}
}

// A request that names an action the catalog does not declare for the target, or one that declares no arm, is refused
// whole, and the provider is never asked: an action that did not opt in is not something the provider is told of.
func TestActionAccessRefusesBeforeTheProviderIsCalled(t *testing.T) {
	for _, tc := range []struct {
		name    string
		request resourcev2.ActionAccessRequest
	}{
		{"an unknown action", instanceAccessRequest("vanish")},
		{"an action with no arm", instanceAccessRequest("look")},
		{"one with an arm among one without", instanceAccessRequest("drop", "look")},
		{"an action of another scope", connectionAccessRequest("drop")},
		{"a connection action named as an instance action", instanceAccessRequest("sync")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &accessProvider{answer: func(resourcev2.ActionAccessRequest) []resourcev2.ActionAccess {
				t.Error("the provider was asked")
				return nil
			}}
			c := NewClient(pipe(t, serverOf(p)))
			ctx := acceptedCatalogContext(t.Context(), t, c, testGet().Route)
			if _, err := c.ActionAccess(ctx, tc.request); resourcev2.ErrorCode(err) != "UNSUPPORTED" {
				t.Fatalf("error = %v, want UNSUPPORTED", err)
			}
			if p.asked.Load() != 0 || p.runs.Load() != 0 {
				t.Fatalf("the provider was asked %d times and ran %d actions", p.asked.Load(), p.runs.Load())
			}
		})
	}
}

func TestActionAccessRefusesAnOversizeRequestOnTheWire(t *testing.T) {
	p := &accessProvider{answer: func(resourcev2.ActionAccessRequest) []resourcev2.ActionAccess { return nil }}
	conn := pipe(t, serverOf(p))
	ctx := acceptedCatalogContext(t.Context(), t, NewClient(conn), testGet().Route)
	huge := []byte(`{"actions":["` + strings.Repeat("a", resourcev2.MaxActionAccessBytes) + `"]}`)
	err := rawActionAccess(ctx, t, conn, thisSDKAnnounces, testGet().Route, huge)
	if resourcev2.ErrorCode(err) != "RESOURCE_LIMIT" {
		t.Fatalf("an oversize request: %v", err)
	}
	var many []string
	for i := range resourcev2.MaxActionAccessActions + 1 {
		many = append(many, "a"+strings.Repeat("b", i))
	}
	_, err = NewClient(conn).ActionAccess(ctx, instanceAccessRequest(many...))
	if resourcev2.ErrorCode(err) != "INVALID_REQUEST" {
		t.Fatalf("thirty-three actions: %v", err)
	}
	for name, body := range map[string][]byte{
		"an unknown member": []byte(`{"actions":["drop"],"extra":1}`),
		"a duplicate key":   []byte(`{"actions":["drop"],"actions":["drop"]}`),
		"a trailing value":  []byte(`{"actions":["drop"]} {}`),
		"not an object":     []byte(`["drop"]`),
		"no actions":        []byte(`{"actions":[]}`),
	} {
		err = rawActionAccess(ctx, t, conn, thisSDKAnnounces, testGet().Route, body)
		if resourcev2.ErrorCode(err) != "INVALID_REQUEST" {
			t.Errorf("%s: %v", name, err)
		}
	}
	if p.asked.Load() != 0 {
		t.Fatalf("the provider was asked %d times", p.asked.Load())
	}
}

func TestActionAccessAnswersOnlyAHostThatAnnouncedIt(t *testing.T) {
	p := &accessProvider{answer: func(resourcev2.ActionAccessRequest) []resourcev2.ActionAccess {
		return []resourcev2.ActionAccess{{Action: "drop", State: resourcev2.AccessAllowed}}
	}}
	conn := pipe(t, serverOf(p))
	ctx := acceptedCatalogContext(t.Context(), t, NewClient(conn), testGet().Route)
	body, err := resourcev2.EncodeActionAccessRequest(instanceAccessRequest("drop"))
	if err != nil {
		t.Fatal(err)
	}
	for _, announced := range []string{"", v047Announces, "actionPreview"} {
		err = rawActionAccess(ctx, t, conn, announced, testGet().Route, body)
		if resourcev2.ErrorCode(err) != "UNSUPPORTED" {
			t.Errorf("a host that announced %q: %v", announced, err)
		}
		if told := rawFeatures(t, conn, announced); slices.Contains(told, resourcev2.FeatureActionAccess) {
			t.Errorf("a host that announced %q was told %v", announced, told)
		}
	}
	if p.asked.Load() != 0 {
		t.Fatalf("the provider was asked %d times", p.asked.Load())
	}
	if err = rawActionAccess(ctx, t, conn, thisSDKAnnounces, testGet().Route, body); err != nil {
		t.Fatalf("a host that announced it: %v", err)
	}
	if told := rawFeatures(t, conn, thisSDKAnnounces); !slices.Contains(told, resourcev2.FeatureActionAccess) {
		t.Fatalf("a host that announced it was told %v", told)
	}
}

func TestActionAccessIsRefusedOnAnyOtherOperation(t *testing.T) {
	p := &accessProvider{answer: func(resourcev2.ActionAccessRequest) []resourcev2.ActionAccess { return nil }}
	conn := pipe(t, serverOf(p))
	ctx, err := outgoingSession(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	out := &resourcepb.AncillaryResponse{}
	e := &envelope{message: out}
	err = conn.Invoke(ctx, resourcepb.ResourceAncillary_Call_FullMethodName,
		&resourcepb.AncillaryRequest{
			Version: contract.ResourceWire, Operation: ancillaryListConnections,
			AccessJson: []byte(`{"actions":["drop"]}`),
		}, e)
	if err == nil {
		err = e.err
	}
	if resourcev2.ErrorCode(domainErrorOrNil(err)) != "INVALID_REQUEST" {
		t.Fatalf("an access body on another operation: %v", err)
	}
}

// A provider that answers badly is at fault, and the host never reads what it said.
func TestActionAccessRefusesABadAnswer(t *testing.T) {
	for name, answers := range map[string][]resourcev2.ActionAccess{
		"a denial with no reason": {{Action: "drop", State: resourcev2.AccessDenied}},
		"an unknown state":        {{Action: "drop", State: "maybe"}},
		"an answer twice": {
			{Action: "drop", State: resourcev2.AccessAllowed}, {Action: "drop", State: resourcev2.AccessAllowed},
		},
		"a reason over the limit": {{
			Action: "drop", State: resourcev2.AccessDenied,
			Reason: strings.Repeat("r", resourcev2.MaxActionAccessReasonBytes+1),
		}},
		"a state that is not text": {{Action: "drop", State: ""}},
	} {
		t.Run(name, func(t *testing.T) {
			p := &accessProvider{answer: func(resourcev2.ActionAccessRequest) []resourcev2.ActionAccess {
				return answers
			}}
			c := NewClient(pipe(t, serverOf(p)))
			ctx := acceptedCatalogContext(t.Context(), t, c, testGet().Route)
			if _, err := c.ActionAccess(ctx, instanceAccessRequest("drop")); resourcev2.ErrorCode(err) != "INTERNAL" {
				t.Fatalf("error = %v, want INTERNAL", err)
			}
		})
	}
}

func TestActionAccessWithoutTheTraitSendsNothing(t *testing.T) {
	p := &nativeOnlyActionProvider{}
	var calls preparedRPCs
	s := calls.server()
	RegisterServer(s, p)
	c := NewClient(pipe(t, s))
	_, err := c.ActionAccess(t.Context(), instanceAccessRequest("drop"))
	if resourcev2.ErrorCode(err) != "UNSUPPORTED" {
		t.Fatalf("error = %v, want UNSUPPORTED", err)
	}
	calls.assertCalls(t, preparedCalls{unary: 1, features: 1}) // The negotiation alone: no ancillary call follows.
}

func TestTheClientAnnouncesActionAccess(t *testing.T) {
	md, _ := metadata.FromOutgoingContext(announceFeatureExtensions(context.Background()))
	values := md.Get(featureExtensionsMetadata)
	if len(values) != 1 || !slices.Contains(strings.Split(values[0], ","), string(resourcev2.FeatureActionAccess)) {
		t.Fatalf("the client announced %v", values)
	}
	if slices.Contains(baselineFeatures, resourcev2.FeatureActionAccess) {
		t.Fatal("the frozen baseline holds actionAccess: a host that predates it would refuse its plugin")
	}
}

// A Controller serves the arm through its registrations, over the wire, on both scopes that have a type or a route.
func TestControllerServesTheProviderArmOverGRPC(t *testing.T) {
	var asked atomic.Int32
	base := &nativeOnlyActionProvider{}
	type handler = func(context.Context, *string, resourcev2.ActionAccessRequest) ([]resourcev2.ActionAccess, error)
	arm := func(action string) handler {
		return func(_ context.Context, _ *string, r resourcev2.ActionAccessRequest) ([]resourcev2.ActionAccess, error) {
			asked.Add(1)
			reason := "Not for " + r.Route.Connection + "."
			return []resourcev2.ActionAccess{{Action: action, State: resourcev2.AccessDenied, Reason: reason}}, nil
		}
	}
	controller, err := resourcev2.NewController(resourcev2.Config[string]{
		Catalog: base.Catalog,
		Registrations: []resourcev2.Registration[string]{{
			Type:    "opaque/type",
			Actions: accessDescriptors()["opaque/type"],
			Action: func(context.Context, *string, resourcev2.ActionRequest) (resourcev2.Value, error) {
				return resourcev2.Value{Kind: "null"}, nil
			},
			ActionAccess: arm("drop"),
		}},
		ConnectionActions: &resourcev2.ConnectionActionRegistration[string]{
			Actions: accessDescriptors()[""],
			Action: func(context.Context, *string, resourcev2.ActionRequest) (resourcev2.Value, error) {
				return resourcev2.Value{Kind: "null"}, nil
			},
			ActionAccess: arm("sync"),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = controller.Close() })
	c := NewClient(pipe(t, serverOf(controller)))
	ctx := acceptedCatalogContext(t.Context(), t, c, testGet().Route)

	if told, featuresErr := c.Features(ctx); featuresErr != nil || !told.Has(resourcev2.FeatureActionAccess) {
		t.Fatalf("features = %v, %v", told.Traits, featuresErr)
	}
	for _, request := range []resourcev2.ActionAccessRequest{
		instanceAccessRequest("drop"),
		{Route: testGet().Route, Actions: []string{"sync"}},
	} {
		got, accessErr := c.ActionAccess(ctx, request)
		want := resourcev2.ActionAccess{
			Action: request.Actions[0], State: resourcev2.AccessDenied, Reason: "Not for explicit.",
		}
		if accessErr != nil || len(got) != 1 || got[0] != want {
			t.Fatalf("ActionAccess(%v) = %+v, %v", request.Actions, got, accessErr)
		}
	}
	_, noArmErr := c.ActionAccess(ctx, instanceAccessRequest("look"))
	if resourcev2.ErrorCode(noArmErr) != "UNSUPPORTED" {
		t.Fatalf("an action with no arm: %v", noArmErr)
	}
	if asked.Load() != 2 {
		t.Fatalf("the handlers were asked %d times, want 2", asked.Load())
	}
}
