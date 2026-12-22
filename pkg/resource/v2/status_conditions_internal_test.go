package resourcev2

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
)

// conditionedPresentation is a full declaration that also takes its status word from two conditions, one of them with
// no word for the false outcome.
func conditionedPresentation() *TypePresentation {
	p := fullPresentation()
	p.StatusConditions = []StatusCondition{
		{Type: "Degraded", True: "Broken"},
		{Type: "Ready", True: "Ready", False: "Waiting"},
	}
	return p
}

func conditions(n int) []StatusCondition {
	out := make([]StatusCondition, n)
	for i := range out {
		out[i] = StatusCondition{Type: "t" + strings.Repeat("x", i), True: "Ready"}
	}
	return out
}

func TestStatusConditionsValidate(t *testing.T) {
	long := strings.Repeat("w", MaxStatusWordBytes)
	for name, list := range map[string][]StatusCondition{
		"four entries":        conditions(4),
		"strings at the cap":  {{Type: long, True: long, False: long}},
		"no word when true":   {{Type: "Ready", False: "Waiting"}},
		"no word when false":  {{Type: "Ready", True: "Ready"}},
		"a word with no role": {{Type: "Ready", True: "Unlisted"}},
		"none":                {},
	} {
		p := conditionedPresentation()
		p.StatusConditions = list
		if err := p.Validate(); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	over := long + "w"
	for name, tc := range map[string]struct {
		list []StatusCondition
		code string
	}{
		"five entries":           {conditions(5), "RESOURCE_LIMIT"},
		"a long type":            {[]StatusCondition{{Type: over, True: "a"}}, "RESOURCE_LIMIT"},
		"a long true word":       {[]StatusCondition{{Type: "a", True: over}}, "RESOURCE_LIMIT"},
		"a long false word":      {[]StatusCondition{{Type: "a", False: over}}, "RESOURCE_LIMIT"},
		"an empty type":          {[]StatusCondition{{True: "a"}}, "INVALID_REQUEST"},
		"two empty words":        {[]StatusCondition{{Type: "a"}}, "INVALID_REQUEST"},
		"a type twice":           {[]StatusCondition{{Type: "a", True: "b"}, {Type: "a", False: "c"}}, "INVALID_REQUEST"},
		"a control in the type":  {[]StatusCondition{{Type: "a\x1b[2J", True: "b"}}, "INVALID_REQUEST"},
		"a newline in true":      {[]StatusCondition{{Type: "a", True: "b\nc"}}, "INVALID_REQUEST"},
		"a C1 control in false":  {[]StatusCondition{{Type: "a", False: "b\u009b"}}, "INVALID_REQUEST"},
		"an override in true":    {[]StatusCondition{{Type: "a", True: "b\u202ec"}}, "INVALID_REQUEST"},
		"a zero width in false":  {[]StatusCondition{{Type: "a", False: "b\u200b"}}, "INVALID_REQUEST"},
		"a line separator":       {[]StatusCondition{{Type: "a", True: "b\u2028"}}, "INVALID_REQUEST"},
		"a word that is not UTF": {[]StatusCondition{{Type: "a", True: "\xff"}}, "INVALID_REQUEST"},
	} {
		p := conditionedPresentation()
		p.StatusConditions = tc.list
		err := p.Validate()
		if got := ErrorCode(err); got != tc.code {
			t.Errorf("%s: code %q (%v), want %s", name, got, err, tc.code)
			continue
		}
		// An error names no value of the plugin's.
		for _, entry := range tc.list {
			for _, value := range []string{entry.Type, entry.True, entry.False} {
				if len(value) > 3 && strings.Contains(err.Error(), value) {
					t.Errorf("%s: the error holds a declared value", name)
				}
			}
		}
		if ErrorCode(ValidateAuthoredCatalog(presentationCatalog(p))) != tc.code {
			t.Errorf("%s: an author was not refused", name)
		}
	}
}

// The words are read from conditions, so a declaration that does not say where the conditions are is a mistake of its
// author.
func TestStatusConditionsNeedTheConditionsField(t *testing.T) {
	p := conditionedPresentation()
	p.ConditionsField = nil
	if got := ErrorCode(p.Validate()); got != "INVALID_REQUEST" {
		t.Errorf("status conditions with no conditions field: code %q, want INVALID_REQUEST", got)
	}
}

func TestStatusConditionsRoundTripThroughTheWireAndJSON(t *testing.T) {
	wire, err := ToProtoCatalog(presentationCatalog(conditionedPresentation()))
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := proto.Marshal(wire)
	if err != nil {
		t.Fatal(err)
	}
	var decoded resourcepb.Catalog
	if err = proto.Unmarshal(encoded, &decoded); err != nil {
		t.Fatal(err)
	}
	got, err := FromProtoCatalog(&decoded)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got.Types[0].Presentation, conditionedPresentation()) {
		t.Errorf("over the wire: %#v", got.Types[0].Presentation)
	}
	document, err := json.Marshal(presentationCatalog(conditionedPresentation()))
	if err != nil {
		t.Fatal(err)
	}
	var read Catalog
	if err = json.Unmarshal(document, &read); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(read.Types[0].Presentation, conditionedPresentation()) {
		t.Errorf("through JSON: %#v", read.Types[0].Presentation)
	}
	const member = `"statusConditions":[{"type":"Degraded","true":"Broken"},` +
		`{"type":"Ready","true":"Ready","false":"Waiting"}]`
	if !strings.Contains(string(document), member) {
		t.Errorf("the JSON members changed: %s", document)
	}
}

