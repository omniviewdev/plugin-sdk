package resourcev2

// AgentValues declares whether AI agents may read the values of the objects of a
// resource type, apart from whether a host records them in history. An agent is
// whatever reads resources for a model: a host's AI tools and its MCP server.
//
// Hidden means a host's reads of an object give an agent no value of its body and
// none of the facts derived with the record, a model representation among them
// however safe it already is, and that the answers of the type's actions are
// withheld too. The host keeps what says which object this is and what it holds:
// the reference; apiVersion, kind and type; of metadata the name, generateName,
// uid, resourceVersion, generation, creation and deletion timestamps and any text
// that repeats the identity; and the name of every key, the length of every list
// and every null. A map key that holds data therefore stays visible. What history
// records (facts, labels and keys) stays readable to agents through the host's
// graph tools: History decides that. Readable means an agent may be given the
// object as the person sees it, subject to whatever else the host withholds.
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
// host that announced FeatureAgentValues; an older host may hide nothing by type.
// A value this SDK does not know makes the catalog invalid, so a third value
// needs a feature of its own.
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
