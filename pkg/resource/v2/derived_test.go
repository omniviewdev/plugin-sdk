package resourcev2

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"
)

func derivedFixture() DerivedFacts {
	owner := controllerAddress()
	owner.ID = "owner"
	return DerivedFacts{
		Facts: map[string]FactValue{
			"group":   StringFact(""),
			"images":  StringsFact([]string{"docker.io/library/nginx", ""}),
			"none":    StringsFact(nil),
			"labels2": StringMapFact(map[string]string{"app": "web", "tier": ""}),
			"empty":   StringMapFact(nil),
			"ready":   BoolFact(false),
			"count":   NumberFact(0),
			"ratio":   NumberFact(-1.5),
		},
		Parts: []DerivedPart{
			{Category: "container", Name: "web", Facts: map[string]FactValue{"image": StringFact("docker.io/library/nginx")}},
			{Category: "initContainer", Name: "web"},
		},
		Links: []DerivedLink{
			{Relation: LinkRelationController, Target: ResourceReference{Address: owner}, UID: "owner-uid"},
			{Relation: LinkRelationMember, Target: ResourceReference{Address: owner, Incarnation: codecToken("owner-uid")}, UID: "owner-uid", Facts: map[string]FactValue{"chart": StringFact("web")}},
		},
	}
}

func derivedDescriptor() ResourceType {
	return ResourceType{
		Type: "opaque/type", IdentityDimensions: []Dimension{}, QueryDimensions: []Dimension{}, Representations: []Representation{controllerRepresentation()},
		Capabilities: []Capability{},
		Facts: []FactField{
			{Name: "group", Kind: FactKindString}, {Name: "images", Kind: FactKindStrings}, {Name: "none", Kind: FactKindStrings},
			{Name: "labels2", Kind: FactKindStringMap}, {Name: "empty", Kind: FactKindStringMap}, {Name: "ready", Kind: FactKindBool},
			{Name: "count", Kind: FactKindNumber}, {Name: "ratio", Kind: FactKindNumber}, {Name: "image", Kind: FactKindString},
			{Name: "chart", Kind: FactKindString, Description: "Chart name."},
		},
		Links: []string{LinkRelationController, LinkRelationMember},
	}
}

func TestDerivedFactsRoundTripProtoAndJSON(t *testing.T) {
	derived := derivedFixture()
	observation := SourceObservation{Record: CompactSourceRecord(codecRecord()), Derived: &derived}
	adapterRoundTrip(t, observation, ToProtoSourceObservation, FromProtoSourceObservation)
	record := codecRecord()
	record.Derived = &derived
	adapterRoundTrip(t, record, ToProtoRecord, FromProtoRecord)
	empty := SourceObservation{Record: CompactSourceRecord(codecRecord()), Derived: &DerivedFacts{}}
	adapterRoundTrip(t, empty, ToProtoSourceObservation, FromProtoSourceObservation)
	catalog := Catalog{Provider: "test", Revision: "catalog", Coverage: Coverage{Kind: "complete", Paths: []string{}}, Types: []ResourceType{derivedDescriptor()}}
	adapterRoundTrip(t, catalog, ToProtoCatalog, FromProtoCatalog)

	data, err := json.Marshal(observation)
	if err != nil {
		t.Fatal(err)
	}
	var decoded SourceObservation
	if err = json.Unmarshal(data, &decoded); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(decoded.Derived, observation.Derived) {
		t.Fatalf("JSON round trip changed derived facts:\n got %#v\nwant %#v", decoded.Derived, observation.Derived)
	}
	if !strings.Contains(string(data), `"none":[]`) || !strings.Contains(string(data), `"empty":{}`) || !strings.Contains(string(data), `"ready":false`) {
		t.Fatalf("set empty and zero values must stay present in JSON: %s", data)
	}
	data, err = json.Marshal(catalog)
	if err != nil {
		t.Fatal(err)
	}
	var decodedCatalog Catalog
	if err = json.Unmarshal(data, &decodedCatalog); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(decodedCatalog.Types[0].Facts, catalog.Types[0].Facts) || !reflect.DeepEqual(decodedCatalog.Types[0].Links, catalog.Types[0].Links) {
		t.Fatalf("catalog JSON round trip changed declarations: %+v", decodedCatalog.Types[0])
	}
}

