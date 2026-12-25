package plugin

import (
	"context"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"

	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
)

// The tests below serve a resourcev2.Controller that declares actions of all four
// scopes over a real gRPC pair, the SDK's server on one end and its client on the
// other, as a plugin and its host have them: the registration's streaming lane, and the
// connection and plugin scopes, which carry no resource type and, for the plugin's,
// no route.

// controllerActions is such a controller and the host's client of it.
type controllerActions struct {
	client *Client
	route  resourcev2.AccessRoute
	// ctx carries the accepted catalog observation of route; context.Background() carries none.
	ctx context.Context //nolint:containedctx // A test fixture: the host's accepted observation.
	// ran counts the handlers that ran, and requests holds what each of them received.
	ran      atomic.Int32
	requests chan resourcev2.ActionRequest
}

func holdInput() resourcev2.Value {
	return resourcev2.Value{
		Kind: "map",
		Map:  map[string]resourcev2.Value{"hold": {Kind: "bool", Bool: true}},
	}
}

func (f *controllerActions) saw(request resourcev2.ActionRequest) {
	f.ran.Add(1)
	f.requests <- request
}

// stream is the streaming handler of every scope: ready, one progress event naming the
// action and, unless the input asks to hold, a return that the SDK completes. A held
// stream returns only when its context ends.
func (f *controllerActions) stream(
	ctx context.Context,
	request resourcev2.ActionRequest,
	events chan<- sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation],
) error {
	f.saw(request)
	if err := emitAll(ctx, events, readyEvent(), progressEvent(request.Action)); err != nil {
		return err
	}
	if request.Input.Kind == "map" && request.Input.Map["hold"].Bool {
		<-ctx.Done()
		return ctx.Err()
	}
	return nil
}

func newControllerActions(t *testing.T) *controllerActions {
	t.Helper()
	f := &controllerActions{route: testGet().Route, requests: make(chan resourcev2.ActionRequest, 32)}
	stop := sdkaction.CancellationStop
	finite := func(result string) func(context.Context, *string, resourcev2.ActionRequest) (resourcev2.Value, error) {
		return func(_ context.Context, _ *string, request resourcev2.ActionRequest) (resourcev2.Value, error) {
			f.saw(request)
			return resourcev2.Value{Kind: "string", String: result + ":" + request.Route.Connection}, nil
		}
	}
	base := &nativeOnlyActionProvider{}
	controller, err := resourcev2.NewController(resourcev2.Config[string]{
		Catalog: base.Catalog,
		Registrations: []resourcev2.Registration[string]{{
			Type: "opaque/type",
			Actions: []sdkaction.Descriptor{
				{ID: "describe", Scope: sdkaction.ScopeInstance, Effect: sdkaction.EffectRead},
				{ID: "restart", Scope: sdkaction.ScopeInstance, Effect: sdkaction.EffectWrite, Streaming: true, Cancellation: stop},
			},
			Action: finite("described"),
			StreamAction: func(
				ctx context.Context,
				_ *string,
				request resourcev2.ActionRequest,
				events chan<- sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation],
			) error {
				return f.stream(ctx, request, events)
			},
		}},
		ConnectionActions: &resourcev2.ConnectionActionRegistration[string]{
			Actions: []sdkaction.Descriptor{
				{ID: "ping", Scope: sdkaction.ScopeConnection, Effect: sdkaction.EffectRead},
				{ID: "watch", Scope: sdkaction.ScopeConnection, Effect: sdkaction.EffectRead, Streaming: true, Cancellation: stop},
			},
			Action: finite("pong"),
			StreamAction: func(
				ctx context.Context,
				_ *string,
				request resourcev2.ActionRequest,
				events chan<- sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation],
			) error {
				return f.stream(ctx, request, events)
			},
		},
		PluginActions: &resourcev2.PluginActionRegistration{
			Actions: []sdkaction.Descriptor{
				{ID: "status", Scope: sdkaction.ScopePlugin, Effect: sdkaction.EffectRead},
				{ID: "tail", Scope: sdkaction.ScopePlugin, Effect: sdkaction.EffectRead, Streaming: true, Cancellation: stop},
			},
			Action: func(_ context.Context, request resourcev2.ActionRequest) (resourcev2.Value, error) {
				f.saw(request)
				return resourcev2.Value{Kind: "string", String: "ok"}, nil
			},
			StreamAction: f.stream,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if closeErr := controller.Close(); closeErr != nil {
			t.Error(closeErr)
		}
	})
	server := grpc.NewServer()
	RegisterServer(server, controller)
	f.client = NewClient(pipe(t, server))
	f.ctx = acceptedCatalogContext(context.Background(), t, f.client, f.route)
	return f
}

