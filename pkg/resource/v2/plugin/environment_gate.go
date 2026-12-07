package plugin

import resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"

// A host that predates environment fingerprints refuses a catalog carrying a
// field it does not know, so a plugin sends them only on calls that announce
// FeatureEnvironmentIdentity. Everything else the host receives is unchanged.

// withoutEnvironmentIdentity removes the environment fingerprints from an
// encoded response.
func withoutEnvironmentIdentity(out *resourcepb.Response) {
	for _, t := range out.GetCatalog().GetTypes() {
		t.Environment = nil
	}
}
