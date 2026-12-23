package plugin

import (
	"slices"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
)

// agentValuesField is ResourceType.agent_values on the wire.
const agentValuesField = 22

func agentValuesCatalog(values resourcev2.AgentValues) resourcev2.Catalog {
	catalog := presentationCatalog()
	catalog.Types[0].AgentValues = values
	return catalog
}

func sentCatalog(t *testing.T, catalog resourcev2.Catalog, announced string) *resourcepb.Response {
	t.Helper()
	s := &server{impl: &mixedAuthorityProvider{catalog: catalog}}
	out, err := s.Call(announcing(announced), environmentCatalogRequest())
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// A host of SDK v0.64.0 refuses a catalog that carries a member it does not know, so it is sent the bytes that the
// same plugin would send with no declaration.
func TestAgentValuesReachOnlyHostsThatAnnouncedThem(t *testing.T) {
	if !strings.Contains(thisSDKAnnounces, "agentValues") {
		t.Fatal("the client of this SDK does not announce agent values")
	}
	without := sentCatalog(t, presentationCatalog(), thisSDKAnnounces)
	for name, announced := range map[string]string{
		"a host of SDK v0.64.0":      beforeAgentValuesAnnounces,
		"a host that announces none": "",
	} {
		sent := sentCatalog(t, agentValuesCatalog(resourcev2.AgentValuesHidden), announced)
		if got := sent.GetCatalog().GetTypes()[0].GetAgentValues(); got != "" {
			t.Errorf("%s was sent agentValues %q", name, got)
		}
		if announced == beforeAgentValuesAnnounces {
			sent.GetCatalog().GetTypes()[0].AgentValues = ""
			sent.GetCatalog().Revision, without.GetCatalog().Revision = "", ""
			if !proto.Equal(sent.GetCatalog().GetTypes()[0], without.GetCatalog().GetTypes()[0]) {
				t.Errorf("%s: the rest of the type differs from that of a plugin that declares nothing", name)
			}
		}
	}
	for _, values := range []resourcev2.AgentValues{resourcev2.AgentValuesHidden, resourcev2.AgentValuesReadable} {
		sent := sentCatalog(t, agentValuesCatalog(values), thisSDKAnnounces)
		if got := sent.GetCatalog().GetTypes()[0].GetAgentValues(); got != string(values) {
			t.Errorf("a host that announced the feature was sent %q, want %q", got, values)
		}
	}
}

// A caller that reads the member and no history declaration is told what the sensitive mark it loses would have said:
// without it, HiddenFromAgents would answer that agents may read a sensitive type.
func TestASensitiveTypeStaysHiddenFromAgentsWithoutItsHistory(t *testing.T) {
	declared := historyCatalog()
	declared.Types[1].History = &resourcev2.HistoryPolicy{Sensitive: true}
	declared.Types[1].AgentValues = resourcev2.AgentValuesReadable
	for announced, want := range map[string][]string{
		"agentValues":                     {"hidden", "readable", ""},
		"agentValues,historyDeclarations": {"", "readable", ""},
		"":                                {"", "", ""},
	} {
		types := sentCatalog(t, declared, announced).GetCatalog().GetTypes()
		got := []string{types[0].GetAgentValues(), types[1].GetAgentValues(), types[2].GetAgentValues()}
		if !slices.Equal(got, want) {
			t.Errorf("announcing %q: agentValues %q, want %q", announced, got, want)
		}
	}
}

// A consumer plugin is answered by the host, which withholds what the consumer did not announce.
func TestDelegatedCatalogWithholdsAgentValues(t *testing.T) {
	for announced, want := range map[string]string{beforeAgentValuesAnnounces: "", thisSDKAnnounces: "hidden"} {
		out := sentCatalog(t, agentValuesCatalog(resourcev2.AgentValuesHidden), thisSDKAnnounces)
		ProjectDelegatedCatalog(announcing(announced), out)
		if got := out.GetCatalog().GetTypes()[0].GetAgentValues(); got != want {
			t.Errorf("announced %q: sent %q, want %q", announced, got, want)
		}
	}
}

// A confirmation of one projection is never taken for the catalog of the other.
func TestAgentValuesAreAProjectionOfTheCatalog(t *testing.T) {
	features := resourcev2.FeatureSet{}
	with := catalogProjectionOf(announcing(thisSDKAnnounces), features)
	before := catalogProjectionOf(announcing(beforeAgentValuesAnnounces), features)
	if with == before {
		t.Fatal("a host that reads the member and one that does not have one projection")
	}
}

// The wire carries the member as field 22, and what the client reads is what the plugin declared.
func TestAgentValuesRoundTrip(t *testing.T) {
	sent := sentCatalog(t, agentValuesCatalog(resourcev2.AgentValuesReadable), thisSDKAnnounces)
	descriptor := sent.GetCatalog().GetTypes()[0].ProtoReflect().Descriptor()
	if field := descriptor.Fields().ByName("agent_values"); field == nil || field.Number() != agentValuesField {
		t.Fatal("ResourceType.agent_values is not field 22")
	}
	encoded, err := proto.Marshal(sent)
	if err != nil {
		t.Fatal(err)
	}
	if err = ValidateWire(encoded, (&resourcepb.Response{}).ProtoReflect().Descriptor()); err != nil {
		t.Fatal(err)
	}
	var read resourcepb.Response
	if err = proto.Unmarshal(encoded, &read); err != nil {
		t.Fatal(err)
	}
	catalog, err := resourcev2.FromProtoCatalog(read.GetCatalog())
	if err != nil {
		t.Fatal(err)
	}
	readable := func(k resourcev2.ResourceType) bool { return k.AgentValues == resourcev2.AgentValuesReadable }
	if !slices.ContainsFunc(catalog.Types, readable) {
		t.Fatal("the client did not read the declaration")
	}
}
