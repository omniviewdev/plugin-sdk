package plugin

import (
	"context"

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
// default revision for connection scope. Plugin scope needs no revision. An
// operation ID requires FeatureActionCancellation already negotiated on c.
// The server independently checks the current catalog and descriptor.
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
		return resourcev2.Value{}, err
	}
	out, err := c.call(ctx, &resourcepb.Request{Operation: &resourcepb.Request_Action{Action: p}})
	if err != nil {
		return resourcev2.Value{}, err
	}
	value, err := decodeValueResponse(out)
	if err != nil {
		return resourcev2.Value{}, err
	}
	if err = resourcev2.ValidateResolvedActionOutput(descriptor, value); err != nil {
		return resourcev2.Value{}, err
	}
	return value, nil
}

// admitActionInput uses discovery only for the cold callers, which pass nil typ.
func (c *Client) admitActionInput(
	ctx context.Context, in resourcev2.ActionRequest, typ *resourcev2.ResourceType, streaming bool,
) (*resourcepb.ActionInput, *sdkaction.Descriptor, error) {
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
		if in.OperationID != "" {
			features := c.features.Load()
			if features == nil {
				return nil, nil, unsupported("negotiate features before preparing an action with an operation ID")
			}
			if !features.Has(resourcev2.FeatureActionCancellation) {
				return nil, nil, unsupported("action cancellation unsupported")
			}
		}
	}
	p, err := resourcev2.ToProtoActionRequest(in)
	return p, descriptor, err
}

// coldActionProvider omits preparatory feature warmup during cold admission.
// A cold plugin action without an operation ID has no feature dependency.
type coldActionProvider struct{ *Client }

func (p coldActionProvider) GetActions(
	ctx context.Context, route resourcev2.AccessRoute, key string,
) ([]sdkaction.Descriptor, error) {
	return p.getActions(ctx, route, key)
}

func (c *Client) admitColdAction(
	ctx context.Context, in resourcev2.ActionRequest, streaming bool,
) (*sdkaction.Descriptor, error) {
	if in.OperationID != "" {
		if err := c.requireActionCancellation(ctx); err != nil {
			return nil, err
		}
	}
	provider := coldActionProvider{c}
	var err error
	if streaming {
		_, err = resourcev2.AdmitStreamingAction(ctx, provider, in)
	} else {
		_, err = resourcev2.AdmitOperation(ctx, provider, in)
	}
	if err != nil || in.ExpectedDescriptor == nil {
		return nil, err
	}
	return resourcev2.ResolveActionDescriptor(ctx, provider, in, streaming)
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
		if typ.Type != "" {
			return invalid("prepared connection or plugin action has a resource type")
		}
		if err := resourcev2.ValidateActionRequest(in); err != nil {
			return err
		}
	}
	if scope != sdkaction.ScopePlugin {
		revision, _ := resourcev2.CatalogRevisionForRouteFromContext(ctx, provider, in.Route)
		if err := resourcev2.ValidateCatalogRevision(revision); err != nil {
			return err
		}
		if scope != sdkaction.ScopeConnection {
			// Reuse catalog admission on only the observed type, preserving its
			// identity, scope and capability checks without loading other types.
			if _, err := resourcev2.AdmitCatalogOperation(resourcev2.Catalog{
				Provider: provider,
				Types:    []resourcev2.ResourceType{*typ},
				Revision: revision,
				Coverage: resourcev2.Coverage{Kind: "partial", Reason: "only the observed type is included"},
			}, in); err != nil {
				return err
			}
		}
	}
	return resourcev2.ValidateActionDescriptorRequest(in, *descriptor, streaming)
}
