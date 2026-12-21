package resourcev2

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
)

// valueJSON is the tagged JSON of a value.
func valueJSON(t *testing.T, v Value) string {
	t.Helper()
	encoded, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

// A patch in JSON is read in two passes: the raw reader that counts and bounds what it reads, and the typed decode
// that builds the list. These tests hold what the first one refuses, and that the typed decode is never reached for it.

// jsonPatchRequest is the JSON of an update that carries the one change given, as the text of a change.
func jsonPatchRequest(t *testing.T, changes ...string) string {
	t.Helper()
	request := dryRunWireRequest()
	request.Input = Value{}
	request.Patch = []FieldChange{{Path: FieldPath{"placeholder"}, Remove: true}}
	encoded, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	const placeholder = `[{"path":["placeholder"],"remove":true}]`
	if !strings.Contains(string(encoded), placeholder) {
		t.Fatalf("the fixture is %s", encoded)
	}
	return strings.Replace(string(encoded), placeholder, "["+strings.Join(changes, ",")+"]", 1)
}

func decodeJSONPatch(t *testing.T, changes ...string) error {
	t.Helper()
	return json.Unmarshal([]byte(jsonPatchRequest(t, changes...)), new(MutationRequest))
}

// The members of a change are read by their exact names, once, and none is null: Go's decoder matches names without
// regard to case and reads a null as no value, which would drop the check an `expected` stands for.
func TestAChangeInJSONHasExactMembersEachOnceAndNoNull(t *testing.T) {
	value := valueJSON(t, Value{Kind: "int64", Int: "3"})
	valid := `{"path":["spec","replicas"],"value":` + value + `,"expected":` + value + `}`
	if err := decodeJSONPatch(t, valid); err != nil {
		t.Fatalf("a valid change: %v", err)
	}
	for name, change := range map[string]string{
		"a capitalised expected, then a null": `{"path":["a"],"remove":true,"expected":` + value + `,"Expected":null}`,
		"a capitalised member alone":          `{"path":["a"],"Remove":true}`,
		"a capitalised path":                  `{"Path":["a"],"remove":true}`,
		"an upper case member":                `{"path":["a"],"REMOVE":true}`,
		"a null expected":                     `{"path":["a"],"value":` + value + `,"expected":null}`,
		"a null value":                        `{"path":["a"],"value":null}`,
		"a null path":                         `{"path":null,"remove":true}`,
		"a null remove":                       `{"path":["a"],"remove":null}`,
		"a repeated member":                   `{"path":["a"],"remove":true,"remove":false}`,
		"a member repeated in another case":   `{"path":["a"],"remove":true,"Remove":true}`,
		"an unknown member":                   `{"path":["a"],"remove":true,"force":true}`,
		"a change that is not an object":      `"path"`,
		"a null change":                       `null`,
		"a path that is not a list":           `{"path":"a","remove":true}`,
		"a segment that is not a string":      `{"path":[1],"remove":true}`,
		"a remove that is not a bool":         `{"path":["a"],"remove":"yes"}`,
		"a value that is not an object":       `{"path":["a"],"value":3}`,
		"an expected that is not an object":   `{"path":["a"],"remove":true,"expected":"3"}`,
	} {
		if err := decodeJSONPatch(t, change); err == nil {
			t.Errorf("%s was accepted", name)
		}
		var standalone FieldChange
		if err := json.Unmarshal([]byte(change), &standalone); err == nil {
			t.Errorf("%s was accepted on its own", name)
		}
	}
}

// A patch that is present is never dropped: a request with an empty patch and a valid input is not a request to
// write the input, in JSON as it is not on the wire.
func TestAnEmptyPatchIsRefusedOnBothJSONPaths(t *testing.T) {
	request := dryRunWireRequest()
	request.Patch = []FieldChange{}
	if encoded, err := json.Marshal(request); err == nil {
		t.Fatalf("an invalid request was marshalled to %s", encoded)
	}
	whole, err := json.Marshal(dryRunWireRequest())
	if err != nil {
		t.Fatal(err)
	}
	withEmpty := strings.Replace(string(whole), `"operation":"update"`, `"operation":"update","patch":[]`, 1)
	if withEmpty == string(whole) {
		t.Fatalf("the fixture is %s", whole)
	}
	if err = json.Unmarshal([]byte(withEmpty), new(MutationRequest)); err == nil {
		t.Fatal("an empty patch beside an input was accepted")
	}
	// The same request on the wire has no patch to carry: it is a whole-object update, and so it is not
	// representable. Encoding it is refused, not read as one.
	if _, err = ToProtoMutationRequest(request); err == nil {
		t.Fatal("an empty patch beside an input was encoded")
	}
}

// One sentence says what the exclusivity of an input and a patch is, whichever path found the request wanting.
func TestInputAndPatchExclusivitySaysTheSameOnEveryPath(t *testing.T) {
	neither := dryRunWireRequest()
	neither.Input = Value{}
	both := patchWireRequest()
	both.Input = Value{Kind: "map", Map: map[string]Value{}}

	messageOf := func(err error) string {
		var typed *ResourceOperationError
		if !errors.As(err, &typed) {
			t.Fatalf("not a classified error: %v", err)
		}
		return typed.Message
	}
	var sentences []string
	record := func(name string, err error) {
		if err == nil {
			t.Fatalf("%s was accepted", name)
		}
		sentences = append(sentences, messageOf(err))
	}
	record("neither, domain", ValidateMutationRequest(neither))
	record("both, domain", ValidateMutationRequest(both))

	jsonNeither, err := json.Marshal(neither)
	if err != nil || strings.Contains(string(jsonNeither), `"input"`) || strings.Contains(string(jsonNeither), `"patch"`) {
		t.Fatalf("the JSON of a request with neither: %s, %v", jsonNeither, err)
	}
	record("neither, JSON", json.Unmarshal(jsonNeither, new(MutationRequest)))
	// The JSON of a request with both, as a peer that skipped Marshal would write it.
	input, err := json.Marshal(Value{Kind: "map", Map: map[string]Value{}})
	if err != nil {
		t.Fatal(err)
	}
	withPatch := jsonPatchRequest(t, `{"path":["a"],"remove":true}`)
	record("both, JSON", json.Unmarshal([]byte(strings.Replace(withPatch, `"operation":"update"`,
		`"operation":"update","input":`+string(input), 1)), new(MutationRequest)))

	p, err := ToProtoMutationRequest(patchWireRequest())
	if err != nil {
		t.Fatal(err)
	}
	p.Input = &resourcepb.Value{Selection: &resourcepb.Value_NullValue{NullValue: &resourcepb.NullValue{}}}
	_, err = FromProtoMutationRequest(p)
	record("both, proto", err)
	p, err = ToProtoMutationRequest(dryRunWireRequest())
	if err != nil {
		t.Fatal(err)
	}
	p.Input = nil
	_, err = FromProtoMutationRequest(p)
	record("neither, proto", err)

	for i, sentence := range sentences {
		if sentence != sentences[0] {
			t.Errorf("sentence %d is %q, sentence 0 is %q", i, sentence, sentences[0])
		}
	}
}

// The raw reader holds the bounds of a patch before the typed decode builds a list, a path or a value. A refusal
// of the raw reader says so in its sentence; the typed decode and ValidateMutationRequest say it another way, so
// the sentence is the proof that the typed decode was never reached.
func TestAPatchInJSONIsBoundedBeforeTheTypedDecode(t *testing.T) {
	segments := func(n int) string { return `["` + strings.Repeat(`k","`, n-1) + `k"]` }
	crowd := strings.Repeat(`{"path":["a"],"remove":true},`, MaxPatchChanges) + `{"path":["a"],"remove":true}`
	hugeValue := valueJSON(t, Value{Kind: "string", String: strings.Repeat("v", 4*MaxPatchBytes+1)})
	for name, change := range map[string]string{
		"a path of 200,000 segments":   `{"path":` + segments(200_000) + `,"remove":true}`,
		"a path of 17 segments":        `{"path":` + segments(MaxFieldPathSegments+1) + `,"remove":true}`,
		"a segment of 257 bytes":       `{"path":["` + strings.Repeat("k", MaxFieldPathSegmentBytes+1) + `"],"remove":true}`,
		"257 changes":                  crowd,
		"a value of 4 MiB and more":    `{"path":["a"],"value":` + hugeValue + `}`,
		"an expected of 4 MiB or more": `{"path":["a"],"remove":true,"expected":` + hugeValue + `}`,
	} {
		err := decodeJSONPatch(t, change)
		var typed *ResourceOperationError
		if !errors.As(err, &typed) || typed.Code != "RESOURCE_LIMIT" || !strings.Contains(typed.Message, "JSON patch") {
			t.Errorf("%s: %v, want the raw reader's RESOURCE_LIMIT", name, err)
		}
	}
	// What the raw reader admits, the typed decode and the validator still hold to their exact bounds.
	if err := decodeJSONPatch(t, `{"path":`+segments(MaxFieldPathSegments)+`,"remove":true}`); err != nil {
		t.Errorf("a path of 16 segments: %v", err)
	}
}

// FuzzPatchJSON holds that no document makes the reader or the decoder panic, that what is accepted is a request
// ValidateMutationRequest accepts, and that it marshals back to a request that decodes to the same patch.
func FuzzPatchJSON(f *testing.F) {
	f.Add(`{"route":{"connection":"c"},"reference":{"address":{"provider":"p","authority":"a","type":"t","id":"i"}},` +
		`"operation":"update","patch":[{"path":["a","b"],"value":{"kind":"bool","bool":true},"expected":{"kind":"null"}}]}`)
	f.Add(`{"patch":[{"path":["a"],"remove":true,"Remove":true}]}`)
	f.Add(`{"patch":[null]}`)
	f.Add(`{"patch":[{"path":[` + strings.Repeat(`"k",`, 40) + `"k"],"remove":true}]}`)
	f.Fuzz(func(t *testing.T, document string) {
		var request MutationRequest
		if err := json.Unmarshal([]byte(document), &request); err != nil {
			return
		}
		if err := ValidateMutationRequest(request); err != nil {
			t.Fatalf("accepted a request that does not validate: %v", err)
		}
		encoded, err := json.Marshal(request)
		if err != nil {
			t.Fatalf("an accepted request does not marshal: %v", err)
		}
		var again MutationRequest
		if err = json.Unmarshal(encoded, &again); err != nil {
			t.Fatalf("an accepted request does not decode again: %v", err)
		}
		if len(again.Patch) != len(request.Patch) {
			t.Fatalf("a patch of %d changes came back as %d", len(request.Patch), len(again.Patch))
		}
	})
}
