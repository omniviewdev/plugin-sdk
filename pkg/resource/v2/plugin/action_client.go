package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"

	"github.com/omniviewdev/plugin-sdk/internal/actionoutcome"
	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
)

// Action invokes a finite provider action under the accepted catalog observation.
func (c *Client) Action(ctx context.Context, in resourcev2.ActionRequest) (resourcev2.Value, error) {
	return c.callAction(ctx, in, nil)
}

// ActionPrepared dispatches a finite action using in.ExpectedDescriptor and the
// caller's admitted type and catalog revision, without client discovery. Pass
// the observed typ for an instance or type action, and a zero ResourceType for
// connection or plugin scope. Pin the routed catalog revision in ctx; use a
// default revision for local connection scope. Plugin and delegated actions
// need no consumer revision. Delegation requires a pinned, finite action.
// Negotiate FeaturePreparedActions on c before dispatch. An operation ID also
// requires FeatureActionCancellation. The server independently checks the
// current catalog and descriptor. Errors that cannot establish the native
// outcome expose ActionOutcomeUnknown() bool through errors.As.
func (c *Client) ActionPrepared(
	ctx context.Context, in resourcev2.ActionRequest, typ resourcev2.ResourceType,
) (resourcev2.Value, error) {
	return c.callAction(ctx, in, &typ)
}

// StreamActionPrepared uses the observations and negotiation required by
// ActionPrepared on the streaming lane. Readiness, events and terminal outcomes
// follow StreamAction; the caller owns out and must not pass a nil channel.
func (c *Client) StreamActionPrepared(
	ctx context.Context,
	in resourcev2.ActionRequest,
	typ resourcev2.ResourceType,
	out chan<- sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation],
) error {
	if out == nil {
		return invalid("missing action event channel")
	}
	return c.streamAction(ctx, in, &typ, out)
}

func (c *Client) callAction(
	ctx context.Context, in resourcev2.ActionRequest, typ *resourcev2.ResourceType,
) (resourcev2.Value, error) {
	p, descriptor, err := c.admitActionInput(ctx, in, typ, false)
	if err != nil {
		return resourcev2.Value{}, unsent(err)
	}
	out, err := c.call(ctx, &resourcepb.Request{Operation: &resourcepb.Request_Action{Action: p}})
	if err != nil {
		return resourcev2.Value{}, err
	}
	value, err := decodeValueResponse(out)
	if err != nil {
		return resourcev2.Value{}, actionoutcome.MarkUnknown(err)
	}
	if err = resourcev2.ValidateResolvedActionOutput(descriptor, value); err != nil {
		return resourcev2.Value{}, actionoutcome.MarkUnknown(err)
	}
	return value, nil
}

var _ resourcev2.ActionPreviewer = (*Client)(nil)

// PreviewAction asks the plugin for a dry run of a finite action: what running it would
// change, answered as a Preview, with nothing changed. The request is the one Action
// takes, admitted the same way. The client sends nothing, and answers UNSUPPORTED,
// unless the plugin states FeatureActionPreview and the action's descriptor declares
// preview dryRun. A request carries no operation ID: a preview is not an operation to
// cancel by ID. Cancel it with ctx.
func (c *Client) PreviewAction(ctx context.Context, in resourcev2.ActionRequest) (sdkaction.Preview, error) {
	return c.callPreview(ctx, in, nil)
}

// PreviewActionPrepared is PreviewAction under the observations of ActionPrepared: it
// uses in.ExpectedDescriptor and the caller's admitted type and catalog revision,
// without client discovery, so that a preview is one call to the plugin. The
// negotiation and the pin of ActionPrepared apply, and a plugin that does not state
// FeatureActionPreview is answered UNSUPPORTED without a call.
func (c *Client) PreviewActionPrepared(
	ctx context.Context, in resourcev2.ActionRequest, typ resourcev2.ResourceType,
) (sdkaction.Preview, error) {
	return c.callPreview(ctx, in, &typ)
}

