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
// author. It is inert when a block is encoded or read: a host that withholds ConditionsField and keeps the entries
// still encodes its catalog.
func TestStatusConditionsWithoutTheConditionsFieldAreRefusedOnlyForAnAuthor(t *testing.T) {
	p := conditionedPresentation()
	p.ConditionsField = nil
	catalog := presentationCatalog(p)

	for name, err := range map[string]error{
		"ValidateAuthoredCatalog":         ValidateAuthoredCatalog(catalog),
		"ValidateAuthoredCatalogFeatures": ValidateAuthoredCatalogFeatures(catalog, FeatureSet{}),
	} {
		if got := ErrorCode(err); got != "INVALID_REQUEST" {
			t.Errorf("%s: code %q (%v), want INVALID_REQUEST", name, got, err)
		}
	}

	if err := p.Validate(); err != nil {
		t.Errorf("Validate: %v", err)
	}
	document, err := json.Marshal(catalog)
	if err != nil {
		t.Fatalf("the catalog was not encoded as JSON: %v", err)
	}
	var read Catalog
	if err = json.Unmarshal(document, &read); err != nil {
		t.Fatalf("the JSON was not read: %v", err)
	}
	if !reflect.DeepEqual(read.Types[0].Presentation, p) {
		t.Errorf("through JSON: %#v", read.Types[0].Presentation)
	}
	wire, err := ToProtoCatalog(catalog)
	if err != nil {
		t.Fatalf("the catalog was not encoded for the wire: %v", err)
	}
	got, err := FromProtoCatalog(wire)
	if err != nil {
		t.Fatal(err)
	}
	if got.Dropped.Presentation != 0 || !reflect.DeepEqual(got.Types[0].Presentation, p) {
		t.Errorf("over the wire: dropped %d, %#v", got.Dropped.Presentation, got.Types[0].Presentation)
	}
}

// The adapter refuses a count over its bound before it builds the list: Validate would refuse the block too, after
// every entry had been built.
func TestTheAdapterBoundsStatusConditionsBeforeBuildingThem(t *testing.T) {
	entries := make([]*resourcepb.StatusCondition, MaxPresentationStatusConditions+1)
	for i := range entries {
		entries[i] = &resourcepb.StatusCondition{Type: "a", TrueWord: "b"}
	}
	decoder := adapterDecoder{}
	got := decoder.presentation(&resourcepb.TypePresentation{StatusConditions: entries})
	if got != nil || ErrorCode(decoder.err) != "RESOURCE_LIMIT" {
		t.Errorf("five entries: built %#v, error %v", got, decoder.err)
	}
}

// A presentation or one of its parts read on its own passes the raw admission before the typed decode, so a list over
// its bound is refused as a count and not after its elements were decoded. An element of these lists is not valid on
// its own, which the typed decode would answer first.
func TestAPresentationReadAloneIsAdmittedBeforeItIsDecoded(t *testing.T) {
	for name, document := range map[string]string{
		"status conditions": `{"statusConditions":` + repeatJSON(`{}`, MaxPresentationStatusConditions+1) + `}`,
		"columns":           `{"columns":` + repeatJSON(`{}`, MaxPresentationColumns+1) + `}`,
	} {
		var out TypePresentation
		err := json.Unmarshal([]byte(document), &out)
		if got := ErrorCode(err); got != "RESOURCE_LIMIT" {
			t.Errorf("%s: code %q (%v), want RESOURCE_LIMIT", name, got, err)
		}
	}
}

