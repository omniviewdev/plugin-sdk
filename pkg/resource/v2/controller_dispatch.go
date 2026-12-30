package resourcev2

import (
	"context"
	"slices"

	"github.com/omniviewdev/plugin-sdk/internal/actionoutcome"
	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
	"github.com/omniviewdev/plugin-sdk/pkg/resource/v2/internal/delegation"
)

// Get acquires one canonical record using an explicit representation and accepted
// route catalog observation. It leases the native client, requires both catalog
// capability and a matching Get registration, then fences the catalog and validates
// result identity/provenance before success. It never starts a connection.
// Callback inputs/results follow Registration's ownership and concurrency rules.
// Cancellation or a retired admission can reject a callback's otherwise successful
// result; a nonnil error means the returned record is not accepted.
func (c *Controller[T]) Get(ctx context.Context, request GetRequest) (record Record, err error) {
	var r *Registration[T]
	defer c.guardContext(ctx, "get", &r, &err)
	if err = ValidateGetRequest(request); err != nil {
		return record, err
	}
	ctx, client, done, err := c.lease(ctx, request.Route)
	if err != nil {
		return record, err
	}
	defer done()
	a := request.Reference.Address
	var descriptor ResourceType
	r, descriptor, err = c.resolve(
		ctx,
		request.Route,
		a.Provider,
		a.Type,
		request.Representation,
		nil,
		&a,
		OperationGet,
	)
	if err != nil {
		return record, err
	}
	record, err = r.Get(ctx, client, request)
	if err == nil {
		err = c.fenceCatalog(ctx, request.Route)
	}
	if err == nil {
		record, err = admitRecordResult(ctx, "get", descriptor, record, func(r Record) error {
			return checkRecord(r, descriptor, a.Provider, a.Authority, request.Representation, &request.Reference, nil)
		})
	}
	return record, err
}

// Enumerate acquires one bounded source page for an admitted target, not a host
// query result or snapshot/live handoff. It leases an already-started generation
// when Lifecycle is configured and requires an exact catalog capability and
// callback. Page size, identity, membership, representation, and catalog fences
// apply before success. Source cursors retain native semantics.
// Inputs/results follow Registration's ownership rules; ignore the page on error.
func (c *Controller[T]) Enumerate(ctx context.Context, request EnumerateRequest) (page SourcePage, err error) {
	var r *Registration[T]
	defer c.guardContext(ctx, "enumerate", &r, &err)
	if err = ValidateEnumerateRequest(request); err != nil {
		return page, err
	}
	return c.dispatchPage(ctx, request.Target, request.PageSize, OperationEnumerate, &r,
		func(ctx context.Context, client *T, registration *Registration[T], _ ResourceType) (SourcePage, error) {
			return registration.Enumerate(ctx, client, request)
		})
}

// NativeQuery invokes one admitted provider-native query and validates its bounded
// source page. Native query support is independent of enumeration; it is not a
// universal query planner. Catalog capability and a matching callback are both
// required. The call leases the generation without implicitly starting it and
// rejects stale catalog or generation results.
// Inputs/results follow Registration's ownership rules; ignore the page on error.
func (c *Controller[T]) NativeQuery(ctx context.Context, request NativeQueryRequest) (page SourcePage, err error) {
	var r *Registration[T]
	defer c.guardContext(ctx, "native_query", &r, &err)
	if err = ValidateNativeQueryRequest(request); err != nil {
		return page, err
	}
	return c.dispatchPage(
		ctx,
		request.Target,
		request.PageSize,
		OperationNativeQuery,
		&r,
		func(ctx context.Context, client *T, registration *Registration[T], descriptor ResourceType) (SourcePage, error) {
			if err := ValidateNativeQueryInput(descriptor, request); err != nil {
				return SourcePage{}, err
			}
			return registration.NativeQuery(ctx, client, request)
		},
	)
}