func TestFactValueJSONRejectsAmbiguousValues(t *testing.T) {
	for _, data := range []string{`null`, `[1]`, `{"key":1}`, `{"key":null}`} {
		var value FactValue
		if err := json.Unmarshal([]byte(data), &value); err == nil {
			t.Errorf("%s decoded as %+v", data, value)
		}
	}
	for _, value := range []FactValue{{}, {String: codecToken("a"), Bool: new(bool)}} {
		if _, err := json.Marshal(value); err == nil {
			t.Errorf("value without exactly one kind encoded: %+v", value)
		}
	}
}

// Frame splitting trusts the computed size; a set oneof member costs bytes
// even when it holds a zero value.
func TestDerivedFactsWireSizeIsExact(t *testing.T) {
	derived := derivedFixture()
	for _, observation := range []SourceObservation{
		{Record: CompactSourceRecord(codecRecord()), Derived: &derived},
		{Record: CompactSourceRecord(codecRecord()), Derived: &DerivedFacts{}},
	} {
		size, err := SourceObservationWireSize(observation)
		if err != nil {
			t.Fatal(err)
		}
		p, err := ToProtoSourceObservation(observation)
		if err != nil {
			t.Fatal(err)
		}
		if size != proto.Size(p) {
			t.Fatalf("SourceObservationWireSize = %d, encoded %d", size, proto.Size(p))
		}
	}
	record := codecRecord()
	record.Derived = &derived
	size, err := RecordWireSize(record)
	if err != nil {
		t.Fatal(err)
	}
	p, err := ToProtoRecord(record)
	if err != nil {
		t.Fatal(err)
	}
	if size != proto.Size(p) {
		t.Fatalf("RecordWireSize = %d, encoded %d", size, proto.Size(p))
	}
}

