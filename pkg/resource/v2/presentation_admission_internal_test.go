package resourcev2

import (
	"encoding/json"
	"reflect"
	"strconv"
	"strings"
	"testing"

	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
)

func minimalCatalog(n int) Catalog {
	c := Catalog{Provider: "p", Revision: "r", Coverage: Coverage{Kind: "complete"}}
	c.Types = make([]ResourceType, n)
	for i := range c.Types {
		c.Types[i] = ResourceType{Type: "t", Representations: []Representation{{ID: "j", Revision: "1"}}}
	}
	return c
}

func admissionNodes(t *testing.T, c Catalog) int {
	t.Helper()
	b := metadataBudget{
		depthLimit: maxDomainDepth * reflectionDepthAllowance, nodeLimit: maxDomainNodes * reflectionNodeAllowance,
	}
	if err := b.visit(reflect.ValueOf(c), 0); err != nil {
		t.Fatal(err)
	}
	return b.nodes
}

// A type that declares no presentation costs the reflection admission nothing for it: the nodes of a catalog without
// blocks are what they were before the member existed. They are what SDK v0.58.0 charged (10, 31 and 52 nodes for 0,
// 1 and 2 minimal types, read off the walk of that tag), so a catalog that was admitted then is admitted still. The
// other members added since are held in admission_legacy_cost_internal_test.go.
func TestAnAbsentPresentationCostsNoAdmissionNodes(t *testing.T) {
	for n, want := range map[int]int{0: 10, 1: 31, 2: 52} {
		if got := admissionNodes(t, minimalCatalog(n)); got != want {
			t.Errorf("%d minimal types cost %d nodes, want %d", n, got, want)
		}
	}
	// The most minimal types that the budget admitted before the member.
	const admittedBefore = (maxDomainNodes*reflectionNodeAllowance - 10) / 21
	if err := admission(minimalCatalog(admittedBefore)); err != nil {
		t.Fatalf("a catalog of %d minimal types was admitted before and is refused now: %v", admittedBefore, err)
	}
}

// presentationJSON is the JSON of a type that declares a presentation, written out so a test can break one member.
func presentationJSON(presentation string) string {
	return `{"type":"t","identityDimensions":[],"queryDimensions":[],"representations":[{"id":"j","revision":"1"}],` +
		`"capabilities":[],"presentation":` + presentation + `}`
}

func catalogJSON(presentation string) string {
	return `{"provider":"p","revision":"r","coverage":{"kind":"complete","paths":[]},"types":[` +
		presentationJSON(`{"group":"ok"}`) + `,` + presentationJSON(presentation) + `]}`
}

func repeatJSON(item string, n int) string {
	return "[" + strings.TrimSuffix(strings.Repeat(item+",", n), ",") + "]"
}