func (f *controllerActions) instance(action string) resourcev2.ActionRequest {
	request := actionInput()
	request.Action = action
	return request
}

func (f *controllerActions) connection(action string) resourcev2.ActionRequest {
	return resourcev2.ActionRequest{Route: f.route, Action: action, Input: resourcev2.Value{Kind: "null"}}
}

func plugin(action string) resourcev2.ActionRequest {
	return resourcev2.ActionRequest{Action: action, Input: resourcev2.Value{Kind: "null"}}
}

func descriptorIDs(descriptors []sdkaction.Descriptor) []string {
	ids := make([]string, len(descriptors))
	for i, descriptor := range descriptors {
		ids[i] = descriptor.ID
	}
	return ids
}

// Discovery names the scope: a route and a type, a route and an empty type, or
// neither. The plugin's names no route, so it has no catalog to pin and is answered
// to a host that accepted none.
func TestActionsOfEveryScopeAreDiscoveredOverGRPC(t *testing.T) {
	f := newControllerActions(t)
	for name, tc := range map[string]struct {
		ctx   context.Context //nolint:containedctx // The host's accepted observation, or none.
		route resourcev2.AccessRoute
		typ   string
		want  []string
	}{
		"a type":                     {f.ctx, f.route, "opaque/type", []string{"describe", "restart"}},
		"a connection":               {f.ctx, f.route, "", []string{"ping", "watch"}},
		"the plugin":                 {f.ctx, resourcev2.AccessRoute{}, "", []string{"status", "tail"}},
		"the plugin, nothing pinned": {context.Background(), resourcev2.AccessRoute{}, "", []string{"status", "tail"}},
	} {
		descriptors, err := f.client.GetActions(tc.ctx, tc.route, tc.typ)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := descriptorIDs(descriptors); !slices.Equal(got, tc.want) {
			t.Fatalf("%s: discovered %v, want %v", name, got, tc.want)
		}
	}
	// Only resource declarations depend on the route's type catalog.
	stale := resourcev2.WithCatalogRevision(context.Background(), "stale")
	if _, err := f.client.GetActions(stale, f.route, "opaque/type"); resourcev2.ErrorCode(err) != "RESET_REQUIRED" {
		t.Fatalf("type discovery under a stale pin: %v", err)
	}
	if _, err := f.client.GetActions(stale, f.route, ""); err != nil {
		t.Fatalf("connection declarations need no pin: %v", err)
	}
	if _, err := f.client.GetActions(stale, resourcev2.AccessRoute{}, ""); err != nil {
		t.Fatalf("plugin discovery needs no pin: %v", err)
	}
}

// A type needs a route, and a message with no route is the plugin's discovery only
// when it names no type: the server's fence skip for the plugin's discovery must not
// open any other.
func TestActionDiscoveryOfATypeNeedsARouteOverGRPC(t *testing.T) {
	f := newControllerActions(t)
	if _, err := f.client.GetActions(f.ctx, resourcev2.AccessRoute{}, "opaque/type"); resourcev2.ErrorCode(err) != "INVALID_REQUEST" {
		t.Fatalf("the client sent a type without a route: %v", err)
	}
	// What the client does not send, the server still refuses.
	_, err := f.client.ancillary(
		context.Background(),
		&resourcepb.AncillaryRequest{Operation: ancillaryActions, Type: "opaque/type"},
	)
	if resourcev2.ErrorCode(err) != "INVALID_REQUEST" {
		t.Fatalf("the server discovered a type without a route: %v", err)
	}
	_, err = f.client.ancillary(
		f.ctx,
		&resourcepb.AncillaryRequest{Operation: ancillaryActions, Route: &resourcepb.AccessRoute{}},
	)
	if resourcev2.ErrorCode(err) != "INVALID_REQUEST" {
		t.Fatalf("the server read an empty route as the plugin's: %v", err)
	}
}

