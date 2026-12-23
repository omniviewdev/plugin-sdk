package plugin

import (
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
)

// A host that predates ResourceType.AgentValues refuses a catalog carrying a field
// it does not know. A plugin therefore sends the member only on calls that announce
// FeatureAgentValues. Such a host may hide nothing by type: type-level hiding
// starts with omniview #1653. It is not sent `hidden` as HistoryPolicy.Sensitive
// instead: no released host hides by type for agents, so that would protect nobody
// and would cost those hosts the recorded facts.

// hideSensitiveFromAgents writes `hidden` for each sensitive type that says
// nothing of agents, for a caller that reads the member and is not sent the history
// declarations HiddenFromAgents would otherwise read.
func hideSensitiveFromAgents(out *resourcepb.Response) {
	for _, t := range out.GetCatalog().GetTypes() {
		if t.GetAgentValues() == "" && t.GetHistory().GetSensitive() {
			t.AgentValues = string(resourcev2.AgentValuesHidden)
		}
	}
}

// withoutAgentValues removes what agents may read from each type of an encoded
// response.
func withoutAgentValues(out *resourcepb.Response) {
	for _, t := range out.GetCatalog().GetTypes() {
		t.AgentValues = ""
	}
}
