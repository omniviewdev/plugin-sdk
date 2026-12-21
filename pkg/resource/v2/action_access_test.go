package resourcev2_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

var _ resourcev2.ActionAccessor = (*resourcev2.Controller[struct{}])(nil)

func armedAction(id string, scope sdkaction.Scope) sdkaction.Descriptor {
	return sdkaction.Descriptor{
		ID: id, Scope: scope, Effect: sdkaction.EffectWrite,
		Availability: &sdkaction.Availability{
			Reason: "You cannot do that.", Provider: &sdkaction.ProviderAccess{Operations: []string{"widgets:Do"}},
		},
	}
}

func answersAllowed(_ context.Context, _ *string, r resourcev2.ActionAccessRequest) ([]resourcev2.ActionAccess, error) {
	answers := make([]resourcev2.ActionAccess, len(r.Actions))
	for i, id := range r.Actions {
		answers[i] = resourcev2.ActionAccess{Action: id, State: resourcev2.AccessAllowed}
	}
	return answers, nil
}

func TestRegistrationHoldsTheProviderArmAndItsHandlerTogether(t *testing.T) {
	armed := []sdkaction.Descriptor{armedAction("drop", sdkaction.ScopeType)}
	plain := []sdkaction.Descriptor{{ID: "drop", Scope: sdkaction.ScopeType, Effect: sdkaction.EffectWrite}}
	for _, tc := range []struct {
		name string
		cfg  func(*resourcev2.Config[string])
		ok   bool
	}{
		{"an arm with its handler", func(c *resourcev2.Config[string]) {
			c.Registrations = []resourcev2.Registration[string]{{
				Type: "opaque/type", Actions: armed, Action: runsNothing, ActionAccess: answersAllowed,
			}}
		}, true},
		{"an arm with no handler", func(c *resourcev2.Config[string]) {
			c.Registrations = []resourcev2.Registration[string]{{
				Type: "opaque/type", Actions: armed, Action: runsNothing,
			}}
		}, false},
		{"a handler with no arm", func(c *resourcev2.Config[string]) {
			c.Registrations = []resourcev2.Registration[string]{{
				Type: "opaque/type", Actions: plain, Action: runsNothing, ActionAccess: answersAllowed,
			}}
		}, false},
		{"a connection arm with its handler", func(c *resourcev2.Config[string]) {
			c.ConnectionActions = &resourcev2.ConnectionActionRegistration[string]{
				Actions: []sdkaction.Descriptor{armedAction("sync", sdkaction.ScopeConnection)},
				Action:  runsNothing, ActionAccess: answersAllowed,
			}
		}, true},
		{"a connection arm with no handler", func(c *resourcev2.Config[string]) {
			c.ConnectionActions = &resourcev2.ConnectionActionRegistration[string]{
				Actions: []sdkaction.Descriptor{armedAction("sync", sdkaction.ScopeConnection)}, Action: runsNothing,
			}
		}, false},
		{"a plugin action with an arm", func(c *resourcev2.Config[string]) {
			c.PluginActions = &resourcev2.PluginActionRegistration{
				Actions: []sdkaction.Descriptor{armedAction("status", sdkaction.ScopePlugin)},
				Action: func(context.Context, resourcev2.ActionRequest) (resourcev2.Value, error) {
					return resourcev2.Value{Kind: "null"}, nil
				},
			}
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := previewConfig()
			tc.cfg(&cfg)
			controller, err := resourcev2.NewController(cfg)
			if (err == nil) != tc.ok {
				t.Fatalf("NewController = %v, want ok = %v", err, tc.ok)
			}
			if controller != nil {
				_ = controller.Close()
			}
		})
	}
}

