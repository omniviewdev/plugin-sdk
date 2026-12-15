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

	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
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
			{Relation: LinkRelationOwns, Direction: EdgeIncoming, Target: ResourceReference{Address: owner}, UID: "owner-uid"},
			{
				Relation: LinkRelationMemberOf, Direction: EdgeIncoming, UID: "owner-uid",
				Target: ResourceReference{Address: owner, Incarnation: codecToken("owner-uid")},
				Facts:  map[string]FactValue{"chart": StringFact("web")},
			},
			{Relation: string(RelSameResource), Direction: EdgeSymmetric, Target: ResourceReference{Address: owner}},
			{Relation: "kubernetes.routes_to", Direction: EdgeOutgoing, Target: ResourceReference{Address: owner}},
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
		Links: []string{LinkRelationOwns, LinkRelationMemberOf, string(RelSameResource), "kubernetes.routes_to"},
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
			out[i] = DerivedLink{
				Relation: LinkRelationMemberOf, Direction: EdgeIncoming, Target: ResourceReference{Address: controllerAddress()},
			}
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
	linkWith := func(change func(*DerivedLink)) DerivedFacts {
		link := DerivedLink{
			Relation: LinkRelationMemberOf, Direction: EdgeIncoming, Target: ResourceReference{Address: controllerAddress()},
		}
		change(&link)
		return DerivedFacts{Links: []DerivedLink{link}}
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
		"relation":        linkWith(func(l *DerivedLink) { l.Relation = "kubernetes." + text(MaxRelationshipTypeBytes) }),
		"link target":     {Links: []DerivedLink{{Relation: LinkRelationMemberOf}}},
		"long uid":        linkWith(func(l *DerivedLink) { l.UID = text(MaxFactTextBytes + 1) }),
		"uid differs":     {Links: []DerivedLink{{Relation: LinkRelationMemberOf, Target: mismatched, UID: "two"}}},
		"link fact kind":  linkWith(func(l *DerivedLink) { l.Facts = map[string]FactValue{"a": {}} }),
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
		"undeclared relation":  func(d *DerivedFacts) { d.Links[0].Relation = string(RelUses) },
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
		"duplicate relation": func(r *ResourceType) { r.Links = append(r.Links, LinkRelationMemberOf) },
		"too many relations": func(r *ResourceType) {
			r.Links = []string{
				"owns", "runs_on", "uses", "exposes", "manages", "member_of", "selects", "same_resource", "backed_by",
			}
		},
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

// memberLink is a declared member link to id carrying facts.
func memberLink(id string, facts map[string]FactValue) DerivedLink {
	target := controllerAddress()
	target.ID = id
	return DerivedLink{
		Relation: LinkRelationMemberOf, Direction: EdgeIncoming, Target: ResourceReference{Address: target}, Facts: facts,
	}
}

// fullFacts are declared facts at their per-field bounds, about 34 KB.
func fullFacts() map[string]FactValue {
	items := make([]string, MaxFactListItems)
	labels := make(map[string]string, MaxFactMapEntries)
	for i := range items {
		items[i] = strings.Repeat("i", MaxFactTextBytes)
		labels[fmt.Sprint("k", i)] = strings.Repeat("v", MaxFactTextBytes)
	}
	return map[string]FactValue{"images": StringsFact(items), "labels2": StringMapFact(labels)}
}

// linksOver returns member links carrying facts, just past limit by measure.
func linksOver(facts map[string]FactValue, limit int, measure func(DerivedFacts) int) DerivedFacts {
	one := measure(DerivedFacts{Links: []DerivedLink{memberLink("member-0", facts)}})
	derived := DerivedFacts{Links: make([]DerivedLink, limit/one+1)}
	for i := range derived.Links {
		derived.Links[i] = memberLink(fmt.Sprint("member-", i), facts)
	}
	return derived
}

// The per-field bounds allow derived facts far larger than a frame, so one
// record's or observation's facts are bounded as a whole.
func TestDerivedFactsAggregateBounds(t *testing.T) {
	flags := make(map[string]FactValue, MaxDerivedFacts)
	for i := range MaxDerivedFacts {
		flags[fmt.Sprint("flag", i)] = BoolFact(true)
	}
	nodes := linksOver(flags, MaxDerivedNodes, derivedWireNodes)
	if DerivedWireSize(nodes) > MaxDerivedBytes {
		t.Fatal("the node case must stay within the byte bound")
	}
	for name, derived := range map[string]DerivedFacts{"bytes": linksOver(fullFacts(), MaxDerivedBytes, DerivedWireSize), "nodes": nodes} {
		if err := validateDerivedFacts(derived); ErrorCode(err) != "RESOURCE_LIMIT" {
			t.Fatalf("%s past the aggregate bound: %v, want RESOURCE_LIMIT", name, err)
		}
	}
}

// Derived facts never fail the Get or page carrying them: facts that fail the
// descriptor or a bound, or that alone take a page over its budget, are
// dropped and the provider's records stay untouched.
func TestAdmitOperationResultDropsDerivedFacts(t *testing.T) {
	ctx := context.Background()
	descriptor := derivedDescriptor()
	facts := fullFacts()
	valid := derivedFixture()
	undeclared := derivedFixture()
	undeclared.Facts["other"] = BoolFact(true)
	over := linksOver(facts, MaxDerivedBytes, DerivedWireSize)
	record := controllerRecord()
	get := GetRequest{Reference: record.Reference, Representation: record.Representation.ID}
	for name, tc := range map[string]struct {
		derived *DerivedFacts
		kept    bool
	}{"declared": {&valid, true}, "undeclared": {&undeclared, false}, "past the aggregate bound": {&over, false}} {
		record.Derived = tc.derived
		got, err := AdmitOperationResult(ctx, get, record, descriptor)
		if err != nil || (got.Derived != nil) != tc.kept {
			t.Fatalf("%s: error %v, derived kept %v, want %v", name, err, got.Derived != nil, tc.kept)
		}
	}

	member := linksOver(facts, MaxDerivedBytes/2, DerivedWireSize)
	size := DerivedWireSize(member)
	page := SourcePage{Count: Count{Kind: "unknown"}, Coverage: Coverage{Kind: "complete", Paths: []string{}}, Consistency: ConsistencyPointInTime}
	for len(page.Records)*size <= MaxMessageBytes {
		r := controllerRecord()
		r.Reference.Address.ID = fmt.Sprint("record-", len(page.Records))
		r.Derived = &member
		page.Records = append(page.Records, r)
	}
	if err := ValidateSourcePage(page); ErrorCode(err) != "RESOURCE_LIMIT" {
		t.Fatalf("page carrying its derived facts: %v, want RESOURCE_LIMIT", err)
	}
	got, err := AdmitOperationResult(ctx, EnumerateRequest{Target: controllerTarget()}, page, descriptor)
	if err != nil || len(got.Records) != len(page.Records) {
		t.Fatalf("page failed on derived facts: %v", err)
	}
	for i := range got.Records {
		if got.Records[i].Derived != nil || page.Records[i].Derived != &member {
			t.Fatalf("record %d kept derived facts or the provider's record changed", i)
		}
	}
}

// A Derived that does not decode or fails its bounds drops only the derived
// facts: the record or observation carrying it still decodes.
func TestDecodeDropsMalformedDerivedFacts(t *testing.T) {
	text := func(s string) *resourcepb.FactValue {
		return &resourcepb.FactValue{Value: &resourcepb.FactValue_StringValue{StringValue: s}}
	}
	cases := map[string]*resourcepb.DerivedFacts{
		"duplicate fact":    {Facts: []*resourcepb.FactEntry{{Name: "group", Value: text("a")}, {Name: "group", Value: text("b")}}},
		"invalid fact name": {Facts: []*resourcepb.FactEntry{{Name: "Not A Fact", Value: text("a")}}},
	}
	for name, value := range map[string]*resourcepb.FactValue{
		"nil string wrapper":     {Value: (*resourcepb.FactValue_StringValue)(nil)},
		"nil strings wrapper":    {Value: (*resourcepb.FactValue_StringsValue)(nil)},
		"nil string map wrapper": {Value: (*resourcepb.FactValue_StringMapValue)(nil)},
		"nil bool wrapper":       {Value: (*resourcepb.FactValue_BoolValue)(nil)},
		"nil number wrapper":     {Value: (*resourcepb.FactValue_NumberValue)(nil)},
	} {
		cases[name] = &resourcepb.DerivedFacts{Parts: []*resourcepb.DerivedPart{{Category: "container", Name: "web", Facts: []*resourcepb.FactEntry{{Name: "image", Value: value}}}}}
	}
	for name, derived := range cases {
		record, err := ToProtoRecord(codecRecord())
		if err != nil {
			t.Fatal(err)
		}
		record.Derived = derived
		decoded, err := FromProtoRecord(record)
		if err != nil || decoded.Derived != nil {
			t.Fatalf("%s: record error %v, derived %+v", name, err, decoded.Derived)
		}
		observation, err := ToProtoSourceObservation(SourceObservation{Record: CompactSourceRecord(codecRecord())})
		if err != nil {
			t.Fatal(err)
		}
		observation.Derived = derived
		decodedObservation, err := FromProtoSourceObservation(observation)
		if err != nil || decodedObservation.Derived != nil {
			t.Fatalf("%s: observation error %v, derived %+v", name, err, decodedObservation.Derived)
		}
	}
}

// A Get whose record fits its response only without its derived facts, as with
// a source revision near the wire's byte limit, returns the record without them.
func TestAdmitOperationResultFitsRecordResponse(t *testing.T) {
	record := controllerRecord()
	revision := strings.Repeat("r", MaxMessageBytes-2-messageFieldSize(recordWireSize(record))-64)
	record.SourceRevision = &revision
	if recordFrameBudget(record) != nil {
		t.Fatal("the record must fit its response without derived facts")
	}
	record.Derived = &DerivedFacts{Facts: map[string]FactValue{"images": StringsFact([]string{strings.Repeat("i", MaxFactTextBytes)})}}
	get := GetRequest{Reference: record.Reference, Representation: record.Representation.ID}
	got, err := AdmitOperationResult(context.Background(), get, record, derivedDescriptor())
	if err != nil || got.Derived != nil {
		t.Fatalf("error %v, derived kept %v", err, got.Derived != nil)
	}
	if _, err = ToProtoRecord(got); err != nil {
		t.Fatalf("the admitted record does not encode: %v", err)
	}
}

// A plugin never names another plugin: what resources of two plugins have in common
// is joined by a key (package link). A derived link whose target names another
// provider than the observed object does is refused, which drops the derived facts
// and keeps the record, as every other derived fact that fails its admission is.
func TestADerivedLinkThatNamesAnotherProviderIsRefused(t *testing.T) {
	descriptor := derivedDescriptor()
	record := controllerRecord()
	foreign := derivedFixture()
	foreign.Links[0].Target.Address.Provider = record.Reference.Address.Provider + "-other"

	own := derivedFixture()
	if err := ValidateDerivedFactsOf(record.Reference.Address, descriptor, own); err != nil {
		t.Fatalf("a link inside one provider was refused: %v", err)
	}
	if err := ValidateDerivedFactsOf(record.Reference.Address, descriptor, foreign); ErrorCode(err) != "INVALID_REQUEST" {
		t.Fatalf("a link to another provider: error = %v", err)
	}
	if err := ValidateDerivedFacts(descriptor, foreign); err != nil {
		t.Fatalf("the descriptor does not know the provider of the object, so it says nothing of it: %v", err)
	}

	record.Derived = &foreign
	get := GetRequest{Reference: record.Reference, Representation: record.Representation.ID}
	got, err := AdmitOperationResult(context.Background(), get, record, descriptor)
	if err != nil || got.Derived != nil || got.Reference.Address.ID != record.Reference.Address.ID {
		t.Fatalf("error %v, derived kept %v: the record is kept and its derived facts are dropped", err, got.Derived != nil)
	}
}

// The same holds for what a source emits: a snapshot and a change keep their observation and lose the derived facts
// whose link names another provider.
func TestControllerSourceDropsDerivedLinksToAnotherProvider(t *testing.T) {
	own := derivedFixture()
	foreign := derivedFixture()
	foreign.Links[0].Target.Address.Provider += "-other"
	observations := []SourceObservation{
		{Record: CompactSourceRecord(controllerRecord()), Derived: &own},
		{Record: CompactSourceRecord(controllerRecord()), Derived: &foreign},
	}
	change := observations[1]
	source := func(ctx context.Context, _ *string, _ SourceRequest, emitter SourceEmitter) error {
		if err := emitter.Snapshot(ctx, observations); err != nil {
			return err
		}
		coverage := SourceCoverage{Enumeration: EnumerationExhausted, Consistency: ConsistencyBestEffort}
		if err := emitter.EndSnapshot(ctx, coverage, ContinuityBestEffort); err != nil {
			return err
		}
		return emitter.Changes(ctx, []SourceChange{{Kind: SourceChangeUpsert, Observation: &change}}, nil)
	}
	cfg := derivedControllerConfig()
	cfg.Registrations = []Registration[string]{{Type: "opaque/type", Source: source}}
	controller := newTestController(t, cfg)
	emitter := &changeRecordingEmitter{}
	ctx := acceptedControllerContext(context.Background(), t, controller)
	if err := controller.OpenSource(ctx, controllerSourceOpen(SourceModeSnapshotAndUpdates), emitter); err != nil {
		t.Fatal(err)
	}
	snapshot := emitter.observations
	if len(snapshot) != 2 || !reflect.DeepEqual(snapshot[0].Derived, &own) || snapshot[1].Derived != nil {
		t.Fatalf("snapshot derived facts: %+v", snapshot)
	}
	if len(emitter.changes) != 1 || emitter.changes[0].Observation.Derived != nil {
		t.Fatalf("change derived facts: %+v", emitter.changes)
	}
}