// dispatchPage keeps admission and postdispatch fences identical for both
// finite page operations. The caller's guard classifies errors.
func (c *Controller[T]) dispatchPage(
	ctx context.Context,
	target ReadTarget,
	size uint32,
	operation Operation,
	registration **Registration[T],
	invoke func(context.Context, *T, *Registration[T], ResourceType) (SourcePage, error),
) (SourcePage, error) {
	ctx, client, done, err := c.lease(ctx, target.Route)
	if err != nil {
		return SourcePage{}, err
	}
	defer done()
	selected, descriptor, err := c.resolve(
		ctx, target.Route, target.Provider, target.Type, target.Representation, target.Scope, nil, operation,
	)
	*registration = selected
	if err != nil {
		return SourcePage{}, err
	}
	page, err := invoke(ctx, client, selected, descriptor)
	if err == nil {
		err = c.fenceCatalog(ctx, target.Route)
	}
	if err == nil {
		page, err = admitPage(ctx, string(operation), page, descriptor, target, size)
	}
	return page, err
}

// Mutate dispatches only the requested create, update, or delete verb after exact
// catalog and registration admission. One Mutate callback does not advertise all
// verbs. The call leases the native generation and validates returned identity.
// It has no catalog fence after the write: a catalog that changed meanwhile does not
// undo the outcome the registration answered. It never starts clients or grants resource authority.
// Inputs/results follow Registration's ownership rules. An error can occur after
// the native write, so it does not prove the side effect failed or permit blind
// replay; the returned record is not accepted on error. A request with DryRun set is
// INVALID_REQUEST here and never reaches the registration's Mutate: a dry run is
// MutateDryRun's alone. A request with Patch set is the same: a patch is MutatePatch's.
func (c *Controller[T]) Mutate(ctx context.Context, request MutationRequest) (Record, error) {
	if request.DryRun {
		return Record{}, NewError("INVALID_REQUEST", "A dry run goes to MutateDryRun, never to Mutate.")
	}
	if request.Patch != nil {
		return Record{}, NewError("INVALID_REQUEST", "A patch goes to MutatePatch, never to Mutate.")
	}
	return c.mutate(ctx, request)
}

// MutateDryRun answers a dry run of an update or create: the Record the write would
// store, with nothing written. The request must have DryRun set, and its capability
// must declare Capability.DryRun for the verb and scope; the registration that handles
// the verb must have MutateDryRun. Admission, the lease and the result checks are
// Mutate's, and the answer is fenced by the catalog, which a write's is not. The registration's Mutate is never called.
func (c *Controller[T]) MutateDryRun(ctx context.Context, request MutationRequest) (Record, error) {
	if !request.DryRun {
		return Record{}, NewError("INVALID_REQUEST", "MutateDryRun takes a dry run: DryRun must be set.")
	}
	return c.mutate(ctx, request)
}

// MutatePatch applies a field patch to an update, all or none, and returns the Record it
// stored. The request must have Patch set and DryRun clear: a dry run of a patch is
// MutateDryRun's, for a capability that declares both. Its capability must declare
// Capability.Patch for the update and scope, and the registration that handles the verb
// must have MutatePatch. Admission, the lease and the result checks are
// Mutate's. The registration's Mutate is never called.
func (c *Controller[T]) MutatePatch(ctx context.Context, request MutationRequest) (Record, error) {
	if request.Patch == nil {
		return Record{}, NewError("INVALID_REQUEST", "MutatePatch takes a patch: Patch must be set.")
	}
	if request.DryRun {
		return Record{}, NewError("INVALID_REQUEST", "A dry run of a patch goes to MutateDryRun, never to MutatePatch.")
	}
	return c.mutate(ctx, request)
}

