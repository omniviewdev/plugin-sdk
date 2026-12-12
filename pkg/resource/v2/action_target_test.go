package resourcev2

import (
	"encoding/json"
	"reflect"
	"testing"

	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
)

func typeActionRequest() ActionRequest {
	return ActionRequest{
		Route:      AccessRoute{Connection: "connection"},
		TypeTarget: &TypeActionTarget{Provider: "provider", Authority: "authority", Type: "type", Scope: QueryScope{}},
		Action:     "run", Input: Value{Kind: "null"},
	}
}

func connectionActionRequest() ActionRequest {
	return ActionRequest{Route: AccessRoute{Connection: "connection"}, Action: "run", Input: Value{Kind: "null"}}
}

func pluginActionRequest() ActionRequest {
	return ActionRequest{Action: "run", Input: Value{Kind: "null"}}
}

// actionFormsByScope is one valid request of each of the four scopes.
func actionFormsByScope() map[sdkaction.Scope]ActionRequest {
	return map[sdkaction.Scope]ActionRequest{
		sdkaction.ScopeInstance:   instanceActionRequest(""),
		sdkaction.ScopeType:       typeActionRequest(),
		sdkaction.ScopeConnection: connectionActionRequest(),
		sdkaction.ScopePlugin:     pluginActionRequest(),
	}
}

func TestActionRequestScopeFollowsTheTarget(t *testing.T) {
	for want, request := range actionFormsByScope() {
		if got := request.Scope(); got != want {
			t.Fatalf("scope = %q, want %q", got, want)
		}
		if err := ValidateActionRequest(request); err != nil {
			t.Fatalf("%s request refused: %v", want, err)
		}
	}
}

func TestActionTargetsAreAtMostOneAndTheRouteFitsTheScope(t *testing.T) {
	both := typeActionRequest()
	both.Reference = instanceActionRequest("").Reference
	instanceWithoutRoute := instanceActionRequest("")
	instanceWithoutRoute.Route = AccessRoute{}
	typeWithoutRoute := typeActionRequest()
	typeWithoutRoute.Route = AccessRoute{}
	halfReference := pluginActionRequest()
	halfReference.Reference.Address.Provider = "provider"
	incarnation := "incarnation"
	incarnationOnly := pluginActionRequest()
	incarnationOnly.Reference.Incarnation = &incarnation
	for name, request := range map[string]ActionRequest{
		"two targets":                both,
		"instance without a route":   instanceWithoutRoute,
		"type without a route":       typeWithoutRoute,
		"incomplete reference":       halfReference,
		"an incarnation and no name": incarnationOnly,
	} {
		if err := ValidateActionRequest(request); err == nil {
			t.Fatalf("%s accepted", name)
		}
	}
}

func TestActionRequestJSONOfEveryScope(t *testing.T) {
	for scope, request := range actionFormsByScope() {
		encoded, err := json.Marshal(request)
		if err != nil {
			t.Fatalf("%s: %v", scope, err)
		}
		var members map[string]json.RawMessage
		if err = json.Unmarshal(encoded, &members); err != nil {
			t.Fatal(err)
		}
		// The JSON carries the target of the scope and nothing else.
		for member, want := range map[string]bool{
			"route":      scope != sdkaction.ScopePlugin,
			"reference":  scope == sdkaction.ScopeInstance,
			"typeTarget": scope == sdkaction.ScopeType,
		} {
			if _, present := members[member]; present != want {
				t.Fatalf("%s request: member %q present = %v, want %v: %s", scope, member, present, want, encoded)
			}
		}
		var decoded ActionRequest
		if err = json.Unmarshal(encoded, &decoded); err != nil {
			t.Fatalf("%s: %v", scope, err)
		}
		if !reflect.DeepEqual(request, decoded) {
			t.Fatalf("%s request changed: %#v", scope, decoded)
		}
	}
	// A route a plugin action does not have is refused, not read as an empty one.
	for _, input := range []string{
		`{"route":{"connection":""},"action":"run","input":{"kind":"null"}}`,
		`{"reference":{"address":{"provider":"p","authority":"a","type":"t","id":"i","scope":[]}},"action":"run","input":{"kind":"null"}}`,
	} {
		var request ActionRequest
		if err := json.Unmarshal([]byte(input), &request); err == nil {
			t.Fatalf("accepted %s", input)
		}
	}
}

