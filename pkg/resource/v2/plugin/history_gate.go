package plugin

import resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"

// A host that predates history declarations refuses a catalog carrying a field
// it does not know, and the facts it may read under FeatureDerivedFacts are no
// exception: it refuses a tracking on one. A plugin therefore sends the
// declarations only on calls that announce FeatureHistoryDeclarations.
// Everything else the host receives is unchanged.

// withoutHistoryDeclarations removes the history declarations from an encoded
// response: each type's history policy and each declared fact's tracking.
func withoutHistoryDeclarations(out *resourcepb.Response) {
	for _, t := range out.GetCatalog().GetTypes() {
		t.History = nil
		for _, fact := range t.Facts {
			fact.Track = ""
		}
	}
}
