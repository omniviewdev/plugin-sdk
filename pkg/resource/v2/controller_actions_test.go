package resourcev2

import (
	"context"
	"slices"
	"sync/atomic"
	"testing"
	"time"
)

// The tests below drive the controller's action dispatch: a registration's StreamAction
// beside its Action, and the connection and plugin scopes, which Config declares
// because they have no resource type.

const actionWait = 3 * time.Second

func connectionDescriptor(id string, streaming bool) ActionDescriptor {
	return ActionDescriptor{ID: id, Scope: ActionScopeConnection, Streaming: streaming}
}

func pluginDescriptor(id string, streaming bool) ActionDescriptor {
	return ActionDescriptor{ID: id, Scope: ActionScopePlugin, Streaming: streaming}
}

func connectionRequest(action string) ActionRequest {
	return ActionRequest{Route: controllerTarget().Route, Action: action, Input: Value{Kind: "null"}}
}

func pluginRequest(action string) ActionRequest {
	return ActionRequest{Action: action, Input: Value{Kind: "null"}}
}

func awaitSignal[V any](t *testing.T, signal <-chan V, what string) V {
	t.Helper()
	select {
	case v := <-signal:
		return v
	case <-time.After(actionWait):
		t.Fatalf("%s did not happen", what)
	}
	panic("unreachable")
}

// A registration's StreamAction is dispatched under the lease of the route's client,
// as its Action is: it holds the lease until it returns, and retiring the generation
// cancels it and waits for it.
func TestRegistrationStreamActionRunsUnderTheClientLease(t *testing.T) {
	cfg := controllerConfig()
	var destroyed atomic.Int32
	cfg.Lifecycle = controllerLifecycle(&destroyed)
	entered := make(chan *string, 1)
	var seen atomic.Pointer[ActionRequest]
	cfg.Registrations = []Registration[string]{{
		Type:    "opaque/type",
		Actions: []ActionDescriptor{{ID: "watch", Scope: ActionScopeInstance, Streaming: true}},
		StreamAction: func(ctx context.Context, client *string, request ActionRequest, events chan<- ActionEvent) error {
			seen.Store(&request)
			events <- ActionEvent{Type: ActionEventReady}
			entered <- client
			<-ctx.Done()
			return ctx.Err()
		},
	}}
	c := newTestController(t, cfg)
	startTestConnection(t, c)
	events := make(chan ActionEvent, 4)
	done := make(chan error, 1)
	go func() {
		done <- c.StreamAction(acceptedControllerContext(context.Background(), t, c), laneRequest("watch"), events)
	}()
	if client := awaitSignal(t, entered, "the stream"); client == nil || *client != "explicit" {
		t.Fatalf("the stream ran with client %v, want the route's", client)
	}
	if got := (<-events).Type; got != ActionEventReady {
		t.Fatalf("first event = %q, want ready", got)
	}
	if request := seen.Load(); request == nil || request.Action != "watch" {
		t.Fatalf("the registration saw %+v", request)
	}
	select {
	case err := <-done:
		t.Fatalf("the stream returned while its lease was held: %v", err)
	default:
	}
	if _, err := c.StopConnection(context.Background(), "explicit"); err != nil {
		t.Fatal(err)
	}
	assertControllerCode(t, awaitSignal(t, done, "the stream's end"), "CANCELLED")
	if destroyed.Load() != 1 {
		t.Fatalf("destroy calls = %d", destroyed.Load())
	}
}