func (c *Client) callPreview(
	ctx context.Context, in resourcev2.ActionRequest, typ *resourcev2.ResourceType,
) (sdkaction.Preview, error) {
	if in.OperationID != "" {
		return sdkaction.Preview{}, invalid("a dry run carries no operation id")
	}
	if in.Delegated() {
		return sdkaction.Preview{}, invalid("a dry run carries no delegation token")
	}
	features, err := c.negotiateFeatures(ctx)
	if err != nil {
		return sdkaction.Preview{}, err
	}
	if !features.Has(resourcev2.FeatureActionPreview) {
		return sdkaction.Preview{}, unsupported("action preview unsupported")
	}
	p, descriptor, err := c.admitActionInput(ctx, in, typ, false)
	if err != nil {
		return sdkaction.Preview{}, err
	}
	if descriptor == nil && typ == nil {
		if descriptor, err = resourcev2.ResolveActionDescriptor(ctx, c, in, false); err != nil {
			return sdkaction.Preview{}, err
		}
	}
	if descriptor == nil || descriptor.Preview != sdkaction.PreviewDryRun {
		return sdkaction.Preview{}, unsupported("action does not declare a preview")
	}
	p.DryRun = true
	out, err := c.call(ctx, &resourcepb.Request{Operation: &resourcepb.Request_Action{Action: p}})
	if err != nil {
		return sdkaction.Preview{}, err
	}
	return decodePreviewResponse(out)
}

func decodePreviewResponse(out *resourcepb.Response) (sdkaction.Preview, error) {
	if out.GetPreviewJson() == nil {
		return sdkaction.Preview{}, invalid("unexpected response result")
	}
	return decodePreview(out.GetPreviewJson())
}

// decodePreview reads the preview_json of a response: one nonempty Preview document
// within its byte budget. The wire admits it with this function before the response is
// decoded, and the client reads it with the same.
func decodePreview(raw []byte) (sdkaction.Preview, error) {
	if len(raw) == 0 {
		return sdkaction.Preview{}, invalid("empty action preview")
	}
	if len(raw) > sdkaction.MaxPreviewBytes {
		return sdkaction.Preview{}, limited("action preview exceeds limit")
	}
	var preview sdkaction.Preview
	if err := json.Unmarshal(raw, &preview); err != nil {
		if errors.Is(err, sdkaction.ErrLimit) {
			return sdkaction.Preview{}, limited("action preview exceeds limit")
		}
		return sdkaction.Preview{}, invalid("invalid action preview")
	}
	return preview, nil
}

// admitActionInput uses discovery only for the cold callers, which pass nil typ.
func (c *Client) admitActionInput(
	ctx context.Context, in resourcev2.ActionRequest, typ *resourcev2.ResourceType, streaming bool,
) (*resourcepb.ActionInput, *sdkaction.Descriptor, error) {
	if err := checkDispatchPin(in); err != nil {
		return nil, nil, err
	}
	if in.ExpectedRevision != nil {
		// A plugin that does not state the trait is never sent a revision: it would write regardless.
		features, err := c.negotiateFeatures(ctx)
		if err != nil {
			return nil, nil, err
		}
		if !features.Has(resourcev2.FeatureActionRevision) {
			return nil, nil, unsupported("action revisions are not supported")
		}
	}
	if in.Delegated() && (streaming || typ == nil) {
		// The token goes only to the descriptor the caller pinned, on the finite lane:
		// prepared dispatch needs no discovery of the owner's route, which no catalog
		// of this plugin holds.
		return nil, nil, invalid("a delegated action is a pinned finite action")
	}
	descriptor := in.ExpectedDescriptor
	if typ == nil {
		var err error
		descriptor, err = c.admitColdAction(ctx, in, streaming)
		if err != nil {
			return nil, nil, err
		}
	} else {
		if err := validatePreparedAction(ctx, in, typ, streaming); err != nil {
			return nil, nil, err
		}
		features := c.features.Load()
		if features == nil || !features.Has(resourcev2.FeaturePreparedActions) {
			return nil, nil, unsupported("prepared actions were not negotiated")
		}
		if in.OperationID != "" && !features.Has(resourcev2.FeatureActionCancellation) {
			return nil, nil, unsupported("action cancellation unsupported")
		}
	}
	p, err := resourcev2.ToProtoActionRequest(in)
	return p, descriptor, err
}

func (c *Client) admitColdAction(
	ctx context.Context, in resourcev2.ActionRequest, streaming bool,
) (*sdkaction.Descriptor, error) {
	if in.OperationID != "" {
		if err := c.requireActionCancellation(ctx); err != nil {
			return nil, err
		}
	}
	var err error
	if streaming {
		_, err = resourcev2.AdmitStreamingAction(ctx, c, in)
	} else {
		_, err = resourcev2.AdmitOperation(ctx, c, in)
	}
	if err != nil || in.ExpectedDescriptor == nil {
		return nil, err
	}
	return resourcev2.ResolveActionDescriptor(ctx, c, in, streaming)
}

