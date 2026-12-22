package plugin

import resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"

// A host that predates type presentation refuses a catalog carrying a field it
// does not know. A plugin therefore sends ResourceType.Presentation only on calls
// that announce FeatureTypePresentation. Everything else the host receives is
// unchanged, and a plugin built before the member never sends it.
//
// TypePresentation.StatusConditions came after the block, so a host may read the
// one and not the other: it travels only on calls that also announce
// FeatureStatusConditions.

// withoutStatusConditions removes the status conditions of each type from an
// encoded response.
func withoutStatusConditions(out *resourcepb.Response) {
	for _, t := range out.GetCatalog().GetTypes() {
		if p := t.GetPresentation(); p != nil {
			p.StatusConditions = nil
		}
	}
}

// withoutTypePresentation removes the presentation of each type from an encoded
// response.
func withoutTypePresentation(out *resourcepb.Response) {
	for _, t := range out.GetCatalog().GetTypes() {
		t.Presentation = nil
	}
}
