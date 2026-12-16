package plugin

import resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"

// A host that predates link keys refuses a catalog carrying a field it does not
// know, and the history declarations it may read under
// FeatureHistoryDeclarations are no exception: it refuses a history policy with a
// field it does not know. A plugin therefore sends the link declarations only on
// calls that announce FeatureLinkKeys. Everything else the host receives is
// unchanged. The condition of a key (KeyField.When) is one of the link
// declarations and is withheld with them; a host that announces FeatureLinkKeys
// but was built before the condition refuses a catalog that declares one.

// withoutLinkKeys removes the link declarations from an encoded response: the kinds
// the plugin adds, the keys of the connection, each type's keys and the opt-in of
// each type to being recorded from its lists.
func withoutLinkKeys(out *resourcepb.Response) {
	catalog := out.GetCatalog()
	if catalog == nil {
		return
	}
	catalog.KeyKinds = nil
	catalog.ConnectionKeys = nil
	for _, t := range catalog.GetTypes() {
		t.Keys = nil
		if history := t.GetHistory(); history != nil {
			history.RecordListings = false
		}
	}
}
