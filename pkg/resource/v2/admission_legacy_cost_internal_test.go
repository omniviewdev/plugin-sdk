package resourcev2

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"path"
	"reflect"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"
)

// The rule of the budget of admission: a newer SDK never refuses what an older one admitted unless the content is new.
// A member that SDK v0.58.0 did not have costs nothing while it is unset, so a catalog or a request that uses only
// the members of v0.58.0 costs the node walk, the wire and the JSON readers what it cost then.

// walkNodes is what the node walk charges for v, with no limit.
func walkNodes(t *testing.T, v any) int {
	t.Helper()
	b := metadataBudget{depthLimit: 1 << 20, nodeLimit: 1 << 40}
	if err := b.visit(reflect.ValueOf(v), 0); err != nil {
		t.Fatal(err)
	}
	return b.nodes
}

func shortHash(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:8])
}

// The walk charges a catalog of the members of v0.58.0 what the walk of v0.58.0 charged: exactly, so that no catalog
// that was under its budget is over it.
func TestTheWalkChargesALegacyCatalogWhatV058Charged(t *testing.T) {
	for _, shape := range legacyShapes() {
		for _, types := range []int{0, 1, 2, 7} {
			want := legacyCatalogNodes + types*shape.perType
			if got := walkNodes(t, legacyCatalog(shape, types)); got != want {
				t.Errorf("%s, %d types: the walk charges %d nodes, v0.58.0 charged %d", shape.name, types, got, want)
			}
		}
	}
}

// The same holds for the readers that see the bytes: a catalog of the members of v0.58.0 spells the same protobuf and
// the same JSON as it did, so the wire admission and the JSON reader count what they counted.
func TestALegacyCatalogSpellsTheBytesOfV058(t *testing.T) {
	for _, shape := range legacyShapes() {
		catalog := legacyCatalog(shape, 3)
		p, err := ToProtoCatalog(catalog)
		if err != nil {
			t.Fatal(err)
		}
		wire, err := proto.MarshalOptions{Deterministic: true}.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		encoded, err := json.Marshal(catalog)
		if err != nil {
			t.Fatal(err)
		}
		if got := shortHash(wire); got != shape.wire {
			t.Errorf("%s: the protobuf is %s, v0.58.0 wrote %s", shape.name, got, shape.wire)
		}
		if got := shortHash(encoded); got != shape.json {
			t.Errorf("%s: the JSON is %s, v0.58.0 wrote %s", shape.name, got, shape.json)
		}
	}
}

// A catalog right at the budget of v0.58.0 (as many types as its walk admitted) is admitted whole: by the walk, by
// ValidateCatalog and by the protobuf round trip. One type more is over the budget, as it was.
func TestACatalogAtTheV058BudgetBoundaryIsAdmitted(t *testing.T) {
	for _, shape := range legacyShapes() {
		fit := (maxDomainNodes*reflectionNodeAllowance - legacyCatalogNodes) / shape.perType
		at := legacyCatalog(shape, fit)
		if err := admission(at); err != nil {
			t.Errorf("%s: %d types, the limit of v0.58.0: %v", shape.name, fit, err)
			continue
		}
		if err := ValidateCatalog(at); err != nil {
			t.Errorf("%s: %d types: ValidateCatalog: %v", shape.name, fit, err)
		}
		if _, err := ToProtoCatalog(at); err != nil {
			t.Errorf("%s: %d types: the protobuf encoding: %v", shape.name, fit, err)
		}
		over := legacyCatalog(shape, fit+1)
		if err := admission(over); ErrorCode(err) != "RESOURCE_LIMIT" {
			t.Errorf("%s: %d types, one over the limit of v0.58.0: %v", shape.name, fit+1, err)
		}
	}
}

// The depth and the bytes that the walk charges are the other budgets that an absent member could touch. A catalog of
// the members of v0.58.0 needs the depth it needed (8, for a native query of string properties) and charges the
// bytes it charged (96).
func TestAnAbsentMemberAddsNoDepthAndNoBytes(t *testing.T) {
	catalog := legacyCatalog(legacyShapes()[1], 1)
	catalog.Types[0].Type = "widgets" // The catalog that was measured, to the byte.
	minimal := -1
	for depth := range 64 {
		b := metadataBudget{depthLimit: depth, nodeLimit: 1 << 40}
		if b.visit(reflect.ValueOf(catalog), 0) == nil {
			minimal = depth
			break
		}
	}
	if minimal != 8 {
		t.Errorf("the catalog needs a depth of %d, v0.58.0 needed 8", minimal)
	}
	b := metadataBudget{depthLimit: 64, nodeLimit: 1 << 40}
	if err := b.visit(reflect.ValueOf(catalog), 0); err != nil {
		t.Fatal(err)
	}
	if b.bytes != 96 {
		t.Errorf("the catalog charges %d bytes, v0.58.0 charged 96", b.bytes)
	}
}