// A host that reads a block which breaks a rule of the member drops the block and keeps the catalog, so no such word
// reaches a person.
func TestAHostDropsAPresentationWithBadStatusConditions(t *testing.T) {
	for name, mutate := range map[string]func(p *resourcepb.TypePresentation){
		"five entries": func(p *resourcepb.TypePresentation) {
			for len(p.GetStatusConditions()) <= MaxPresentationStatusConditions {
				p.StatusConditions = append(p.StatusConditions, &resourcepb.StatusCondition{
					Type: "more" + strings.Repeat("x", len(p.GetStatusConditions())), TrueWord: "Ready",
				})
			}
		},
		"an override in a word": func(p *resourcepb.TypePresentation) {
			p.StatusConditions[0].TrueWord = "a\u202eb"
		},
		"a long word": func(p *resourcepb.TypePresentation) {
			p.StatusConditions[0].FalseWord = strings.Repeat("w", MaxStatusWordBytes+1)
		},
		"no conditions field": func(p *resourcepb.TypePresentation) { p.ConditionsField = nil },
	} {
		wire := mustProtoCatalog(t, presentationCatalog(conditionedPresentation()))
		mutate(wire.GetTypes()[0].GetPresentation())
		got, err := FromProtoCatalog(wire)
		if err != nil {
			t.Fatalf("%s: the catalog was refused whole: %v", name, err)
		}
		if got.Types[0].Presentation != nil || got.Dropped.Presentation != 1 {
			t.Errorf("%s: the block was kept (%#v) or not counted (%d)",
				name, got.Types[0].Presentation, got.Dropped.Presentation)
		}
	}
}

// The raw JSON reader holds the bounds of the member before the typed decode builds a list or a string of it.
func TestStatusConditionsJSONBoundsAreEnforcedByTheRawReader(t *testing.T) {
	entry := `{"type":"a","true":"b","false":"c"}`
	long := strings.Repeat("w", MaxStatusWordBytes+1)
	for name, tc := range map[string]struct{ list, code string }{
		"five entries":            {repeatJSON(entry, MaxPresentationStatusConditions+1), "RESOURCE_LIMIT"},
		"a long type":             {`[{"type":"` + long + `","true":"b"}]`, "RESOURCE_LIMIT"},
		"a long true word":        {`[{"type":"a","true":"` + long + `"}]`, "RESOURCE_LIMIT"},
		"a long false word":       {`[{"type":"a","false":"` + long + `"}]`, "RESOURCE_LIMIT"},
		"an unknown member":       {`[{"type":"a","true":"b","role":"info"}]`, "INVALID_REQUEST"},
		"a repeated member":       {`[{"type":"a","true":"b","true":"c"}]`, "INVALID_REQUEST"},
		"a null list":             {`null`, "INVALID_REQUEST"},
		"an entry not an object":  {`["a"]`, "INVALID_REQUEST"},
		"a word that is a number": {`[{"type":"a","true":1}]`, "INVALID_REQUEST"},
	} {
		block := `{"conditionsField":{"path":["c"],"type":"t","status":"s"},"statusConditions":` + tc.list + `}`
		for where, document := range map[string]string{
			"a type": presentationJSON(block), "a catalog": catalogJSON(block),
		} {
			_, err := readJSON([]byte(document), MaxMessageBytes, jsonReadDomain)
			if got := ErrorCode(err); got != tc.code {
				t.Errorf("%s in %s: the raw reader answered %q (%v), want %s", name, where, got, err, tc.code)
			}
		}
	}
	good := presentationJSON(`{"conditionsField":{"path":["c"],"type":"t","status":"s"},"statusConditions":` +
		repeatJSON(entry, MaxPresentationStatusConditions) + `}`)
	if _, err := readJSON([]byte(good), MaxMessageBytes, jsonReadDomain); err != nil {
		t.Errorf("a member inside its bounds was refused by the raw reader: %v", err)
	}
	var out StatusCondition
	if err := json.Unmarshal([]byte(`{"true":"b"}`), &out); ErrorCode(err) != "INVALID_REQUEST" {
		t.Errorf("an entry read on its own with no type: %v", err)
	}
}

func TestStatusConditionsCloneOwnsItsStorage(t *testing.T) {
	p := conditionedPresentation()
	clone := p.Clone()
	p.StatusConditions[0].True = "edited"
	if !slices.Equal(clone.StatusConditions, conditionedPresentation().StatusConditions) {
		t.Errorf("an edit of the declaration reached its clone: %#v", clone.StatusConditions)
	}
}

func TestStatusConditionsFeatureIsANegotiatedTrait(t *testing.T) {
	if err := ValidateFeatures(FeatureSet{Traits: []Feature{FeatureStatusConditions}}); err != nil {
		t.Errorf("the trait is not known: %v", err)
	}
	if !slices.Contains(NegotiatedFeatures(), FeatureStatusConditions) {
		t.Error("the trait is not one that is announced before it is used")
	}
}

// A catalog that was admitted before status conditions existed is admitted at the same cost: a presentation that
// declares none is charged nothing for the member.
func TestAbsentStatusConditionsCostNoAdmissionNodes(t *testing.T) {
	const before = 187 // measured before the member was added
	if got := walkNodes(t, presentationCatalog(fullPresentation())); got != before {
		t.Errorf("a presentation with no status conditions costs %d nodes, it cost %d", got, before)
	}
}
