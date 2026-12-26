package plugin

import (
	"strings"
	"testing"

	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
)

// A host from before the member refuses a whole list for it, so it is sent the action without it, and a run that it
// pins to that is still a run of the declaration.
func TestTheOppositeReachesOnlyHostsThatAnnouncedIt(t *testing.T) {
	provider := &agentOnlyProvider{declared: []sdkaction.Descriptor{{
		ID: "suspend", Label: "Suspend", Scope: sdkaction.ScopeInstance, Effect: sdkaction.EffectWrite,
		ReversedBy: "resume",
	}, {
		ID: "resume", Label: "Resume", Scope: sdkaction.ScopeInstance, Effect: sdkaction.EffectWrite,
	}}}
	server := &ancillaryServer{owner: &server{impl: provider}}
	if !strings.Contains(thisSDKAnnounces, "actionReversedBy") {
		t.Fatal("the client of this SDK does not announce actionReversedBy by itself")
	}
	older := strings.ReplaceAll(thisSDKAnnounces, ",actionReversedBy", "")
	for announced, sent := range map[string]bool{thisSDKAnnounces: true, older: false, "": false} {
		response, err := server.actionCatalog(announcing(announced),
			&resourcepb.AncillaryRequest{Type: "opaque/type"}, resourcev2.AccessRoute{Connection: "c"})
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(response.GetJson()), `"reversedBy"`) != sent {
			t.Errorf("announced %q: %s", announced, response.GetJson())
		}
		read := readActions(t, response.GetJson())
		if err = validatePinned(read[0], provider.declared[0]); err != nil {
			t.Errorf("announced %q: the pin: %v", announced, err)
		}
	}
	if provider.declared[0].ReversedBy != "resume" {
		t.Error("the provider's own declaration was changed")
	}
}
