package plugin

import resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"

// A host that predates DeletesContents refuses a catalog carrying a field it does not know. A plugin therefore sends it
// only on calls that announce FeatureDeletesContents.

// withoutDeletesContents removes the flag of each type from an encoded response.
func withoutDeletesContents(out *resourcepb.Response) {
	for _, t := range out.GetCatalog().GetTypes() {
		t.DeletesContents = false
	}
}
