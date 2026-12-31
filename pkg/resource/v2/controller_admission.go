package resourcev2

import (
	"context"
	"reflect"
	"slices"

	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
)

func (c *Controller[T]) registrations(ctx context.Context, route AccessRoute, typ string) ([]Registration[T], error) {
	var result []Registration[T]
	for _, r := range c.cfg.Registrations {
		if r.Type == typ && (r.Connection == "" || r.Connection == route.Connection) {
			result = append(result, r)
		}
	}
	if c.cfg.ResolveRegistration != nil {
		r, err := c.cfg.ResolveRegistration(ctx, route, typ)
		if err != nil {
			return nil, err
		}
		if r.Type != typ || (r.Connection != "" && r.Connection != route.Connection) {
			return nil, NewError("INTERNAL", "Dynamic registration changed the requested type or route.")
		}
		r.Actions = fittingNamedActions(r.Actions)
		if err = validateActionPreviews(r.Actions, r.PreviewAction != nil); err != nil {
			return nil, err
		}
		broken := validateWrites(r, c.cfg.reaches())
		for _, other := range result {
			if broken == nil {
				broken = effectsMeet(r, other)
			}
		}
		if !c.cfg.DynamicActionAccess && (r.ActionAccess != nil || declaresProviderAccess(r.Actions)) {
			return nil, NewError("INVALID_REQUEST", "Dynamic provider access requires Config.DynamicActionAccess.")
		}
		if err = validateActionAccess(r.Actions, r.ActionAccess != nil); err != nil {
			return nil, err
		}
		if !c.cfg.DynamicActionRevision && r.PinsRevision {
			return nil, NewError("INVALID_REQUEST", "Dynamic action revisions require Config.DynamicActionRevision.")
		}
		result = append(result, r)
		if broken != nil {
			withhold(ctx, result, c.cfg.reaches(), broken)
		}
	}
	return result, nil
}

func handles[T any](r Registration[T], op Operation) bool {
	switch op {
	case OperationGet:
		return r.Get != nil
	case OperationEnumerate:
		return r.Enumerate != nil
	case OperationNativeQuery:
		return r.NativeQuery != nil
	case OperationCreate:
		return !r.withheld && (r.Mutate != nil || r.Create != nil)
	case OperationMutationUpdate:
		return r.Mutate != nil
	case OperationDelete:
		return r.Mutate != nil
	case OperationAction:
		return r.Action != nil || r.StreamAction != nil
	case OperationSourceUpdates:
		return r.Source != nil
	default:
		return false
	}
}

// intersectScope narrows a catalog declaration to a registration restriction.
func intersectScope(a, b QueryScope) (QueryScope, bool) {
	if b == nil {
		return a, true
	}
	if len(a) != len(b) {
		return nil, false
	}
	out := make(QueryScope, 0, len(a))
	for _, ac := range a {
		constraint, ok := intersectConstraint(ac, scopeConstraint(b, ac.Dimension))
		if !ok {
			return nil, false
		}
		out = append(out, constraint)
	}
	return out, true
}

func intersectConstraint(a ScopeConstraint, b *ScopeConstraint) (ScopeConstraint, bool) {
	if b == nil {
		return ScopeConstraint{}, false
	}
	if a.Match == ScopeAny {
		return *b, true
	}
	if b.Match == ScopeAny {
		return a, true
	}
	if a.Values == nil || b.Values == nil {
		return ScopeConstraint{}, false
	}
	values := make([]string, 0)
	for _, value := range *a.Values {
		if slices.Contains(*b.Values, value) {
			values = append(values, value)
		}
	}
	return ScopeConstraint{Dimension: a.Dimension, Match: ScopeOneOf, Values: &values}, true
}

func scopeContains(outer, inner QueryScope) bool {
	if outer == nil {
		return true
	}
	if len(outer) != len(inner) {
		return false
	}
	for _, wanted := range inner {
		allowed := scopeConstraint(outer, wanted.Dimension)
		if allowed == nil || !constraintContains(*allowed, wanted) {
			return false
		}
	}
	return true
}

// SourceGuaranteeForTarget returns the first source-updates guarantee whose
// declared scope contains the target scope, matching operation admission.
// It returns an empty string when no capability matches.
func SourceGuaranteeForTarget(descriptor ResourceType, target ReadTarget) string {
	for _, capability := range descriptor.Capabilities {
		if capability.Operation == OperationSourceUpdates && scopeContains(capability.Scope, target.Scope) {
			return capability.Guarantee
		}
	}
	return ""
}

