package plugin

import (
	"context"
	"time"

	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
)

// actionAccessTimeout bounds an access call, as the SDK bounds its other short reads (a related read, the catalog
// check of a source: five seconds). A caller's own shorter deadline wins. The client applies it before it negotiates,
// and the server again, so a provider that waits on the network cannot hold a menu open.
const actionAccessTimeout = 5 * time.Second

// allowedAccessField reports whether an actionAccess call may set the member: only its version, operation, route and
// body.
func allowedAccessField(name protoreflect.Name) bool {
	switch name {
	case "version", "operation", "route", "access_json":
		return true
	}
	return false
}

// requireOnlyAccessFields refuses a request that carries anything beside its route and body, such as a second target.
func requireOnlyAccessFields(r *resourcepb.AncillaryRequest) error {
	var extra bool
	r.ProtoReflect().Range(func(f protoreflect.FieldDescriptor, _ protoreflect.Value) bool {
		extra = extra || !allowedAccessField(f.Name())
		return !extra
	})
	if extra || len(r.ProtoReflect().GetUnknown()) != 0 {
		return invalid("unexpected field in an action access request")
	}
	return nil
}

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
	if err = requireOnlyAccessFields(r); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, actionAccessTimeout)
	defer cancel()
	request, err := resourcev2.DecodeActionAccessRequest(route, r.GetAccessJson())
	if err != nil {
		return nil, err
	}
	catalog, ok := s.owner.impl.(resourcev2.ActionCatalog)
	if !ok {
		return nil, unsupported("action catalog unsupported")
	}
	// Admit the target as a run of the action would: the provider, the dimensions and the type's capability, against
	// the pinned catalog. A provider never sees a target its catalog does not hold.
	admit := resourcev2.ActionRequest{
		Route: request.Route, Reference: request.Reference, TypeTarget: request.TypeTarget,
		Action: request.Actions[0], Input: resourcev2.Value{Kind: "null"},
	}
	if _, err = resourcev2.AdmitOperation(ctx, s.owner.impl, admit); err != nil {
		return nil, err
	}
	if _, err = resourcev2.ResolveActionAccessDescriptors(ctx, catalog, request); err != nil {
		return nil, err
	}
	answers, err := provider.ActionAccess(ctx, request)
	if ctxErr := ctx.Err(); ctxErr != nil {
		// The deadline or the caller ended the call: whatever the provider returned late is not an answer. The
		// transport maps this to its one timed-out sentence.
		return nil, ctxErr
	}
	if err != nil {
		return nil, err
	}
	answers = resourcev2.DropUnsolicitedActionAccess(request, answers)
	raw, err := resourcev2.EncodeActionAccessAnswers(request, answers)
	if err != nil {
		return nil, resourcev2.NewError("INTERNAL", "Action access returned an invalid answer.")
	}
	return &resourcepb.AncillaryResponse{
		Version: contract.ResourceWire,
		Result:  &resourcepb.AncillaryResponse_Json{Json: raw},
	}, nil
}

// announcesActionAccess reports whether the caller of an incoming call announced
// FeatureActionAccess: a host that reads the answers. A request from a caller that did
// not is refused, as the trait is not stated to it.
func announcesActionAccess(ctx context.Context) bool {
	return announcesFeature(ctx, resourcev2.FeatureActionAccess)
}
