package plugin

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
)

type agentOnlyProvider struct {
	ancillaryFixtureProvider

	declared []sdkaction.Descriptor
}

func (p *agentOnlyProvider) GetActions(
	context.Context, resourcev2.AccessRoute, string,
) ([]sdkaction.Descriptor, error) {
	return p.declared, nil
}

// A host from before the member refuses a whole list for it, so it is sent the action as it knows it, and a run that it
// pins to that is still a run of the declaration.
func TestWhomAnActionIsForReachesOnlyHostsThatAnnouncedIt(t *testing.T) {
	off := false
	provider := &agentOnlyProvider{declared: []sdkaction.Descriptor{{
		ID: "bare", Label: "Bare", Scope: sdkaction.ScopeInstance, Effect: sdkaction.EffectWrite,
		ParamsSchema: &sdkaction.Schema{}, Presentation: &sdkaction.Presentation{AgentOnly: true},
	}, {
		ID: "restart", Label: "Restart", Scope: sdkaction.ScopeInstance, Effect: sdkaction.EffectWrite, FormState: "read",
		ParamsSchema: &sdkaction.Schema{Properties: map[string]sdkaction.SchemaProperty{
			"force": {Type: sdkaction.SchemaBoolean, Title: "Force"},
		}},
		Presentation: &sdkaction.Presentation{Palette: &off, AgentOnly: true},
	}, {
		ID: "read", Label: "Read", Scope: sdkaction.ScopeInstance, Effect: sdkaction.EffectRead, Hidden: true,
	}}}
	server := &ancillaryServer{owner: &server{impl: provider}}
	if !strings.Contains(thisSDKAnnounces, "actionAgentOnly") {
		t.Fatal("the client of this SDK does not announce actionAgentOnly by itself")
	}
	older := strings.ReplaceAll(thisSDKAnnounces, ",actionAgentOnly", "")
	for announced, sent := range map[string]bool{
		withDuties: true, thisSDKAnnounces: true, older: false, older + ",actionFormHints": false, "": false,
	} {
		response, err := server.actionCatalog(announcing(announced),
			&resourcepb.AncillaryRequest{Type: "opaque/type"}, resourcev2.AccessRoute{Connection: "c"})
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(response.GetJson()), `"agentOnly"`) != sent {
			t.Errorf("announced %q: %s", announced, response.GetJson())
		}
		read := readActions(t, response.GetJson())
		for i := range read[:2] {
			if read[i].PersonEligible() == sent || !read[i].AgentEligible() {
				t.Errorf("announced %q: %s is for people %v and for agents %v", announced, read[i].ID,
					read[i].PersonEligible(), read[i].AgentEligible())
			}
			if err = validatePinned(read[i], provider.declared[i]); err != nil {
				t.Errorf("announced %q: the pin of %s: %v", announced, read[i].ID, err)
			}
		}
		if read[1].Presentation == nil || read[1].Presentation.Palette == nil {
			t.Errorf("announced %q: the other hints went too: %s", announced, response.GetJson())
		}
	}
	for _, declared := range provider.declared[:2] {
		if !declared.Presentation.AgentOnly {
			t.Errorf("%s: the provider's own declaration was changed", declared.ID)
		}
	}
}

func readActions(t *testing.T, raw []byte) []sdkaction.Descriptor {
	t.Helper()
	var read []sdkaction.Descriptor
	if err := json.Unmarshal(raw, &read); err != nil {
		t.Fatal(err)
	}
	return read
}

// validatePinned judges a run of declared by a host that pins it to what it was sent.
func validatePinned(sent, declared sdkaction.Descriptor) error {
	return resourcev2.ValidateActionDescriptorRequest(resourcev2.ActionRequest{
		Route: resourcev2.AccessRoute{Connection: "c"}, Action: sent.ID, Input: resourcev2.Value{Kind: "map"},
		Reference: resourcev2.ResourceReference{Address: resourcev2.ResourceAddress{
			Provider: "p", Authority: "a", Type: "opaque/type", ID: "one",
		}},
		ExpectedDescriptor: &sent,
	}, declared, false)
}
