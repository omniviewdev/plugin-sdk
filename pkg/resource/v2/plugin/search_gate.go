package plugin

import resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"

// A host that predates the search metadata refuses a catalog carrying a field it does not know. A plugin therefore
// sends ResourceType.ShortNames, Categories and Keywords only on calls that announce FeatureSearchMetadata.
// Everything else the host receives is unchanged.

// withoutSearchMetadata removes the short names, categories and keywords of each type from an encoded response.
func withoutSearchMetadata(out *resourcepb.Response) {
	for _, t := range out.GetCatalog().GetTypes() {
		t.ShortNames = nil
		t.Categories = nil
		t.Keywords = nil
	}
}
