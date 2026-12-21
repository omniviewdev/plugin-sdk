package plugin

import (
	"context"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
)

// checkCatalogRoute compares the caller's observation without acquiring a new pin.
func (s *server) checkCatalogRoute(ctx context.Context, route *resourcepb.AccessRoute) error {
	in, err := resourcev2.FromProtoAccessRoute(route)
	if err != nil {
		return err
	}
	catalog, err := s.impl.Catalog(ctx, resourcev2.CatalogRequest{Route: in})
	if err != nil {
		return err
	}
	return resourcev2.CheckCatalogRevisionForRoute(ctx, catalog, in)
}

// checkActionRoute fences the catalog route of an action message. A plugin action
// names no route and so has no catalog to fence: the decoder refuses a message
// without a route unless it targets the plugin, so a nil route reaches no other
// scope.
func (s *server) checkActionRoute(ctx context.Context, route *resourcepb.AccessRoute) error {
	if route == nil {
		return nil
	}
	return s.checkCatalogRoute(ctx, route)
}

// checkFiniteRoute fences the catalog route of a finite request.
func (s *server) checkFiniteRoute(ctx context.Context, r *resourcepb.Request) error {
	if r.GetAction() != nil {
		return s.checkActionRoute(ctx, finiteRoute(r))
	}
	return s.checkCatalogRoute(ctx, finiteRoute(r))
}

func finiteRoute(r *resourcepb.Request) *resourcepb.AccessRoute {
	switch op := r.Operation.(type) {
	case *resourcepb.Request_Get:
		return op.Get.GetRoute()
	case *resourcepb.Request_Enumerate:
		return op.Enumerate.GetTarget().GetRoute()
	case *resourcepb.Request_NativeQuery:
		return op.NativeQuery.GetTarget().GetRoute()
	case *resourcepb.Request_Mutate:
		return op.Mutate.GetRoute()
	case *resourcepb.Request_Action:
		return op.Action.GetRoute()
	}
	return nil
}

func ancillaryRoutes(r *resourcepb.AncillaryRequest) []*resourcepb.AccessRoute {
	switch r.Operation {
	case ancillaryActions:
		// Discovery of the plugin's own actions names no route, so no catalog is
		// fenced for it; actionCatalog refuses a type without a route.
		if r.Route == nil {
			return nil
		}
		return []*resourcepb.AccessRoute{r.Route}
	case ancillaryActionAccess,
		ancillaryScopeValues,
		ancillarySchemaDocument,
		ancillaryGroups,
		ancillaryDefinition,
		ancillaryRelationships,
		ancillaryWatchScopeValues:
		return []*resourcepb.AccessRoute{r.Route}
	case ancillaryResolveSchema:
		return []*resourcepb.AccessRoute{r.GetSchemaRequest().GetRoute()}
	case ancillaryHealth, ancillaryEvents:
		return []*resourcepb.AccessRoute{r.Get.GetRoute()}
	}
	return nil
}

func (s *server) checkCatalogRoutes(ctx context.Context, routes []*resourcepb.AccessRoute) error {
	for _, route := range routes {
		if err := s.checkCatalogRoute(ctx, route); err != nil {
			return err
		}
	}
	return nil
}

func (s *server) checkAncillaryCatalogs(ctx context.Context, request *resourcepb.AncillaryRequest) error {
	if request.Operation == ancillaryResolveRelationships {
		in, err := resourcev2.FromProtoRelationshipResolutionRequest(request.RelationshipResolution)
		if err != nil {
			return err
		}
		for _, target := range in.Targets {
			if err := s.checkRelationshipTarget(ctx, in, target); err != nil {
				return err
			}
		}
		return s.checkCatalogRoute(ctx, request.RelationshipResolution.GetSource().GetRoute())
	}
	return s.checkCatalogRoutes(ctx, ancillaryRoutes(request))
}

func (s *server) checkRelationshipTarget(
	ctx context.Context,
	in resourcev2.RelationshipResolutionRequest,
	target resourcev2.ReadTarget,
) error {
	sourceProvider := in.Source.Reference.Address.Provider

	if target.Route != in.Source.Route || target.Provider != sourceProvider {
		revision, ok := resourcev2.QualifiedCatalogRevisionFromContext(ctx, target.Provider, target.Route)
		if !ok {
			return resourcev2.NewError(
				"RESET_REQUIRED",
				"An explicit accepted catalog revision is required for each relationship target route.",
			)
		}
		if err := resourcev2.ValidateCatalogRevision(revision); err != nil {
			return err
		}
	}
	catalog, err := s.impl.Catalog(ctx, resourcev2.CatalogRequest{Route: target.Route})
	if err != nil {
		return err
	}
	if catalog.Provider != target.Provider {
		return resourcev2.NewError("RESET_REQUIRED", "The accepted target catalog provider no longer matches.")
	}
	if err := resourcev2.CheckCatalogRevisionForRoute(ctx, catalog, target.Route); err != nil {
		return err
	}
	return nil
}
