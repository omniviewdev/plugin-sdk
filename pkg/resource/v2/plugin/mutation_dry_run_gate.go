package plugin

import (
	"context"
	"slices"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
)

// A host that predates mutation dry runs refuses a catalog carrying a field it does not know, so a
// plugin sends Capability.DryRun only on calls that announce FeatureMutationDryRun. The other half of
// the gate keeps a dry run from writing. A plugin on an SDK from before MutationInput.dry_run ignores
// the field and performs the update, so the host side sends it only to a plugin that states the trait
// (Client.MutateDryRun), and this side refuses it, before the provider is called, from a host that did not
// announce the trait and for a capability that does not declare it (resourcev2.AdmitOperation). A dry run
// reaches the provider's MutateDryRun and never its Mutate.

// withoutMutationDryRun removes the declaration of a dry run from an encoded catalog.
func withoutMutationDryRun(out *resourcepb.Response) {
	for _, t := range out.GetCatalog().GetTypes() {
		for _, capability := range t.GetCapabilities() {
			capability.DryRun = false
		}
	}
}

// withStatedDryRun adds FeatureMutationDryRun to features when the plugin stated it, and only
// when catalog declares a dry run, the one case that reads it: a catalog that declares one from
// a plugin that did not state the trait is refused by ValidateCatalogFeatures.
func (c *Client) withStatedDryRun(
	ctx context.Context, catalog resourcev2.Catalog, features resourcev2.FeatureSet,
) (resourcev2.FeatureSet, error) {
	declared := slices.ContainsFunc(catalog.Types, func(t resourcev2.ResourceType) bool {
		return slices.ContainsFunc(t.Capabilities, func(capability resourcev2.Capability) bool { return capability.DryRun })
	})
	if !declared {
		return features, nil
	}
	stated, err := c.negotiateFeatures(ctx)
	if err != nil {
		return features, err
	}
	if stated.Has(resourcev2.FeatureMutationDryRun) {
		features.Traits = append(features.Traits, resourcev2.FeatureMutationDryRun)
	}
	return features, nil
}

// checkAnnouncedMutationDryRun refuses a dry run from a caller that did not announce FeatureMutationDryRun.
// It runs before the request is decoded, so nothing of it reaches admission or the provider.
func checkAnnouncedMutationDryRun(ctx context.Context, in *resourcepb.MutationInput) error {
	if in.GetDryRun() && !announcesFeature(ctx, resourcev2.FeatureMutationDryRun) {
		return unsupported("mutation dry run unsupported")
	}
	return nil
}

// checkMutationDryRun refuses, without a call, a dry run for a plugin that does not state
// FeatureMutationDryRun. Such a plugin ignores the field and would perform the write.
func (c *Client) checkMutationDryRun(ctx context.Context, in resourcev2.MutationRequest) error {
	if err := resourcev2.ValidateMutationRequest(in); err != nil {
		return err
	}
	features, err := c.negotiateFeatures(ctx)
	if err != nil {
		return err
	}
	if !features.Has(resourcev2.FeatureMutationDryRun) {
		return unsupported("mutation dry run unsupported")
	}
	return nil
}