//nolint:nonamedreturns // guardContext classifies the final error.
func (c *Controller[T]) mutate(ctx context.Context, request MutationRequest) (record Record, err error) {
	var r *Registration[T]
	asked := false
	if request.DryRun {
		defer c.guardContext(ctx, "mutate", &r, &err)
	} else {
		defer c.guardWrite(ctx, "mutate", &r, &err)
	}
	defer refusedUnasked(&asked, &err)
	if err = ValidateMutationRequest(request); err != nil {
		return record, err
	}
	ctx, client, done, err := c.lease(ctx, request.Route)
	if err != nil {
		return record, err
	}
	defer done()
	a := request.Reference.Address
	var descriptor ResourceType
	r, descriptor, err = c.resolveTarget(ctx, operationTarget{
		route:     request.Route,
		provider:  a.Provider,
		typ:       a.Type,
		address:   &a,
		operation: mutationOperation(request.Operation),
		dryRun:    request.DryRun,
		patch:     len(request.Patch) != 0,
	})
	if err != nil {
		return record, err
	}
	asked = true
	switch {
	case request.DryRun:
		record, err = r.MutateDryRun(ctx, client, request)
	case len(request.Patch) != 0:
		record, err = r.MutatePatch(ctx, client, request)
	case r.Create != nil && request.Operation == VerbCreate:
		record, err = c.createByMutate(ctx, r, client, descriptor, request)
	default:
		record, err = r.Mutate(ctx, client, request)
	}
	if err != nil {
		return record, err
	}
	if request.DryRun {
		err = c.fenceCatalog(ctx, request.Route)
	}
	if err == nil {
		record, err = admitRecordResult(ctx, "mutate", descriptor, record, func(r Record) error {
			return checkRecord(r, descriptor, a.Provider, a.Authority, "", &request.Reference, nil)
		})
	}
	// What fails from here on fails after the write: it does not say how the write ended.
	if err != nil && !request.DryRun {
		err = actionoutcome.MarkUnknown(err)
	}
	return record, err
}

// Action dispatches a finite action under admission and a native lease, then
// validates the returned Value. As in StreamAction, no catalog fence follows: the
// revision admitted the work, and a catalog that changed meanwhile does not undo its
// outcome. Instance and type actions
// need the exact catalog and registration of their type. A connection action is
// served by Config.ConnectionActions under the local catalog revision or the
// server's binding for the declared owner. A plugin action is admitted by its descriptor alone and
// served by Config.PluginActions, with no route, lease or catalog. The registration
// must hold the finite handler. StreamAction is the streaming lane and is not
// invoked here. Inputs/results follow Registration's ownership rules. An error
// can follow a native side effect and is not evidence that replay is safe; ignore
// the returned Value on error.
func (c *Controller[T]) Action(ctx context.Context, request ActionRequest) (value Value, err error) {
	var r *Registration[T]
	asked := false
	defer c.guardWrite(ctx, "action", &r, &err)
	defer refusedUnasked(&asked, &err)
	run, err := c.beginAction(ctx, request, false)
	r = run.registration
	if err != nil {
		return value, err
	}
	defer run.done()
	// The host writes what was planned: a plan that a person said yes to is not run by the plugin.
	if run.descriptor != nil && run.descriptor.Accepts != nil {
		return value, NewError(errorCodeUnsupported, plannedNotRun)
	}
	if request.Input, err = FillActionDefaults(run.descriptor, request.Input); err != nil {
		return value, err
	}
	asked = true
	value, err = r.Action(run.ctx, run.client, request)
	if err != nil {
		return value, err
	}
	if err = ValidateResolvedActionOutput(run.descriptor, value); err != nil {
		return value, actionoutcome.MarkUnknown(&ResourceOperationError{
			Code: "INTERNAL", Message: "Action returned an invalid result.", Err: err,
		})
	}
	return value, nil
}

const (
	plannedNotRun = "This action is planned: what it changes is written by the host, and it has no run."
	invalidPlan   = "Action returned an invalid plan."
)

// PlanAction asks what an action that accepts chosen objects would change: the admission of Action, and then the
// registration's PlanAction and never its Action. The request names what was chosen, each of an accepted type and
// exactly one where the action takes one, and carries the token of a call that borrows the owner's connection to read
// it. A plan changes nothing, so an error is never an unknown outcome. A plan that breaks its bounds is INTERNAL and is
// not returned.
func (c *Controller[T]) PlanAction(ctx context.Context, request ActionRequest) (ActionPlan, error) {
	var (
		plan ActionPlan
		err  error
		r    *Registration[T]
	)
	func() {
		defer c.guardContext(ctx, "plan_action", &r, &err)
		plan, err = c.planAction(ctx, request, &r)
	}()
	return plan, err
}

