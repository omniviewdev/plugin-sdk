package resourcev2

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
)

// ValidateActionDescriptorRequest checks the advertised target, lane, and input:
// the descriptor's Scope must be the scope the request targets (ActionRequest.Scope).
func ValidateActionDescriptorRequest(request ActionRequest, descriptor ActionDescriptor, streaming bool) error {
	if err := ValidateActionDescriptors([]ActionDescriptor{descriptor}); err != nil {
		return err
	}
	if request.ExpectedDescriptor != nil && !equalActionDescriptors(*request.ExpectedDescriptor, descriptor) {
		return NewError("RESET_REQUIRED", "Action descriptor changed.")
	}
	if descriptor.ID != request.Action {
		return invalid("action descriptor does not match request")
	}
	if descriptor.Scope != request.Scope() {
		return invalid("action scope does not match target")
	}
	if descriptor.Streaming != streaming {
		return NewError(errorCodeUnsupported, "Action execution lane is unsupported.")
	}
	return ValidateActionInput(descriptor, request.Input)
}

// ActionDescriptorDigest returns the lowercase hex SHA-256 of the descriptor's
// JSON after its shape is validated. Equal descriptors have equal digests
// across marshal round trips, so a host can pin the descriptor an action ran under.
func ActionDescriptorDigest(d ActionDescriptor) (string, error) {
	if err := ValidateActionDescriptors([]ActionDescriptor{d}); err != nil {
		return "", err
	}
	data, err := json.Marshal(d)
	if err != nil {
		return "", invalid("invalid action descriptor JSON")
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

func equalActionDescriptors(a, b ActionDescriptor) bool {
	left, leftErr := json.Marshal(a)
	right, rightErr := json.Marshal(b)
	return leftErr == nil && rightErr == nil && bytes.Equal(left, right)
}

// ResolveActionDescriptor retains an optional discovered declaration for validation.
// Nil means discovery is unavailable, not that any schema or execution hint was asserted.
func ResolveActionDescriptor(
	ctx context.Context,
	provider any,
	request ActionRequest,
	streaming bool,
) (*ActionDescriptor, error) {
	if err := ValidateActionRequest(request); err != nil {
		return nil, admissionRejected(ctx, "resolve_action_descriptor", err)
	}
	if resolver, ok := provider.(interface {
		resolveActionDescriptor(context.Context, ActionRequest, bool) (*ActionDescriptor, error)
	}); ok {
		return resolver.resolveActionDescriptor(ctx, request, streaming)
	}
	catalog, ok := provider.(ActionCatalog)
	if !ok {
		return admissionActionResult(ctx, "resolve_action_descriptor")(unavailableActionDescriptor(request))
	}
	target := actionOperationTarget(request)
	descriptors, err := catalog.GetActions(ctx, request.Route, target.typ)
	if err != nil {
		if ErrorCode(err) == errorCodeUnsupported {
			return admissionActionResult(ctx, "resolve_action_descriptor")(unavailableActionDescriptor(request))
		}
		return nil, err
	}
	return admissionActionResult(ctx, "resolve_action_descriptor")(selectActionDescriptor(request, descriptors, streaming))
}

// unavailableActionDescriptor is the outcome of a request no descriptor was found
// for because the provider describes none. A type or instance action may still run
// undescribed: its catalog capability admits it. A connection or plugin action has
// no such capability, so only a descriptor admits it.
func unavailableActionDescriptor(request ActionRequest) (*ActionDescriptor, error) {
	if request.ExpectedDescriptor != nil {
		return nil, NewError("RESET_REQUIRED", "Expected action descriptor is unavailable.")
	}
	if scope := request.Scope(); scope == ActionScopeConnection || scope == ActionScopePlugin {
		return nil, NewError(errorCodeUnsupported, "Action is not advertised.")
	}
	return nil, nil //nolint:nilnil // Nil is valid absent optional discovery metadata, not a missing required result.
}

// selectActionDescriptor picks the descriptor that advertises the requested action
// and checks the request against it. An ID that two descriptors share is
// ambiguous: it is refused, never resolved to the first of them.
func selectActionDescriptor(
	request ActionRequest,
	descriptors []ActionDescriptor,
	streaming bool,
) (*ActionDescriptor, error) {
	if descriptors == nil {
		return unavailableActionDescriptor(request)
	}
	if err := ValidateActionDescriptors(descriptors); err != nil {
		return nil, err
	}
	selected := -1
	for i := range descriptors {
		if descriptors[i].ID != request.Action {
			continue
		}
		if selected >= 0 {
			return nil, invalid("duplicate action descriptor")
		}
		selected = i
	}
	if selected >= 0 {
		descriptor := cloneActionDescriptor(descriptors[selected])
		return &descriptor, ValidateActionDescriptorRequest(request, descriptor, streaming)
	}
	if request.ExpectedDescriptor != nil {
		return nil, NewError("RESET_REQUIRED", "Expected action descriptor is unavailable.")
	}
	return nil, NewError(errorCodeUnsupported, "Action is not advertised.")
}

// ValidateResolvedActionOutput validates only constraints actually discovered.
func ValidateResolvedActionOutput(descriptor *ActionDescriptor, value Value) error {
	if descriptor == nil {
		return ValidateValue(value)
	}
	return ValidateActionOutput(*descriptor, value)
}

// GetActions returns the descriptors of the scope its arguments name. A route and
// a type give the instance and type actions of that type, whose declarations agree
// across scopes: a conflicting ID is omitted because this discovery API cannot
// express its scope. A route and an empty type give the connection actions of
// Config.ConnectionActions, and an empty route and an empty type the plugin
// actions of Config.PluginActions; both answer an empty, not nil, list when the
// controller declares none, since discovery of these scopes is never unknown. A
// type needs a route.
func (c *Controller[T]) GetActions(ctx context.Context, route AccessRoute, typ string) ([]ActionDescriptor, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if typ == "" && route.Connection == "" {
		return declaredActions(c.pluginActions), nil
	}
	if err := validateRoute(route); err != nil {
		return nil, err
	}
	if typ == "" {
		return declaredActions(c.connectionActions), nil
	}
	registrations, err := c.registrations(ctx, route, typ)
	if err != nil {
		return nil, err
	}
	return mergeScopedActionDescriptors(registrations)
}

// declaredActions is an owned copy of the descriptors of a connection or plugin
// registration: empty, never nil, when the controller declares none.
func declaredActions[T any](registration *Registration[T]) []ActionDescriptor {
	if registration == nil || len(registration.Actions) == 0 {
		return []ActionDescriptor{}
	}
	return cloneActionDescriptors(registration.Actions)
}

// mergeScopedActionDescriptors preserves unknown versus explicitly empty discovery.
// A conflicting ID cannot describe all scopes, so it is omitted from the catalog.
func mergeScopedActionDescriptors[T any](registrations []Registration[T]) ([]ActionDescriptor, error) {
	var out []ActionDescriptor
	positions := make(map[string]int)
	conflicts := make(map[string]bool)
	for _, registration := range registrations {
		if err := validateRegistrationActions(registration.Actions); err != nil {
			return nil, err
		}
		if registration.Actions != nil && out == nil {
			out = make([]ActionDescriptor, 0)
		}
		for _, descriptor := range registration.Actions {
			if index, exists := positions[descriptor.ID]; exists {
				if !equalActionDescriptors(out[index], descriptor) {
					conflicts[descriptor.ID] = true
				}
			} else {
				positions[descriptor.ID] = len(out)
				out = append(out, descriptor)
			}
		}
	}
	filtered := out[:0]
	for _, descriptor := range out {
		if !conflicts[descriptor.ID] {
			filtered = append(filtered, descriptor)
		}
	}
	return cloneActionDescriptors(filtered), nil
}

// resolveActionDescriptor selects the same registration and descriptor as dispatch
// does on the requested lane, without leasing a client or running anything.
func (c *Controller[T]) resolveActionDescriptor(
	ctx context.Context,
	request ActionRequest,
	streaming bool,
) (descriptor *ActionDescriptor, err error) {
	var registration *Registration[T]
	defer c.guardContext(ctx, "resolve_action_descriptor", &registration, &err)
	registration, descriptor, err = c.selectAction(ctx, request, streaming)
	return admissionActionResult(ctx, "resolve_action_descriptor")(descriptor, err)
}

// selectAction admits an action request on a lane: the registration that serves it
// and the descriptor that admits it. A type or instance action is resolved against
// the route's catalog, as every operation is. A connection action has no type, so
// the route's catalog revision alone admits it, and a plugin action has no route,
// so no catalog applies. The two are served by Config.ConnectionActions and
// Config.PluginActions, and a descriptor must advertise them. The registration
// must also hold the handler of the lane.
func (c *Controller[T]) selectAction(
	ctx context.Context,
	request ActionRequest,
	streaming bool,
) (*Registration[T], *ActionDescriptor, error) {
	var registration *Registration[T]
	switch request.Scope() {
	case ActionScopePlugin:
		registration = c.pluginActions
	case ActionScopeConnection:
		if _, err := c.admitCatalog(ctx, "", request.Route); err != nil {
			return nil, nil, err
		}
		registration = c.connectionActions
	default:
		target := actionOperationTarget(request)
		var err error
		registration, _, err = c.resolve(
			ctx,
			target.route,
			target.provider,
			target.typ,
			"",
			target.scope,
			target.address,
			OperationAction,
		)
		if err != nil {
			return nil, nil, err
		}
	}
	if registration == nil {
		return nil, nil, admissionRejected(ctx, "resolve", NewError(errorCodeUnsupported, "Operation handler is not registered."))
	}
	descriptor, err := selectActionDescriptor(request, registration.Actions, streaming)
	if err != nil {
		return registration, nil, err
	}
	if streaming && registration.StreamAction == nil {
		return registration, nil, NewError(errorCodeUnsupported, "Streaming action handler is not registered.")
	}
	if !streaming && registration.Action == nil {
		return registration, nil, NewError(errorCodeUnsupported, "Action handler is not registered.")
	}
	return registration, descriptor, nil
}

// connectionActionRegistration validates Config.ConnectionActions and returns the
// registration the controller dispatches: the handlers, with an owned copy of the
// descriptors.
func connectionActionRegistration[T any](c *ConnectionActionRegistration[T]) (*Registration[T], error) {
	if err := validateActionRegistration(
		c.Actions, ActionScopeConnection, c.Action != nil, c.StreamAction != nil,
	); err != nil {
		return nil, err
	}
	return &Registration[T]{
		Action:       c.Action,
		StreamAction: c.StreamAction,
		Actions:      cloneActionDescriptors(c.Actions),
	}, nil
}

// pluginActionRegistration validates Config.PluginActions and returns the
// registration the controller dispatches. A plugin action has no client, so its
// handlers are adapted once, here, to the signature of a registration's.
func pluginActionRegistration[T any](p *PluginActionRegistration) (*Registration[T], error) {
	if err := validateActionRegistration(
		p.Actions, ActionScopePlugin, p.Action != nil, p.StreamAction != nil,
	); err != nil {
		return nil, err
	}
	registration := &Registration[T]{Actions: cloneActionDescriptors(p.Actions)}
	if action := p.Action; action != nil {
		registration.Action = func(ctx context.Context, _ *T, request ActionRequest) (Value, error) {
			return action(ctx, request)
		}
	}
	if stream := p.StreamAction; stream != nil {
		registration.StreamAction = func(
			ctx context.Context,
			_ *T,
			request ActionRequest,
			events chan<- ActionEvent,
		) error {
			return stream(ctx, request, events)
		}
	}
	return registration, nil
}

// validateActionRegistration checks the actions a connection or plugin registration
// declares: a valid catalog whose every descriptor has the registration's scope and
// a handler for its lane. These actions are declared with their handlers, so a
// descriptor without one is a construction error, not an unsupported request.
func validateActionRegistration(actions []ActionDescriptor, scope ActionScope, finite, streaming bool) error {
	if err := ValidateActionCatalog(actions); err != nil {
		return err
	}
	for i := range actions {
		switch action := &actions[i]; {
		case action.Scope != scope:
			return NewError("INVALID_REQUEST", "Action registration declares an action of another scope.")
		case action.Streaming && !streaming:
			return NewError("INVALID_REQUEST", "Action registration declares a streaming action without StreamAction.")
		case !action.Streaming && !finite:
			return NewError("INVALID_REQUEST", "Action registration declares a finite action without Action.")
		}
	}
	return nil
}

// validateRegistrationActions checks the actions a registration declares on its type:
// a valid catalog whose every descriptor has instance or type scope. The other two
// scopes have no type to be declared on; Config.ConnectionActions and
// Config.PluginActions declare them. It runs when a controller is constructed, for a
// static registration, and when a dynamic registration is discovered.
func validateRegistrationActions(actions []ActionDescriptor) error {
	if err := ValidateActionCatalog(actions); err != nil {
		return err
	}
	for i := range actions {
		if scope := actions[i].Scope; scope == ActionScopeConnection || scope == ActionScopePlugin {
			return NewError("INVALID_REQUEST", "Registration declares an action of a scope that has no type.")
		}
	}
	return nil
}
