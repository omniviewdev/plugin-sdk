package resourcev2

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"
)

func TestSchemaBindingJSONDepthRemainsSymmetric(t *testing.T) {
	for _, tc := range []struct {
		depth    int
		accepted bool
	}{{MaxValueDepth - 1, true}, {MaxValueDepth, false}} {
		document := strings.Repeat("[", tc.depth) + "null" + strings.Repeat("]", tc.depth)
		input := `{"state":"available","revision":"revision","dialect":"fixture","document":` + document + `}`
		var decoded SchemaBinding
		err := json.Unmarshal([]byte(input), &decoded)
		if !tc.accepted {
			if ErrorCode(err) != "RESOURCE_LIMIT" {
				t.Fatalf("schema depth %d: %v", tc.depth, err)
			}
			continue
		}
		if err != nil {
			t.Fatalf("schema depth %d: %v", tc.depth, err)
		}
		if _, err := json.Marshal(decoded); err != nil {
			t.Fatalf("schema depth %d re-encode: %v", tc.depth, err)
		}
	}
}

func TestDomainJSONTaggedValueDepthBoundary(t *testing.T) {
	body := Value{Kind: "string", String: "leaf"}
	for range MaxValueDepth - 1 {
		body = Value{Kind: "list", List: []Value{body}}
	}
	body = Value{Kind: "map", Map: map[string]Value{"child": body}}
	record := codecRecord()
	record.Body = body
	route := AccessRoute{Connection: "route"}
	target := ReadTarget{Route: route, Provider: record.Reference.Address.Provider, Authority: record.Reference.Address.Authority, Type: record.Reference.Address.Type, Scope: QueryScope{}, Representation: record.Representation.ID}
	for _, tc := range []struct {
		name   string
		input  any
		output any
	}{
		{"record", record, &Record{}},
		{"source page", SourcePage{Records: []Record{record}, Count: Count{Kind: "unknown"}, Coverage: record.Coverage, Consistency: ConsistencyBestEffort}, &SourcePage{}},
		{"native query", NativeQueryRequest{Target: target, Language: "native.v1", Query: body, PageSize: 1}, &NativeQueryRequest{}},
		{"action", ActionRequest{Route: route, Reference: record.Reference, Action: "inspect", Input: body}, &ActionRequest{}},
		{"mutation", MutationRequest{Route: route, Reference: record.Reference, Operation: "patch", Input: body}, &MutationRequest{}},
		{"apply request", ApplyRequest{
			Route: route, Reference: record.Reference, Mode: ApplyPreview, ExpectedRevision: *record.SourceRevision,
			Representation: record.Representation, Input: body,
		}, &ApplyRequest{}},
		{"apply result", ApplyResult{Record: record}, &ApplyResult{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data, err := json.Marshal(tc.input)
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(data, tc.output); err != nil {
				t.Fatalf("depth %d decode: %v", MaxValueDepth, err)
			}
			roundtrip, err := json.Marshal(tc.output)
			if err != nil {
				t.Fatal(err)
			}
			if string(data) != string(roundtrip) {
				t.Fatal("domain round trip changed JSON")
			}
		})
	}
	record.Body = Value{Kind: "map", Map: map[string]Value{"child": body}}
	overDepth := SourcePage{Records: []Record{record}, Count: Count{Kind: "unknown"}, Coverage: record.Coverage, Consistency: ConsistencyBestEffort}
	if _, err := json.Marshal(overDepth); ErrorCode(err) != "RESOURCE_LIMIT" {
		t.Fatalf("over-depth source page: %v", err)
	}
	native := strings.Repeat("[", MaxValueDepth+1) + "null" + strings.Repeat("]", MaxValueDepth+1)
	if err := ValidateJSON([]byte(native)); ErrorCode(err) != "RESOURCE_LIMIT" {
		t.Fatalf("native JSON depth limit: %v", err)
	}
	if _, err := parseJSON([]byte(native)); ErrorCode(err) != "RESOURCE_LIMIT" {
		t.Fatalf("schema JSON depth limit: %v", err)
	}
	if err := ValidateResourceOptionsJSON([]byte(`{"other":` + native + `}`)); ErrorCode(err) != "RESOURCE_LIMIT" {
		t.Fatalf("non-resource option JSON depth limit: %v", err)
	}
}

