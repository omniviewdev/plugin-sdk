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
	// projection says which gated declarations the projection carried. A
	// confirmation holds only for a caller whose announcement gives the same one.
	projection catalogProjection
}

// catalogProjection is which gated declarations of a catalog a caller was sent: the
// ones that travel only on a call that announced their feature. Two calls get the
// same catalog from one provider state exactly when their projections are equal, so
// a confirmation of one is never taken for the catalog of the other. A declaration
// that is gated the same way is added here, and nowhere else.
type catalogProjection struct {
	// pointReads: Dimension.SelectsID.
	pointReads bool
	// searchMetadata: ResourceType.ShortNames, Categories and Keywords.
	searchMetadata bool
	// typePresentation: ResourceType.Presentation.
	typePresentation bool
	// statusConditions: TypePresentation.StatusConditions.
	statusConditions bool
	// leavingField: TypePresentation.LeavingField.
	leavingField bool
	// conditionsWithoutStatus: ConditionsHint.WithoutStatus and the hint that says it.
	conditionsWithoutStatus bool
	// agentValues: ResourceType.AgentValues.
	agentValues bool
	// dryRun: Capability.DryRun.
	dryRun bool
	// dryRunStated is not an announcement but the provider's own state: whether it stated
	// FeatureMutationDryRun when the catalog was validated. A catalog that declares a dry run is
	// valid only while it does, so a confirmation holds only for a provider that still does.
	dryRunStated bool
	// patch: Capability.Patch, and patchStated the provider's own FeatureMutationPatch, as dryRun and
	// dryRunStated are for a dry run.
	patch       bool
	patchStated bool
	// unread: Catalog.Unread.
	unread bool
	// kinds: the keys of the core kinds that a reader has to name.
	kinds linkKinds
	// deletesContents: ResourceType.DeletesContents.
	deletesContents bool
	// typePlural: ResourceType.Plural.
	typePlural bool
}

// catalogProjectionOf reads which gated declarations the caller of an incoming call
// announced, and whether the provider (features) states the traits a declaration needs.
func catalogProjectionOf(ctx context.Context, features resourcev2.FeatureSet) catalogProjection {
	return catalogProjection{
		pointReads:              announcesFeature(ctx, resourcev2.FeaturePointReads),
		searchMetadata:          announcesFeature(ctx, resourcev2.FeatureSearchMetadata),
		deletesContents:         announcesFeature(ctx, resourcev2.FeatureDeletesContents),
		typePlural:              announcesFeature(ctx, resourcev2.FeatureTypePlural),
		typePresentation:        announcesFeature(ctx, resourcev2.FeatureTypePresentation),
		statusConditions:        announcesFeature(ctx, resourcev2.FeatureStatusConditions),
		leavingField:            announcesFeature(ctx, resourcev2.FeatureLeavingField),
		conditionsWithoutStatus: announcesFeature(ctx, resourcev2.FeatureConditionsWithoutStatus),
		agentValues:             announcesFeature(ctx, resourcev2.FeatureAgentValues),
		dryRun:                  announcesFeature(ctx, resourcev2.FeatureMutationDryRun),
		dryRunStated:            features.Has(resourcev2.FeatureMutationDryRun),
		patch:                   announcesFeature(ctx, resourcev2.FeatureMutationPatch),
		patchStated:             features.Has(resourcev2.FeatureMutationPatch),
		unread:                  announcesFeature(ctx, resourcev2.FeatureCatalogUnread),
		kinds:                   linkKindsOf(ctx),
	}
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
	projection := catalogProjectionOf(ctx, features)
	last := s.catalog.Load()
	if last != nil && last.token == offer && last.route == in.Route && last.value == value && last.sources == sources &&
		last.projection == projection {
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
			route: in.Route, token: token, value: value, sources: sources, projection: projection,
		})
	}
	return &resourcepb.Response{Result: &resourcepb.Response_Catalog{Catalog: p}}, nil
}