func scopeConstraint(scope QueryScope, dimension string) *ScopeConstraint {
	for i := range scope {
		if scope[i].Dimension == dimension {
			return &scope[i]
		}
	}
	return nil
}

func constraintContains(allowed, wanted ScopeConstraint) bool {
	if allowed.Match == ScopeAny {
		return true
	}
	if wanted.Match != ScopeOneOf || wanted.Values == nil || allowed.Values == nil {
		return false
	}
	for _, value := range *wanted.Values {
		if !slices.Contains(*allowed.Values, value) {
			return false
		}
	}
	return true
}

// Catalog discovers one explicit route under a generation lease without starting
// clients or requiring an accepted catalog observation. It validates callback
// output, intersects advertised capabilities with installed registrations/scopes,
// and binds the revision to this controller or native generation.
// Callback containers must remain stable during SDK use; the result is not a
// blanket deep copy. Catalog callbacks may reenter WithClient using the supplied
// context, but must not synchronously retire their leased generation.
func (c *Controller[T]) Catalog(ctx context.Context, request CatalogRequest) (catalog Catalog, err error) {
	var registration *Registration[T]
	defer c.guardContext(ctx, "catalog", &registration, &err)
	ctx, _, done, err := c.lease(ctx, request.Route)
	if err != nil {
		return Catalog{}, err
	}
	defer done()
	catalog, err = c.cfg.Catalog(ctx, request)
	if err != nil {
		return Catalog{}, err
	}
	if err = ctx.Err(); err != nil {
		return Catalog{}, err
	}
	if err = ValidateProviderCatalog(ctx, c, catalog); err != nil {
		return Catalog{}, err
	}
	catalog.Types = append([]ResourceType(nil), catalog.Types...)
	for i := range catalog.Types {
		typ := &catalog.Types[i]
		if err = c.catalogCapabilities(ctx, request.Route, typ); err != nil {
			return Catalog{}, err
		}
	}
	nonce := c.catalogNonce
	if slot, ok := ctx.Value(catalogSlotKey{}).(*clientSlot[T]); ok {
		c.mu.Lock()
		current := c.clients[request.Route.Connection] == slot && !slot.stopping && slot.ctx.Err() == nil
		c.mu.Unlock()
		if !current {
			return Catalog{}, NewError("RESET_REQUIRED", "Catalog client generation retired.")
		}
		nonce = slot.catalogNonce
	}
	if ctx.Err() != nil {
		return Catalog{}, NewError("RESET_REQUIRED", "Catalog client generation retired.")
	}
	catalog.Unread = repairUnread(catalog.Unread)
	bound := slices.Clone(catalog.Unread)
	for _, typ := range catalog.Types { // What a person was told of a write is part of what the host accepted.
		for _, w := range typ.Writes {
			bound = append(bound, typ.Type, w.Verb, string(w.Consent))
		}
	}
	catalog.Revision = boundCatalogRevision(nonce, catalog.Revision, bound...)
	return catalog, nil
}

// CatalogChanged tells the controller that Config.Catalog or ResolveRegistration
// answers something else than before, for any route. Call it after the new answer
// is served and outside a catalog callback. An open source that follows is
// checked against the new catalog before it emits again, and ends with a
// bindingChanged reset when its own selected contract is no longer offered. A
// provider whose catalog never changes while a source is open needs no call.
func (c *Controller[T]) CatalogChanged() {
	c.catalogChanges.Add(1)
}

// catalogCapabilities intersects declared support with installed registration
// scopes without changing the provider-owned capability slice.
func (c *Controller[T]) catalogCapabilities(ctx context.Context, route AccessRoute, typ *ResourceType) error {
	registrations, err := c.registrations(ctx, route, typ.Type)
	if err != nil {
		return err
	}
	caps := make([]Capability, 0, len(typ.Capabilities))
	for _, capability := range typ.Capabilities {
		for _, registration := range registrations {
			candidate, ok, candidateErr := registeredCapability(capability, registration, typ.QueryDimensions)
			if candidateErr != nil {
				return candidateErr
			}
			if !ok {
				continue
			}
			if !slices.ContainsFunc(caps, func(previous Capability) bool {
				return reflect.DeepEqual(previous, candidate)
			}) {
				caps = append(caps, candidate)
			}
		}
	}
	typ.Capabilities = caps
	return declareWrites(typ, registrations)
}

