package plugin

import (
	"context"
	"slices"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
)

// actionAccessCall answers the provider arm of availability. It is the one path a
// provider is asked: it calls only the provider's ActionAccess, and only for actions the
// provider's own catalog declares for the target with the arm, so a provider is never
// asked about an action that did not opt in, and a request that names one is refused
// whole before the provider is called. It answers only a host that announced
// actionAccess. Answers for actions the request did not name are dropped.
func (s *ancillaryServer) actionAccessCall(
	ctx context.Context,
	r *resourcepb.AncillaryRequest,
	route resourcev2.AccessRoute,
) (*resourcepb.AncillaryResponse, error) {
	if !announcesActionAccess(ctx) {
		return nil, unsupported("action access unsupported")
	}
	provider, ok := s.owner.impl.(resourcev2.ActionAccessor)
	if !ok {
		return nil, unsupported("ActionAccess unsupported")
	}
	features, err := resourcev2.DetectFeatures(ctx, s.owner.impl)
	if err != nil {
		return nil, err
	}
	if !features.Has(resourcev2.FeatureActionAccess) {
		return nil, unsupported("action access unsupported")
	}
	if r.GetRoute() == nil {
		return nil, invalid("missing access route")
	}
	request, err := resourcev2.DecodeActionAccessRequest(route, r.GetAccessJson())
	if err != nil {
		return nil, err
	}
	catalog, ok := s.owner.impl.(resourcev2.ActionCatalog)
	if !ok {
		return nil, unsupported("action catalog unsupported")
	}
	if _, err = resourcev2.ResolveActionAccessDescriptors(ctx, catalog, request); err != nil {
		return nil, err
	}
	answers, err := provider.ActionAccess(ctx, request)
	if err != nil {
		return nil, err
	}
	answers = slices.DeleteFunc(slices.Clone(answers), func(a resourcev2.ActionAccess) bool {
		return !slices.Contains(request.Actions, a.Action)
	})
	raw, err := resourcev2.EncodeActionAccessAnswers(request, answers)
	if err != nil {
		return nil, resourcev2.NewError("INTERNAL", "Action access returned an invalid answer.")
	}
	return &resourcepb.AncillaryResponse{
		Version: resourcev2.WireVersion,
		Result:  &resourcepb.AncillaryResponse_Json{Json: raw},
	}, nil
}

// announcesActionAccess reports whether the caller of an incoming call announced
// FeatureActionAccess: a host that reads the answers. A request from a caller that did
// not is refused, as the trait is not stated to it.
func announcesActionAccess(ctx context.Context) bool {
	return announcesFeature(ctx, resourcev2.FeatureActionAccess)
}