func validatePreparedAction(
	ctx context.Context, in resourcev2.ActionRequest, typ *resourcev2.ResourceType, streaming bool,
) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	descriptor := in.ExpectedDescriptor
	if descriptor == nil {
		return invalid("prepared action requires an expected descriptor")
	}
	// Validate the pinned descriptor against the request without comparing the
	// descriptor to itself. The original request still carries the pin on wire.
	in.ExpectedDescriptor = nil
	scope := in.Scope()
	var provider string
	switch scope {
	case sdkaction.ScopeInstance:
		provider = in.Reference.Address.Provider
	case sdkaction.ScopeType:
		provider = in.TypeTarget.Provider
	default:
		if !reflect.ValueOf(typ).Elem().IsZero() {
			return invalid("prepared connection or plugin action has a resource type")
		}
		if err := resourcev2.ValidateActionRequest(in); err != nil {
			return err
		}
	}
	// A delegated action names the owner's connection: no catalog of this plugin pins it.
	if scope != sdkaction.ScopePlugin && !in.Delegated() {
		revision, _ := resourcev2.CatalogRevisionForRouteFromContext(ctx, provider, in.Route)
		if err := resourcev2.ValidateCatalogRevision(revision); err != nil {
			return err
		}
		if scope != sdkaction.ScopeConnection {
			// Reuse catalog admission on only the observed type, preserving its
			// identity, scope and capability checks without loading other types.
			// Its keys were admitted with the whole catalog, which alone says the
			// kinds that the provider adds: a type by itself cannot name them.
			observed := *typ
			observed.Keys = nil
			if _, err := resourcev2.AdmitCatalogOperation(resourcev2.Catalog{
				Provider: provider,
				Types:    []resourcev2.ResourceType{observed},
				Revision: revision,
				Coverage: resourcev2.Coverage{Kind: "partial", Reason: "only the observed type is included"},
			}, in); err != nil {
				return err
			}
		}
	}
	return resourcev2.ValidateActionDescriptorRequest(in, *descriptor, streaming)
}

var _ resourcev2.ActionPlanner = (*Client)(nil)

// PlanAction asks the plugin what an action that accepts chosen objects would change. The request is that of a
// delegated finite action: the pinned descriptor and the token of a grant that reads and writes nothing, with the
// chosen objects. A host announces FeatureActionPlan with Announce, and the client sends nothing to a plugin that
// does not state it. A request carries no operation ID and no revision: a plan is not a run. Cancel it with ctx.
func (c *Client) PlanAction(ctx context.Context, in resourcev2.ActionRequest) (resourcev2.ActionPlan, error) {
	if in.OperationID != "" || in.ExpectedRevision != nil {
		return resourcev2.ActionPlan{}, invalid("a plan is no run: it carries no operation id or revision")
	}
	if !in.Delegated() {
		return resourcev2.ActionPlan{}, resourcev2.DelegationNotActive()
	}
	features, err := c.negotiateFeatures(ctx)
	if err != nil {
		return resourcev2.ActionPlan{}, err
	}
	if !features.Has(resourcev2.FeatureActionPlan) {
		return resourcev2.ActionPlan{}, unsupported("action plans unsupported")
	}
	p, descriptor, err := c.admitActionInput(ctx, in, &resourcev2.ResourceType{}, false)
	if err != nil {
		return resourcev2.ActionPlan{}, err
	}
	if err = resourcev2.CheckActionChosen(in, descriptor); err != nil {
		return resourcev2.ActionPlan{}, err
	}
	p.Plan = true
	out, err := c.call(ctx, &resourcepb.Request{Operation: &resourcepb.Request_Action{Action: p}})
	if err != nil {
		return resourcev2.ActionPlan{}, err
	}
	if out.GetPlan() == nil {
		return resourcev2.ActionPlan{}, invalid("unexpected response result")
	}
	plan, err := resourcev2.FromProtoActionPlan(out.GetPlan())
	if err == nil {
		// Held here too: a provider with no Controller answers for itself.
		err = resourcev2.CheckActionPlanSkips(plan.Skipped, in.Chosen)
	}
	if err != nil {
		return resourcev2.ActionPlan{}, err
	}
	return plan, nil
}