func registeredCapability[T any](
	capability Capability,
	registration Registration[T],
	dimensions []Dimension,
) (Capability, bool, error) {
	if !handles(registration, capability.Operation) {
		return Capability{}, false, nil
	}
	if registration.Scope != nil {
		if err := ValidateScope(registration.Scope, dimensions); err != nil {
			return Capability{}, false, err
		}
	}
	scope, ok := intersectScope(capability.Scope, registration.Scope)
	if ok && capability.DryRun && registration.MutateDryRun == nil {
		return Capability{}, false, NewError("INVALID_REQUEST", "A dry run capability needs a MutateDryRun handler.")
	}
	if ok && capability.Patch && registration.MutatePatch == nil {
		return Capability{}, false, NewError("INVALID_REQUEST", "A patch capability needs a MutatePatch handler.")
	}
	return Capability{
		Operation: capability.Operation, Scope: scope, Guarantee: capability.Guarantee,
		DryRun: capability.DryRun, Patch: capability.Patch,
	}, ok, nil
}

// ScopeForAddress projects validated identity onto declared query dimensions.
// Selection-only dimensions remain explicit any/unknown. This is support
// qualification only: callers must independently admit trusted access covering
// that entire derived scope and must never infer a narrower native selection.
func ScopeForAddress(address ResourceAddress, descriptor ResourceType) (QueryScope, error) {
	if err := ValidateAddress(address, descriptor.IdentityDimensions); err != nil {
		return nil, err
	}
	if _, err := dimensions(descriptor.QueryDimensions); err != nil {
		return nil, err
	}
	scope, _ := queryScopeForIdentity(address, descriptor.QueryDimensions)
	return scope, nil
}

// queryScopeForIdentity does not infer selection-only dimensions from opaque IDs.
// An unknown dimension is any only for capability qualification, never evidence
// of narrow membership or authority to acquire a wider source.
func queryScopeForIdentity(address ResourceAddress, dimensions []Dimension) (QueryScope, bool) {
	scope := make(QueryScope, 0, len(dimensions))
	exact := true
	for _, dimension := range dimensions {
		constraint := ScopeConstraint{Dimension: dimension.Name, Match: ScopeAny}
		found := false
		for _, entry := range address.Scope {
			if entry.Dimension == dimension.Name {
				values := []string{entry.Value}
				constraint.Match, constraint.Values = ScopeOneOf, &values
				found = true
				break
			}
		}
		if !found {
			exact = false
		}
		scope = append(scope, constraint)
	}
	return scope, exact
}

// identityWithinQueryScope checks only dimensions shared by identity and query.
// Selection-only filtering and its coverage claim belong to the native source.
func identityWithinQueryScope(address ResourceAddress, scope QueryScope) bool {
	for _, entry := range address.Scope {
		constraint := scopeConstraint(scope, entry.Dimension)
		if constraint == nil || constraint.Match == ScopeAny {
			continue
		}
		if constraint.Values == nil || !slices.Contains(*constraint.Values, entry.Value) {
			return false
		}
	}
	return true
}

type operationTarget struct {
	route          AccessRoute
	provider       string
	typ            string
	representation string
	scope          QueryScope
	address        *ResourceAddress
	operation      Operation
	// dryRun is set for a mutation that asks for a dry run: admission then needs a capability
	// that declares Capability.DryRun, whatever other capability covers the scope.
	dryRun bool
	// patch is set for a mutation that carries a field patch: admission then needs a capability
	// that declares Capability.Patch, and with dryRun one capability that declares both.
	patch bool
	// write is set for a WriteRequest: it needs a provider with Write and not with Mutate.
	write bool
	// actionScope is set for an action only. A connection action names a route and
	// no type, and a plugin action neither: no catalog capability admits them.
	actionScope sdkaction.Scope
	// delegated marks an action that runs on a connection the host borrowed from another
	// plugin: its route is the owner's, so no catalog of this provider admits or fences it.
	delegated bool
}

