package plugin

import (
	"strings"
	"testing"

	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
)

// A host from before the member refuses a whole list for it, so it is sent the action without it, and a run that it
// pins to that is still a run of the declaration (resource/v2).
func TestAFieldsPathReachesOnlyHostsThatAnnouncedIt(t *testing.T) {
	provider := &agentOnlyProvider{declared: []sdkaction.Descriptor{{
		ID: "set-limits", Label: "Set limits", Scope: sdkaction.ScopeConnection,
		Effect: sdkaction.EffectWrite, ConnectionOwner: "owner",
		Accepts: &sdkaction.Accepts{Types: []string{"nodepools"}, Selection: sdkaction.SelectOne},
		ParamsSchema: &sdkaction.Schema{Properties: map[string]sdkaction.SchemaProperty{
			"cpu": {Type: sdkaction.SchemaString, Path: "/spec/limits/cpu"},
		}},
	}}}
	server := &ancillaryServer{owner: &server{impl: provider}}
	if !strings.Contains(thisSDKAnnounces, "actionFormPaths") {
		t.Fatal("the client of this SDK does not announce actionFormPaths by itself")
	}
	older := strings.ReplaceAll(thisSDKAnnounces, ",actionFormPaths", "")
	for announced, sent := range map[string]bool{thisSDKAnnounces + ",actionPlan": true, older + ",actionPlan": false} {
		response, err := server.actionCatalog(announcing(announced),
			&resourcepb.AncillaryRequest{}, resourcev2.AccessRoute{Connection: "c"})
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(response.GetJson()), `"path"`) != sent {
			t.Errorf("announced %q: %s", announced, response.GetJson())
		}
	}
	if provider.declared[0].ParamsSchema.Properties["cpu"].Path == "" {
		t.Error("the provider's own declaration was changed")
	}
}
