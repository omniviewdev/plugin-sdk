package resourcev2

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"

	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
)

// ValidateActionDescriptorRequest checks the advertised target, execution lane,
// and input. Resolution may precede consent and token minting. Only dispatch
// requires the host's grant for a declaration naming a connection owner.
func ValidateActionDescriptorRequest(request ActionRequest, descriptor sdkaction.Descriptor, streaming bool) error {
	if err := admission(descriptor); err != nil {
		return err
	}
	if err := validateResourceActionDescriptor(descriptor); err != nil {
		return err
	}
	return validateActionDescriptorRequest(request, descriptor, streaming)
}

// validateActionDescriptorRequest checks the dispatch lane of an admitted declaration.
func validateActionDescriptorRequest(request ActionRequest, descriptor sdkaction.Descriptor, streaming bool) error {
	if request.ExpectedDescriptor != nil && !pinsDescriptor(*request.ExpectedDescriptor, descriptor) {
		return NewError("RESET_REQUIRED", "Action descriptor changed.")
	}
	if descriptor.ID != request.Action {
		return invalid("action descriptor does not match request")
	}
	if descriptor.Scope != request.Scope() {
		return invalid("action scope does not match target")
	}
	if descriptor.Effect == sdkaction.EffectOpenUI || descriptor.Streaming != streaming {
		return NewError(errorCodeUnsupported, "Action execution lane is unsupported.")
	}
	if request.Delegated() && descriptor.ConnectionOwner == "" {
		return invalid(delegationDeclaredNot)
	}
	return ValidateActionInput(descriptor, request.Input)
}

// pinsDescriptor reports whether a run pinned to pinned is a run of declared: of the declaration as it is, or as a host
// that does not read the form hints, who an action is for, or what takes it back, was sent it.
func pinsDescriptor(pinned, declared sdkaction.Descriptor) bool {
	if equalActionDescriptors(pinned, declared) || equalActionDescriptors(pinned, declared.WithoutFormHints()) {
		return true
	}
	if declared.ParamsSchema != nil && declared.ParamsSchema.HasFormPaths() &&
		pinsDescriptor(pinned, declared.WithoutFormPaths()) {
		return true
	}
	if declared.ReversedBy != "" && pinsDescriptor(pinned, declared.WithoutReversedBy()) {
		return true
	}
	if declared.Presentation == nil || !declared.Presentation.AgentOnly {
		return false
	}
	return pinsDescriptor(pinned, declared.WithoutAgentOnly())
}

func equalActionDescriptors(a, b sdkaction.Descriptor) bool {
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
) (*sdkaction.Descriptor, error) {
	return resolveActionObservation(ctx, provider, request, streaming, false)
}

// ResolveAdvertisedActionDescriptor resolves the exact action declaration and,
// for pinned requests, also requires the same declaration in public discovery.
// An unpinned request retains the provider's ordinary scoped resolution.
func ResolveAdvertisedActionDescriptor(
	ctx context.Context,
	provider any,
	request ActionRequest,
	streaming bool,
) (*sdkaction.Descriptor, error) {
	return resolveActionObservation(ctx, provider, request, streaming, true)
}