func (c *Controller[T]) planAction(
	ctx context.Context, request ActionRequest, r **Registration[T],
) (ActionPlan, error) {
	run, err := c.beginAction(ctx, request, false)
	*r = run.registration
	if err != nil {
		return ActionPlan{}, err
	}
	defer run.done()
	if err = CheckActionChosen(request, run.descriptor); err != nil {
		return ActionPlan{}, err
	}
	if request.Input, err = FillActionDefaults(run.descriptor, request.Input); err != nil {
		return ActionPlan{}, err
	}
	plan, err := run.registration.planAction(run.ctx, run.client, request)
	if err != nil {
		return ActionPlan{}, err
	}
	if _, err = ToProtoActionPlan(plan); err == nil {
		err = CheckActionPlanSkips(plan.Skipped, request.Chosen)
	}
	if err != nil {
		return ActionPlan{}, &ResourceOperationError{Code: errorCodeInternal, Message: invalidPlan, Err: err}
	}
	return plan, nil
}

// CheckActionPlanSkips refuses a plan that says it leaves out what nobody chose: a skipped object is a chosen one, at
// its address and incarnation.
func CheckActionPlanSkips(skipped []PlanSkip, chosen []ResourceReference) error {
	if len(skipped) == 0 {
		return nil
	}
	incarnations := make(map[string]string, len(chosen))
	for _, reference := range chosen {
		key, err := AddressKey(reference.Address)
		if err != nil || reference.Incarnation == nil {
			return invalid("a chosen object is named with its incarnation")
		}
		incarnations[key] = *reference.Incarnation
	}
	for _, skip := range skipped {
		key, err := AddressKey(skip.Reference.Address)
		if err != nil {
			return err
		}
		incarnation, picked := incarnations[key]
		if !picked || skip.Reference.Incarnation == nil || *skip.Reference.Incarnation != incarnation {
			return invalid("a plan skips only chosen objects")
		}
	}
	return nil
}

// CheckActionChosen holds a request for a plan to what its action accepts.
func CheckActionChosen(request ActionRequest, descriptor *sdkaction.Descriptor) error {
	switch {
	case descriptor == nil || descriptor.Accepts == nil:
		return NewError(errorCodeUnsupported, "Action is not planned.")
	case len(request.Chosen) == 0 || descriptor.Accepts.Selection == sdkaction.SelectOne && len(request.Chosen) != 1:
		return invalid("The action takes another number of chosen objects.")
	}
	for _, chosen := range request.Chosen {
		if !descriptor.Accepts.Takes(chosen.Address.Type) {
			return invalid("The action does not accept a chosen object's type.")
		}
	}
	return nil
}

// PreviewAction dispatches a dry run of a finite action, the twin of Action: the same
// admission, scopes and lease, with a catalog fence after it, and the same pin of the expected
// descriptor, but to the registration's PreviewAction, and never to its Action. The
// descriptor must declare sdkaction.PreviewDryRun; an action that declares none, and an
// undescribed one, is UNSUPPORTED, whatever the registration holds. A preview changes
// nothing, so an error is never an unknown outcome. A preview that breaks its bounds is
// INTERNAL and is not returned.
func (c *Controller[T]) PreviewAction(ctx context.Context, request ActionRequest) (sdkaction.Preview, error) {
	var (
		preview sdkaction.Preview
		err     error
		r       *Registration[T]
	)
	func() {
		defer c.guardContext(ctx, "preview_action", &r, &err)
		preview, err = c.previewAction(ctx, request, &r)
	}()
	return preview, err
}