func admitTarget(catalog Catalog, target operationTarget) (ResourceType, QueryScope, error) {
	if target.actionScope == sdkaction.ScopeConnection || target.actionScope == sdkaction.ScopePlugin {
		return ResourceType{}, nil, NewError("UNSUPPORTED", "Action scope is not declared by the route catalog.")
	}
	if catalog.Provider != target.provider {
		return ResourceType{}, nil, NewError("INVALID_REQUEST", "Request provider does not match the route catalog.")
	}
	var descriptor *ResourceType
	for i := range catalog.Types {
		if catalog.Types[i].Type == target.typ {
			descriptor = &catalog.Types[i]
			break
		}
	}
	if descriptor == nil {
		return ResourceType{}, nil, NewError("UNSUPPORTED", "Resource type is not declared by the route catalog.")
	}
	scope := target.scope
	if target.address != nil {
		if err := ValidateAddress(*target.address, descriptor.IdentityDimensions); err != nil {
			return ResourceType{}, nil, err
		}
		if scope == nil {
			scope, _ = queryScopeForIdentity(*target.address, descriptor.QueryDimensions)
		} else if err := ValidateScope(scope, descriptor.QueryDimensions); err != nil {
			return ResourceType{}, nil, err
		} else if !identityWithinQueryScope(*target.address, scope) {
			// A point read's own scope, which names the ID the address scope leaves any.
			return ResourceType{}, nil, NewError("INVALID_REQUEST", "Address is outside the requested scope.")
		}
	} else if err := ValidateScope(scope, descriptor.QueryDimensions); err != nil {
		return ResourceType{}, nil, err
	}
	if target.representation != "" && !declaresRepresentation(descriptor, target.representation) {
		return ResourceType{}, nil, NewError("UNSUPPORTED", "Representation is not declared by the route catalog.")
	}
	covered, patchable := false, false
	for _, capability := range descriptor.Capabilities {
		if capability.Operation == target.operation && scopeContains(capability.Scope, scope) {
			covered = true
			patchable = patchable || capability.Patch
			if (!target.dryRun || capability.DryRun) && (!target.patch || capability.Patch) {
				return *descriptor, scope, nil
			}
		}
	}
	if covered && target.patch && !patchable {
		return ResourceType{}, nil, NewError("UNSUPPORTED", "Patch is not declared for this type and scope.")
	}
	if covered && target.patch && target.dryRun {
		return ResourceType{}, nil, NewError("UNSUPPORTED", "Dry run of a patch is not declared for this type and scope.")
	}
	if covered {
		return ResourceType{}, nil, NewError("UNSUPPORTED", "Dry run is not declared for this type and scope.")
	}
	return ResourceType{}, nil, NewError("UNSUPPORTED", "Operation is not declared for this type and scope.")
}

func declaresRepresentation(descriptor *ResourceType, id string) bool {
	for i := range descriptor.Representations {
		if descriptor.Representations[i].ID == id {
			return true
		}
	}
	return false
}

// mutationOperation keeps mutation update distinct from advisory watch delivery.
func mutationOperation(verb string) Operation {
	switch verb {
	case "create":
		return OperationCreate
	case "update":
		return OperationMutationUpdate
	case "delete":
		return OperationDelete
	default:
		return ""
	}
}

// actionOperationTarget is what admission reads of an action request: its type or
// object for a type or instance action, the route alone for a connection action
// and nothing for a plugin action.
func actionOperationTarget(request ActionRequest) operationTarget {
	target := operationTarget{
		route: request.Route, operation: OperationAction, actionScope: request.Scope(), delegated: request.Delegated(),
	}
	switch target.actionScope {
	case sdkaction.ScopeType:
		target.provider = request.TypeTarget.Provider
		target.typ = request.TypeTarget.Type
		target.scope = request.TypeTarget.Scope
	case sdkaction.ScopeInstance:
		a := request.Reference.Address
		target.provider, target.typ, target.address = a.Provider, a.Type, &a
	}
	return target
}

func describeOperation(request any) (operationTarget, error) {
	switch request := request.(type) {
	case GetRequest:
		a := request.Reference.Address
		validationErr := ValidateGetRequest(request)
		return operationTarget{
			route:          request.Route,
			provider:       a.Provider,
			typ:            a.Type,
			representation: request.Representation,
			address:        &a,
			operation:      OperationGet,
		}, validationErr
	case EnumerateRequest:
		t := request.Target
		validationErr := ValidateEnumerateRequest(request)
		return operationTarget{
			route:          t.Route,
			provider:       t.Provider,
			typ:            t.Type,
			representation: t.Representation,
			scope:          t.Scope,
			operation:      OperationEnumerate,
		}, validationErr
	case NativeQueryRequest:
		t := request.Target
		validationErr := ValidateNativeQueryRequest(request)
		return operationTarget{
			route:          t.Route,
			provider:       t.Provider,
			typ:            t.Type,
			representation: t.Representation,
			scope:          t.Scope,
			operation:      OperationNativeQuery,
		}, validationErr
	case MutationRequest:
		a := request.Reference.Address
		validationErr := ValidateMutationRequest(request)
		return operationTarget{
			route:     request.Route,
			provider:  a.Provider,
			typ:       a.Type,
			address:   &a,
			operation: mutationOperation(request.Operation),
			dryRun:    request.DryRun,
			patch:     len(request.Patch) != 0,
		}, validationErr
	case WriteRequest: // A create can have no name, so it is admitted by its type and scope.
		t := request.Target
		return operationTarget{
			route: request.Route, provider: t.Provider, typ: t.Type, scope: t.Scope,
			operation: mutationOperation(request.Verb), write: true,
		}, ValidateScope(t.Scope)
	case ActionRequest:
		target := actionOperationTarget(request)
		return target, ValidateActionRequest(request)
	case ReadTarget:
		validationErr := ValidateEnumerateRequest(EnumerateRequest{Target: request})
		return operationTarget{
			route:          request.Route,
			provider:       request.Provider,
			typ:            request.Type,
			representation: request.Representation,
			scope:          request.Scope,
			operation:      OperationSourceUpdates,
		}, validationErr
	default:
		return operationTarget{}, NewError("UNSUPPORTED", "Unsupported finite resource operation.")
	}
}