// A controller states actionAccess only when a registration serves the arm.
func TestControllerStatesActionAccessOnlyWithAHandler(t *testing.T) {
	with := previewConfig()
	with.Registrations = []resourcev2.Registration[string]{{
		Type: "opaque/type", Actions: []sdkaction.Descriptor{armedAction("drop", sdkaction.ScopeType)},
		Action: runsNothing, ActionAccess: answersAllowed,
	}}
	without := previewConfig()
	without.Registrations = []resourcev2.Registration[string]{{
		Type:    "opaque/type",
		Actions: []sdkaction.Descriptor{{ID: "drop", Scope: sdkaction.ScopeType, Effect: sdkaction.EffectWrite}},
		Action:  runsNothing,
	}}
	for name, tc := range map[string]struct {
		cfg  resourcev2.Config[string]
		want bool
	}{"with a handler": {with, true}, "without": {without, false}} {
		controller, err := resourcev2.NewController(tc.cfg)
		if err != nil {
			t.Fatal(err)
		}
		features, err := controller.Features(t.Context())
		if err != nil || features.Has(resourcev2.FeatureActionAccess) != tc.want {
			t.Errorf("%s: features = %v, %v", name, features.Traits, err)
		}
		_ = controller.Close()
	}
}

type accessingTraits struct{ declaredTraits }

func (accessingTraits) ActionAccess(
	context.Context, resourcev2.ActionAccessRequest,
) ([]resourcev2.ActionAccess, error) {
	return nil, nil
}

func TestDetectFeaturesWithdrawsActionAccessWithoutTheAccessor(t *testing.T) {
	listed := []resourcev2.Feature{resourcev2.FeatureActionCatalog, resourcev2.FeatureActionAccess}
	got, err := resourcev2.DetectFeatures(t.Context(), declaredTraits{traits: listed})
	if err != nil || !slices.Equal(got.Traits, []resourcev2.Feature{resourcev2.FeatureActionCatalog}) {
		t.Fatalf("a provider without ActionAccess states %v, %v", got.Traits, err)
	}
	got, err = resourcev2.DetectFeatures(t.Context(), accessingTraits{declaredTraits{traits: listed}})
	if err != nil || !slices.Equal(got.Traits, listed) {
		t.Fatalf("a provider with ActionAccess states %v, %v", got.Traits, err)
	}
	if err = resourcev2.ValidateFeatures(got); err != nil {
		t.Fatal(err)
	}
}

func TestActionAccessRequestAdmission(t *testing.T) {
	route := resourcev2.AccessRoute{Connection: "explicit"}
	reference := resourcev2.ResourceReference{Address: resourcev2.ResourceAddress{
		Provider: "test", Authority: "authority", Type: "opaque/type", ID: "id", Scope: []resourcev2.ScopeEntry{},
	}}
	typeTarget := &resourcev2.TypeActionTarget{
		Provider: "test", Authority: "authority", Type: "opaque/type", Scope: resourcev2.QueryScope{},
	}
	drop := []string{"drop"}
	asks := func(ref resourcev2.ResourceReference, target *resourcev2.TypeActionTarget) resourcev2.ActionAccessRequest {
		return resourcev2.ActionAccessRequest{Route: route, Reference: ref, TypeTarget: target, Actions: drop}
	}
	thirtyThree := make([]string, 33)
	for i := range thirtyThree {
		thirtyThree[i] = strings.Repeat("a", i+1)
	}
	for _, tc := range []struct {
		name string
		r    resourcev2.ActionAccessRequest
		ok   bool
	}{
		{"an instance target", asks(reference, nil), true},
		{"a type target", asks(resourcev2.ResourceReference{}, typeTarget), true},
		{"a connection target", resourcev2.ActionAccessRequest{Route: route, Actions: []string{"drop"}}, true},
		{"thirty-two actions", resourcev2.ActionAccessRequest{Route: route, Actions: thirtyThree[:32]}, true},
		{"thirty-three actions", resourcev2.ActionAccessRequest{Route: route, Actions: thirtyThree}, false},
		{"no actions", resourcev2.ActionAccessRequest{Route: route}, false},
		{"an empty action", resourcev2.ActionAccessRequest{Route: route, Actions: []string{""}}, false},
		{"an action twice", resourcev2.ActionAccessRequest{Route: route, Actions: []string{"a", "a"}}, false},
		{"no route", resourcev2.ActionAccessRequest{Reference: reference, Actions: []string{"drop"}}, false},
		{"two targets", asks(reference, typeTarget), false},
	} {
		if err := resourcev2.ValidateActionAccessRequest(tc.r); (err == nil) != tc.ok {
			t.Errorf("%s: %v, want ok = %v", tc.name, err, tc.ok)
		}
	}

	raw, err := resourcev2.EncodeActionAccessRequest(asks(reference, nil))
	if err != nil {
		t.Fatal(err)
	}
	back, err := resourcev2.DecodeActionAccessRequest(route, raw)
	if err != nil || back.Reference.Address.ID != "id" || !slices.Equal(back.Actions, []string{"drop"}) {
		t.Fatalf("round trip = %+v, %v", back, err)
	}
}