func TestActionRequestProtoOfEveryScope(t *testing.T) {
	for scope, request := range actionFormsByScope() {
		wire, err := ToProtoActionRequest(request)
		if err != nil {
			t.Fatalf("%s: %v", scope, err)
		}
		// The message carries the target of the scope and nothing else.
		if (wire.Route != nil) != (scope != sdkaction.ScopePlugin) ||
			(wire.Reference != nil) != (scope == sdkaction.ScopeInstance) ||
			(wire.TypeTarget != nil) != (scope == sdkaction.ScopeType) {
			t.Fatalf("%s request encoded route=%v reference=%v typeTarget=%v",
				scope, wire.Route != nil, wire.Reference != nil, wire.TypeTarget != nil)
		}
		decoded, err := FromProtoActionRequest(wire)
		if err != nil {
			t.Fatalf("%s: %v", scope, err)
		}
		if !reflect.DeepEqual(request, decoded) || decoded.Scope() != scope {
			t.Fatalf("%s request changed: %#v", scope, decoded)
		}
	}
}

// A message that carries what its scope does not, or a target or route it leaves
// empty, is not what the encoder writes and is refused rather than read as another scope.
func TestActionRequestProtoRefusesWhatTheEncoderDoesNotWrite(t *testing.T) {
	wireOf := func(request ActionRequest) *resourcepb.ActionInput {
		wire, err := ToProtoActionRequest(request)
		if err != nil {
			t.Fatal(err)
		}
		return wire
	}
	instance := instanceActionRequest("")
	for name, wire := range map[string]*resourcepb.ActionInput{
		"two targets": func() *resourcepb.ActionInput {
			w := wireOf(typeActionRequest())
			w.Reference = wireOf(instance).Reference
			return w
		}(),
		"an empty reference": func() *resourcepb.ActionInput {
			w := wireOf(connectionActionRequest())
			w.Reference = &resourcepb.ResourceReference{Address: &resourcepb.ResourceAddress{}}
			return w
		}(),
		"an empty route": func() *resourcepb.ActionInput {
			w := wireOf(pluginActionRequest())
			w.Route = &resourcepb.AccessRoute{}
			return w
		}(),
		"an instance without a route": func() *resourcepb.ActionInput {
			w := wireOf(instance)
			w.Route = nil
			return w
		}(),
		"a type without a route": func() *resourcepb.ActionInput {
			w := wireOf(typeActionRequest())
			w.Route = nil
			return w
		}(),
	} {
		if _, err := FromProtoActionRequest(wire); err == nil {
			t.Fatalf("accepted %s", name)
		}
	}
}

func TestTypeActionTargetRoundTrip(t *testing.T) {
	request := typeActionRequest()
	encoded, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	var decoded ActionRequest
	if err = json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(request, decoded) {
		t.Fatalf("JSON target changed: %#v", decoded)
	}
	wire, err := ToProtoActionRequest(request)
	if err != nil {
		t.Fatal(err)
	}
	if wire.Reference != nil || wire.TypeTarget == nil {
		t.Fatal("type target encoded as instance")
	}
	decoded, err = FromProtoActionRequest(wire)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(request, decoded) {
		t.Fatalf("protobuf target changed: %#v", decoded)
	}
	wire.Reference = &resourcepb.ResourceReference{}
	if _, err = FromProtoActionRequest(wire); err == nil {
		t.Fatal("accepted two wire targets")
	}
}

func TestTypeActionTargetStrictJSON(t *testing.T) {
	for _, input := range []string{
		`{"route":{"connection":"connection"},"typeTarget":{"provider":"provider","authority":"authority","type":"type","scope":[],"id":"fake"},"action":"run","input":{"kind":"null"}}`,
		`{"route":{"connection":"connection"},"typeTarget":{"provider":"provider","provider":"other","authority":"authority","type":"type","scope":[]},"action":"run","input":{"kind":"null"}}`,
	} {
		var request ActionRequest
		if err := json.Unmarshal([]byte(input), &request); err == nil {
			t.Fatal("accepted invalid type target")
		}
	}
}