// AdmitOperation is shared by controller and transport admission. Direct
// providers must declare the route/type/scope and implement the optional method.
// A connection action has no type: the route's accepted catalog observation alone
// admits it. A plugin action has no route either, so no catalog applies and its
// descriptor alone admits it; the provider's discovery must advertise it.
// Requests are domain values, not generated transport messages or pointers.
// Use a nonnil provider and context. Finite request values, not pointers, are
// accepted; unsupported shapes or missing optional traits return UNSUPPORTED.
// This calls Catalog and requires the exact accepted route observation. It does
// not invoke the operation, retain a lease after return, or authorize the caller.
// Providers/callers must still fence dispatch and results against retirement.
func AdmitOperation(ctx context.Context, provider Provider, request any) (descriptor ResourceType, err error) {
	defer func() {
		if recover() != nil {
			err = NewError("INTERNAL", "Provider admission handler panicked.")
		}
	}()
	target, err := describeOperation(request)
	if err != nil {
		return descriptor, admissionRejected(ctx, "admit_operation", err)
	}
	if err = ctx.Err(); err != nil {
		return descriptor, &ResourceOperationError{Code: ErrorCode(err), Err: err}
	}
	supported := false
	switch target.operation {
	case OperationGet:
		_, supported = provider.(Getter)
	case OperationEnumerate:
		_, supported = provider.(Enumerator)
	case OperationNativeQuery:
		_, supported = provider.(NativeQuerier)
	case OperationCreate, OperationMutationUpdate, OperationDelete:
		switch {
		case target.write:
			_, supported = provider.(interface {
				Write(context.Context, WriteRequest) (RunAnswer, error)
			})
		case target.dryRun:
			_, supported = provider.(DryRunMutator)
		case target.patch:
			_, supported = provider.(PatchMutator)
		default:
			_, supported = provider.(Mutator)
		}
		if target.patch && supported {
			// A dry run of a patch needs the patch lane as well: the capability declares both.
			_, supported = provider.(PatchMutator)
		}
	case OperationAction:
		_, supported = provider.(Actioner)
	case OperationSourceUpdates:
		_, supported = provider.(SourceProvider)
	}
	if !supported {
		return descriptor, admissionRejected(ctx, "admit_operation", NewError("UNSUPPORTED", "Operation handler is not implemented."))
	}
	descriptor, err = admitProviderTarget(ctx, provider, target)
	if err != nil {
		return descriptor, err
	}
	switch value := request.(type) {
	case NativeQueryRequest:
		err = admissionRejected(ctx, "admit_operation", ValidateNativeQueryInput(descriptor, value))
	case ActionRequest:
		if value.ExpectedDescriptor != nil {
			_, err = ResolveActionDescriptor(ctx, provider, value, false)
		}
	}
	return descriptor, err
}

// AdmitStreamingAction admits the independent streaming action interface without
// requiring a finite Action method or fabricating finite action support.
// It requires a nonnil provider/context and an accepted route catalog observation,
// except for a plugin action, which has no route: its descriptor alone admits it.
// A connection action needs the route's observation alone, with no type.
// It calls Catalog but not StreamAction, acquires no lasting lease, and grants no
// authority. Admission success cannot replace a result or generation fence.
func AdmitStreamingAction(
	ctx context.Context,
	provider Provider,
	request ActionRequest,
) (descriptor ResourceType, err error) {
	defer func() {
		if recover() != nil {
			err = NewError("INTERNAL", "Provider admission handler panicked.")
		}
	}()
	target, err := describeOperation(request)
	if err != nil {
		return descriptor, admissionRejected(ctx, "admit_streaming_action", err)
	}
	if _, ok := provider.(StreamingActioner); !ok {
		return descriptor, admissionRejected(ctx, "admit_streaming_action", NewError("UNSUPPORTED", "Streaming action handler is not implemented."))
	}
	descriptor, err = admitProviderTarget(ctx, provider, target)
	if err == nil && request.ExpectedDescriptor != nil {
		_, err = ResolveActionDescriptor(ctx, provider, request, true)
	}
	return descriptor, err
}