func TestPublicDomainJSONRejectsMalformedIdentity(t *testing.T) {
	cases := []struct {
		name, source string
		destination  func() any
	}{
		{
			"duplicate address field",
			`{"provider":"p","provider":"p","authority":"a","type":"t","scope":[],"id":"id"}`,
			func() any { return &ResourceAddress{} },
		},
		{
			"unknown address field",
			`{"provider":"p","authority":"a","type":"t","scope":[],"id":"id","namespace":"x"}`,
			func() any { return &ResourceAddress{} },
		},
		{
			"wrong field case",
			`{"Provider":"p","authority":"a","type":"t","scope":[],"id":"id"}`,
			func() any { return &ResourceAddress{} },
		},
		{
			"missing scope",
			`{"provider":"p","authority":"a","type":"t","id":"id"}`,
			func() any { return &ResourceAddress{} },
		},
		{
			"null scope",
			`{"provider":"p","authority":"a","type":"t","scope":null,"id":"id"}`,
			func() any { return &ResourceAddress{} },
		},
		{
			"object scope",
			`{"provider":"p","authority":"a","type":"t","scope":{},"id":"id"}`,
			func() any { return &ResourceAddress{} },
		},
		{
			"duplicate dimensions",
			`{"provider":"p","authority":"a","type":"t","scope":[{"dimension":"x","value":"a"},{"dimension":"x","value":"b"}],"id":"id"}`,
			func() any { return &ResourceAddress{} },
		},
		{
			"unpaired surrogate",
			`{"provider":"p","authority":"a","type":"t","scope":[],"id":"\ud800"}`,
			func() any { return &ResourceAddress{} },
		},
		{"any null values", `{"dimension":"x","match":"any","values":null}`, func() any { return &ScopeConstraint{} }},
		{"any empty values", `{"dimension":"x","match":"any","values":[]}`, func() any { return &ScopeConstraint{} }},
		{"oneOf absent values", `{"dimension":"x","match":"oneOf"}`, func() any { return &ScopeConstraint{} }},
		{
			"oneOf null values",
			`{"dimension":"x","match":"oneOf","values":null}`,
			func() any { return &ScopeConstraint{} },
		},
		{
			"oneOf unknown field",
			`{"dimension":"x","match":"oneOf","values":[],"unknown":0}`,
			func() any { return &ScopeConstraint{} },
		},
		{
			"duplicate nested entry member",
			`[{"dimension":"x","dimension":"x","match":"any"}]`,
			func() any { return new(QueryScope) },
		},
		{
			"duplicate query dimension",
			`[{"dimension":"x","match":"any"},{"dimension":"x","match":"any"}]`,
			func() any { return new(QueryScope) },
		},
		{"null query scope", `null`, func() any { return new(QueryScope) }},
		{
			"empty cursor",
			`{"target":{"route":{"connection":"c"},"provider":"p","authority":"a","type":"t","scope":[],"representation":"native"},"cursor":""}`,
			func() any { return &EnumerateRequest{} },
		},
		{
			"null cursor",
			`{"target":{"route":{"connection":"c"},"provider":"p","authority":"a","type":"t","scope":[],"representation":"native"},"cursor":null}`,
			func() any { return &EnumerateRequest{} },
		},
		{
			"unknown route field",
			`{"route":{"connection":"c","principal":"caller"}}`,
			func() any { return &CatalogRequest{} },
		},
		{
			"duplicate schema revision",
			`{"id":"doc","revision":"r","revision":"r"}`,
			func() any { return &SchemaDocumentReference{} },
		},
		{
			"old catalog hint",
			`{"provider":"p","types":[],"revision":"r","coverage":{"kind":"complete","paths":[]},"nativeAuthorityHint":{"scheme":"fixture.v1","id":"id","continuity":"connectionLocal"}}`,
			func() any { return &Catalog{} },
		},
		{
			"null type hint",
			`{"type":"cluster/pod","identityDimensions":[],"queryDimensions":[],"representations":[],"capabilities":[],"nativeAuthorityHint":null}`,
			func() any { return &ResourceType{} },
		},
		{
			"invalid type hint",
			`{"type":"cluster/pod","identityDimensions":[],"queryDimensions":[],"representations":[],"capabilities":[],"nativeAuthorityHint":{"scheme":"fixture.v1","id":"id","continuity":"authoritative"}}`,
			func() any { return &ResourceType{} },
		},
		{
			"null type description",
			`{"type":"vm","identityDimensions":[],"queryDimensions":[],"representations":[],"capabilities":[],"description":null}`,
			func() any { return &ResourceType{} },
		},
		{
			"non-string type description",
			`{"type":"vm","identityDimensions":[],"queryDimensions":[],"representations":[],"capabilities":[],"description":42}`,
			func() any { return &ResourceType{} },
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := json.Unmarshal([]byte(tc.source), tc.destination()); ErrorCode(err) != "INVALID_REQUEST" {
				t.Fatalf("class %s: %v", ErrorCode(err), err)
			}
		})
	}
}