func TestFiniteActionsOfEveryScopeRunOverGRPC(t *testing.T) {
	f := newControllerActions(t)
	// The handlers see the target of their scope and nothing else: the Controller's
	// handlers are handed the request the host sent, decoded from the wire.
	for _, tc := range []struct {
		name    string
		ctx     context.Context //nolint:containedctx // The host's accepted observation, or none.
		request resourcev2.ActionRequest
		want    string
		scope   sdkaction.Scope
	}{
		{"an instance action", f.ctx, f.instance("describe"), "described:explicit", sdkaction.ScopeInstance},
		{"a connection action", f.ctx, f.connection("ping"), "pong:explicit", sdkaction.ScopeConnection},
		{"a plugin action", f.ctx, plugin("status"), "ok", sdkaction.ScopePlugin},
		{"a plugin action, nothing pinned", context.Background(), plugin("status"), "ok", sdkaction.ScopePlugin},
		{
			"a plugin action, a stale pin ignored",
			resourcev2.WithCatalogRevision(context.Background(), "stale"), plugin("status"), "ok", sdkaction.ScopePlugin,
		},
	} {
		value, err := f.client.Action(tc.ctx, tc.request)
		if err != nil || value.String != tc.want {
			t.Fatalf("%s = %+v, %v; want %q", tc.name, value, err, tc.want)
		}
		if seen := <-f.requests; seen.Scope() != tc.scope || seen.Action != tc.request.Action {
			t.Fatalf("%s: the handler saw %+v, want a %s request", tc.name, seen, tc.scope)
		}
	}

	// The expected descriptor is the one the host saw: a connection or plugin action runs
	// only when it is still advertised as it was.
	descriptors, err := f.client.GetActions(f.ctx, f.route, "")
	if err != nil {
		t.Fatal(err)
	}
	pinned := f.connection("ping")
	pinned.ExpectedDescriptor = &descriptors[0]
	if _, err = f.client.Action(f.ctx, pinned); err != nil {
		t.Fatalf("a pinned connection action: %v", err)
	}
	f.ran.Store(0)
	pinned.ExpectedDescriptor = &sdkaction.Descriptor{
		ID: "ping", Scope: sdkaction.ScopeConnection, Effect: sdkaction.EffectRead, Group: "other",
	}
	if _, err = f.client.Action(f.ctx, pinned); resourcev2.ErrorCode(err) != "RESET_REQUIRED" {
		t.Fatalf("a changed descriptor ran: %v", err)
	}

	// What the controller does not advertise, or advertises on the other lane or scope,
	// is refused before a handler runs.
	stale := resourcev2.WithCatalogRevision(context.Background(), "stale")
	for name, tc := range map[string]struct {
		ctx     context.Context //nolint:containedctx // The host's accepted observation, or none.
		request resourcev2.ActionRequest
		code    string
	}{
		"a connection action under a stale pin":     {stale, f.connection("ping"), "RESET_REQUIRED"},
		"a connection action that is not declared":  {f.ctx, f.connection("missing"), "UNSUPPORTED"},
		"a plugin action that is not declared":      {f.ctx, plugin("missing"), "UNSUPPORTED"},
		"a streaming connection action":             {f.ctx, f.connection("watch"), "UNSUPPORTED"},
		"a streaming plugin action":                 {f.ctx, plugin("tail"), "UNSUPPORTED"},
		"a connection action named as the plugin's": {f.ctx, plugin("ping"), "UNSUPPORTED"},
		"a plugin action named as the connection's": {f.ctx, f.connection("status"), "UNSUPPORTED"},
	} {
		if _, err = f.client.Action(tc.ctx, tc.request); resourcev2.ErrorCode(err) != tc.code {
			t.Fatalf("%s: code %q, want %q: %v", name, resourcev2.ErrorCode(err), tc.code, err)
		}
	}
	if f.ran.Load() != 0 {
		t.Fatalf("a refused action reached a handler %d times", f.ran.Load())
	}
}

func eventTypeList(events []sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation]) []sdkaction.EventType {
	return eventTypes(events)
}