// admitProviderTarget admits the target against the provider's current catalog for
// the route. A connection action has no type and is admitted by that route
// observation alone, and a plugin action has no route and no catalog to pin: its
// descriptor alone admits it, which ResolveActionDescriptor checks.
func admitProviderTarget(ctx context.Context, provider Provider, target operationTarget) (ResourceType, error) {
	if target.actionScope == sdkaction.ScopePlugin || target.delegated {
		return ResourceType{}, nil
	}
	catalog, err := admitRouteCatalog(ctx, provider, target)
	if err != nil {
		return ResourceType{}, err
	}
	if target.actionScope == sdkaction.ScopeConnection {
		return ResourceType{}, nil
	}
	descriptor, _, err := admitTarget(catalog, target)
	return descriptor, admissionRejected(ctx, "admit_provider_target", err)
}

// admitRouteCatalog checks the caller's accepted observation of the target's route
// catalog: present and well formed, and still the provider's current one.
func admitRouteCatalog(ctx context.Context, provider Provider, target operationTarget) (Catalog, error) {
	revision, _ := CatalogRevisionForRouteFromContext(ctx, target.provider, target.route)
	if err := ValidateCatalogRevision(revision); err != nil {
		return Catalog{}, err
	}
	if err := ctx.Err(); err != nil {
		return Catalog{}, &ResourceOperationError{Code: ErrorCode(err), Err: err}
	}
	catalog, err := provider.Catalog(ctx, CatalogRequest{Route: target.route})
	if err != nil {
		return Catalog{}, err
	}
	if err = ctx.Err(); err != nil {
		return Catalog{}, &ResourceOperationError{Code: ErrorCode(err), Err: err}
	}
	if err = validateAdmittedCatalog(ctx, provider, catalog); err != nil {
		return Catalog{}, err
	}
	if err = CheckCatalogRevisionForRoute(ctx, catalog, target.route); err != nil {
		return Catalog{}, err
	}
	return catalog, nil
}

// ValidateOperationResult binds finite provider output to its admitted request
// and catalog descriptor. Native source cursors remain opaque source tokens.
// Pass matching domain request/result values, not pointers; nil or mismatched
// result types fail validation. This checks shapes and binding, not authorization,
// current catalog equality, side-effect success, or source continuity.
func ValidateOperationResult(request any, result any, descriptor ResourceType) error {
	switch request := request.(type) {
	case GetRequest:
		record, ok := result.(Record)
		if !ok {
			return NewError("INTERNAL", "Get returned the wrong result type.")
		}
		a := request.Reference.Address
		return checkRecord(record, descriptor, a.Provider, a.Authority, request.Representation, &request.Reference, nil)
	case EnumerateRequest:
		page, ok := result.(SourcePage)
		if !ok {
			return NewError("INTERNAL", "Enumeration returned the wrong result type.")
		}
		return checkPage(context.Background(), page, descriptor, request.Target, request.PageSize)
	case NativeQueryRequest:
		page, ok := result.(SourcePage)
		if !ok {
			return NewError("INTERNAL", "Native query returned the wrong result type.")
		}
		return checkPage(context.Background(), page, descriptor, request.Target, request.PageSize)
	case MutationRequest:
		record, ok := result.(Record)
		if !ok {
			return NewError("INTERNAL", "Mutation returned the wrong result type.")
		}
		a := request.Reference.Address
		return checkRecord(record, descriptor, a.Provider, a.Authority, "", &request.Reference, nil)
	case ActionRequest:
		value, ok := result.(Value)
		if !ok {
			return NewError("INTERNAL", "Action returned the wrong result type.")
		}
		return ValidateValue(value)
	default:
		return NewError("UNSUPPORTED", "Unsupported finite resource operation.")
	}
}

func (c *Controller[T]) fenceCatalog(ctx context.Context, route AccessRoute) error {
	if ctx.Err() != nil {
		return NewError("RESET_REQUIRED", "The admitted catalog generation retired during the operation.")
	}
	catalog, err := c.Catalog(ctx, CatalogRequest{Route: route})
	if err != nil {
		return err
	}
	return CheckCatalogRevisionForRoute(ctx, catalog, route)
}

