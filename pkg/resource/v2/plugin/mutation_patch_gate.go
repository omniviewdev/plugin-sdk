package plugin

import (
	"context"
	"slices"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
)

// A field patch is gated like a dry run (mutation_dry_run_gate.go), and for a stronger reason. A host that
// predates it refuses a catalog carrying Capability.patch, so a plugin sends the flag only on calls that announce
// FeatureMutationPatch. A plugin on an SDK from before MutationInput.patch refuses the field, or, on a loose reader,
// reads an update with no input and writes nothing it was asked to. So the host side sends a patch only to a plugin
// that states the trait (Client.MutatePatch), and this side refuses it, before the provider is called, from a host
// that did not announce the trait and for a capability that does not declare it (resourcev2.AdmitOperation). A patch
// reaches the provider's MutatePatch and never its Mutate.

// withoutMutationPatch removes the declaration of a patch from an encoded catalog.
func withoutMutationPatch(out *resourcepb.Response) {
	for _, t := range out.GetCatalog().GetTypes() {
		for _, capability := range t.GetCapabilities() {
			capability.Patch = false
		}
	}
}

// withStatedPatch adds FeatureMutationPatch to features when the plugin stated it, and only when catalog
// declares a patch, the one case that reads it: a catalog that declares one from a plugin that did not state the
// trait is refused by ValidateCatalogFeatures.
func (c *Client) withStatedPatch(
	ctx context.Context, catalog resourcev2.Catalog, features resourcev2.FeatureSet,
) (resourcev2.FeatureSet, error) {
	declared := slices.ContainsFunc(catalog.Types, func(t resourcev2.ResourceType) bool {
		return slices.ContainsFunc(t.Capabilities, func(capability resourcev2.Capability) bool { return capability.Patch })
	})
	if !declared {
		return features, nil
	}
	stated, err := c.negotiateFeatures(ctx)
	if err != nil {
		return features, err
	}
	if stated.Has(resourcev2.FeatureMutationPatch) {
		features.Traits = append(features.Traits, resourcev2.FeatureMutationPatch)
	}
	return features, nil
}

// checkAnnouncedMutationPatch refuses a patch from a caller that did not announce FeatureMutationPatch. It runs
// before the request is decoded, so nothing of it reaches admission or the provider.
func checkAnnouncedMutationPatch(ctx context.Context, in *resourcepb.MutationInput) error {
	if len(in.GetPatch()) != 0 && !announcesFeature(ctx, resourcev2.FeatureMutationPatch) {
		return unsupported("mutation patch unsupported")
	}
	return nil
}

// checkMutationPatch refuses, without a call, a patch for a plugin that does not state FeatureMutationPatch. Such a
// plugin refuses the field or writes nothing of what the patch says.
func (c *Client) checkMutationPatch(ctx context.Context, in resourcev2.MutationRequest) error {
	if err := resourcev2.ValidateMutationRequest(in); err != nil {
		return err
	}
	features, err := c.negotiateFeatures(ctx)
	if err != nil {
		return err
	}
	if !features.Has(resourcev2.FeatureMutationPatch) {
		return unsupported("mutation patch unsupported")
	}
	return nil
}