func resolveActionObservation(
	ctx context.Context,
	provider any,
	request ActionRequest,
	streaming, requireAdvertisement bool,
) (*sdkaction.Descriptor, error) {
	if err := ValidateActionRequest(request); err != nil {
		return nil, admissionRejected(ctx, "resolve_action_descriptor", err)
	}
	resolver, scoped := provider.(interface {
		resolveActionDescriptor(context.Context, ActionRequest, bool) (*sdkaction.Descriptor, error)
	})
	if scoped && (!requireAdvertisement || request.ExpectedDescriptor == nil) {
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
	descriptor, err := admissionActionResult(ctx, "resolve_action_descriptor")(selectActionDescriptor(request, descriptors, streaming))
	if err != nil || !scoped {
		return descriptor, err
	}
	return resolver.resolveActionDescriptor(ctx, request, streaming)
}

// unavailableActionDescriptor is the outcome of a request no descriptor was found
// for because the provider describes none. A type or instance action may still run
// undescribed: its catalog capability admits it. A connection or plugin action has
// no such capability, so only a descriptor admits it.
func unavailableActionDescriptor(request ActionRequest) (*sdkaction.Descriptor, error) {
	if request.ExpectedDescriptor != nil {
		return nil, NewError("RESET_REQUIRED", "Expected action descriptor is unavailable.")
	}
	if scope := request.Scope(); scope == sdkaction.ScopeConnection || scope == sdkaction.ScopePlugin {
		return nil, NewError(errorCodeUnsupported, "Action is not advertised.")
	}
	return nil, nil //nolint:nilnil // Nil is valid absent optional discovery metadata, not a missing required result.
}

// selectActionDescriptor admits discovery and checks the request against its declaration.
func selectActionDescriptor(
	request ActionRequest,
	descriptors []sdkaction.Descriptor,
	streaming bool,
) (*sdkaction.Descriptor, error) {
	if descriptors == nil {
		return unavailableActionDescriptor(request)
	}
	scope := request.Scope()
	if scope == sdkaction.ScopeInstance {
		scope = sdkaction.ScopeType
	}
	if err := validateResourceActionCatalog(descriptors, scope); err != nil {
		return nil, err
	}
	for i := range descriptors {
		if descriptors[i].ID == request.Action {
			descriptor := descriptors[i].Clone()
			return &descriptor, validateActionDescriptorRequest(request, descriptor, streaming)
		}
	}
	if request.ExpectedDescriptor != nil {
		return nil, NewError("RESET_REQUIRED", "Expected action descriptor is unavailable.")
	}
	return nil, NewError(errorCodeUnsupported, "Action is not advertised.")
}

// ValidateActionPreview admits the Preview a provider answered to a dry run. One that
// breaks its bounds is INTERNAL: the provider is at fault, and it is never returned.
func ValidateActionPreview(preview sdkaction.Preview) error {
	if err := preview.Validate(); err != nil {
		return &ResourceOperationError{Code: errorCodeInternal, Message: "Action returned an invalid preview.", Err: err}
	}
	return nil
}

// ValidateResolvedActionOutput validates only constraints actually discovered.
func ValidateResolvedActionOutput(descriptor *sdkaction.Descriptor, value Value) error {
	if descriptor == nil {
		return ValidateValue(value)
	}
	return ValidateActionOutput(*descriptor, value)
}

// ValidateActionCatalogResponse admits the declarations returned by GetActions.
// A resource type admits both instance and type declarations. Connection and
// plugin catalogs admit only their exact scope. ConnectionOwner is valid on a
// connection action alone, which then runs only delegated, unary and with no preview.
func ValidateActionCatalogResponse(route AccessRoute, typ string, actions []sdkaction.Descriptor) error {
	scope, err := actionCatalogScope(route, typ)
	if err != nil {
		return err
	}
	return validateResourceActionCatalog(actions, scope)
}

func actionCatalogScope(route AccessRoute, typ string) (sdkaction.Scope, error) {
	if typ == "" && route.Connection == "" {
		return sdkaction.ScopePlugin, nil
	}
	if err := validateRoute(route); err != nil {
		return "", err
	}
	if typ == "" {
		return sdkaction.ScopeConnection, nil
	}
	if err := text(typ, true); err != nil {
		return "", err
	}
	return sdkaction.ScopeType, nil
}

func validateResourceActionDescriptor(descriptor sdkaction.Descriptor) error {
	if err := actionValidationError(sdkaction.Validate(descriptor)); err != nil {
		return err
	}
	return validateDelegatedDescriptor(&descriptor)
}

// validateAuthoredActionCatalog is validateResourceActionCatalog for the actions a plugin declares or registers: it
// also holds them to the rules of an author (sdkaction.ValidateAuthoredCatalog). What a host reads from a plugin built
// on an earlier SDK goes through validateResourceActionCatalog, which keeps the limits of SDK v0.58.0.
func validateAuthoredActionCatalog(actions []sdkaction.Descriptor, catalogScope sdkaction.Scope) error {
	if err := validateResourceActionCatalog(actions, catalogScope); err != nil {
		return err
	}
	return actionValidationError(sdkaction.ValidateAuthoredCatalog(actions))
}

func validateResourceActionCatalog(actions []sdkaction.Descriptor, catalogScope sdkaction.Scope) error {
	if err := admission(actions); err != nil {
		return err
	}
	if err := actionValidationError(sdkaction.ValidateCatalog(actions)); err != nil {
		return err
	}
	for i := range actions {
		descriptor := &actions[i]
		if err := validateDelegatedDescriptor(descriptor); err != nil {
			return err
		}
		if descriptor.Scope != catalogScope &&
			(catalogScope != sdkaction.ScopeType || descriptor.Scope != sdkaction.ScopeInstance) {
			return invalid("action catalog descriptor scope does not match target")
		}
	}
	return nil
}

// validateNamedActions holds the actions that a declaration names to what a host can do with them: every one is
// declared in the same registration and is what its member says (see formStateRead and opposite). NewController holds
// each registration, and the connection and plugin actions, to this.
func validateNamedActions(actions []sdkaction.Descriptor) error {
	for i := range actions {
		action := &actions[i]
		if action.ReversedBy != "" {
			if _, fits := opposite(actions, action); !fits {
				return invalid("action is reversed by no write of the same scope that a person is offered and that names " +
					"no opposite of its own")
			}
		}
		if action.FormState != "" {
			if _, fits := formStateRead(actions, action); !fits {
				return invalid("action form state does not name a finite read of the same scope without confirmation or input")
			}
		}
	}
	return nil
}

// fittingNamedActions is validateNamedActions for a registration built while the plugin runs, where rights or an
// optional part can leave an action out: it never refuses. A member that names an action that is not there stays, and
// one that names an action that cannot be what it says is dropped. The actions given are not changed.
func fittingNamedActions(actions []sdkaction.Descriptor) []sdkaction.Descriptor {
	out, copied := actions, false
	drop := func(i int, member func(*sdkaction.Descriptor)) {
		if !copied {
			out, copied = slices.Clone(actions), true
		}
		member(&out[i])
	}
	for i := range actions {
		action := &actions[i]
		if action.ReversedBy != "" {
			if declared, fits := opposite(actions, action); declared && !fits {
				drop(i, func(d *sdkaction.Descriptor) { d.ReversedBy = "" })
			}
		}
		if action.FormState != "" {
			if declared, fits := formStateRead(actions, action); declared && !fits {
				drop(i, func(d *sdkaction.Descriptor) { d.FormState = "" })
			}
		}
	}
	return out
}

// opposite reports whether the action that ReversedBy names is among actions, and whether it can take a state back: a
// write of the same scope that a person is offered. It names no opposite itself: only the action that opens a state
// does, or two that name each other would never end it.
func opposite(actions []sdkaction.Descriptor, opener *sdkaction.Descriptor) (bool, bool) {
	i := slices.IndexFunc(actions, func(a sdkaction.Descriptor) bool { return a.ID == opener.ReversedBy })
	if i < 0 {
		return false, false
	}
	named := &actions[i]
	return true, named.Scope == opener.Scope && named.PersonEligible() && named.ReversedBy == "" &&
		(named.Effect == sdkaction.EffectWrite || named.Effect == sdkaction.EffectDestructive)
}

// formStateRead reports whether the action that FormState names is among actions, and whether a form can run it: a
// finite read of the same scope without a confirmation that requires no input, since a host has none to send.
func formStateRead(actions []sdkaction.Descriptor, form *sdkaction.Descriptor) (bool, bool) {
	i := slices.IndexFunc(actions, func(a sdkaction.Descriptor) bool { return a.ID == form.FormState })
	if i < 0 {
		return false, false
	}
	read := &actions[i]
	return true, read.Scope == form.Scope && read.Effect == sdkaction.EffectRead && !read.Streaming &&
		read.Confirmation == nil && (read.ParamsSchema == nil || len(read.ParamsSchema.Required) == 0)
}

// GetActions returns the descriptors of the scope its arguments name. A route and
// a type give the instance and type actions of that type, whose declarations agree
// across scopes: a conflicting ID is omitted because this discovery API cannot
// express its scope. A route and an empty type give the connection actions of
// Config.ConnectionActions, and an empty route and an empty type the plugin
// actions of Config.PluginActions; both answer an empty, not nil, list when the
// controller declares none, since discovery of these scopes is never unknown. A
// type needs a route.
func (c *Controller[T]) GetActions(ctx context.Context, route AccessRoute, typ string) ([]sdkaction.Descriptor, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	scope, err := actionCatalogScope(route, typ)
	if err != nil {
		return nil, err
	}
	switch scope {
	case sdkaction.ScopePlugin:
		return declaredActions(c.pluginActions), nil
	case sdkaction.ScopeConnection:
		return declaredActions(c.connectionActions), nil
	}
	registrations, err := c.registrations(ctx, route, typ)
	if err != nil {
		return nil, err
	}
	return mergeScopedActionDescriptors(registrations)
}

// DeclaredConnectionActions are the actions of Config.ConnectionActions, as GetActions gives them for a connection. A
// description of the plugin lists them: it needs no connection and calls no handler.
func (c *Controller[T]) DeclaredConnectionActions() []sdkaction.Descriptor {
	return declaredActions(c.connectionActions)
}

// declaredActions is an owned copy of the descriptors of a connection or plugin
// registration: empty, never nil, when the controller declares none.
func declaredActions[T any](registration *Registration[T]) []sdkaction.Descriptor {
	if registration == nil || len(registration.Actions) == 0 {
		return []sdkaction.Descriptor{}
	}
	return cloneActionDescriptors(registration.Actions)
}

// mergeScopedActionDescriptors preserves unknown versus explicitly empty discovery.
// A conflicting ID cannot describe all scopes, so it is omitted from the catalog.
func mergeScopedActionDescriptors[T any](registrations []Registration[T]) ([]sdkaction.Descriptor, error) {
	if len(registrations) == 1 {
		actions := registrations[0].Actions
		if err := validateAuthoredActionCatalog(actions, sdkaction.ScopeType); err != nil {
			return nil, err
		}
		return cloneActionDescriptors(actions), nil
	}
	var out []sdkaction.Descriptor
	positions := make(map[string]int)
	conflicts := make(map[string]bool)
	for _, registration := range registrations {
		if err := validateAuthoredActionCatalog(registration.Actions, sdkaction.ScopeType); err != nil {
			return nil, err
		}
		if registration.Actions != nil && out == nil {
			out = make([]sdkaction.Descriptor, 0)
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
	if err := validateAuthoredActionCatalog(filtered, sdkaction.ScopeType); err != nil {
		return nil, err
	}
	// A registration alone may leave the opposite to another: here it is judged against the whole list.
	return cloneActionDescriptors(fittingNamedActions(filtered)), nil
}

// resolveActionDescriptor selects the same registration and descriptor as dispatch
// does on the requested lane, without leasing a client or running anything.
func (c *Controller[T]) resolveActionDescriptor(
	ctx context.Context,
	request ActionRequest,
	streaming bool,
) (descriptor *sdkaction.Descriptor, err error) {
	var registration *Registration[T]
	defer c.guardContext(ctx, "resolve_action_descriptor", &registration, &err)
	registration, descriptor, err = c.selectAction(ctx, request, streaming)
	if err == nil && request.Scope() == sdkaction.ScopeConnection && descriptor.ConnectionOwner == "" {
		_, err = c.admitCatalog(ctx, "", request.Route)
	}
	return admissionActionResult(ctx, "resolve_action_descriptor")(descriptor, err)
}

// selectAction admits an action request on a lane: the registration that serves it
// and the descriptor that admits it. A type or instance action is resolved against
// the route's catalog, as every operation is. A connection action has no type, so
// the caller can select its declaration before leasing or checking a local route.
// A plugin action has no route. The two are served by Config.ConnectionActions and
// Config.PluginActions, and a descriptor must advertise them. The registration
// must also hold the handler of the lane.
func (c *Controller[T]) selectAction(
	ctx context.Context,
	request ActionRequest,
	streaming bool,
) (*Registration[T], *sdkaction.Descriptor, error) {
	registration, err := c.selectActionRegistration(ctx, request)
	if err != nil {
		return nil, nil, err
	}
	descriptor, err := selectActionDescriptor(request, registration.Actions, streaming)
	if err != nil {
		return registration, nil, err
	}
	if streaming && registration.StreamAction == nil {
		return registration, nil, NewError(errorCodeUnsupported, "Streaming action handler is not registered.")
	}
	// A planned action has no run: see PlanAction.
	if !streaming && registration.Action == nil && (descriptor == nil || descriptor.Accepts == nil) {
		return registration, nil, NewError(errorCodeUnsupported, "Action handler is not registered.")
	}
	return registration, descriptor, nil
}

// selectActionRegistration finds the registration that serves the target of an action
// request: see selectAction for how each scope is admitted.
func (c *Controller[T]) selectActionRegistration(
	ctx context.Context,
	request ActionRequest,
) (*Registration[T], error) {
	var registration *Registration[T]
	switch request.Scope() {
	case sdkaction.ScopePlugin:
		registration = c.pluginActions
	case sdkaction.ScopeConnection:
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
			return nil, err
		}
	}
	if registration == nil {
		return nil, admissionRejected(ctx, "resolve", NewError(errorCodeUnsupported, "Operation handler is not registered."))
	}
	return registration, nil
}

// connectionActionRegistration validates Config.ConnectionActions and returns the
// registration the controller dispatches: the handlers, with an owned copy of the
// descriptors.
func connectionActionRegistration[T any](c *ConnectionActionRegistration[T]) (*Registration[T], error) {
	if err := validateActionRegistration(
		c.Actions, sdkaction.ScopeConnection, c.Action != nil, c.PreviewAction != nil, c.StreamAction != nil,
		c.ActionAccess != nil, c.PlanAction != nil,
	); err != nil {
		return nil, err
	}
	return &Registration[T]{
		planAction:    c.PlanAction,
		Action:        c.Action,
		PreviewAction: c.PreviewAction,
		StreamAction:  c.StreamAction,
		ActionAccess:  c.ActionAccess,
		Actions:       cloneActionDescriptors(c.Actions),
	}, nil
}

// pluginActionRegistration validates Config.PluginActions and returns the
// registration the controller dispatches. A plugin action has no client, so its
// handlers are adapted once, here, to the signature of a registration's.
func pluginActionRegistration[T any](p *PluginActionRegistration) (*Registration[T], error) {
	if err := validateActionRegistration(
		p.Actions, sdkaction.ScopePlugin, p.Action != nil, p.PreviewAction != nil, p.StreamAction != nil, false, false,
	); err != nil {
		return nil, err
	}
	registration := &Registration[T]{Actions: cloneActionDescriptors(p.Actions)}
	if action := p.Action; action != nil {
		registration.Action = func(ctx context.Context, _ *T, request ActionRequest) (Value, error) {
			return action(ctx, request)
		}
	}
	if preview := p.PreviewAction; preview != nil {
		registration.PreviewAction = func(ctx context.Context, _ *T, request ActionRequest) (sdkaction.Preview, error) {
			return preview(ctx, request)
		}
	}
	if stream := p.StreamAction; stream != nil {
		registration.StreamAction = func(
			ctx context.Context,
			_ *T,
			request ActionRequest,
			events chan<- sdkaction.Event[Value, ResourceOperationError, ActivityPresentation],
		) error {
			return stream(ctx, request, events)
		}
	}
	return registration, nil
}

// validateActionPreviews requires the preview handler of a registration that
// declares a preview: an action that declares one without it could only be run.
func validateActionPreviews(actions []sdkaction.Descriptor, handler bool) error {
	if handler {
		return nil
	}
	for i := range actions {
		if actions[i].Preview != "" {
			return invalid("Action registration declares a preview without PreviewAction.")
		}
	}
	return nil
}

// declaresProviderAccess reports whether any descriptor declares the provider arm.
func declaresProviderAccess(actions []sdkaction.Descriptor) bool {
	return slices.ContainsFunc(actions, func(d sdkaction.Descriptor) bool {
		return d.Availability != nil && d.Availability.Provider != nil
	})
}

// validateActionAccess requires the access handler of a registration that declares
// the provider arm, and refuses one that has a handler and declares none: a provider
// is asked only about actions that opted in, so the handler could never be called.
func validateActionAccess(actions []sdkaction.Descriptor, handler bool) error {
	declared := declaresProviderAccess(actions)
	switch {
	case declared && !handler:
		return invalid("Action registration declares provider access without ActionAccess.")
	case handler && !declared:
		return invalid("Action registration has ActionAccess and declares no provider access.")
	}
	return nil
}

// validateActionRegistration checks a connection or plugin catalog and requires
// handlers for every executable declaration on its advertised lane.
func validateActionRegistration(
	actions []sdkaction.Descriptor, scope sdkaction.Scope, finite, previews, streaming, access, plans bool,
) error {
	if err := validateAuthoredActionCatalog(actions, scope); err != nil {
		return err
	}
	if err := validateNamedActions(actions); err != nil {
		return err
	}
	if err := validateActionPreviews(actions, previews); err != nil {
		return err
	}
	if err := validateActionAccess(actions, access); err != nil {
		return err
	}
	planned := slices.ContainsFunc(actions, func(d sdkaction.Descriptor) bool { return d.Accepts != nil })
	switch {
	case planned && !plans:
		return invalid("Action registration declares an action that accepts objects without PlanAction.")
	case plans && !planned:
		return invalid("Action registration has PlanAction and declares no action that accepts objects.")
	}
	for i := range actions {
		switch descriptor := &actions[i]; {
		case descriptor.Effect == sdkaction.EffectOpenUI || descriptor.Accepts != nil:
			continue
		case descriptor.Streaming && !streaming:
			return invalid("Action registration declares a streaming action without StreamAction.")
		case !descriptor.Streaming && !finite:
			return invalid("Action registration declares a finite action without Action.")
		}
	}
	return nil
}

func cloneActionDescriptors(descriptors []sdkaction.Descriptor) []sdkaction.Descriptor {
	if descriptors == nil {
		return nil
	}
	copied := make([]sdkaction.Descriptor, len(descriptors))
	for i := range descriptors {
		copied[i] = descriptors[i].Clone()
	}
	return copied
}