func TestDerivedFactsBounds(t *testing.T) {
	text := func(n int) string { return strings.Repeat("x", n) }
	strings64 := make([]string, MaxFactListItems)
	map64 := make(map[string]string, MaxFactMapEntries)
	facts64 := make(map[string]FactValue, MaxDerivedFacts)
	for i := range MaxFactListItems {
		map64[fmt.Sprint("k", i)] = ""
		facts64[fmt.Sprint("f", i)] = BoolFact(true)
	}
	parts := func(n int) []DerivedPart {
		out := make([]DerivedPart, n)
		for i := range out {
			out[i] = DerivedPart{Category: "container", Name: fmt.Sprint("c", i)}
		}
		return out
	}
	links := func(n int) []DerivedLink {
		out := make([]DerivedLink, n)
		for i := range out {
			out[i] = DerivedLink{Relation: LinkRelationMember, Target: ResourceReference{Address: controllerAddress()}}
		}
		return out
	}
	valid := []DerivedFacts{
		{Facts: map[string]FactValue{"a": StringFact(text(MaxFactTextBytes)), "b": StringsFact(strings64), "c": StringMapFact(map64)}},
		{Facts: facts64, Parts: parts(MaxDerivedParts), Links: links(MaxDerivedLinks)},
		{Facts: map[string]FactValue{text(MaxFactNameBytes): BoolFact(true), "a.b.C9": NumberFact(math.MaxFloat64)}},
	}
	for i, derived := range valid {
		if err := validateDerivedFacts(derived); err != nil {
			t.Errorf("valid %d rejected: %v", i, err)
		}
	}
	nan, inf := math.NaN(), math.Inf(1)
	tooMany := map[string]FactValue{"extra": BoolFact(true)}
	for name, value := range facts64 {
		tooMany[name] = value
	}
	mismatched := ResourceReference{Address: controllerAddress(), Incarnation: codecToken("one")}
	invalid := map[string]DerivedFacts{
		"long string":     {Facts: map[string]FactValue{"a": StringFact(text(MaxFactTextBytes + 1))}},
		"long list":       {Facts: map[string]FactValue{"a": StringsFact(append(strings64, ""))}},
		"long list item":  {Facts: map[string]FactValue{"a": StringsFact([]string{text(MaxFactTextBytes + 1)})}},
		"long map":        {Facts: map[string]FactValue{"a": StringMapFact(map[string]string{"x": text(MaxFactTextBytes + 1)})}},
		"empty map key":   {Facts: map[string]FactValue{"a": StringMapFact(map[string]string{"": "x"})}},
		"too many facts":  {Facts: tooMany},
		"fact name":       {Facts: map[string]FactValue{"Upper": BoolFact(true)}},
		"long fact name":  {Facts: map[string]FactValue{text(MaxFactNameBytes + 1): BoolFact(true)}},
		"invalid UTF-8":   {Facts: map[string]FactValue{"a": StringFact("\xff")}},
		"no kind":         {Facts: map[string]FactValue{"a": {}}},
		"two kinds":       {Facts: map[string]FactValue{"a": {String: codecToken("x"), Strings: []string{}}}},
		"NaN":             {Facts: map[string]FactValue{"a": {Number: &nan}}},
		"infinity":        {Facts: map[string]FactValue{"a": {Number: &inf}}},
		"too many parts":  {Parts: parts(MaxDerivedParts + 1)},
		"duplicate part":  {Parts: []DerivedPart{{Category: "container", Name: "a"}, {Category: "container", Name: "a"}}},
		"part category":   {Parts: []DerivedPart{{Category: "a/b", Name: "a"}}},
		"empty part name": {Parts: []DerivedPart{{Category: "container"}}},
		"part fact":       {Parts: []DerivedPart{{Category: "container", Name: "a", Facts: map[string]FactValue{"a": {}}}}},
		"too many links":  {Links: links(MaxDerivedLinks + 1)},
		"relation":        {Links: []DerivedLink{{Relation: text(MaxLinkRelationBytes + 1), Target: ResourceReference{Address: controllerAddress()}}}},
		"link target":     {Links: []DerivedLink{{Relation: LinkRelationMember}}},
		"long uid":        {Links: []DerivedLink{{Relation: LinkRelationMember, Target: ResourceReference{Address: controllerAddress()}, UID: text(MaxFactTextBytes + 1)}}},
		"uid differs":     {Links: []DerivedLink{{Relation: LinkRelationMember, Target: mismatched, UID: "two"}}},
		"link fact kind":  {Links: []DerivedLink{{Relation: LinkRelationMember, Target: ResourceReference{Address: controllerAddress()}, Facts: map[string]FactValue{"a": {}}}}},
	}
	for name, derived := range invalid {
		t.Run(name, func(t *testing.T) {
			observation := SourceObservation{Record: CompactSourceRecord(codecRecord()), Derived: &derived}
			if _, err := ToProtoSourceObservation(observation); err == nil {
				t.Fatal("observation accepted")
			}
			record := codecRecord()
			record.Derived = &derived
			if err := ValidateRecord(record); err == nil {
				t.Fatal("record accepted")
			}
		})
	}
}

func TestValidateDerivedFactsRequiresDeclarations(t *testing.T) {
	descriptor := derivedDescriptor()
	if err := ValidateDerivedFacts(descriptor, derivedFixture()); err != nil {
		t.Fatal(err)
	}
	cases := map[string]func(*DerivedFacts){
		"undeclared fact":      func(d *DerivedFacts) { d.Facts["other"] = BoolFact(true) },
		"kind mismatch":        func(d *DerivedFacts) { d.Facts["group"] = BoolFact(true) },
		"undeclared part fact": func(d *DerivedFacts) { d.Parts[0].Facts = map[string]FactValue{"other": StringFact("x")} },
		"undeclared link fact": func(d *DerivedFacts) { d.Links[0].Facts = map[string]FactValue{"other": StringFact("x")} },
		"undeclared relation":  func(d *DerivedFacts) { d.Links[0].Relation = "owner" },
	}
	for name, mutate := range cases {
		derived := derivedFixture()
		mutate(&derived)
		if err := ValidateDerivedFacts(descriptor, derived); ErrorCode(err) != "INVALID_REQUEST" {
			t.Errorf("%s: error = %v", name, err)
		}
	}
}

