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

// actionRoute is the route of an action message whose catalog this plugin fences. A
// delegated action names the owner's connection, which no catalog of this plugin holds.
func actionRoute(a *resourcepb.ActionInput) *resourcepb.AccessRoute {
	if len(a.GetDelegationToken()) != 0 {
		return nil
	}
	return a.GetRoute()
}

func finiteRoute(r *resourcepb.Request) *resourcepb.AccessRoute {
	switch op := r.Operation.(type) {
	case *resourcepb.Request_Get:
		return op.Get.GetRoute()
	case *resourcepb.Request_Enumerate:
		return op.Enumerate.GetTarget().GetRoute()
	case *resourcepb.Request_NativeQuery:
		return op.NativeQuery.GetTarget().GetRoute()
	case *resourcepb.Request_Write:
		return op.Write.GetHead().GetRoute()
	case *resourcepb.Request_Mutate:
		return op.Mutate.GetRoute()
	}
	return nil
}

func ancillaryRoutes(r *resourcepb.AncillaryRequest) []*resourcepb.AccessRoute {
	switch r.Operation {
	case ancillaryActions:
		// Connection and plugin declarations have no resource type. The route
		// distinguishes their scopes and may belong to another plugin entirely.
		// actionCatalog still refuses a type without a route.
		if r.GetType() == "" || r.GetRoute() == nil {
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
	return s.checkCatalogRoutes(ctx, ancillaryRoutes(request))
}