// What admission refuses never reaches the registration, and what the registration
// returns keeps its own class.
func TestControllerStreamActionAdmissionAndOutcomes(t *testing.T) {
	var calls atomic.Int32
	var revision atomic.Value
	revision.Store("catalog-1")
	cfg := controllerConfig()
	catalog := cfg.Catalog
	cfg.Catalog = func(ctx context.Context, request CatalogRequest) (Catalog, error) {
		out, err := catalog(ctx, request)
		out.Revision = revision.Load().(string)
		return out, err
	}
	var behave func(context.Context) error
	cfg.Registrations = []Registration[string]{{
		Type: "opaque/type",
		Actions: []ActionDescriptor{
			{ID: "watch", Scope: ActionScopeInstance, Streaming: true},
			{ID: "finite", Scope: ActionScopeInstance},
		},
		Action: noopAction,
		StreamAction: func(ctx context.Context, _ *string, _ ActionRequest, events chan<- ActionEvent) error {
			calls.Add(1)
			events <- ActionEvent{Type: ActionEventReady}
			return behave(ctx)
		},
	}}
	c := newTestController(t, cfg)
	accepted := acceptedControllerContext(context.Background(), t, c)
	run := func(ctx context.Context, request ActionRequest) error {
		return c.StreamAction(ctx, request, make(chan ActionEvent, 4))
	}

	invalidID := laneRequest("watch")
	invalidID.OperationID = "not valid!"
	expected := laneRequest("watch")
	expected.ExpectedDescriptor = &ActionDescriptor{ID: "watch", Scope: ActionScopeInstance, Streaming: true, Group: "other"}
	for name, tc := range map[string]struct {
		ctx     context.Context
		request ActionRequest
		code    string
	}{
		"an invalid request":                          {accepted, invalidID, "INVALID_REQUEST"},
		"no accepted catalog":                         {context.Background(), laneRequest("watch"), "RESET_REQUIRED"},
		"a finite action on the streaming lane":       {accepted, laneRequest("finite"), "UNSUPPORTED"},
		"an action that is not advertised":            {accepted, laneRequest("missing"), "UNSUPPORTED"},
		"a descriptor that changed since it was seen": {accepted, expected, "RESET_REQUIRED"},
	} {
		if err := run(tc.ctx, tc.request); ErrorCode(err) != tc.code {
			t.Fatalf("%s: code %q, want %q: %v", name, ErrorCode(err), tc.code, err)
		}
	}
	if calls.Load() != 0 {
		t.Fatalf("a request admission refused reached the registration %d times", calls.Load())
	}

	behave = func(context.Context) error { return nil }
	if err := run(accepted, laneRequest("watch")); err != nil {
		t.Fatalf("a stream that returned nil failed: %v", err)
	}
	behave = func(context.Context) error { return NewError("UNAVAILABLE", "The cluster is unreachable.") }
	if err := run(accepted, laneRequest("watch")); ErrorCode(err) != "UNAVAILABLE" {
		t.Fatalf("the registration's own error lost its class: %v", err)
	}
	behave = func(context.Context) error { panic("native failure") }
	if err := run(accepted, laneRequest("watch")); ErrorCode(err) != "INTERNAL" {
		t.Fatalf("a panic was not contained: %v", err)
	}
	// A stream that returns nil after the catalog it was admitted under changed did
	// not complete under it: the fence of every action applies.
	behave = func(context.Context) error { revision.Store("catalog-2"); return nil }
	if err := run(accepted, laneRequest("watch")); ErrorCode(err) != "RESET_REQUIRED" {
		t.Fatalf("a stream outlived its catalog without notice: %v", err)
	}
}

