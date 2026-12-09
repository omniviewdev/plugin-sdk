package resourcev2

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func instanceActionRequest(operationID string) ActionRequest {
	return ActionRequest{
		Route: AccessRoute{Connection: "connection"},
		Reference: ResourceReference{
			Address: ResourceAddress{
				Provider: "provider", Authority: "authority", Type: "type", ID: "object", Scope: []ScopeEntry{},
			},
		},
		Action:      "run",
		Input:       Value{Kind: "null"},
		OperationID: operationID,
	}
}

// An operation ID is the host's task ID: 1 to 64 of [A-Za-z0-9._-]. Nothing else may
// name a run, whatever the host sends.
func TestValidateOperationID(t *testing.T) {
	for _, tc := range []struct {
		name  string
		id    string
		valid bool
	}{
		{"one character", "a", true},
		{"the longest", strings.Repeat("a", MaxOperationIDBytes), true},
		{"every part of the alphabet", "AZaz09._-", true},
		{"a task ID of the host", "0123456789abcdef0123456789abcdef", true},
		{"empty", "", false},
		{"one byte too long", strings.Repeat("a", MaxOperationIDBytes+1), false},
		{"a space", "a b", false},
		{"a slash", "a/b", false},
		{"a colon", "a:b", false},
		{"a non-ASCII letter", "ñ", false},
		{"a newline", "a\nb", false},
		{"a NUL", "a\x00", false},
		{"a metadata separator", "a,b", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateOperationID(tc.id)
			if tc.valid != (err == nil) {
				t.Fatalf("ValidateOperationID(%q) = %v, valid = %v", tc.id, err, tc.valid)
			}
			if err != nil && ErrorCode(err) != "INVALID_REQUEST" {
				t.Fatalf("class %s, want INVALID_REQUEST", ErrorCode(err))
			}
		})
	}
}

// An action request carries an operation ID or none: a request without one is every
// request of a host that does not track it, and is valid.
func TestActionRequestOperationID(t *testing.T) {
	if err := ValidateActionRequest(instanceActionRequest("")); err != nil {
		t.Fatalf("a request without an operation ID: %v", err)
	}
	if err := ValidateActionRequest(instanceActionRequest("task-1")); err != nil {
		t.Fatalf("a request with an operation ID: %v", err)
	}
	for _, id := range []string{"has space", strings.Repeat("a", MaxOperationIDBytes+1)} {
		if err := ValidateActionRequest(instanceActionRequest(id)); ErrorCode(err) != "INVALID_REQUEST" {
			t.Fatalf("a request with the operation ID %q: %v", id, err)
		}
	}
	typeTarget := typeActionRequest()
	typeTarget.OperationID = "task-2"
	if err := ValidateActionRequest(typeTarget); err != nil {
		t.Fatalf("a type-scoped request with an operation ID: %v", err)
	}
}

// The operation ID crosses both codecs: the JSON the host keeps and the protobuf of
// the wire. It is omitted when empty, so a request without one marshals as it did
// before.
func TestActionRequestOperationIDCrossesTheCodecs(t *testing.T) {
	for _, request := range []ActionRequest{instanceActionRequest("task-1"), typeActionRequest()} {
		request.OperationID = "task-1"
		encoded, err := json.Marshal(request)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(encoded), `"operationId":"task-1"`) {
			t.Fatalf("the operation ID is not in the JSON: %s", encoded)
		}
		var decoded ActionRequest
		if err = json.Unmarshal(encoded, &decoded); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(request, decoded) {
			t.Fatalf("JSON round trip changed the request: %#v", decoded)
		}
		wire, err := ToProtoActionRequest(request)
		if err != nil {
			t.Fatal(err)
		}
		if wire.OperationId != "task-1" {
			t.Fatalf("the operation ID is not on the wire: %q", wire.OperationId)
		}
		decoded, err = FromProtoActionRequest(wire)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(request, decoded) {
			t.Fatalf("protobuf round trip changed the request: %#v", decoded)
		}

		request.OperationID = ""
		encoded, err = json.Marshal(request)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(encoded), "operationId") {
			t.Fatalf("an empty operation ID is in the JSON: %s", encoded)
		}
		if wire, err = ToProtoActionRequest(request); err != nil || wire.OperationId != "" {
			t.Fatalf("an empty operation ID is on the wire: %q, %v", wire.OperationId, err)
		}
	}
}

// The decoders refuse what the request would: a malformed operation ID, and a JSON null
// in place of an omitted member.
func TestActionRequestOperationIDDecodersAreStrict(t *testing.T) {
	encoded, err := json.Marshal(instanceActionRequest(""))
	if err != nil {
		t.Fatal(err)
	}
	withMember := func(member string) []byte {
		return []byte(strings.TrimSuffix(string(encoded), "}") + "," + member + "}")
	}
	for _, tc := range []struct {
		name   string
		member string
		valid  bool
	}{
		{"a valid ID", `"operationId":"task-1"`, true},
		{"a malformed ID", `"operationId":"has space"`, false},
		{"an ID that is too long", `"operationId":"` + strings.Repeat("a", MaxOperationIDBytes+1) + `"`, false},
		{"null in place of the member", `"operationId":null`, false},
		{"a number", `"operationId":7`, false},
		{"the member twice", `"operationId":"a","operationId":"b"`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var decoded ActionRequest
			err := json.Unmarshal(withMember(tc.member), &decoded)
			if tc.valid != (err == nil) {
				t.Fatalf("decoded %s: %v, valid = %v", tc.member, err, tc.valid)
			}
		})
	}
	wire, err := ToProtoActionRequest(instanceActionRequest("task-1"))
	if err != nil {
		t.Fatal(err)
	}
	wire.OperationId = "has space"
	if _, err = FromProtoActionRequest(wire); ErrorCode(err) != "INVALID_REQUEST" {
		t.Fatalf("a malformed operation ID from the wire: %v", err)
	}
}

// actionCancellation is a trait a host reads; it is not the baseline of any host that
// predates it, which is why a plugin states it only to a host that announced it.
func TestValidateFeaturesKnowsActionCancellation(t *testing.T) {
	if err := ValidateFeatures(FeatureSet{Traits: []Feature{FeatureActionCancellation, FeatureStreamingActions}}); err != nil {
		t.Fatalf("a plugin that states actionCancellation: %v", err)
	}
	if FeatureActionCancellation != "actionCancellation" {
		t.Fatalf("the trait is named %q on the wire", FeatureActionCancellation)
	}
	if err := ValidateFeatures(FeatureSet{Traits: []Feature{FeatureActionCancellation, FeatureActionCancellation}}); err == nil {
		t.Fatal("a duplicate trait was accepted")
	}
}