func TestPublicDomainJSONMixedCatalogAuthorityHints(t *testing.T) {
	source := `{"provider":"p","revision":"r","coverage":{"kind":"complete","paths":[]},"types":[{"type":"cluster/pod","identityDimensions":[],"queryDimensions":[],"representations":[],"capabilities":[],"nativeAuthorityHint":{"scheme":"fixture.v1","id":"cluster","continuity":"stableNative"}},{"type":"localHelm/release","identityDimensions":[],"queryDimensions":[],"representations":[],"capabilities":[]}]}`
	var catalog Catalog
	if err := json.Unmarshal([]byte(source), &catalog); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(catalog)
	if err != nil {
		t.Fatal(err)
	}
	var decoded Catalog
	if decodeErr := json.Unmarshal(data, &decoded); decodeErr != nil {
		t.Fatal(decodeErr)
	}
	if decoded.Types[0].NativeAuthorityHint == nil || decoded.Types[0].NativeAuthorityHint.ID != "cluster" ||
		decoded.Types[1].NativeAuthorityHint != nil {
		t.Fatal("JSON round trip inherited or lost a type authority hint")
	}
}

func TestPublicDomainJSONReferenceTokens(t *testing.T) {
	base := `{"address":{"provider":"p","authority":"a","type":"opaque/type","scope":[],"id":"opaque::id/%2F雪"}`
	for _, suffix := range []string{`,"incarnation":""}`, `,"incarnation":null}`} {
		var reference ResourceReference
		if err := reference.UnmarshalJSON([]byte(base + suffix)); ErrorCode(err) != "INVALID_REQUEST" {
			t.Fatalf("optional token accepted: %v", err)
		}
	}
	var reference ResourceReference
	if err := reference.UnmarshalJSON([]byte(base + `}`)); err != nil {
		t.Fatal(err)
	}
	if reference.Incarnation != nil || reference.Address.ID != "opaque::id/%2F雪" ||
		reference.Address.Type != "opaque/type" {
		t.Fatal("adapter invented or normalized identity")
	}
}

func TestPublicDomainJSONNormalizesOnlyAfterAdmission(t *testing.T) {
	var scope QueryScope
	if err := scope.UnmarshalJSON(
		[]byte(`[{"dimension":"z","match":"oneOf","values":["b","a","b"]},{"dimension":"a","match":"any"}]`),
	); err != nil {
		t.Fatal(err)
	}
	if scope[0].Dimension != "a" || scope[1].Values == nil || len(*scope[1].Values) != 2 ||
		(*scope[1].Values)[0] != "a" {
		t.Fatalf("bad normalized scope: %#v", scope)
	}
	var empty ScopeConstraint
	if err := empty.UnmarshalJSON([]byte(`{"dimension":"x","match":"oneOf","values":[]}`)); err != nil {
		t.Fatal(err)
	}
	if empty.Values == nil || *empty.Values == nil || len(*empty.Values) != 0 {
		t.Fatal("empty oneOf lost actual array")
	}
	var request GetRequest
	if err := request.UnmarshalJSON(
		[]byte(
			`{"route":{"connection":"c"},"reference":{"address":{"provider":"p","authority":"a","type":"t","scope":[],"id":"id"}},"representation":"native"}`,
		),
	); err != nil {
		t.Fatal(err)
	}
}