// The traits a controller states follow what its configuration installs: streaming
// when any registration, connection or plugin action has a StreamAction or the
// resolver is declared to install them, and the action catalog for any declared
// action of any scope.
func TestControllerFeaturesStateActionTraits(t *testing.T) {
	instance := ActionDescriptor{ID: "go", Scope: ActionScopeInstance}
	for name, tc := range map[string]struct {
		configure          func(*Config[string])
		catalog, streaming bool
	}{
		"nothing": {func(*Config[string]) {}, false, false},
		"a registration with descriptors": {func(cfg *Config[string]) {
			cfg.Registrations = []Registration[string]{{Type: "opaque/type", Action: noopAction, Actions: []ActionDescriptor{instance}}}
		}, true, false},
		"a registration with StreamAction": {func(cfg *Config[string]) {
			cfg.Registrations = []Registration[string]{{Type: "opaque/type", StreamAction: noopStream}}
		}, false, true},
		"a registration with both": {func(cfg *Config[string]) {
			cfg.Registrations = []Registration[string]{{
				Type: "opaque/type", StreamAction: noopStream, Actions: []ActionDescriptor{instance},
			}}
		}, true, true},
		"connection actions": {func(cfg *Config[string]) {
			cfg.ConnectionActions = &ConnectionActionRegistration[string]{
				Actions: []ActionDescriptor{connectionDescriptor("go", false)}, Action: noopAction,
			}
		}, true, false},
		"streaming connection actions": {func(cfg *Config[string]) {
			cfg.ConnectionActions = &ConnectionActionRegistration[string]{
				Actions: []ActionDescriptor{connectionDescriptor("go", true)}, StreamAction: noopStream,
			}
		}, true, true},
		"plugin actions": {func(cfg *Config[string]) {
			cfg.PluginActions = &PluginActionRegistration{
				Actions: []ActionDescriptor{pluginDescriptor("go", false)}, Action: noopPluginAction,
			}
		}, true, false},
		"streaming plugin actions": {func(cfg *Config[string]) {
			cfg.PluginActions = &PluginActionRegistration{
				Actions: []ActionDescriptor{pluginDescriptor("go", true)}, StreamAction: noopPluginStream,
			}
		}, true, true},
		"a plugin registration with no descriptors": {func(cfg *Config[string]) {
			cfg.PluginActions = &PluginActionRegistration{}
		}, false, false},
		"a resolver alone": {func(cfg *Config[string]) { cfg.ResolveRegistration = resolveNothing }, true, false},
		"a resolver declared to install streaming": {func(cfg *Config[string]) {
			cfg.ResolveRegistration = resolveNothing
			cfg.DynamicStreamingActions = true
		}, true, true},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := controllerConfig()
			tc.configure(&cfg)
			features, err := newTestController(t, cfg).Features(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if err = ValidateFeatures(features); err != nil {
				t.Fatalf("the features are not valid: %v", err)
			}
			if features.Has(FeatureActionCatalog) != tc.catalog || features.Has(FeatureStreamingActions) != tc.streaming {
				t.Fatalf("features = %v, want actionCatalog %v and streamingActions %v", features.Traits, tc.catalog, tc.streaming)
			}
		})
	}
}

func noopPluginAction(context.Context, ActionRequest) (Value, error) { return Value{Kind: "null"}, nil }

func noopPluginStream(context.Context, ActionRequest, chan<- ActionEvent) error { return nil }

func resolveNothing(_ context.Context, _ AccessRoute, typ string) (Registration[string], error) {
	return Registration[string]{Type: typ}, nil
}

func TestControllerConstructionValidatesActionConfiguration(t *testing.T) {
	confirmed := ActionConfirmation{Title: "Run", Label: "Run"}
	for name, configure := range map[string]func(*Config[string]){
		"streaming actions declared without a resolver": func(cfg *Config[string]) { cfg.DynamicStreamingActions = true },
		"a connection action of another scope": func(cfg *Config[string]) {
			cfg.ConnectionActions = &ConnectionActionRegistration[string]{
				Actions: []ActionDescriptor{pluginDescriptor("go", false)}, Action: noopAction,
			}
		},
		"a connection action of instance scope": func(cfg *Config[string]) {
			cfg.ConnectionActions = &ConnectionActionRegistration[string]{
				Actions: []ActionDescriptor{{ID: "go", Scope: ActionScopeInstance}}, Action: noopAction,
			}
		},
		"a plugin action of another scope": func(cfg *Config[string]) {
			cfg.PluginActions = &PluginActionRegistration{
				Actions: []ActionDescriptor{connectionDescriptor("go", false)}, Action: noopPluginAction,
			}
		},
		"a streaming connection action without StreamAction": func(cfg *Config[string]) {
			cfg.ConnectionActions = &ConnectionActionRegistration[string]{
				Actions: []ActionDescriptor{connectionDescriptor("go", true)}, Action: noopAction,
			}
		},
		"a finite connection action without Action": func(cfg *Config[string]) {
			cfg.ConnectionActions = &ConnectionActionRegistration[string]{
				Actions: []ActionDescriptor{connectionDescriptor("go", false)}, StreamAction: noopStream,
			}
		},
		"a streaming plugin action without StreamAction": func(cfg *Config[string]) {
			cfg.PluginActions = &PluginActionRegistration{
				Actions: []ActionDescriptor{pluginDescriptor("go", true)}, Action: noopPluginAction,
			}
		},
		"a finite plugin action without Action": func(cfg *Config[string]) {
			cfg.PluginActions = &PluginActionRegistration{
				Actions: []ActionDescriptor{pluginDescriptor("go", false)}, StreamAction: noopPluginStream,
			}
		},
		"duplicate connection actions": func(cfg *Config[string]) {
			cfg.ConnectionActions = &ConnectionActionRegistration[string]{
				Actions: []ActionDescriptor{connectionDescriptor("go", false), connectionDescriptor("go", false)},
				Action:  noopAction,
			}
		},
		"a dangerous plugin action without a confirmation": func(cfg *Config[string]) {
			danger := pluginDescriptor("go", false)
			danger.Dangerous = true
			cfg.PluginActions = &PluginActionRegistration{Actions: []ActionDescriptor{danger}, Action: noopPluginAction}
		},
		"a connection confirmation that names a target": func(cfg *Config[string]) {
			named := connectionDescriptor("go", false)
			named.Dangerous = true
			named.Confirmation = &ActionConfirmation{Title: "Run {name}", Label: "Run"}
			cfg.ConnectionActions = &ConnectionActionRegistration[string]{
				Actions: []ActionDescriptor{named}, Action: noopAction,
			}
		},
		"a descriptor without an id": func(cfg *Config[string]) {
			cfg.PluginActions = &PluginActionRegistration{
				Actions: []ActionDescriptor{{Scope: ActionScopePlugin}}, Action: noopPluginAction,
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := controllerConfig()
			configure(&cfg)
			controller, err := NewController(cfg)
			if err == nil {
				_ = controller.Close()
				t.Fatal("the configuration was accepted")
			}
			assertControllerCode(t, err, "INVALID_REQUEST")
		})
	}

	// Valid declarations on both lanes, with a confirmation a dangerous action needs.
	danger := connectionDescriptor("drop", false)
	danger.Dangerous, danger.Confirmation = true, &confirmed
	cfg := controllerConfig()
	cfg.ConnectionActions = &ConnectionActionRegistration[string]{
		Actions: []ActionDescriptor{danger, connectionDescriptor("watch", true)}, Action: noopAction, StreamAction: noopStream,
	}
	cfg.PluginActions = &PluginActionRegistration{
		Actions: []ActionDescriptor{pluginDescriptor("ping", false), pluginDescriptor("tail", true)},
		Action:  noopPluginAction, StreamAction: noopPluginStream,
	}
	newTestController(t, cfg)
}

