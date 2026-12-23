package plugin

import resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"

// A host that predates Catalog.unread refuses a catalog carrying a field it does not know, so a plugin sends it only
// on calls that announce FeatureCatalogUnread.

// withoutCatalogUnread removes the member from an encoded response.
func withoutCatalogUnread(out *resourcepb.Response) {
	if catalog := out.GetCatalog(); catalog != nil {
		catalog.Unread = nil
	}
}
