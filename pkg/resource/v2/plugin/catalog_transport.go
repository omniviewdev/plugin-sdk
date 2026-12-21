package plugin

import (
	"context"
	"crypto/rand"

	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
)

// A new client offers "full" or the opaque identifier from its last admitted
// full response. Only an exact echo with a version-only response means that
// representation is unchanged. Older peers ignore metadata and use full frames.
// One slot per endpoint bounds retention regardless of route churn. A racing
// replacement only costs another full transfer; each RPC pins its own offer.
const catalogSnapshotKey = "omniview-resource-catalog-snapshot-v1"

const fullCatalog = "full"

type clientCatalog struct {
	route resourcev2.AccessRoute
	token string
	value resourcev2.Catalog
}

type serverCatalog struct {
	route   resourcev2.AccessRoute
	token   string
	value   *resourcev2.Catalog
	sources bool
	// pointReads says whether the projection carried Dimension.SelectsID: a
	// confirmation holds only for a caller that announced the same.
	pointReads bool
	// searchMetadata says whether the projection carried ResourceType.ShortNames,
	// Categories and Keywords, which holds the same way.
	searchMetadata bool
}

func (c *Client) requestCatalog(
	ctx context.Context, in resourcev2.CatalogRequest, r *resourcepb.Request,
) (*resourcepb.Response, *clientCatalog, string, error) {
	if in.Refresh {
		out, err := c.call(ctx, r)
		return out, nil, "", err
	}
	previous := c.catalog.Load()
	offer := fullCatalog
	if previous != nil && previous.route == in.Route {
		offer = previous.token
	} else {
		previous = nil
	}
	ctx = metadata.AppendToOutgoingContext(ctx, catalogSnapshotKey, offer)
	var header metadata.MD
	out, err := c.call(ctx, r, grpc.Header(&header))
	values := header.Get(catalogSnapshotKey)
	if len(values) != 1 || len(values[0]) == 0 || len(values[0]) > 64 || values[0] == fullCatalog {
		return out, nil, "", err
	}
	return out, previous, values[0], err
}

func catalogOffer(ctx context.Context) string {
	values := metadata.ValueFromIncomingContext(ctx, catalogSnapshotKey)
	if len(values) != 1 || len(values[0]) > 64 {
		return ""
	}
	// Only confirm the full projection. A different announcement can change
	// history, environment, keys or derived facts without changing the catalog.
	traits := metadata.ValueFromIncomingContext(ctx, featureExtensionsMetadata)
	if !announcedIn(traits, resourcev2.FeatureDerivedFacts) ||
		!announcedIn(traits, resourcev2.FeatureEnvironmentIdentity) ||
		!announcedIn(traits, resourcev2.FeatureHistoryDeclarations) ||
		!announcedIn(traits, resourcev2.FeatureLinkKeys) {
		return ""
	}
	return values[0]
}

func (s *server) confirmCatalog(
	ctx context.Context, provider resourcev2.ImmutableCatalogProvider, in resourcev2.CatalogRequest, offer string,
) (*resourcepb.Response, error) {
	value, err := provider.ImmutableCatalog(ctx, in)
	if err != nil {
		return nil, err
	}
	if value == nil {
		return nil, invalid("missing immutable catalog")
	}
	features, err := resourcev2.DetectFeatures(ctx, provider)
	if err != nil {
		return nil, err
	}
	// ValidateCatalogFeatures depends on source-session support. A change
	// must recheck legacy update declarations even for the same pointer.
	sources := features.Has(resourcev2.FeatureSourceSessions)
	pointReads := announcesFeature(ctx, resourcev2.FeaturePointReads)
	searchMetadata := announcesFeature(ctx, resourcev2.FeatureSearchMetadata)
	last := s.catalog.Load()
	if last != nil && last.token == offer && last.route == in.Route && last.value == value && last.sources == sources &&
		last.pointReads == pointReads && last.searchMetadata == searchMetadata {
		if grpc.SetHeader(ctx, metadata.Pairs(catalogSnapshotKey, offer)) == nil {
			return &resourcepb.Response{}, nil
		}
	}
	if err = resourcev2.ValidateAuthoredCatalogFeatures(*value, features); err != nil {
		return nil, err
	}
	p, err := resourcev2.ToProtoCatalog(*value)
	if err != nil {
		return nil, err
	}
	// Never send a process address or derive identity from an opaque revision.
	token := rand.Text()
	if grpc.SetHeader(ctx, metadata.Pairs(catalogSnapshotKey, token)) == nil {
		s.catalog.Store(&serverCatalog{
			route: in.Route, token: token, value: value, sources: sources,
			pointReads: pointReads, searchMetadata: searchMetadata,
		})
	}
	return &resourcepb.Response{Result: &resourcepb.Response_Catalog{Catalog: p}}, nil
}
