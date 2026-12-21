package plugin

import resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"

// A host that predates point reads refuses a catalog carrying a field it does not
// know. A plugin therefore sends Dimension.SelectsID only on calls that announce
// FeaturePointReads, and reads a source opened without the announcement as a
// collection (pointread.Withhold). Everything else the host receives is unchanged.

// withoutPointReads removes the declaration of the dimension that selects an ID
// from an encoded response. Only a query dimension carries it.
func withoutPointReads(out *resourcepb.Response) {
	for _, t := range out.GetCatalog().GetTypes() {
		for _, dimension := range t.GetQueryDimensions() {
			dimension.SelectsId = false
		}
	}
}