// The raw JSON admission enforces each bound of the presentation as it reads the tokens, before the typed decode
// builds a column, a path, a role map or a string: a document that breaks a bound is refused by the reader alone, in
// a type read on its own and in a catalog.
func TestPresentationJSONBoundsAreEnforcedByTheRawReader(t *testing.T) {
	column := `{"id":"c","title":"T","path":["a"],"cell":"text","priority":0}`
	for _, tc := range []struct {
		name, presentation, code string
	}{
		{"33 columns", `{"columns":` + repeatJSON(column, MaxPresentationColumns+1) + `}`, "RESOURCE_LIMIT"},
		{"65 status words", `{"statusRoles":{` + strings.TrimSuffix(func() string {
			var b strings.Builder
			for i := range MaxPresentationStatusRoles + 1 {
				b.WriteString(`"w` + strconv.Itoa(i) + `":"info",`)
			}
			return b.String()
		}(), ",") + `}}`, "RESOURCE_LIMIT"},
		{"65 read-only paths", `{"readOnlyPaths":` + repeatJSON(`["a"]`, MaxPresentationReadOnlyPaths+1) + `}`,
			"RESOURCE_LIMIT"},
		{"a path of 17 segments", `{"statusField":` + repeatJSON(`"k"`, MaxFieldPathSegments+1) + `}`, "RESOURCE_LIMIT"},
		{"a column path of 17 segments", `{"columns":[{"id":"c","title":"T","path":` +
			repeatJSON(`"k"`, MaxFieldPathSegments+1) + `,"cell":"text","priority":0}]}`, "RESOURCE_LIMIT"},
		{"a segment of 257 bytes", `{"createdField":["` + strings.Repeat("s", MaxFieldPathSegmentBytes+1) + `"]}`,
			"RESOURCE_LIMIT"},
		{"a group of 65 bytes", `{"group":"` + strings.Repeat("g", MaxPresentationGroupBytes+1) + `"}`, "RESOURCE_LIMIT"},
		{"a column id of 65 bytes", `{"columns":[{"id":"` + strings.Repeat("i", MaxColumnIDBytes+1) +
			`","title":"T","path":["a"],"cell":"text","priority":0}]}`, "RESOURCE_LIMIT"},
		{"a status word of 129 bytes", `{"statusRoles":{"` + strings.Repeat("w", MaxStatusWordBytes+1) + `":"info"}}`,
			"RESOURCE_LIMIT"},
		{"a condition member of 257 bytes", `{"conditionsField":{"path":["a"],"type":"t","status":"s","reason":"` +
			strings.Repeat("m", MaxFieldPathSegmentBytes+1) + `"}}`, "RESOURCE_LIMIT"},
		{"an unknown member", `{"sparkle":true}`, "INVALID_REQUEST"},
		{"an unknown column member", `{"columns":[{"id":"c","title":"T","path":["a"],"cell":"text","priority":0,"w":1}]}`,
			"INVALID_REQUEST"},
		{"a repeated member", `{"group":"a","group":"b"}`, "INVALID_REQUEST"},
		{"a null member", `{"columns":null}`, "INVALID_REQUEST"},
		{"a segment that is not a string", `{"statusField":["a",1]}`, "INVALID_REQUEST"},
		{"a column that is not an object", `{"columns":["a"]}`, "INVALID_REQUEST"},
		{"a block that is not an object", `[]`, "INVALID_REQUEST"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for name, document := range map[string]string{
				"a type read on its own": presentationJSON(tc.presentation),
				"a type in a catalog":    catalogJSON(tc.presentation),
			} {
				_, err := readJSON([]byte(document), MaxMessageBytes, jsonReadDomain)
				if got := ErrorCode(err); got != tc.code {
					t.Errorf("%s: the raw reader answered %q (%v), want %s", name, got, err, tc.code)
				}
			}
		})
	}
	column2 := `{"id":"c","title":"T","path":["a"],"cell":"text","priority":1,"description":"d"}`
	good := `{"columns":` + repeatJSON(column2, MaxPresentationColumns) + `,"createdField":["a"],"statusField":["s"],` +
		`"statusRoles":{"Ready":"healthy"},"conditionsField":{"path":["c"],"type":"t","status":"s"},` +
		`"readOnlyPaths":[["a"]],"group":"g","list":"none"}`
	for _, document := range []string{presentationJSON(good), catalogJSON(good), presentationJSON(`{}`)} {
		if _, err := readJSON([]byte(document), MaxMessageBytes, jsonReadDomain); err != nil {
			t.Errorf("a presentation inside its bounds was refused by the raw reader: %v", err)
		}
	}
}

// A member of another object that is called presentation is not a type's presentation: the raw reader leaves it to
// the typed decode, which refuses what it does not know.
func TestPresentationJSONRawReaderOnlyReadsTheMemberOfAType(t *testing.T) {
	document := `{"provider":"p","revision":"r","coverage":{"kind":"complete","paths":[]},"types":[],"presentation":[1,2]}`
	var out Catalog
	if err := json.Unmarshal([]byte(document), &out); err == nil {
		t.Fatal("a catalog with a member it does not know was accepted")
	}
}