// previewAction is PreviewAction under its panic guard. It sets r as soon as the registration is known, so that the
// guard classifies an error with the classifier of the registration that raised it.
func (c *Controller[T]) previewAction(
	ctx context.Context, request ActionRequest, r **Registration[T],
) (sdkaction.Preview, error) {
	run, err := c.beginAction(ctx, request, false)
	*r = run.registration
	if err != nil {
		return sdkaction.Preview{}, err
	}
	defer run.done()
	if run.descriptor == nil || run.descriptor.Preview != sdkaction.PreviewDryRun {
		return sdkaction.Preview{}, NewError(errorCodeUnsupported, "Action does not declare a preview.")
	}
	if run.registration.PreviewAction == nil {
		return sdkaction.Preview{}, NewError(errorCodeUnsupported, "Action preview handler is not registered.")
	}
	if request.Input, err = FillActionDefaults(run.descriptor, request.Input); err != nil {
		return sdkaction.Preview{}, err
	}
	preview, err := run.registration.PreviewAction(run.ctx, run.client, request)
	if err != nil {
		return sdkaction.Preview{}, err
	}
	if err = c.fenceAction(run, request); err != nil {
		return sdkaction.Preview{}, err
	}
	// A host takes a revision to mean that the run can be held to it, which only a type that pins can.
	if !run.registration.PinsRevision {
		preview.Revision = ""
	}
	if err = ValidateActionPreview(preview); err != nil {
		return sdkaction.Preview{}, err
	}
	return preview, nil
}

var _ ActionAccessor = (*Controller[struct{}])(nil)

// ActionAccess asks the registration that serves the target of request about the
// provider arm of the named actions: one call for all of them. It admits the target as
// an action does, with the route's lease and catalog fence, and refuses an action the
// registration does not declare for the target's scope with the arm. An answer for an
// action the request did not name is INTERNAL and is not returned.
func (c *Controller[T]) ActionAccess(ctx context.Context, request ActionAccessRequest) ([]ActionAccess, error) {
	var (
		answers []ActionAccess
		err     error
		r       *Registration[T]
	)
	func() {
		defer c.guardContext(ctx, "action_access", &r, &err)
		answers, err = c.actionAccess(ctx, request, &r)
	}()
	return answers, err
}

func (c *Controller[T]) actionAccess(
	ctx context.Context, request ActionAccessRequest, r **Registration[T],
) ([]ActionAccess, error) {
	if err := ValidateActionAccessRequest(request); err != nil {
		return nil, err
	}
	target := ActionRequest{Route: request.Route, Reference: request.Reference, TypeTarget: request.TypeTarget}
	runCtx, client, done, err := c.lease(ctx, request.Route)
	if err != nil {
		return nil, err
	}
	defer done()
	if target.Scope() == sdkaction.ScopeConnection {
		if _, err = c.admitCatalog(runCtx, "", target.Route); err != nil {
			return nil, err
		}
	}
	registration, err := c.selectActionRegistration(runCtx, target)
	*r = registration
	if err != nil {
		return nil, err
	}
	scope := target.Scope()
	for _, id := range request.Actions {
		if !slices.ContainsFunc(registration.Actions, func(d sdkaction.Descriptor) bool {
			return d.ID == id && d.Scope == scope && d.Availability != nil && d.Availability.Provider != nil
		}) {
			return nil, NewError(errorCodeUnsupported, "Action does not declare provider access.")
		}
	}
	if registration.ActionAccess == nil {
		return nil, NewError(errorCodeUnsupported, "Action access handler is not registered.")
	}
	answers, err := registration.ActionAccess(runCtx, client, request)
	if err != nil {
		return nil, err
	}
	if err = c.fenceCatalog(runCtx, request.Route); err != nil {
		return nil, err
	}
	answers = DropUnsolicitedActionAccess(request, answers)
	if err = ValidateActionAccessAnswers(request, answers); err != nil {
		return nil, NewError("INTERNAL", "Action access returned an invalid answer.")
	}
	return answers, nil
}

