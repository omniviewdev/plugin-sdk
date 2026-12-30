package plugin

import (
	"context"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
)

// A host that answers a consumer plugin's catalog request over the host connections callback is the sender of a
// catalog, as a plugin is to the host: the consumer's strict codec refuses a member it does not know, so the catalog
// carries only what the consumer announced it reads. The callback client announces with
// AnnounceFeatureExtensions on every call, and a consumer built on an older SDK announces nothing.

// AnnounceFeatureExtensions tells the peer of an outgoing call which extension traits this SDK's side of the call
// reads: the same announcement the resource client makes.
func AnnounceFeatureExtensions(ctx context.Context) context.Context {
	return announceFeatureExtensions(ctx)
}

// ProjectDelegatedCatalog removes from an encoded catalog response the declarations that the caller of an incoming
// call did not announce, so a consumer built on an older SDK is never sent a member it would refuse. Each declaration
// that is gated by a feature is withheld here with the same helper the resource server uses.
func ProjectDelegatedCatalog(ctx context.Context, out *resourcepb.Response) {
	withoutUnreadKinds(out, linkKindsOf(ctx))
	if !announcesFeature(ctx, resourcev2.FeatureCatalogUnread) {
		withoutCatalogUnread(out)
	}
	if !announcesFeature(ctx, resourcev2.FeatureSearchMetadata) {
		withoutSearchMetadata(out)
	}
	if !announcesFeature(ctx, resourcev2.FeatureDeletesContents) {
		withoutDeletesContents(out)
	}
	if !announcesFeature(ctx, resourcev2.FeatureTypePlural) {
		withoutTypePlural(out)
	}
	if !announcesFeature(ctx, resourcev2.FeatureTypePresentation) {
		withoutTypePresentation(out)
	}
	if !announcesFeature(ctx, resourcev2.FeatureStatusConditions) {
		withoutStatusConditions(out)
	}
	if !announcesFeature(ctx, resourcev2.FeatureLeavingField) {
		withoutLeavingField(out)
	}
	if !announcesFeature(ctx, resourcev2.FeatureConditionsWithoutStatus) {
		withoutConditionsWithoutStatus(out)
	}
	if !announcesFeature(ctx, resourcev2.FeatureAgentValues) {
		withoutAgentValues(out)
	}
	// A delegated update has no dry run, so a delegated catalog never declares one, whatever the consumer
	// announced: the consumer could not use it, and one built before the member refuses it.
	withoutMutationDryRun(out)
	withoutMutationPatch(out)
	withoutWrites(out) // The same holds for a create: a borrowed connection has none.
}