// Discovery answers the scope its arguments name, an owned copy of it.
func TestControllerDiscoversEachScopeApart(t *testing.T) {
	cfg := controllerConfig()
	instance := ActionDescriptor{ID: "go", Scope: ActionScopeInstance}
	cfg.Registrations = []Registration[string]{{Type: "opaque/type", Action: noopAction, Actions: []ActionDescriptor{instance}}}
	connection := []ActionDescriptor{connectionDescriptor("ping", false), connectionDescriptor("watch", true)}
	plugin := []ActionDescriptor{pluginDescriptor("status", false)}
	cfg.ConnectionActions = &ConnectionActionRegistration[string]{
		Actions: slices.Clone(connection), Action: noopAction, StreamAction: noopStream,
	}
	cfg.PluginActions = &PluginActionRegistration{Actions: slices.Clone(plugin), Action: noopPluginAction}
	c := newTestController(t, cfg)
	ctx := context.Background()
	route := controllerTarget().Route

	for name, tc := range map[string]struct {
		route AccessRoute
		typ   string
		want  []ActionDescriptor
	}{
		"a type":       {route, "opaque/type", []ActionDescriptor{instance}},
		"a connection": {route, "", connection},
		"the plugin":   {AccessRoute{}, "", plugin},
	} {
		got, err := c.GetActions(ctx, tc.route, tc.typ)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !slices.EqualFunc(got, tc.want, equalActionDescriptors) {
			t.Fatalf("%s: discovered %+v, want %+v", name, got, tc.want)
		}
	}
	if _, err := c.GetActions(ctx, AccessRoute{}, "opaque/type"); err == nil {
		t.Fatal("a type was discovered without a route")
	}

	got, _ := c.GetActions(ctx, route, "")
	got[0].ID = "changed"
	if again, _ := c.GetActions(ctx, route, ""); again[0].ID != "ping" {
		t.Fatal("a caller changed the controller's declaration")
	}

	// A controller that declares none answers an empty list, not an unknown one.
	bare := newTestController(t, controllerConfig())
	for name, route := range map[string]AccessRoute{"connection": route, "plugin": {}} {
		got, err := bare.GetActions(ctx, route, "")
		if err != nil || got == nil || len(got) != 0 {
			t.Fatalf("%s discovery of a controller with none = %#v, %v", name, got, err)
		}
	}
}