func TestStreamingActionsOfEveryScopeRunOverGRPC(t *testing.T) {
	f := newControllerActions(t)
	want := []sdkaction.EventType{
		sdkaction.EventReady, sdkaction.EventProgress, sdkaction.EventComplete,
	}
	for name, tc := range map[string]struct {
		ctx     context.Context //nolint:containedctx // The host's accepted observation, or none.
		request resourcev2.ActionRequest
		scope   sdkaction.Scope
	}{
		"an instance action":              {f.ctx, f.instance("restart"), sdkaction.ScopeInstance},
		"a connection action":             {f.ctx, f.connection("watch"), sdkaction.ScopeConnection},
		"a plugin action":                 {f.ctx, plugin("tail"), sdkaction.ScopePlugin},
		"a plugin action, nothing pinned": {context.Background(), plugin("tail"), sdkaction.ScopePlugin},
	} {
		events, err := startStreamIn(tc.ctx, t, f.client, tc.request).finish(t)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := eventTypeList(events); !slices.Equal(got, want) {
			t.Fatalf("%s: events %v, want %v", name, got, want)
		}
		if seen := <-f.requests; seen.Scope() != tc.scope {
			t.Fatalf("%s: the handler saw a %s request", name, seen.Scope())
		}
	}

	// A refused request reaches no handler, and ends the stream with its status.
	f.ran.Store(0)
	for name, tc := range map[string]struct {
		request resourcev2.ActionRequest
		code    string
	}{
		"a connection action that is not declared": {f.connection("missing"), "UNSUPPORTED"},
		"a finite connection action":               {f.connection("ping"), "UNSUPPORTED"},
		"a finite plugin action":                   {plugin("status"), "UNSUPPORTED"},
	} {
		_, err := startStreamIn(f.ctx, t, f.client, tc.request).finish(t)
		if resourcev2.ErrorCode(err) != tc.code {
			t.Fatalf("%s: code %q, want %q: %v", name, resourcev2.ErrorCode(err), tc.code, err)
		}
	}
	if f.ran.Load() != 0 {
		t.Fatalf("a refused action reached a handler %d times", f.ran.Load())
	}
}

// A host cancels a connection or plugin action by the operation ID it sent, as it
// cancels any other: the producer's context ends and the stream's last event is cancelled.
func TestStreamingActionsOfEveryScopeAreCancelledByOperationID(t *testing.T) {
	f := newControllerActions(t)
	for name, tc := range map[string]struct {
		ctx     context.Context //nolint:containedctx // The host's accepted observation, or none.
		request resourcev2.ActionRequest
	}{
		"a connection action": {f.ctx, f.connection("watch")},
		"a plugin action":     {context.Background(), plugin("tail")},
	} {
		request := tc.request
		request.Input = holdInput()
		request.OperationID = "task-" + request.Action
		live := startStreamIn(tc.ctx, t, f.client, request)
		if got := live.next(t).Type; got != sdkaction.EventReady {
			t.Fatalf("%s: first event %q", name, got)
		}
		live.next(t) // progress: the producer now holds until its context ends.
		found, err := f.client.CancelAction(context.Background(), request.OperationID)
		if err != nil || !found {
			t.Fatalf("%s: cancel found=%v: %v", name, found, err)
		}
		events, err := live.finish(t)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := eventTypeList(events); !slices.Equal(got, []sdkaction.EventType{sdkaction.EventCancelled}) {
			t.Fatalf("%s: events after the cancel %v, want only cancelled", name, got)
		}
	}
}

// A finite plugin or connection action is an operation too: it can be cancelled by its ID.
func TestFiniteActionsOfEveryScopeKeepTheirOperationID(t *testing.T) {
	f := newControllerActions(t)
	// A second run under a live ID is refused, so the ID names one run of one scope.
	request := plugin("tail")
	request.Input = holdInput()
	request.OperationID = "task-shared"
	live := startStreamIn(context.Background(), t, f.client, request)
	live.next(t) // ready
	other := f.connection("ping")
	other.OperationID = request.OperationID
	if _, err := f.client.Action(f.ctx, other); resourcev2.ErrorCode(err) != "INVALID_REQUEST" {
		t.Fatalf("a second run under a live ID: %v", err)
	}
	live.cancel()
	_, _ = live.finish(t)
}