// admitCatalog checks the caller's accepted observation of the route's catalog:
// present and well formed, and still the current one. It returns that catalog.
// provider is the provider the request names, empty for a connection action.
func (c *Controller[T]) admitCatalog(ctx context.Context, provider string, route AccessRoute) (Catalog, error) {
	revision, _ := CatalogRevisionForRouteFromContext(ctx, provider, route)
	if err := ValidateCatalogRevision(revision); err != nil {
		return Catalog{}, err
	}
	catalog, err := c.Catalog(ctx, CatalogRequest{Route: route})
	if err != nil {
		return Catalog{}, err
	}
	if err = CheckCatalogRevisionForRoute(ctx, catalog, route); err != nil {
		return Catalog{}, err
	}
	return catalog, nil
}

func (c *Controller[T]) resolve(
	ctx context.Context,
	route AccessRoute,
	provider, typ, representation string,
	scope QueryScope,
	address *ResourceAddress,
	op Operation,
) (*Registration[T], ResourceType, error) {
	return c.resolveTarget(ctx, operationTarget{
		route:          route,
		provider:       provider,
		typ:            typ,
		representation: representation,
		scope:          scope,
		address:        address,
		operation:      op,
	})
}

// resolveTarget admits target against the route's catalog and selects the one registration that
// handles its operation.
func (c *Controller[T]) resolveTarget(
	ctx context.Context, target operationTarget,
) (*Registration[T], ResourceType, error) {
	catalog, err := c.admitCatalog(ctx, target.provider, target.route)
	if err != nil {
		return nil, ResourceType{}, err
	}
	descriptor, scope, err := admitTarget(catalog, target)
	if err != nil {
		return nil, ResourceType{}, admissionRejected(ctx, "resolve", err)
	}
	typ, op, route := target.typ, target.operation, target.route
	registrations, err := c.registrations(ctx, route, typ)
	if err != nil {
		return nil, ResourceType{}, err
	}
	var selected *Registration[T]
	for i := range registrations {
		r := &registrations[i]
		if handles(*r, op) && scopeContains(r.Scope, scope) {
			if selected != nil {
				return nil, ResourceType{}, admissionRejected(ctx, "resolve", NewError("INTERNAL", "Operation has overlapping registrations."))
			}
			selected = r
		}
	}
	if selected == nil {
		return nil, ResourceType{}, admissionRejected(ctx, "resolve", NewError("UNSUPPORTED", "Operation handler is not registered."))
	}
	if target.dryRun && selected.MutateDryRun == nil {
		return nil, ResourceType{}, admissionRejected(
			ctx, "resolve", NewError("UNSUPPORTED", "Dry run handler is not registered."),
		)
	}
	if target.patch && selected.MutatePatch == nil {
		return nil, ResourceType{}, admissionRejected(
			ctx, "resolve", NewError("UNSUPPORTED", "Patch handler is not registered."),
		)
	}
	return selected, descriptor, nil
}

func sameAddress(a, b ResourceAddress) bool {
	if a.Provider != b.Provider || a.Authority != b.Authority || a.Type != b.Type || a.ID != b.ID ||
		len(a.Scope) != len(b.Scope) {
		return false
	}
	for _, ae := range a.Scope {
		if !slices.Contains(b.Scope, ae) {
			return false
		}
	}
	return true
}

func checkRecord(
	record Record,
	descriptor ResourceType,
	provider, authority, representation string,
	reference *ResourceReference,
	scope QueryScope,
) error {
	if err := ValidateRecord(record); err != nil {
		return err
	}
	a := record.Reference.Address
	if err := ValidateAddress(a, descriptor.IdentityDimensions); err != nil {
		return err
	}
	if a.Provider != provider || a.Authority != authority || a.Type != descriptor.Type {
		return NewError("INTERNAL", "Provider response changed resource target identity.")
	}
	if reference != nil {
		if !sameAddress(a, reference.Address) {
			return NewError("INTERNAL", "Provider response changed exact resource identity.")
		}
		if reference.Incarnation != nil &&
			(record.Reference.Incarnation == nil || *reference.Incarnation != *record.Reference.Incarnation) {
			return NewError("RESET_REQUIRED", "Resource incarnation changed.")
		}
	}
	if scope != nil && !identityWithinQueryScope(a, scope) {
		return NewError("INTERNAL", "Provider response escaped requested identity scope.")
	}
	if representation != "" && record.Representation.ID != representation {
		return NewError("INTERNAL", "Provider response changed requested representation.")
	}
	for i := range descriptor.Representations {
		if descriptor.Representations[i] == record.Representation {
			return nil
		}
	}
	return NewError("INTERNAL", "Provider response representation is not catalog-bound.")
}