// Every pair of request scope and descriptor scope: only equal scopes are admitted.
func TestActionDescriptorAdmitsOnlyTheRequestsOfItsScope(t *testing.T) {
	for descriptorScope := range actionFormsByScope() {
		for requestScope, request := range actionFormsByScope() {
			descriptor := ActionDescriptor{ID: request.Action, Scope: descriptorScope}
			err := ValidateActionDescriptorRequest(request, descriptor, false)
			if matches := descriptorScope == requestScope; (err == nil) != matches {
				t.Fatalf("%s descriptor, %s request: err = %v", descriptorScope, requestScope, err)
			}
		}
	}
}

func TestConnectionActionsAreAdmittedAndDispatched(t *testing.T) {
	cfg := controllerConfig()
	var destroyed atomic.Int32
	cfg.Lifecycle = controllerLifecycle(&destroyed)
	var calls atomic.Int32
	var received atomic.Pointer[ActionRequest]
	entered := make(chan *string, 1)
	cfg.ConnectionActions = &ConnectionActionRegistration[string]{
		Actions: []ActionDescriptor{connectionDescriptor("ping", false), connectionDescriptor("watch", true)},
		Action: func(_ context.Context, client *string, request ActionRequest) (Value, error) {
			calls.Add(1)
			received.Store(&request)
			return Value{Kind: "string", String: *client}, nil
		},
		StreamAction: func(ctx context.Context, client *string, _ ActionRequest, events chan<- ActionEvent) error {
			calls.Add(1)
			events <- ActionEvent{Type: ActionEventReady}
			entered <- client
			<-ctx.Done()
			return ctx.Err()
		},
	}
	c := newTestController(t, cfg)
	startTestConnection(t, c)
	accepted := acceptedControllerContext(context.Background(), t, c)

	// An action runs under its route's client, so the connection has to be started.
	notStarted := connectionRequest("ping")
	notStarted.Route = AccessRoute{Connection: "other"}
	if _, err := c.Action(accepted, notStarted); ErrorCode(err) != "INVALID_REQUEST" {
		t.Fatalf("an action of a connection that is not started ran: %v", err)
	}

	value, err := c.Action(accepted, connectionRequest("ping"))
	if err != nil || value.String != "explicit" {
		t.Fatalf("connection action = %+v, %v", value, err)
	}
	if request := received.Load(); request == nil || request.Route != controllerTarget().Route || request.Scope() != ActionScopeConnection {
		t.Fatalf("the handler received %+v", request)
	}
	if _, err = AdmitOperation(accepted, c, connectionRequest("ping")); err != nil {
		t.Fatalf("admission by the route's catalog alone failed: %v", err)
	}

	// The route's accepted catalog observation is the admission: absent or stale refuses.
	before := calls.Load()
	for name, ctx := range map[string]context.Context{
		"no observation":  context.Background(),
		"a stale one":     WithCatalogRevision(context.Background(), "stale"),
		"a malformed one": WithCatalogRevision(context.Background(), ""),
	} {
		_, err = c.Action(ctx, connectionRequest("ping"))
		if ErrorCode(err) != "RESET_REQUIRED" {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if _, err = AdmitOperation(WithCatalogRevision(context.Background(), "stale"), c, connectionRequest("ping")); ErrorCode(err) != "RESET_REQUIRED" {
		t.Fatalf("admission accepted a stale observation: %v", err)
	}

	// Only what the controller advertises on the lane is dispatched.
	for name, tc := range map[string]struct {
		request   ActionRequest
		streaming bool
	}{
		"an action that is not declared":           {connectionRequest("missing"), false},
		"a streaming action on the finite lane":    {connectionRequest("watch"), false},
		"a finite action on the streaming lane":    {connectionRequest("ping"), true},
		"a plugin request for a connection action": {pluginRequest("ping"), false},
	} {
		var err error
		if tc.streaming {
			err = c.StreamAction(accepted, tc.request, make(chan ActionEvent, 1))
		} else {
			_, err = c.Action(accepted, tc.request)
		}
		if ErrorCode(err) != "UNSUPPORTED" {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if calls.Load() != before {
		t.Fatalf("a refused request reached a handler: %d calls, %d before", calls.Load(), before)
	}

	// The streaming lane holds the lease until it returns.
	events := make(chan ActionEvent, 2)
	done := make(chan error, 1)
	go func() { done <- c.StreamAction(accepted, connectionRequest("watch"), events) }()
	if client := awaitSignal(t, entered, "the connection stream"); client == nil || *client != "explicit" {
		t.Fatalf("the stream ran with client %v", client)
	}
	if _, err = c.StopConnection(context.Background(), "explicit"); err != nil {
		t.Fatal(err)
	}
	assertControllerCode(t, awaitSignal(t, done, "the stream's end"), "CANCELLED")
}

func TestUndeclaredConnectionAndPluginActionsAreUnsupported(t *testing.T) {
	c := newTestController(t, controllerConfig())
	accepted := acceptedControllerContext(context.Background(), t, c)
	for name, request := range map[string]ActionRequest{
		"connection": connectionRequest("ping"),
		"plugin":     pluginRequest("ping"),
	} {
		if _, err := c.Action(accepted, request); ErrorCode(err) != "UNSUPPORTED" {
			t.Fatalf("%s: %v", name, err)
		}
		if err := c.StreamAction(accepted, request, make(chan ActionEvent, 1)); ErrorCode(err) != "UNSUPPORTED" {
			t.Fatalf("%s stream: %v", name, err)
		}
	}
}

func TestPluginActionsAreAdmittedByTheirDescriptorAndDispatched(t *testing.T) {
	cfg := controllerConfig()
	var calls atomic.Int32
	var received atomic.Pointer[ActionRequest]
	started := make(chan struct{}, 1)
	cfg.PluginActions = &PluginActionRegistration{
		Actions: []ActionDescriptor{pluginDescriptor("ping", false), pluginDescriptor("tail", true)},
		Action: func(_ context.Context, request ActionRequest) (Value, error) {
			calls.Add(1)
			received.Store(&request)
			return Value{Kind: "string", String: "pong"}, nil
		},
		StreamAction: func(ctx context.Context, _ ActionRequest, events chan<- ActionEvent) error {
			events <- ActionEvent{Type: ActionEventReady}
			started <- struct{}{}
			<-ctx.Done()
			return ctx.Err()
		},
	}
	c := newTestController(t, cfg)

	// No route, no connection and no catalog observation: the descriptor admits it.
	ctx := context.Background()
	value, err := c.Action(ctx, pluginRequest("ping"))
	if err != nil || value.String != "pong" {
		t.Fatalf("plugin action = %+v, %v", value, err)
	}
	if request := received.Load(); request == nil || request.Route != (AccessRoute{}) || request.Scope() != ActionScopePlugin {
		t.Fatalf("the handler received %+v", request)
	}
	if _, err = AdmitOperation(ctx, c, pluginRequest("ping")); err != nil {
		t.Fatalf("admission of a plugin action needs no catalog: %v", err)
	}
	descriptor, err := ResolveActionDescriptor(ctx, c, pluginRequest("ping"), false)
	if err != nil || descriptor == nil || descriptor.Scope != ActionScopePlugin {
		t.Fatalf("descriptor = %+v, %v", descriptor, err)
	}

	// The descriptor the caller saw is the one that must still be advertised.
	changed := pluginRequest("ping")
	changed.ExpectedDescriptor = &ActionDescriptor{ID: "ping", Scope: ActionScopePlugin, Group: "other"}
	if _, err = c.Action(ctx, changed); ErrorCode(err) != "RESET_REQUIRED" {
		t.Fatalf("a changed descriptor ran: %v", err)
	}
	for name, request := range map[string]ActionRequest{
		"an action that is not declared":        pluginRequest("missing"),
		"a streaming action on the finite lane": pluginRequest("tail"),
		"a connection request":                  connectionRequest("ping"),
	} {
		if _, err = c.Action(ctx, request); err == nil {
			t.Fatalf("%s ran", name)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("handler calls = %d, want only the first", calls.Load())
	}

	// The stream's context ends with the controller, and the closed controller refuses.
	done := make(chan error, 1)
	go func() { done <- c.StreamAction(ctx, pluginRequest("tail"), make(chan ActionEvent, 2)) }()
	awaitSignal(t, started, "the plugin stream")
	if err = c.Close(); err != nil {
		t.Fatal(err)
	}
	assertControllerCode(t, awaitSignal(t, done, "the stream's end"), "CANCELLED")
	_, err = c.Action(ctx, pluginRequest("ping"))
	assertControllerCode(t, err, "CANCELLED")
}

// A connection or plugin action has no catalog capability to admit it, so a
// descriptor that discovery does not advertise leaves nothing that does: unlike a
// type's undescribed action, which its capability still admits.
func TestUndescribedConnectionAndPluginActionsAreRefused(t *testing.T) {
	ctx := context.Background()
	for name, provider := range map[string]any{
		"a provider without discovery":              struct{}{},
		"a provider whose discovery is unavailable": optionalActionCatalog{},
		"a provider that does not advertise it":     optionalActionCatalog{descriptors: []ActionDescriptor{}},
	} {
		for scope, request := range map[string]ActionRequest{
			"connection": connectionRequest("ping"),
			"plugin":     pluginRequest("ping"),
		} {
			if descriptor, err := ResolveActionDescriptor(ctx, provider, request, false); ErrorCode(err) != "UNSUPPORTED" || descriptor != nil {
				t.Fatalf("%s, %s action: %+v, %v", name, scope, descriptor, err)
			}
			request.ExpectedDescriptor = &ActionDescriptor{ID: "ping", Scope: request.Scope()}
			if _, err := ResolveActionDescriptor(ctx, provider, request, false); ErrorCode(err) != "RESET_REQUIRED" {
				t.Fatalf("%s, %s action with an expectation: %v", name, scope, err)
			}
		}
	}
	// A provider that does advertise it is resolved.
	advertised := optionalActionCatalog{descriptors: []ActionDescriptor{pluginDescriptor("ping", false)}}
	if descriptor, err := ResolveActionDescriptor(ctx, advertised, pluginRequest("ping"), false); err != nil || descriptor == nil {
		t.Fatalf("an advertised plugin action: %+v, %v", descriptor, err)
	}
	// The catalog alone cannot admit them: it declares resource types.
	catalog, err := controllerConfig().Catalog(ctx, CatalogRequest{Route: controllerTarget().Route})
	if err != nil {
		t.Fatal(err)
	}
	for _, request := range []ActionRequest{connectionRequest("ping"), pluginRequest("ping")} {
		if _, err = AdmitCatalogOperation(catalog, request); ErrorCode(err) != "UNSUPPORTED" {
			t.Fatalf("the catalog admitted a %s action: %v", request.Scope(), err)
		}
	}
}

// A plugin action's handler keeps the class of the error it returns, and a panic in
// it is contained, like the handler of every other scope.
func TestPluginActionErrorsKeepTheirClass(t *testing.T) {
	cfg := controllerConfig()
	cfg.PluginActions = &PluginActionRegistration{
		Actions: []ActionDescriptor{pluginDescriptor("fail", false), pluginDescriptor("panic", false)},
		Action: func(_ context.Context, request ActionRequest) (Value, error) {
			if request.Action == "panic" {
				panic("native failure")
			}
			return Value{}, NewError("UNAVAILABLE", "The service is unreachable.")
		},
	}
	c := newTestController(t, cfg)
	_, err := c.Action(context.Background(), pluginRequest("fail"))
	assertControllerCode(t, err, "UNAVAILABLE")
	_, err = c.Action(context.Background(), pluginRequest("panic"))
	assertControllerCode(t, err, "INTERNAL")
}

// Authoring errors in what a registration declares fail when the controller is built,
// as they do for connection and plugin actions, not when a host first asks.
func TestControllerConstructionValidatesRegistrationActions(t *testing.T) {
	instance := ActionDescriptor{ID: "go", Scope: ActionScopeInstance}
	for name, actions := range map[string][]ActionDescriptor{
		"duplicate action IDs":                      {instance, instance},
		"a dangerous action without a confirmation": {{ID: "drop", Scope: ActionScopeType, Dangerous: true}},
		"a type confirmation that names a target": {{
			ID: "rename", Scope: ActionScopeType, Confirmation: &ActionConfirmation{Title: "Rename {name}", Label: "Rename"},
		}},
		"a connection action":        {connectionDescriptor("go", false)},
		"a plugin action":            {pluginDescriptor("go", false)},
		"a descriptor without an id": {{Scope: ActionScopeInstance}},
		"a descriptor of no scope":   {{ID: "go"}},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := controllerConfig()
			cfg.Registrations = []Registration[string]{{Type: "opaque/type", Action: noopAction, Actions: actions}}
			controller, err := NewController(cfg)
			if err == nil {
				_ = controller.Close()
				t.Fatal("the registration was accepted")
			}
			assertControllerCode(t, err, "INVALID_REQUEST")
		})
	}

	// What the rules allow is built: {name} in the confirmation of an instance action,
	// a dangerous action that has one, an action nothing describes, and none at all.
	cfg := controllerConfig()
	cfg.Registrations = []Registration[string]{
		{Type: "opaque/type", Action: noopAction, Actions: []ActionDescriptor{
			{ID: "rename", Scope: ActionScopeInstance, Confirmation: &ActionConfirmation{Title: "Rename {name}", Label: "Rename"}},
			{ID: "drop", Scope: ActionScopeType, Dangerous: true, Confirmation: &ActionConfirmation{Title: "Drop", Label: "Drop"}},
		}},
		{Type: "other/type", Action: noopAction},
		{Type: "third/type", Action: noopAction, Actions: []ActionDescriptor{}},
	}
	newTestController(t, cfg)
}

// An ID that two descriptors share is ambiguous. A dynamic registration is only seen
// when it is resolved, so discovery, resolution and dispatch each refuse it, and none
// takes the first descriptor; an ID only one descriptor has is unaffected.
func TestDynamicRegistrationWithADuplicateActionIDIsRefused(t *testing.T) {
	var calls atomic.Int32
	cfg := controllerConfig()
	cfg.ResolveRegistration = func(_ context.Context, _ AccessRoute, typ string) (Registration[string], error) {
		return Registration[string]{
			Type: typ,
			Action: func(context.Context, *string, ActionRequest) (Value, error) {
				calls.Add(1)
				return Value{Kind: "null"}, nil
			},
			Actions: []ActionDescriptor{
				{ID: "go", Label: "First", Scope: ActionScopeInstance},
				{ID: "go", Label: "Second", Scope: ActionScopeInstance},
				{ID: "other", Scope: ActionScopeInstance},
			},
		}, nil
	}
	c := newTestController(t, cfg)
	ctx := acceptedControllerContext(context.Background(), t, c)

	_, err := c.GetActions(context.Background(), controllerTarget().Route, "opaque/type")
	assertControllerCode(t, err, "INVALID_REQUEST")
	descriptor, err := ResolveActionDescriptor(ctx, c, laneRequest("go"), false)
	assertControllerCode(t, err, "INVALID_REQUEST")
	if descriptor != nil {
		t.Fatalf("the first of two descriptors was resolved: %+v", descriptor)
	}
	_, err = c.Action(ctx, laneRequest("go"))
	assertControllerCode(t, err, "INVALID_REQUEST")
	if calls.Load() != 0 {
		t.Fatalf("an ambiguous action reached its handler %d times", calls.Load())
	}
	if descriptor, err = ResolveActionDescriptor(ctx, c, laneRequest("other"), false); err != nil || descriptor == nil {
		t.Fatalf("an unambiguous action was refused: %+v, %v", descriptor, err)
	}
}

// The same holds for a provider that is not a controller, which a host resolves
// through its discovery: the ambiguous ID is refused wherever it is resolved.
func TestResolveActionDescriptorRefusesADuplicateID(t *testing.T) {
	request := typeActionRequest()
	run := func(label string) ActionDescriptor {
		return ActionDescriptor{ID: "run", Label: label, Scope: ActionScopeType}
	}
	provider := optionalActionCatalog{descriptors: []ActionDescriptor{run("first"), run("second")}}
	descriptor, err := ResolveActionDescriptor(context.Background(), provider, request, false)
	assertControllerCode(t, err, "INVALID_REQUEST")
	if descriptor != nil {
		t.Fatalf("the first of two descriptors was resolved: %+v", descriptor)
	}
	// One descriptor of the ID resolves, as before.
	provider = optionalActionCatalog{descriptors: []ActionDescriptor{run("only")}}
	if descriptor, err = ResolveActionDescriptor(context.Background(), provider, request, false); err != nil || descriptor.Label != "only" {
		t.Fatalf("a single descriptor: %+v, %v", descriptor, err)
	}
}
