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

type hintedActionProvider struct{ ancillaryFixtureProvider }

func (*hintedActionProvider) GetActions(
	context.Context,
	resourcev2.AccessRoute,
	string,
) ([]sdkaction.Descriptor, error) {
	return []sdkaction.Descriptor{{
		ID: "scale", Label: "Scale", Scope: sdkaction.ScopeInstance, Effect: sdkaction.EffectWrite, FormState: "read-scale",
		ParamsSchema: &sdkaction.Schema{Properties: map[string]sdkaction.SchemaProperty{
			"force": {Type: sdkaction.SchemaBoolean, Title: "Force", Default: json.RawMessage(`true`)},
		}},
	}}, nil
}

// A host that does not read the form hints refuses a list that carries one, so it is sent none.
func TestFormHintsReachOnlyHostsThatAnnouncedThem(t *testing.T) {
	server := &ancillaryServer{owner: &server{impl: &hintedActionProvider{}}}
	for _, test := range []struct {
		announced string
		sent      bool
	}{{withDuties, true}, {beforeConditionsWithoutStatusAnnounces + ",conditionsWithoutStatus", false}} {
		response, err := server.actionCatalog(announcing(test.announced),
			&resourcepb.AncillaryRequest{Type: "opaque/type"}, resourcev2.AccessRoute{Connection: "c"})
		if err != nil {
			t.Fatal(err)
		}
		for _, member := range []string{`"formState"`, `"title"`, `"default"`} {
			if strings.Contains(string(response.GetJson()), member) != test.sent {
				t.Errorf("announced %q: %s on the wire: %s", test.announced, member, response.GetJson())
			}
		}
	}
}

// An action's events carry presentations too, and so pinned descriptors: they leave the plugin without the hints, and
// without saying whom an action is for.
func TestNoActionEventCarriesWhatAnOlderHostRefuses(t *testing.T) {
	again := scriptedRequest("stream", "")
	again.ExpectedDescriptor = &sdkaction.Descriptor{
		ID: "stream", Label: "Stream", Scope: sdkaction.ScopeInstance, Effect: sdkaction.EffectRead, FormState: "read-scale",
		Presentation: &sdkaction.Presentation{AgentOnly: true},
		ParamsSchema: &sdkaction.Schema{Properties: map[string]sdkaction.SchemaProperty{
			"force": {Type: sdkaction.SchemaBoolean, Title: "Force it", Default: json.RawMessage(`true`)},
		}},
	}
	progress := progressEvent("working")
	progress.Activity = &resourcev2.ActivityPresentation{Title: "Scale", Actions: []resourcev2.ActivityAction{{
		ID: "again", Kind: "resource-action", Label: "Again",
		Intent: &resourcev2.ResourceActionIntent{PluginID: "p", Request: again},
	}}}
	c := scriptedPair(t, &scriptedActions{
		descriptors: []sdkaction.Descriptor{scriptedStreaming()},
		stream: func(ctx context.Context, _ resourcev2.ActionRequest, out chan<- receiptTestEvent) error {
			return emitAll(ctx, out, readyEvent(), progress, completeEvent("done"))
		},
	})
	events, err := rawActionStream(t, c, scriptedRequest("stream", ""))
	if err != nil {
		t.Fatal(err)
	}
	var joined strings.Builder
	for _, event := range events {
		joined.Write(event.GetActivityJson())
	}
	sent := joined.String()
	if !strings.Contains(sent, `"expectedDescriptor"`) {
		t.Fatalf("no pin was sent: %s", sent)
	}
	for _, hint := range []string{`"formState"`, "Force it", `"default"`, `"agentOnly"`} {
		if strings.Contains(sent, hint) {
			t.Errorf("an event carries %s: %s", hint, sent)
		}
	}
}
