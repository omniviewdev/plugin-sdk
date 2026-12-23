package resourcev2

// AgentValues declares whether AI agents may read the values of the objects of a
// resource type, apart from whether a host records them in history. An agent is
// whatever reads resources for a model: a host's AI tools and its MCP server.
//
// Hidden means a host gives an agent no value of the object's body, nor anything
// read from it. It keeps what says which object this is and what it holds: the
// identity, the names of the keys, and single metadata values such as a
// timestamp or a count. Readable means an agent may be given the object as the
// person sees it, subject to whatever else the host withholds.
//
// Declare it where the two questions have different answers:
//
//	// Kept out of history as arbitrary user configuration, and fine for an agent to read.
//	configMap.History = &resourcev2.HistoryPolicy{Sensitive: true}
//	configMap.AgentValues = resourcev2.AgentValuesReadable
//	// Its chart facts are history, and its body holds rendered Secrets.
//	release.AgentValues = resourcev2.AgentValuesHidden
//
// It is not access control: it changes nothing the person sees in their own
// window, grants no permission and hides no action. A plugin sends it only to a
// host that announced FeatureAgentValues.
type AgentValues string

const (
	// AgentValuesUnset says nothing: a host follows HistoryPolicy.Sensitive, hiding
	// from agents the values of a sensitive type and no other.
	AgentValuesUnset AgentValues = ""
	// AgentValuesHidden hides the values of the type from agents.
	AgentValuesHidden AgentValues = "hidden"
	// AgentValuesReadable lets agents read the values of the type, a sensitive one too.
	AgentValuesReadable AgentValues = "readable"
)

// HiddenFromAgents reports whether a host withholds the values of this type from
// agents, so every host reads the declaration the same way: what AgentValues
// says, and where it says nothing whether History marks the type sensitive. A
// value that this SDK does not know hides them.
func (t ResourceType) HiddenFromAgents() bool {
	switch t.AgentValues {
	case AgentValuesUnset:
		return t.History != nil && t.History.Sensitive
	case AgentValuesReadable:
		return false
	case AgentValuesHidden:
		return true
	default:
		return true
	}
}

func validateAgentValues(v AgentValues) error {
	switch v {
	case AgentValuesUnset, AgentValuesHidden, AgentValuesReadable:
		return nil
	}
	return invalid("a type declares an unknown agentValues")
}