func TestMetadataIgnoresHiddenCredentialsAndBoundsVisibleWork(t *testing.T) {
	cycle := map[string]any{}
	cycle["self"] = cycle
	value := struct {
		Visible string         `json:"visible"`
		Hidden  map[string]any `json:"-"`
		private map[string]any
	}{Visible: "visible", Hidden: cycle, private: map[string]any{"time": time.Now(), "cycle": cycle}}
	if err := ValidateMetadata(value); err != nil {
		t.Fatalf("visited hidden credential graph: %v", err)
	}
	if err := ValidateMetadata(map[string]any{"bad": math.Inf(1)}); ErrorCode(err) != "INVALID_REQUEST" {
		t.Fatalf("nonfinite metadata: %v", err)
	}
	if err := ValidateMetadata(map[string]any{"cycle": cycle}); ErrorCode(err) != "RESOURCE_LIMIT" {
		t.Fatalf("unbounded visible graph: %v", err)
	}
	if err := ValidateMetadata(strings.Repeat("<", MaxMessageBytes/6+1)); ErrorCode(err) != "RESOURCE_LIMIT" {
		t.Fatalf("escaped metadata bytes: %v", err)
	}
}

func TestCanonicalJSONEmitsSelectedEmptyArrays(t *testing.T) {
	address := ResourceAddress{Provider: "p", Authority: "a", Type: "t", ID: "opaque-id"}
	data, err := json.Marshal(address)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"scope":[]`) {
		t.Fatalf("nil identity scope: %s", data)
	}
	var decoded ResourceAddress
	if decodeErr := json.Unmarshal(data, &decoded); decodeErr != nil {
		t.Fatal(decodeErr)
	}
	var scope QueryScope
	data, err = json.Marshal(scope)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "[]" {
		t.Fatalf("nil query scope: %s", data)
	}
	if decodeErr := json.Unmarshal(data, &scope); decodeErr != nil {
		t.Fatal(decodeErr)
	}
	var values []string
	constraint := ScopeConstraint{Dimension: "x", Match: ScopeOneOf, Values: &values}
	data, err = json.Marshal(constraint)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"values":[]`) {
		t.Fatalf("nil selected oneOf: %s", data)
	}
	if decodeErr := json.Unmarshal(data, &constraint); decodeErr != nil {
		t.Fatal(decodeErr)
	}
	data, err = json.Marshal(ScopeConstraint{Dimension: "x", Match: ScopeAny})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), `"values"`) {
		t.Fatalf("any has values: %s", data)
	}
	catalog := Catalog{Provider: "p", Revision: "r", Coverage: Coverage{Kind: "complete"}}
	data, err = json.Marshal(catalog)
	if err != nil {
		t.Fatal(err)
	}
	if decodeErr := json.Unmarshal(data, &catalog); decodeErr != nil {
		t.Fatalf("empty catalog did not roundtrip: %s %v", data, decodeErr)
	}
}

func TestCatalogRequestJSONPreservesExplicitRefresh(t *testing.T) {
	for _, refresh := range []bool{false, true} {
		request := CatalogRequest{Route: AccessRoute{Connection: "explicit"}, Refresh: refresh}
		data, err := json.Marshal(request)
		if err != nil {
			t.Fatal(err)
		}
		var decoded CatalogRequest
		if err := json.Unmarshal(data, &decoded); err != nil || decoded != request {
			t.Fatalf("catalog refresh changed: got %+v, want %+v, error=%v", decoded, request, err)
		}
	}
	for _, input := range []string{
		`{"route":{"connection":"explicit"},"refresh":null}`,
		`{"route":{"connection":"explicit"},"refresh":false,"refresh":true}`,
		`{"route":{"connection":"explicit"},"refresh":"true"}`,
	} {
		var request CatalogRequest
		if err := json.Unmarshal([]byte(input), &request); ErrorCode(err) != "INVALID_REQUEST" {
			t.Fatalf("malformed refresh intent admitted: %s %v", input, err)
		}
	}
}

func TestRepresentationJSONRejectsRetiredSchemaFields(t *testing.T) {
	for _, input := range []string{
		`{"id":"document","revision":"format-1","schema":{"state":"absent"}}`,
		`{"id":"document","revision":"format-1","schemaRevision":"schema-1"}`,
	} {
		var representation Representation
		if err := json.Unmarshal([]byte(input), &representation); ErrorCode(err) != "INVALID_REQUEST" {
			t.Fatalf("retired representation schema admitted: %s %v", input, err)
		}
	}
}