// A member of v0.59.0 that is present is charged like any other, and bounded by the same budget: the rule frees the
// absent, not the new.
func TestAMemberAddedAfterV058IsChargedWhenItIsPresent(t *testing.T) {
	shape := legacyShapes()[0]
	base := walkNodes(t, legacyCatalog(shape, 1))
	for name, edit := range map[string]func(*ResourceType){
		"short names": func(r *ResourceType) { r.ShortNames = []string{"w"} },
		"categories":  func(r *ResourceType) { r.Categories = []string{"all"} },
		"keywords":    func(r *ResourceType) { r.Keywords = []string{"word"} },
		"a presentation, declaring nothing": func(r *ResourceType) {
			r.Presentation = &TypePresentation{}
		},
		"a dry run":    func(r *ResourceType) { r.Capabilities = []Capability{{Operation: OperationCreate, DryRun: true}} },
		"a patch flag": func(r *ResourceType) { r.Capabilities = []Capability{{Operation: OperationCreate, Patch: true}} },
	} {
		catalog := legacyCatalog(shape, 1)
		edit(&catalog.Types[0])
		got := walkNodes(t, catalog)
		without := catalog
		without.Types = []ResourceType{legacyCatalog(shape, 1).Types[0]}
		if name == "a dry run" || name == "a patch flag" {
			// A capability is new content in itself: compare with the same capability without the flag.
			without.Types[0].Capabilities = []Capability{{Operation: OperationCreate}}
			if got <= walkNodes(t, without) {
				t.Errorf("%s: a present flag costs nothing", name)
			}
			continue
		}
		if got <= base {
			t.Errorf("%s: present, it costs %d nodes, as much as absent (%d)", name, got, base)
		}
	}

	request := legacyRequest()
	plain := walkNodes(t, request)
	request.DryRun = true
	if walkNodes(t, request) <= plain {
		t.Error("a dry run on a request costs nothing")
	}
	if walkNodes(t, patchRequest(false)) <= plain {
		t.Error("a patch on a request costs nothing")
	}
	failure := &ResourceOperationError{Code: "CONFLICT", Message: "Changed."}
	absentFields := walkNodes(t, failure)
	failure.Fields = map[string]string{"/a": "Changed."}
	if walkNodes(t, failure) <= absentFields {
		t.Error("the fields of an error cost nothing")
	}

	// A present member is bounded by the same budget: a catalog at the limit, with one list that is present, is over.
	at := legacyCatalog(shape, (maxDomainNodes*reflectionNodeAllowance-legacyCatalogNodes)/shape.perType)
	at.Types[0].Keywords = []string{"a", "b", "c", "d", "e", "f", "g", "h"}
	if err := admission(at); ErrorCode(err) != "RESOURCE_LIMIT" {
		t.Errorf("a catalog at the limit with a present list: %v", err)
	}
}

// An unset member costs nothing whatever shape holds it: a request and an error of the members of v0.58.0 cost what
// they cost.
func TestAnAbsentMemberCostsNothingInARequestOrAnError(t *testing.T) {
	const legacyRequestNodes, legacyErrorNodes = 37, 6
	if got := walkNodes(t, legacyRequest()); got != legacyRequestNodes {
		t.Errorf("a request of the members of v0.58.0: %d nodes, v0.58.0 charged %d", got, legacyRequestNodes)
	}
	if got := walkNodes(t, &ResourceOperationError{Code: "CONFLICT", Message: "Changed."}); got != legacyErrorNodes {
		t.Errorf("an error of the members of v0.58.0: %d nodes, v0.58.0 charged %d", got, legacyErrorNodes)
	}
}

