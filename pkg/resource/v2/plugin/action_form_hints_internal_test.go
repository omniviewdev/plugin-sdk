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
	}{{thisSDKAnnounces, true}, {beforeConditionsWithoutStatusAnnounces + ",conditionsWithoutStatus", false}} {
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
