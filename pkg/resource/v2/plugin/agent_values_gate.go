package plugin

import resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"

// A host that predates ResourceType.AgentValues refuses a catalog carrying a field
// it does not know. A plugin therefore sends the member only on calls that announce
// FeatureAgentValues. Such a host hides from agents what HistoryPolicy marks
// sensitive, which is what a type that declares nothing means to a newer one.

// withoutAgentValues removes what agents may read from each type of an encoded
// response.
func withoutAgentValues(out *resourcepb.Response) {
	for _, t := range out.GetCatalog().GetTypes() {
		t.AgentValues = ""
	}
}