// legacyTypeFields is how many members each type that the walk visits had in SDK v0.58.0. A member added to one
// of them after that is either free while absent (budget:"free-when-absent"), or it is a change of what a catalog
// costs and this table moves with a decision about the budget.
//
//nolint:gochecknoglobals // A table of golden numbers, read by one test.
var legacyTypeFields = map[string]int{
	"action.AffectedFrame": 3, "action.AffectedResource": 5, "action.AffectedScope": 2, "action.Availability": 4,
	"action.Condition": 3, "action.Confirmation": 3, "action.Descriptor": 26, "action.Follows": 4,
	"action.Presentation": 3, "action.ProviderAccess": 1, "action.Schema": 4, "action.SchemaProperty": 10,
	"link.ConnectionKey": 2, "link.KeyCondition": 3, "link.KeyField": 5, "link.KindSpec": 5,
	"v2.AccessRoute": 1, "v2.ActionRequest": 7, "v2.ActivityAction": 6, "v2.ActivityMetric": 5,
	"v2.ActivityPresentation": 6, "v2.ActivityProgress": 6, "v2.AuxiliarySchemaTarget": 3, "v2.Capability": 3,
	"v2.Catalog": 6, "v2.CatalogRequest": 2, "v2.ColumnDefinition": 14, "v2.ConnectionMetadataEntry": 4,
	"v2.ConnectionMetadataError": 2, "v2.ConnectionMetadataObservation": 4, "v2.ConnectionMetadataSnapshot": 7,
	"v2.ConnectionMetadataUpdate": 2, "v2.Count": 2, "v2.Coverage": 3, "v2.DerivedFacts": 3, "v2.DerivedLink": 5,
	"v2.DerivedPart": 3, "v2.Dimension": 3, "v2.EnumerateRequest": 3, "v2.EnvironmentIdentity": 4,
	"v2.FactField": 4, "v2.FactValue": 5, "v2.GetRequest": 3, "v2.HealthCondition": 6, "v2.HistoryPolicy": 3,
	"v2.MutationRequest": 5, "v2.NativeAuthorityHint": 3, "v2.NativeQueryDescriptor": 3,
	"v2.NativeQueryRequest": 5, "v2.ReadTarget": 6, "v2.Record": 6, "v2.Representation": 2,
	"v2.ResourceActionIntent": 2, "v2.ResourceAddress": 5, "v2.ResourceDefinition": 1, "v2.ResourceEvent": 7,
	"v2.ResourceGroup": 5, "v2.ResourceHealth": 5, "v2.ResourceLink": 6, "v2.ResourceNavigationIntent": 5,
	"v2.ResourceOperationError": 4, "v2.ResourceReference": 2, "v2.ResourceType": 17, "v2.SchemaBinding": 7,
	"v2.SchemaDocument": 3, "v2.SchemaDocumentReference": 2, "v2.SchemaDocumentRequest": 2, "v2.SchemaRequest": 3,
	"v2.SchemaTarget": 2, "v2.ScopeConstraint": 3, "v2.ScopeEntry": 2, "v2.ScopeExtractor": 2, "v2.SourcePage": 6,
	"v2.TypeActionTarget": 4,
}

// typesAddedAfterV058 are the types that the walk visits and v0.58.0 did not have. Each is reached only through a
// member that is free while absent, so a catalog that does not use it never meets it.
//
//nolint:gochecknoglobals // A table of golden names, read by one test.
var typesAddedAfterV058 = map[string]bool{
	"v2.TypePresentation": true, "v2.ColumnHint": true, "v2.ConditionsHint": true, "v2.FieldChange": true,
	"v2.StatusCondition": true,
	"v2.ActivityRun":     true, "v2.ActivityPhase": true, "v2.ActivityGroup": true, "v2.ActivityItem": true,
	"action.Accepts": true, "v2.WriteDeclaration": true,
}

// TestEveryMemberAddedAfterV058IsFreeWhenAbsent is the guard of the rule. A member added to a type of the walk that
// is not tagged budget:"free-when-absent" makes the count of untagged members differ from v0.58.0's, and the test
// names it: tag it, or decide that the budget moves.
func TestEveryMemberAddedAfterV058IsFreeWhenAbsent(t *testing.T) {
	seen := map[string]bool{}
	for typ, fields := range metadataFieldPlans {
		if strings.Contains(typ.Name(), "[") {
			continue // The generic event of an action stream: its members are action.Event's.
		}
		name := path.Base(typ.PkgPath()) + "." + typ.Name()
		seen[name] = true
		legacy, existed := legacyTypeFields[name]
		if !existed {
			if !typesAddedAfterV058[name] {
				t.Errorf("%s is a type the walk visits and v0.58.0 did not have: reach it through a member tagged "+
					"budget:%q and list it in typesAddedAfterV058", name, freeWhenAbsentTag)
			}
			continue
		}
		untagged := 0
		for _, field := range fields {
			if !field.freeWhenAbsent {
				untagged++
			}
		}
		if untagged != legacy {
			t.Errorf("%s has %d members that are charged while absent, v0.58.0 had %d: tag a new member "+
				"budget:%q", name, untagged, legacy, freeWhenAbsentTag)
		}
	}
	for name := range legacyTypeFields {
		if !seen[name] {
			t.Errorf("%s is no longer a type the walk visits", name)
		}
	}
}