// AdmitOperationResult checks a finite operation result like
// ValidateOperationResult after admitting its records' derived facts, and
// returns the result to deliver. A Derived that fails the descriptor's declared
// facts, link relations or bounds, or that alone fails its record or page, is
// dropped with a log: derived facts never fail the result carrying them. The
// provider's records are never modified.
func AdmitOperationResult[O any](ctx context.Context, request any, result O, descriptor ResourceType) (O, error) {
	var admitted any
	var err error
	switch request := request.(type) {
	case GetRequest:
		record, ok := any(result).(Record)
		if !ok {
			return result, NewError("INTERNAL", "Get returned the wrong result type.")
		}
		a := request.Reference.Address
		admitted, err = admitRecordResult(ctx, string(OperationGet), descriptor, record, func(r Record) error {
			return checkRecord(r, descriptor, a.Provider, a.Authority, request.Representation, &request.Reference, nil)
		})
	case MutationRequest:
		record, ok := any(result).(Record)
		if !ok {
			return result, NewError("INTERNAL", "Mutation returned the wrong result type.")
		}
		a := request.Reference.Address
		admitted, err = admitRecordResult(ctx, "mutate", descriptor, record, func(r Record) error {
			return checkRecord(r, descriptor, a.Provider, a.Authority, "", &request.Reference, nil)
		})
	case EnumerateRequest:
		page, ok := any(result).(SourcePage)
		if !ok {
			return result, NewError("INTERNAL", "Enumeration returned the wrong result type.")
		}
		admitted, err = admitPage(ctx, string(OperationEnumerate), page, descriptor, request.Target, request.PageSize)
	case NativeQueryRequest:
		page, ok := any(result).(SourcePage)
		if !ok {
			return result, NewError("INTERNAL", "Native query returned the wrong result type.")
		}
		admitted, err = admitPage(ctx, string(OperationNativeQuery), page, descriptor, request.Target, request.PageSize)
	default:
		return result, ValidateOperationResult(request, result, descriptor)
	}
	if err != nil {
		return result, err
	}
	return admitted.(O), nil
}

func checkPage(ctx context.Context, page SourcePage, descriptor ResourceType, target ReadTarget, size uint32) error {
	if err := ValidateSourcePage(page); err != nil {
		return admissionPageInvalid(ctx, target, "page_shape", err)
	}
	return checkPageRecords(ctx, page, descriptor, target, size)
}

// checkPageRecords checks a valid page's length and records against its read target.
func checkPageRecords(ctx context.Context, page SourcePage, descriptor ResourceType, target ReadTarget, size uint32) error {
	if size != 0 && len(page.Records) > int(size) {
		return admissionPageInvalid(ctx, target, "page_size_exceeded", NewError("INTERNAL", "Provider response exceeded requested source page size."))
	}
	for i := range page.Records {
		record := &page.Records[i]
		if err := checkRecord(
			*record,
			descriptor,
			target.Provider,
			target.Authority,
			target.Representation,
			nil,
			target.Scope,
		); err != nil {
			return admissionPageInvalid(ctx, target, "record_invalid", err)
		}
		for j := range i {
			if sameAddress(record.Reference.Address, page.Records[j].Reference.Address) {
				return admissionPageInvalid(ctx, target, "duplicate_identity", NewError("INTERNAL", "Source page repeats resource identity."))
			}
		}
	}
	return nil
}

// AdmitCatalogOperation uses an already acquired catalog without another
// discovery RPC. A ReadTarget requests source update capability admission.
// It validates domain request values against declared support only; it neither
// checks a provider's optional Go traits nor an accepted/current revision pair.
// A catalog declares resource types, so a connection or plugin action, which has
// none, is UNSUPPORTED here: only discovery advertises it.
// No native work, lasting lease, or access authorization occurs. Keep catalog
// containers stable while using the returned descriptor, which can share them.
func AdmitCatalogOperation(catalog Catalog, request any) (ResourceType, error) {
	if err := ValidateCatalog(catalog); err != nil {
		return ResourceType{}, err
	}
	target, err := describeOperation(request)
	if err != nil {
		return ResourceType{}, admissionRejected(context.Background(), "admit_catalog", err)
	}
	descriptor, _, err := admitTarget(catalog, target)
	return descriptor, admissionRejected(context.Background(), "admit_catalog", err)
}