// StreamAction dispatches a streaming action, the twin of Action: the same
// admission, scopes and lease, held until the registration's StreamAction returns.
// It has no catalog fence after that: the revision admitted the work, and a catalog
// that changed meanwhile does not undo its outcome. The registration's
// StreamAction sends events on events, which the framework owns and the producer
// never closes, and follows StreamingActioner's protocol; a registration without
// one is UNSUPPORTED. The SDK server gives the producer's terminal event and its
// deadline and cancellation, so this method adds none.
func (c *Controller[T]) StreamAction(
	ctx context.Context,
	request ActionRequest,
	events chan<- sdkaction.Event[Value, ResourceOperationError, ActivityPresentation],
) (err error) {
	var r *Registration[T]
	asked := false
	defer c.guardWrite(ctx, "stream_action", &r, &err)
	defer refusedUnasked(&asked, &err)
	run, err := c.beginAction(ctx, request, true)
	r = run.registration
	if err != nil {
		return err
	}
	defer run.done()
	if request.Input, err = FillActionDefaults(run.descriptor, request.Input); err != nil {
		return err
	}
	asked = true
	return r.StreamAction(run.ctx, run.client, request, events)
}

// actionRun is an action request admitted on a lane: the context it runs under,
// the native client leased for it, the registration that serves it and the
// descriptor that admits it. registration is set even when admission failed after
// selecting it, so that its classifier sees the error.
type actionRun[T any] struct {
	ctx          context.Context //nolint:containedctx // The context is the run's lease, handed to the handler.
	client       *T
	done         func()
	registration *Registration[T]
	descriptor   *sdkaction.Descriptor
}

// beginAction validates the request, takes what its scope runs under (the route's
// client lease, or for a plugin action, which has no route, the controller's own
// lifetime) and selects the registration and descriptor that admit it on the lane.
// On success the caller calls done when the handler returns.
func (c *Controller[T]) beginAction(ctx context.Context, request ActionRequest, streaming bool) (run actionRun[T], err error) {
	if err = ValidateActionRequest(request); err != nil {
		return run, err
	}
	scope := request.Scope()
	if scope == sdkaction.ScopeConnection {
		// Select before leasing: even an unpinned direct call must not fall back
		// to a local connection with the same name as the owner's.
		run.registration, run.descriptor, err = c.selectAction(ctx, request, streaming)
		if err != nil {
			return run, err
		}
		if owner := run.descriptor.ConnectionOwner; owner != "" && (request.Delegated() ||
			!delegation.Active(ctx, owner, request.Route.Connection, request.Action, request.OperationID)) {
			return run, DelegationNotActive()
		}
	}
	if scope == sdkaction.ScopePlugin || (scope == sdkaction.ScopeConnection && run.descriptor.ConnectionOwner != "") {
		// A plugin action has no route. A delegated action has the owner's, which no
		// client of this plugin serves: its handler gets a nil client and the borrowed
		// connection from the context the server bound.
		var cancel context.CancelFunc
		run.ctx, cancel, err = c.controllerContext(ctx)
		run.done = cancel
	} else {
		run.ctx, run.client, run.done, err = c.lease(ctx, request.Route)
	}
	if err != nil {
		return run, err
	}
	if scope != sdkaction.ScopeConnection {
		run.registration, run.descriptor, err = c.selectAction(run.ctx, request, streaming)
	} else if run.descriptor.ConnectionOwner == "" {
		_, err = c.admitCatalog(run.ctx, "", request.Route)
	}
	// A handler that does not look at the revision would write whatever the object is at.
	if err == nil && request.ExpectedRevision != nil && !run.registration.PinsRevision {
		err = NewError(errorCodeUnsupported, "Action does not run against a revision.")
	}
	if err != nil {
		run.done()
	}
	return run, err
}

// fenceAction rejects a result the admitted catalog no longer backs. A plugin
// action has no catalog, and a delegated action runs on a catalog of the owner's.
func (c *Controller[T]) fenceAction(run actionRun[T], request ActionRequest) error {
	if request.Scope() == sdkaction.ScopePlugin || (run.descriptor != nil && run.descriptor.ConnectionOwner != "") {
		return nil
	}
	return c.fenceCatalog(run.ctx, request.Route)
}