// A host that reads a catalog keeps it when one type's presentation breaks a rule: the block is dropped, the type and
// the others stay, and the count says how many blocks were dropped. An author is held to the rules strictly.
func TestAHostDropsAnInvalidPresentationAndKeepsTheCatalog(t *testing.T) {
	catalog := presentationCatalog(fullPresentation())
	catalog.Types = append(catalog.Types, catalog.Types[0], catalog.Types[0])
	catalog.Types[2].Type, catalog.Types[3].Type = "gizmos", "sprockets"
	wire, err := ToProtoCatalog(catalog)
	if err != nil {
		t.Fatal(err)
	}
	wire.Types[0].Presentation.Columns[0].Cell = "sparkline"
	wire.Types[2].Presentation.StatusField.Segments = []string{"status", "*"}
	// The blocks of "widgets" and "gizmos" are dropped; the block of "sprockets" and the type without one are kept.
	got, err := FromProtoCatalog(wire)
	if err != nil {
		t.Fatalf("the catalog was refused whole: %v", err)
	}
	if got.Dropped.Presentation != 2 {
		t.Errorf("dropped presentations = %d, want 2", got.Dropped.Presentation)
	}
	if got.Types[0].Presentation != nil || got.Types[2].Presentation != nil {
		t.Errorf("an invalid block was kept: %#v, %#v", got.Types[0].Presentation, got.Types[2].Presentation)
	}
	if !reflect.DeepEqual(got.Types[3].Presentation, fullPresentation()) {
		t.Errorf("a valid block was changed: %#v", got.Types[3].Presentation)
	}
	if got.Types[0].Type != "widgets" || len(got.Types) != 4 {
		t.Errorf("the types changed: %d", len(got.Types))
	}
	// The same message with every block valid drops none.
	clean, err := FromProtoCatalog(mustProtoCatalog(t, presentationCatalog(fullPresentation())))
	if err != nil || clean.Dropped.Presentation != 0 {
		t.Errorf("a valid catalog dropped %d (%v)", clean.Dropped.Presentation, err)
	}
	// The count is never encoded.
	got.Dropped.Presentation = 5
	again, err := ToProtoCatalog(got)
	if err != nil {
		t.Fatal(err)
	}
	back, err := FromProtoCatalog(again)
	if err != nil || back.Dropped.Presentation != 0 {
		t.Errorf("the count crossed the wire: %d (%v)", back.Dropped.Presentation, err)
	}
	// An author who declares the same breach is refused, with the code of the rule.
	broken := presentationCatalog(fullPresentation())
	broken.Types[0].Presentation.Columns[0].Cell = "sparkline"
	if err = ValidateAuthoredCatalog(broken); ErrorCode(err) != "INVALID_REQUEST" {
		t.Errorf("an author was not refused: %v", err)
	}
	if _, err = ToProtoCatalog(broken); ErrorCode(err) != "INVALID_REQUEST" {
		t.Errorf("a catalog with an invalid block was encoded: %v", err)
	}
}

func mustProtoCatalog(t *testing.T, c Catalog) *resourcepb.Catalog {
	t.Helper()
	wire, err := ToProtoCatalog(c)
	if err != nil {
		t.Fatal(err)
	}
	return wire
}

// A block that has more entries than a bound is dropped as an invalid one is: the count is checked before the list
// is built, and the catalog stays.
func TestAHostDropsAPresentationThatBreaksACountBound(t *testing.T) {
	wire := mustProtoCatalog(t, presentationCatalog(fullPresentation()))
	block := wire.GetTypes()[0].GetPresentation()
	for len(block.GetColumns()) <= MaxPresentationColumns {
		block.Columns = append(block.Columns, &resourcepb.ColumnHint{
			Id: "x" + strconv.Itoa(len(block.GetColumns())), Title: "T",
			Path: &resourcepb.FieldPath{Segments: []string{"a"}}, Cell: "text",
		})
	}
	got, err := FromProtoCatalog(wire)
	if err != nil || got.Dropped.Presentation != 1 || got.Types[0].Presentation != nil {
		t.Fatalf("dropped %d, presentation %v, err %v", got.Dropped.Presentation, got.Types[0].Presentation, err)
	}
}