func TestResourceTypeFactDeclarations(t *testing.T) {
	if err := validateType(derivedDescriptor()); err != nil {
		t.Fatal(err)
	}
	many := make([]FactField, MaxFactFields+1)
	for i := range many {
		many[i] = FactField{Name: fmt.Sprint("f", i), Kind: FactKindBool}
	}
	cases := map[string]func(*ResourceType){
		"host name":          func(r *ResourceType) { r.Facts = append(r.Facts, FactField{Name: "name", Kind: FactKindString}) },
		"host type":          func(r *ResourceType) { r.Facts = append(r.Facts, FactField{Name: "type", Kind: FactKindString}) },
		"host labels":        func(r *ResourceType) { r.Facts = append(r.Facts, FactField{Name: "labels", Kind: FactKindStringMap}) },
		"identity dimension": func(r *ResourceType) { r.IdentityDimensions = []Dimension{{Name: "group"}} },
		"query dimension":    func(r *ResourceType) { r.QueryDimensions = []Dimension{{Name: "images"}} },
		"duplicate":          func(r *ResourceType) { r.Facts = append(r.Facts, FactField{Name: "group", Kind: FactKindString}) },
		"kind":               func(r *ResourceType) { r.Facts = append(r.Facts, FactField{Name: "other", Kind: "list"}) },
		"name":               func(r *ResourceType) { r.Facts = append(r.Facts, FactField{Name: "9lives", Kind: FactKindBool}) },
		"too many":           func(r *ResourceType) { r.Facts = many },
		"relation":           func(r *ResourceType) { r.Links = append(r.Links, "Owner") },
		"duplicate relation": func(r *ResourceType) { r.Links = append(r.Links, LinkRelationMember) },
		"too many relations": func(r *ResourceType) { r.Links = []string{"a", "b", "c", "d", "e", "f", "g", "h", "i"} },
	}
	for name, mutate := range cases {
		descriptor := derivedDescriptor()
		mutate(&descriptor)
		if err := validateType(descriptor); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

type changeRecordingEmitter struct {
	recordingSourceEmitter
	changes []SourceChange
}

func (e *changeRecordingEmitter) Changes(_ context.Context, changes []SourceChange, _ *SourceCoverage) error {
	e.changes = append(e.changes, changes...)
	return nil
}

func derivedControllerConfig() Config[string] {
	cfg := controllerConfig()
	catalog := cfg.Catalog
	cfg.Catalog = func(ctx context.Context, request CatalogRequest) (Catalog, error) {
		c, err := catalog(ctx, request)
		c.Types[0].Facts, c.Types[0].Links = derivedDescriptor().Facts, derivedDescriptor().Links
		return c, err
	}
	return cfg
}

// A provider bug in derived facts drops the facts, never the observation or the source.
func TestControllerSourceDropsUndeclaredDerivedFacts(t *testing.T) {
	valid := derivedFixture()
	undeclared := derivedFixture()
	undeclared.Facts["other"] = BoolFact(true)
	observations := []SourceObservation{
		{Record: CompactSourceRecord(controllerRecord()), Derived: &valid},
		{Record: CompactSourceRecord(controllerRecord()), Derived: &undeclared},
	}
	change := observations[1]
	cfg := derivedControllerConfig()
	cfg.Registrations = []Registration[string]{{Type: "opaque/type", Source: func(ctx context.Context, _ *string, _ SourceRequest, emitter SourceEmitter) error {
		if err := emitter.Snapshot(ctx, observations); err != nil {
			return err
		}
		if err := emitter.EndSnapshot(ctx, SourceCoverage{Enumeration: EnumerationExhausted, Consistency: ConsistencyBestEffort}, ContinuityBestEffort); err != nil {
			return err
		}
		return emitter.Changes(ctx, []SourceChange{{Kind: SourceChangeUpsert, Observation: &change}}, nil)
	}}}
	controller := newTestController(t, cfg)
	emitter := &changeRecordingEmitter{}
	if err := controller.OpenSource(acceptedControllerContext(context.Background(), t, controller), controllerSourceOpen(SourceModeSnapshotAndUpdates), emitter); err != nil {
		t.Fatal(err)
	}
	if len(emitter.observations) != 2 || !reflect.DeepEqual(emitter.observations[0].Derived, &valid) || emitter.observations[1].Derived != nil {
		t.Fatalf("snapshot derived facts: %+v", emitter.observations)
	}
	if len(emitter.changes) != 1 || emitter.changes[0].Observation.Derived != nil {
		t.Fatalf("change derived facts: %+v", emitter.changes)
	}
	if observations[1].Derived != &undeclared || change.Derived != &undeclared {
		t.Fatal("the provider's observations were modified")
	}
}

// Snapshot-only sources build observations from records; the facts a
// provider derived while building a record travel with it.
func TestControllerSnapshotSourceCarriesRecordDerivedFacts(t *testing.T) {
	valid := derivedFixture()
	undeclared := derivedFixture()
	undeclared.Links[0].Relation = "owner"
	cfg := derivedControllerConfig()
	cfg.Registrations = []Registration[string]{{Type: "opaque/type", Enumerate: func(_ context.Context, _ *string, request EnumerateRequest) (SourcePage, error) {
		record := controllerRecord()
		record.Derived = &valid
		if request.Cursor != nil {
			record.Derived = &undeclared
			return SourcePage{Records: []Record{record}, Count: Count{Kind: "unknown"}, Coverage: Coverage{Kind: "complete", Paths: []string{}}, Consistency: ConsistencyPointInTime}, nil
		}
		next := "next"
		return SourcePage{Records: []Record{record}, NextCursor: &next, Count: Count{Kind: "unknown"}, Coverage: Coverage{Kind: "complete", Paths: []string{}}, Consistency: ConsistencyPointInTime}, nil
	}}}
	controller := newTestController(t, cfg)
	emitter := &recordingSourceEmitter{}
	if err := controller.OpenSource(acceptedControllerContext(context.Background(), t, controller), controllerSourceOpen(SourceModeSnapshot), emitter); err != nil {
		t.Fatal(err)
	}
	if len(emitter.observations) != 2 || !reflect.DeepEqual(emitter.observations[0].Derived, &valid) || emitter.observations[1].Derived != nil {
		t.Fatalf("snapshot derived facts: %+v", emitter.observations)
	}
	page, err := controller.Enumerate(acceptedControllerContext(context.Background(), t, controller), EnumerateRequest{Target: controllerTarget(), PageSize: 1, Cursor: codecToken("next")})
	if err != nil {
		t.Fatal(err)
	}
	if page.Records[0].Derived != nil {
		t.Fatal("an enumerated record kept undeclared derived facts")
	}
}

type countingExtractor struct{ calls int }

func (x *countingExtractor) Fields() []FactField {
	return []FactField{{Name: "size", Kind: FactKindNumber}}
}
func (x *countingExtractor) Extract(native []int, derived *DerivedFacts) {
	x.calls++
	if len(native) != 0 {
		derived.Facts = map[string]FactValue{"size": NumberFact(float64(len(native)))}
	}
}

func TestDeriveReturnsNilWhenNothingDerived(t *testing.T) {
	extractor := &countingExtractor{}
	if derived := Derive[[]int](extractor, nil); derived != nil {
		t.Fatalf("empty derivation = %+v", derived)
	}
	derived := Derive[[]int](extractor, []int{1, 2})
	if derived == nil || *derived.Facts["size"].Number != 2 || extractor.calls != 2 {
		t.Fatalf("derivation = %+v after %d calls", derived, extractor.calls)
	}
}