func TestActionAccessAnswerAdmission(t *testing.T) {
	request := resourcev2.ActionAccessRequest{Route: resourcev2.AccessRoute{Connection: "c"}, Actions: []string{"a", "b"}}
	answer := func(state resourcev2.AccessState, reason string) []resourcev2.ActionAccess {
		return []resourcev2.ActionAccess{{Action: "a", State: state, Reason: reason}}
	}
	for _, tc := range []struct {
		name    string
		answers []resourcev2.ActionAccess
		ok      bool
	}{
		{"allowed with no reason", answer(resourcev2.AccessAllowed, ""), true},
		{"unknown with a reason", answer(resourcev2.AccessUnknown, "Cannot tell."), true},
		{"denied with a reason", answer(resourcev2.AccessDenied, "No."), true},
		{"a reason of 200 bytes", answer(resourcev2.AccessDenied, strings.Repeat("r", 200)), true},
		{"denied with no reason", answer(resourcev2.AccessDenied, ""), false},
		{"a reason of 201 bytes", answer(resourcev2.AccessDenied, strings.Repeat("r", 201)), false},
		{"an unknown state", answer("maybe", ""), false},
		{"an action not asked about", []resourcev2.ActionAccess{{Action: "c", State: resourcev2.AccessAllowed}}, false},
		{"an action twice", append(answer(resourcev2.AccessAllowed, ""), answer(resourcev2.AccessAllowed, "")...), false},
	} {
		if err := resourcev2.ValidateActionAccessAnswers(request, tc.answers); (err == nil) != tc.ok {
			t.Errorf("%s: %v, want ok = %v", tc.name, err, tc.ok)
		}
		if tc.ok {
			raw, err := resourcev2.EncodeActionAccessAnswers(request, tc.answers)
			if err != nil {
				t.Fatalf("%s: %v", tc.name, err)
			}
			back, err := resourcev2.DecodeActionAccessAnswers(request, raw)
			if err != nil || !slices.Equal(back, tc.answers) {
				t.Errorf("%s: round trip = %+v, %v", tc.name, back, err)
			}
		}
	}
	for name, raw := range map[string]string{
		"null":           `null`,
		"an object":      `{}`,
		"a state number": `[{"action":"a","state":1}]`,
		"unknown member": `[{"action":"a","state":"allowed","extra":1}]`,
		"duplicate key":  `[{"action":"a","action":"b","state":"allowed"}]`,
		"trailing value": `[] []`,
	} {
		if _, err := resourcev2.DecodeActionAccessAnswers(request, []byte(raw)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	oversize := make([]byte, resourcev2.MaxActionAccessBytes+1)
	if _, err := resourcev2.DecodeActionAccessAnswers(request, oversize); resourcev2.ErrorCode(err) != "RESOURCE_LIMIT" {
		t.Errorf("an oversize document: %v", err)
	}
}