// A string is bounded on its raw token, before the decoder reads it into a string. A token that never ends shows the
// order: the decoder would answer that the document is not JSON.
func TestPresentationStringsAreBoundedOnTheRawToken(t *testing.T) {
	endless := strings.Repeat("w", 6*MaxFieldPathSegmentBytes+1)
	alone := map[string]json.Unmarshaler{
		`{"type":"`: &StatusCondition{}, `{"type":"a","true":"`: &StatusCondition{},
		`{"type":"a","false":"`: &StatusCondition{}, `{"group":"`: &TypePresentation{},
		`{"statusRoles":{"`: &TypePresentation{}, `{"statusConditions":[{"type":"`: &TypePresentation{},
		`{"id":"c","title":"`: &ColumnHint{}, `{"path":["a"],"type":"`: &ConditionsHint{},
	}
	for opening, out := range alone {
		err := out.UnmarshalJSON([]byte(opening + endless))
		if got := ErrorCode(err); got != "RESOURCE_LIMIT" {
			t.Errorf("%T after %s: code %q (%v), want RESOURCE_LIMIT", out, opening, got, err)
		}
	}
	nested := `{"type":"t","presentation":{"group":"` + endless
	_, err := readJSON([]byte(nested), MaxMessageBytes, jsonReadDomain)
	if got := ErrorCode(err); got != "RESOURCE_LIMIT" {
		t.Errorf("in a type: code %q (%v), want RESOURCE_LIMIT", got, err)
	}
	// A string where a list or an object is expected is not read either.
	for _, opening := range []string{`{"columns":"`, `{"conditionsField":"`, `{"statusConditions":["`} {
		var block TypePresentation
		err = block.UnmarshalJSON([]byte(opening + endless))
		if ErrorCode(err) != "INVALID_REQUEST" || !strings.Contains(err.Error(), "must be") {
			t.Errorf("an endless string after %s: %v", opening, err)
		}
	}
	var condition StatusCondition
	err = condition.UnmarshalJSON([]byte(`{"` + endless))
	if ErrorCode(err) != "INVALID_REQUEST" || !strings.Contains(err.Error(), "unknown presentation member") {
		t.Errorf("an endless member name: %v", err)
	}
}

// The raw bound leaves room for the longest escape of every byte.
func TestPresentationStringsAtTheirCapMayBeEscaped(t *testing.T) {
	word := strings.Repeat(`\u0077`, MaxStatusWordBytes)
	document := `{"type":"` + word + `","true":"` + word + `","false":"` + word + `"}`
	var condition StatusCondition
	if err := json.Unmarshal([]byte(document), &condition); err != nil {
		t.Fatalf("strings at the cap, escaped: %v", err)
	}
	if want := strings.Repeat("w", MaxStatusWordBytes); condition.Type != want || condition.True != want {
		t.Errorf("read %#v", condition)
	}
	block := `{"conditionsField":{"path":["c"],"type":"t","status":"s"},"statusConditions":[` + document +
		`],"statusRoles":{"` + word + `":"info"}}`
	var out TypePresentation
	if err := json.Unmarshal([]byte(block), &out); err != nil {
		t.Errorf("in a block: %v", err)
	}
}

// A member name is the plugin's own text, escaped characters included: an error names none of it.
func TestPresentationErrorsHoldNoMemberName(t *testing.T) {
	const member = `"zzmarker\u202e":1`
	for document, out := range map[string]json.Unmarshaler{
		`{` + member + `}`:                                   &StatusCondition{},
		`{"type":"a",` + member + `}`:                        &ConditionsHint{},
		`{"id":"a",` + member + `}`:                          &ColumnHint{},
		`{"group":"a",` + member + `}`:                       &TypePresentation{},
		`{"columns":[{` + member + `}]}`:                     &TypePresentation{},
		`{"conditionsField":{` + member + `}}`:               &TypePresentation{},
		`{"statusConditions":[{"type":"a",` + member + `}]}`: &TypePresentation{},
	} {
		err := json.Unmarshal([]byte(document), out)
		if ErrorCode(err) != "INVALID_REQUEST" {
			t.Errorf("%T %s: %v", out, document, err)
			continue
		}
		if strings.Contains(err.Error(), "zzmarker") || strings.ContainsRune(err.Error(), '\u202e') {
			t.Errorf("%T: the error holds the member name: %q", out, err.Error())
		}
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
