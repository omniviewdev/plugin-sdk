package resourcev2_test

import (
	"context"
	"slices"
	"testing"

	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

// The exact JSON of a request, for each scope of target, and of the answers, for each state. A round trip cannot see
// an encoding that changed on both sides at once, so these pin the bytes.
func TestActionAccessWireGoldens(t *testing.T) {
	route := resourcev2.AccessRoute{Connection: "explicit"}
	reference := resourcev2.ResourceReference{Address: resourcev2.ResourceAddress{
		Provider: "test", Authority: "authority", Type: "opaque/type", ID: "id", Scope: []resourcev2.ScopeEntry{},
	}}
	typeTarget := &resourcev2.TypeActionTarget{
		Provider: "test", Authority: "authority", Type: "opaque/type", Scope: resourcev2.QueryScope{},
	}
	for name, tc := range map[string]struct {
		request resourcev2.ActionAccessRequest
		want    string
	}{
		"instance": {
			resourcev2.ActionAccessRequest{Route: route, Reference: reference, Actions: []string{"drop", "look"}},
			`{"reference":{"address":{"provider":"test","authority":"authority","type":"opaque/type","scope":[],"id":"id"}},` +
				`"actions":["drop","look"]}`,
		},
		"type": {
			resourcev2.ActionAccessRequest{Route: route, TypeTarget: typeTarget, Actions: []string{"list-all"}},
			`{"typeTarget":{"provider":"test","authority":"authority","type":"opaque/type","scope":[]},"actions":["list-all"]}`,
		},
		"connection": {
			resourcev2.ActionAccessRequest{Route: route, Actions: []string{"sync"}},
			`{"actions":["sync"]}`,
		},
	} {
		got, err := resourcev2.EncodeActionAccessRequest(tc.request)
		if err != nil || string(got) != tc.want {
			t.Errorf("%s: encoded %s, %v, want %s", name, got, err, tc.want)
		}
		if _, err = resourcev2.DecodeActionAccessRequest(route, []byte(tc.want)); err != nil {
			t.Errorf("%s: the golden does not decode: %v", name, err)
		}
	}

	request := resourcev2.ActionAccessRequest{Route: route, Actions: []string{"a", "b", "c"}}
	answers := []resourcev2.ActionAccess{
		{Action: "a", State: resourcev2.AccessAllowed},
		{Action: "b", State: resourcev2.AccessDenied, Reason: "No."},
		{Action: "c", State: resourcev2.AccessUnknown, Reason: "Cannot tell."},
	}
	want := `[{"action":"a","state":"allowed"},{"action":"b","state":"denied","reason":"No."},` +
		`{"action":"c","state":"unknown","reason":"Cannot tell."}]`
	got, err := resourcev2.EncodeActionAccessAnswers(request, answers)
	if err != nil || string(got) != want {
		t.Fatalf("answers encoded %s, %v, want %s", got, err, want)
	}
	back, decodeErr := resourcev2.DecodeActionAccessAnswers(request, []byte(want))
	if decodeErr != nil || !slices.Equal(back, answers) {
		t.Fatalf("the answers golden decodes to %+v, %v", back, decodeErr)
	}
}

// encoding/json matches a member name without regard to case and accepts null for a field: neither is read here, in
// either direction, so that a spelling the author did not mean cannot turn a denial into an allowance.
func TestActionAccessDecodersAreExactAndRefuseNull(t *testing.T) {
	route := resourcev2.AccessRoute{Connection: "explicit"}
	request := resourcev2.ActionAccessRequest{Route: route, Actions: []string{"drop"}}
	for name, raw := range map[string]string{
		"a case alias beside the member": `[{"action":"drop","state":"denied","reason":"No.","State":"allowed"}]`,
		"a case alias alone":             `[{"Action":"drop","state":"allowed"}]`,
		"a null reason":                  `[{"action":"drop","state":"allowed","reason":null}]`,
		"a null element":                 `[null]`,
	} {
		if got, err := resourcev2.DecodeActionAccessAnswers(request, []byte(raw)); err == nil {
			t.Errorf("answers with %s were read as %+v", name, got)
		}
	}
	for name, raw := range map[string]string{
		"a case alias of actions": `{"Actions":["drop"]}`,
		"a null target":           `{"actions":["drop"],"typeTarget":null}`,
		"a null action list":      `{"actions":null}`,
		"a null action":           `{"actions":[null]}`,
		"a case alias in a target": `{"actions":["drop"],` +
			`"typeTarget":{"Provider":"test","authority":"a","type":"t","scope":[]}}`,
		"a case alias of the target": `{"actions":["drop"],` +
			`"TypeTarget":{"provider":"test","authority":"a","type":"t","scope":[]}}`,
		"a null in a constraint": `{"actions":["drop"],"typeTarget":{"provider":"test","authority":"a","type":"t",` +
			`"scope":[{"dimension":"d","match":"any","values":null}]}}`,
	} {
		if got, err := resourcev2.DecodeActionAccessRequest(route, []byte(raw)); err == nil {
			t.Errorf("a request with %s was read as %+v", name, got)
		}
	}
}

func TestDropUnsolicitedActionAccessKeepsTheRest(t *testing.T) {
	request := resourcev2.ActionAccessRequest{Route: resourcev2.AccessRoute{Connection: "c"}, Actions: []string{"a"}}
	answers := []resourcev2.ActionAccess{
		{Action: "ghost", State: "not a state"},
		{Action: "a", State: resourcev2.AccessDenied, Reason: "No."},
	}
	kept := resourcev2.DropUnsolicitedActionAccess(request, answers)
	if len(kept) != 1 || kept[0].Action != "a" {
		t.Fatalf("kept %+v", kept)
	}
	if err := resourcev2.ValidateActionAccessAnswers(request, kept); err != nil {
		t.Fatal(err)
	}
	if len(answers) != 2 {
		t.Fatal("the caller's answers were changed")
	}
}

func dynamicAccessConfig(flag bool) resourcev2.Config[string] {
	cfg := previewConfig()
	cfg.DynamicActionAccess = flag
	cfg.ResolveRegistration = func(
		_ context.Context, _ resourcev2.AccessRoute, typ string,
	) (resourcev2.Registration[string], error) {
		return resourcev2.Registration[string]{
			Type: typ, Actions: []sdkaction.Descriptor{armedAction("drop", sdkaction.ScopeType)},
			Action: runsNothing, ActionAccess: answersAllowed,
		}, nil
	}
	return cfg
}

// A registration that ResolveRegistration builds is reachable only when the controller says, before any type is
// resolved, that it may hold the arm: otherwise the trait is never stated and the handler never asked.
func TestDynamicProviderAccessNeedsItsDeclaration(t *testing.T) {
	declared, err := resourcev2.NewController(dynamicAccessConfig(true))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = declared.Close() })
	features, err := declared.Features(t.Context())
	if err != nil || !features.Has(resourcev2.FeatureActionAccess) {
		t.Fatalf("a controller with DynamicActionAccess states %v, %v", features.Traits, err)
	}
	if _, err = declared.GetActions(t.Context(), resourcev2.AccessRoute{Connection: "c"}, "opaque/type"); err != nil {
		t.Fatalf("a declared dynamic registration: %v", err)
	}

	undeclared, err := resourcev2.NewController(dynamicAccessConfig(false))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = undeclared.Close() })
	if _, err = undeclared.GetActions(t.Context(), resourcev2.AccessRoute{Connection: "c"}, "opaque/type"); err == nil {
		t.Fatal("an arm on a dynamic registration without DynamicActionAccess was accepted")
	}

	noResolver := previewConfig()
	noResolver.DynamicActionAccess = true
	if _, err = resourcev2.NewController(noResolver); err == nil {
		t.Fatal("DynamicActionAccess without ResolveRegistration was accepted")
	}
}
