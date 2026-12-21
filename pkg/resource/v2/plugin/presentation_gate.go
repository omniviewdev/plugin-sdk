package plugin

import resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"

// A host that predates type presentation refuses a catalog carrying a field it
// does not know. A plugin therefore sends ResourceType.Presentation only on calls
// that announce FeatureTypePresentation. Everything else the host receives is
// unchanged, and a plugin built before the member never sends it.

// withoutTypePresentation removes the presentation of each type from an encoded
// response.
func withoutTypePresentation(out *resourcepb.Response) {
	for _, t := range out.GetCatalog().GetTypes() {
		t.Presentation = nil
	}
}