// The traits the SDK server states to a host of this SDK: streaming actions and the
// action catalog come from the controller's configuration. Prepared dispatch,
// cancellation, and affected-resource receipts are supplied by the transport.
func TestControllerStatesActionTraitsOverGRPC(t *testing.T) {
	f := newControllerActions(t)
	features, err := f.client.Features(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, trait := range []resourcev2.Feature{
		resourcev2.FeatureActionCatalog, resourcev2.FeatureStreamingActions,
		resourcev2.FeatureActionCancellation, resourcev2.FeaturePreparedActions, resourcev2.FeatureActionReceipts,
	} {
		if !features.Has(trait) {
			t.Fatalf("the controller did not state %s: %v", trait, features.Traits)
		}
	}
}

// A message without a route is the plugin's only when it targets the plugin. The
// server skips the catalog fence for it, so a message that targets something else and
// names no route must be refused by its decoder, before anything runs.
func TestARoutelessMessageIsRefusedUnlessItTargetsThePlugin(t *testing.T) {
	f := newControllerActions(t)
	typeTarget := resourcev2.ActionRequest{
		Route: f.route,
		TypeTarget: &resourcev2.TypeActionTarget{
			Provider: "test", Authority: "authority", Type: "opaque/type", Scope: resourcev2.QueryScope{},
		},
		Action: "describe",
		Input:  resourcev2.Value{Kind: "null"},
	}
	for name, request := range map[string]resourcev2.ActionRequest{
		"instance": f.instance("describe"),
		"type":     typeTarget,
	} {
		wire, err := resourcev2.ToProtoActionRequest(request)
		if err != nil {
			t.Fatal(err)
		}
		wire.Route = nil
		ctx := context.Background()
		_, err = f.client.call(ctx, &resourcepb.Request{Operation: &resourcepb.Request_Action{Action: wire}})
		if resourcev2.ErrorCode(err) != "INVALID_REQUEST" {
			t.Fatalf("finite %s action without a route: %v", name, err)
		}
		stream, err := f.client.openStream(
			ctx, 1, resourcepb.ResourceAncillary_StreamAction_FullMethodName,
			&resourcepb.ActionStreamRequest{Version: contract.ResourceWire, Action: wire},
		)
		if err != nil {
			t.Fatal(err)
		}
		var sequence actionStreamSequence
		_, err = (&Client{}).receiveActionEvent(stream, &sequence, actionEventValidators{})
		if resourcev2.ErrorCode(err) != "INVALID_REQUEST" {
			t.Fatalf("streaming %s action without a route: %v", name, err)
		}
	}
	if f.ran.Load() != 0 {
		t.Fatalf("a message without a route reached a handler %d times", f.ran.Load())
	}
}

// The host's client leaves at the terminal event, which ends the call and so the
// producer's context. What a producer still has to do after it sent the terminal event
// runs on a context derived with context.WithoutCancel, as StreamingActioner documents.
func TestProducerContextEndsWhenTheHostReadsTheTerminalEvent(t *testing.T) {
	ended := make(chan struct{})
	cleanupErr := make(chan error, 1)
	c := scriptedPair(t, &scriptedActions{
		descriptors: []sdkaction.Descriptor{scriptedStreaming()},
		stream: func(ctx context.Context, _ resourcev2.ActionRequest, out chan<- sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation]) error {
			if err := emitAll(ctx, out, readyEvent(), completeEvent("done")); err != nil {
				return err
			}
			cleanup := context.WithoutCancel(ctx)
			<-ctx.Done() // The producer holds on until its context ends.
			cleanupErr <- cleanup.Err()
			close(ended)
			return nil
		},
	})
	events, err := runStream(t, c, scriptedRequest("stream", ""))
	if err != nil {
		t.Fatal(err)
	}
	if got := eventTypes(events); !slices.Equal(got, []sdkaction.EventType{
		sdkaction.EventReady, sdkaction.EventComplete,
	}) {
		t.Fatalf("events = %v", got)
	}
	select {
	case <-ended:
	case <-time.After(scopeWatchGuard):
		t.Fatal("the producer's context outlived the host's read of the terminal event")
	}
	if err = <-cleanupErr; err != nil {
		t.Fatalf("a context derived with WithoutCancel ended: %v", err)
	}
}

// startStreamIn is startStream under a context the test chooses: a plugin action has
// no route, so there is no catalog observation to accept for it.
func startStreamIn(ctx context.Context, t *testing.T, c *Client, request resourcev2.ActionRequest) *liveStream {
	t.Helper()
	ctx, cancel := context.WithCancel(ctx)
	t.Cleanup(cancel)
	l := &liveStream{
		events: make(chan sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation], 32), done: make(chan error, 1), cancel: cancel, guard: scopeWatchGuard,
	}
	go func() { l.done <- c.StreamAction(ctx, request, l.events) }()
	return l
}
