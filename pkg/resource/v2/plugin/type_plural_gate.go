package plugin

import resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"

// A host that predates Plural refuses a catalog carrying a field it does not know. A plugin therefore sends it only on
// calls that announce FeatureTypePlural.

// withoutTypePlural removes the plural of each type from an encoded response.
func withoutTypePlural(out *resourcepb.Response) {
	for _, t := range out.GetCatalog().GetTypes() {
		t.Plural = ""
	}
}