// A path segment is one literal key. A name that a reader that walks objects by property name would read from the
// prototype is refused, and so is every Unicode control and format character in any presentation text, whatever the
// existing members of a type accept.
func TestPresentationRefusesPrototypeKeysAndControlCharacters(t *testing.T) {
	for _, segment := range []string{"__proto__", "constructor", "prototype"} {
		for name, mutate := range map[string]func(p *TypePresentation){
			"a column path":    func(p *TypePresentation) { p.Columns[0].Path = FieldPath{"spec", segment} },
			"the status field": func(p *TypePresentation) { p.StatusField = FieldPath{segment} },
			"a read-only path": func(p *TypePresentation) {
				p.ReadOnlyPaths = append(p.ReadOnlyPaths, FieldPath{"a", segment})
			},
			"a condition name":  func(p *TypePresentation) { p.ConditionsField.Reason = segment },
			"the conditions":    func(p *TypePresentation) { p.ConditionsField.Path = FieldPath{segment} },
			"the created field": func(p *TypePresentation) { p.CreatedField = FieldPath{segment} },
		} {
			p := fullPresentation()
			mutate(p)
			if ErrorCode(p.Validate()) != "INVALID_REQUEST" {
				t.Errorf("%s %q was accepted", name, segment)
			}
		}
	}
	// A key that only contains one of the names is a key.
	contains := fullPresentation()
	contains.Columns[0].Path = FieldPath{"constructors", "my__proto__", "prototype.x"}
	if err := contains.Validate(); err != nil {
		t.Errorf("a key that only contains the name was refused: %v", err)
	}
	for name, character := range map[string]string{
		"a C1 control (next line)":       "\u0085",
		"a C0 control":                   "\u0007",
		"a bidirectional override":       "\u202e",
		"a zero-width space":             "\u200b",
		"a zero-width joiner":            "\u200d",
		"a bidirectional isolate":        "\u2066",
		"a soft hyphen":                  "\u00ad",
		"a line separator":               "\u2028",
		"a paragraph separator":          "\u2029",
		"a byte order mark":              "\ufeff",
		"a tag character":                "\U000e0041",
		"a delete character":             "\u007f",
		"an application program command": "\u009f",
	} {
		for field, mutate := range map[string]func(p *TypePresentation, text string){
			"a column title":       func(p *TypePresentation, s string) { p.Columns[0].Title = "T" + s },
			"a column description": func(p *TypePresentation, s string) { p.Columns[1].Description = "d" + s },
			"a column id":          func(p *TypePresentation, s string) { p.Columns[0].ID = "i" + s },
			"the group":            func(p *TypePresentation, s string) { p.Group = "g" + s },
			"a status word": func(p *TypePresentation, s string) {
				p.StatusRoles["Ready"+s] = StatusRoleInfo
			},
			"a path segment":   func(p *TypePresentation, s string) { p.StatusField = FieldPath{"a" + s} },
			"a condition name": func(p *TypePresentation, s string) { p.ConditionsField.Message = "m" + s },
		} {
			p := fullPresentation()
			mutate(p, character)
			if ErrorCode(p.Validate()) != "INVALID_REQUEST" {
				t.Errorf("%s in %s was accepted", name, field)
			}
		}
	}
	// A plain space is text: a title and a status word are words a person reads.
	spaced := fullPresentation()
	spaced.Columns[0].Title = "Ready replicas"
	spaced.StatusRoles["Not Ready"] = StatusRoleAttention
	if err := spaced.Validate(); err != nil {
		t.Errorf("a plain space was refused: %v", err)
	}
}
