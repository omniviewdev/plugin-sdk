package resourcev2

import (
	"encoding/json"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
)

// fullPresentation declares every member once.
func fullPresentation() *TypePresentation {
	return &TypePresentation{
		Columns: []ColumnHint{
			{ID: "state", Title: "State", Path: FieldPath{"status", "phase"}, Cell: CellKindStatus},
			{ID: "size", Title: "Size", Path: FieldPath{"spec", "size"}, Cell: CellKindNumber, Priority: 1,
				Description: "How big the widget is."},
			{ID: "made", Title: "Made", Path: FieldPath{"metadata", "created"}, Cell: CellKindAge},
		},
		CreatedField: FieldPath{"metadata", "created"},
		StatusField:  FieldPath{"status", "phase"},
		StatusRoles: map[string]string{
			"Ready":   StatusRoleHealthy,
			"Broken":  StatusRoleError,
			"Waiting": StatusRoleProgress,
		},
		ConditionsField: &ConditionsHint{
			Path: FieldPath{"status", "conditions"}, Type: "type", Status: "status", Reason: "reason",
			Message: "message", Time: "changed",
		},
		ReadOnlyPaths: []FieldPath{{"metadata", "version"}, {"status"}},
		Group:         "custom",
		List:          ListModeNone,
	}
}

func presentationCatalog(p *TypePresentation) Catalog {
	c := goldenCatalog()
	c.Types[0].Presentation = p
	return c
}

func pathOf(n int) FieldPath {
	path := make(FieldPath, n)
	for i := range path {
		path[i] = "k" + strconv.Itoa(i)
	}
	return path
}

func TestPresentationValidateAcceptsADeclarationAtItsBounds(t *testing.T) {
	if err := (*TypePresentation)(nil).Validate(); err != nil {
		t.Fatalf("a nil declaration declares nothing: %v", err)
	}
	if err := (&TypePresentation{}).Validate(); err != nil {
		t.Fatalf("an empty declaration declares nothing: %v", err)
	}
	if err := fullPresentation().Validate(); err != nil {
		t.Fatal(err)
	}
	atBounds := &TypePresentation{
		StatusRoles: map[string]string{},
		Group:       strings.Repeat("g", MaxPresentationGroupBytes),
		CreatedField: FieldPath{
			strings.Repeat("s", MaxFieldPathSegmentBytes),
		},
		StatusField: pathOf(MaxFieldPathSegments),
	}
	for i := range MaxPresentationColumns {
		atBounds.Columns = append(atBounds.Columns, ColumnHint{
			ID: strings.Repeat(
				"c",
				MaxColumnIDBytes-2,
			) + strconv.Itoa(
				10+i,
			), Title: strings.Repeat("t", MaxColumnTitleBytes),
			Path: FieldPath{"a"}, Cell: CellKindText, Description: strings.Repeat("d", MaxColumnDescriptionBytes),
		})
	}
	for i := range MaxPresentationStatusRoles {
		atBounds.StatusRoles[strings.Repeat("w", MaxStatusWordBytes-3)+strconv.Itoa(100+i)] = StatusRoleInfo
	}
	for i := range MaxPresentationReadOnlyPaths {
		atBounds.ReadOnlyPaths = append(atBounds.ReadOnlyPaths, FieldPath{"p" + strconv.Itoa(i)})
	}
	if err := atBounds.Validate(); err != nil {
		t.Fatalf("a declaration at every bound is valid: %v", err)
	}
	if err := ValidateAuthoredCatalog(presentationCatalog(atBounds)); err != nil {
		t.Fatalf("and so is the catalog that holds it: %v", err)
	}
}

func TestPresentationValidateRefusesWhatBreaksARule(t *testing.T) {
	const invalidCode, limitCode = "INVALID_REQUEST", "RESOURCE_LIMIT"
	for _, tc := range []struct {
		name   string
		mutate func(p *TypePresentation)
		code   string
	}{
		{"a path of 17 segments", func(p *TypePresentation) { p.StatusField = pathOf(MaxFieldPathSegments + 1) }, limitCode},
		{"a segment of 257 bytes", func(p *TypePresentation) {
			p.CreatedField = FieldPath{strings.Repeat("s", MaxFieldPathSegmentBytes+1)}
		}, limitCode},
		{"a wildcard segment", func(p *TypePresentation) { p.Columns[0].Path = FieldPath{"status", "*"} }, invalidCode},
		{"a wildcard inside a segment", func(p *TypePresentation) { p.Columns[0].Path = FieldPath{"sta*"} }, invalidCode},
		{"a filter segment", func(p *TypePresentation) { p.Columns[0].Path = FieldPath{"items", "?(@.a==1)"} }, invalidCode},
		{"a bracket index segment", func(p *TypePresentation) { p.Columns[0].Path = FieldPath{"items[0]"} }, invalidCode},
		{"a numeric index segment", func(p *TypePresentation) { p.Columns[0].Path = FieldPath{"items", "0"} }, invalidCode},
		{"an empty segment", func(p *TypePresentation) { p.StatusField = FieldPath{"status", ""} }, invalidCode},
		{"a segment with a control character", func(p *TypePresentation) {
			p.StatusField = FieldPath{"sta\ntus"}
		}, invalidCode},
		{"a segment that is not UTF-8", func(p *TypePresentation) { p.StatusField = FieldPath{"\xff"} }, invalidCode},
		{"a column without a path", func(p *TypePresentation) { p.Columns[0].Path = nil }, invalidCode},
		{"an unknown cell kind", func(p *TypePresentation) { p.Columns[1].Cell = "sparkline" }, invalidCode},
		{"no cell kind", func(p *TypePresentation) { p.Columns[1].Cell = "" }, invalidCode},
		{"a status column with no roles", func(p *TypePresentation) { p.StatusRoles = nil }, invalidCode},
		{"a status column with empty roles", func(p *TypePresentation) { p.StatusRoles = map[string]string{} }, invalidCode},
		{"a role outside the seven", func(p *TypePresentation) { p.StatusRoles["Ready"] = "fine" }, invalidCode},
		{"a role in another case", func(p *TypePresentation) { p.StatusRoles["Ready"] = "Healthy" }, invalidCode},
		{"duplicate column ids", func(p *TypePresentation) { p.Columns[2].ID = p.Columns[0].ID }, invalidCode},
		{"33 columns", func(p *TypePresentation) {
			for len(p.Columns) <= MaxPresentationColumns {
				p.Columns = append(p.Columns, ColumnHint{
					ID: "extra" + strconv.Itoa(len(p.Columns)), Title: "T", Path: FieldPath{"a"}, Cell: CellKindText,
				})
			}
		}, limitCode},
		{"a column id of 65 bytes", func(p *TypePresentation) {
			p.Columns[0].ID = strings.Repeat("i", MaxColumnIDBytes+1)
		}, limitCode},
		{"an empty column id", func(p *TypePresentation) { p.Columns[0].ID = "" }, invalidCode},
		{"a column title of 65 bytes", func(p *TypePresentation) {
			p.Columns[0].Title = strings.Repeat("t", MaxColumnTitleBytes+1)
		}, limitCode},
		{"an empty column title", func(p *TypePresentation) { p.Columns[0].Title = "" }, invalidCode},
		{"a column description of 257 bytes", func(p *TypePresentation) {
			p.Columns[1].Description = strings.Repeat("d", MaxColumnDescriptionBytes+1)
		}, limitCode},
		{"a priority of 2", func(p *TypePresentation) { p.Columns[0].Priority = 2 }, invalidCode},
		{"a negative priority", func(p *TypePresentation) { p.Columns[0].Priority = -1 }, invalidCode},
		{"a group of 65 bytes", func(p *TypePresentation) {
			p.Group = strings.Repeat("g", MaxPresentationGroupBytes+1)
		}, limitCode},
		{"a group with a control character", func(p *TypePresentation) { p.Group = "a\tb" }, invalidCode},
		{"an unknown list mode", func(p *TypePresentation) { p.List = "all" }, invalidCode},
		{"65 status words", func(p *TypePresentation) {
			for i := range MaxPresentationStatusRoles + 1 {
				p.StatusRoles["word"+strconv.Itoa(i)] = StatusRoleInfo
			}
		}, limitCode},
		{"a status word of 129 bytes", func(p *TypePresentation) {
			p.StatusRoles[strings.Repeat("w", MaxStatusWordBytes+1)] = StatusRoleInfo
		}, limitCode},
		{"an empty status word", func(p *TypePresentation) { p.StatusRoles[""] = StatusRoleInfo }, invalidCode},
		{"65 read-only paths", func(p *TypePresentation) {
			p.ReadOnlyPaths = nil
			for i := range MaxPresentationReadOnlyPaths + 1 {
				p.ReadOnlyPaths = append(p.ReadOnlyPaths, FieldPath{"p" + strconv.Itoa(i)})
			}
		}, limitCode},
		{"a repeated read-only path", func(p *TypePresentation) {
			p.ReadOnlyPaths = append(p.ReadOnlyPaths, FieldPath{"status"})
		}, invalidCode},
		{"an empty read-only path", func(p *TypePresentation) {
			p.ReadOnlyPaths = append(p.ReadOnlyPaths, FieldPath{})
		}, invalidCode},
		{"conditions with no path", func(p *TypePresentation) { p.ConditionsField.Path = nil }, invalidCode},
		{"conditions with no type member", func(p *TypePresentation) { p.ConditionsField.Type = "" }, invalidCode},
		{"a condition member that is a wildcard", func(p *TypePresentation) { p.ConditionsField.Reason = "*" }, invalidCode},
		{"one condition member named twice", func(p *TypePresentation) {
			p.ConditionsField.Message = p.ConditionsField.Reason
		}, invalidCode},
		{"a condition member of 257 bytes", func(p *TypePresentation) {
			p.ConditionsField.Time = strings.Repeat("m", MaxFieldPathSegmentBytes+1)
		}, limitCode},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := fullPresentation()
			tc.mutate(p)
			err := p.Validate()
			if err == nil {
				t.Fatal("the declaration was accepted")
			}
			if got := ErrorCode(err); got != tc.code {
				t.Errorf("code = %s, want %s (%v)", got, tc.code, err)
			}
			if catalogErr := ValidateAuthoredCatalog(presentationCatalog(p)); ErrorCode(catalogErr) != tc.code {
				t.Errorf("the catalog that holds it: %v, want code %s", catalogErr, tc.code)
			}
		})
	}
}

func TestPresentationFeatureIsAValidTrait(t *testing.T) {
	if err := ValidateFeatures(FeatureSet{Traits: []Feature{FeatureTypePresentation, FeaturePresentation}}); err != nil {
		t.Fatalf("typePresentation and the earlier presentation trait are two traits: %v", err)
	}
	if FeatureTypePresentation == FeaturePresentation {
		t.Fatal("the new trait reuses the name of the earlier one")
	}
}

func TestPresentationRoundTripsThroughTheWire(t *testing.T) {
	for _, tc := range []struct {
		name string
		p    *TypePresentation
	}{
		{"a full declaration", fullPresentation()},
		{"an empty declaration", &TypePresentation{}},
		{"none", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wire, err := ToProtoCatalog(presentationCatalog(tc.p))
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
			if !reflect.DeepEqual(got.Types[0].Presentation, tc.p) {
				t.Errorf("presentation = %#v, want %#v", got.Types[0].Presentation, tc.p)
			}
			if got.Types[1].Presentation != nil {
				t.Errorf("a type that declares none gained %#v", got.Types[1].Presentation)
			}
		})
	}
}

func TestPresentationEncodingOwnsItsStorage(t *testing.T) {
	p := fullPresentation()
	wire, err := ToProtoCatalog(presentationCatalog(p))
	if err != nil {
		t.Fatal(err)
	}
	p.Columns[0].Path[0] = "edited"
	p.StatusField[0] = "edited"
	p.ReadOnlyPaths[0][0] = "edited"
	p.ConditionsField.Path[0] = "edited"
	p.StatusRoles["Ready"] = StatusRoleError
	got, err := FromProtoCatalog(wire)
	if err != nil {
		t.Fatal(err)
	}
	if want := fullPresentation(); !reflect.DeepEqual(got.Types[0].Presentation, want) {
		t.Errorf("an edit of the declaration reached the encoded catalog: %#v", got.Types[0].Presentation)
	}
	decoded := got.Types[0].Presentation
	decoded.Columns[0].Path[0] = "edited again"
	again, err := FromProtoCatalog(wire)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(again.Types[0].Presentation, fullPresentation()) {
		t.Errorf("an edit of the decoded declaration reached the encoded catalog")
	}
}

// A message from the wire is held to the same bounds, and a count over a bound is
// refused before the list it counts is built. A host that reads one that breaks a
// bound drops that block, and keeps the catalog.
func TestPresentationFromTheWireIsHeldToItsBounds(t *testing.T) {
	good, err := ToProtoCatalog(presentationCatalog(fullPresentation()))
	if err != nil {
		t.Fatal(err)
	}
	segments := func(n int) *resourcepb.FieldPath {
		path := &resourcepb.FieldPath{}
		for i := range n {
			path.Segments = append(path.Segments, "k"+strconv.Itoa(i))
		}
		return path
	}
	for _, tc := range []struct {
		name   string
		mutate func(p *resourcepb.TypePresentation)
	}{
		{"33 columns", func(p *resourcepb.TypePresentation) {
			for len(p.GetColumns()) <= MaxPresentationColumns {
				p.Columns = append(p.Columns, &resourcepb.ColumnHint{
					Id: "x" + strconv.Itoa(len(p.GetColumns())), Title: "T", Path: segments(1), Cell: "text",
				})
			}
		}},
		{"a path of 17 segments", func(p *resourcepb.TypePresentation) {
			p.StatusField = segments(MaxFieldPathSegments + 1)
		}},
		{"65 read-only paths", func(p *resourcepb.TypePresentation) {
			p.ReadOnlyPaths = nil
			for range MaxPresentationReadOnlyPaths + 1 {
				p.ReadOnlyPaths = append(p.ReadOnlyPaths, segments(1))
			}
		}},
		{"65 status words", func(p *resourcepb.TypePresentation) {
			for i := range MaxPresentationStatusRoles + 1 {
				p.StatusRoles = append(p.StatusRoles, &resourcepb.StatusRole{Word: "w" + strconv.Itoa(i), Role: StatusRoleInfo})
			}
		}},
		{"a status word twice", func(p *resourcepb.TypePresentation) {
			word := p.GetStatusRoles()[0].GetWord()
			p.StatusRoles = append(p.StatusRoles, &resourcepb.StatusRole{Word: word, Role: StatusRoleInfo})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wire, isCatalog := proto.Clone(good).(*resourcepb.Catalog)
			if !isCatalog {
				t.Fatal("clone is not a catalog")
			}
			tc.mutate(wire.GetTypes()[0].GetPresentation())
			got, decodeErr := FromProtoCatalog(wire)
			if decodeErr != nil {
				t.Fatalf("the catalog was refused whole: %v", decodeErr)
			}
			if got.Types[0].Presentation != nil || got.Dropped.Presentation != 1 {
				t.Fatalf("the block was kept (%v) or not counted (%d)", got.Types[0].Presentation, got.Dropped.Presentation)
			}
		})
	}
}

// replacePresentationMember sets one member of the presentation in an encoded type to the JSON in replacement, or
// to null, and the whole presentation to null when path is empty.
func replacePresentationMember(t *testing.T, typeJSON []byte, path, replacement string) []byte {
	t.Helper()
	var object map[string]any
	if unmarshalErr := json.Unmarshal(typeJSON, &object); unmarshalErr != nil {
		t.Fatal(unmarshalErr)
	}
	presentation, isObject := object["presentation"].(map[string]any)
	if !isObject {
		t.Fatal("the encoded type has no presentation")
	}
	switch {
	case path == "" && replacement == "null":
		object["presentation"] = nil
	case replacement == "null":
		presentation[path] = nil
	default:
		var value any
		if unmarshalErr := json.Unmarshal([]byte(replacement), &value); unmarshalErr != nil {
			t.Fatal(unmarshalErr)
		}
		presentation[path] = value
	}
	out, marshalErr := json.Marshal(object)
	if marshalErr != nil {
		t.Fatal(marshalErr)
	}
	return out
}

func TestPresentationJSONIsStrict(t *testing.T) {
	catalog := presentationCatalog(fullPresentation())
	encoded, err := json.Marshal(catalog)
	if err != nil {
		t.Fatal(err)
	}
	var decoded Catalog
	if err = json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(decoded.Types[0].Presentation, catalog.Types[0].Presentation) {
		t.Errorf("presentation = %#v", decoded.Types[0].Presentation)
	}
	typeJSON, err := json.Marshal(catalog.Types[0])
	if err != nil {
		t.Fatal(err)
	}
	withMember := func(path, replacement string) []byte {
		t.Helper()
		return replacePresentationMember(t, typeJSON, path, replacement)
	}
	for _, tc := range []struct {
		name string
		data []byte
	}{
		{"an unknown member", withMember("sparkle", `true`)},
		{"a null block", withMember("", "null")},
		{"null columns", withMember("columns", "null")},
		{"null status roles", withMember("statusRoles", "null")},
		{"a column with an unknown member", withMember("columns",
			`[{"id":"a","title":"A","path":["a"],"cell":"text","priority":0,"width":3}]`)},
		{"a condition hint with an unknown member", withMember("conditionsField",
			`{"path":["a"],"type":"t","status":"s","extra":"x"}`)},
		{"a condition hint with no type", withMember("conditionsField", `{"path":["a"],"status":"s"}`)},
		{"an invalid path", withMember("statusField", `["a","*"]`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out ResourceType
			if unmarshalErr := json.Unmarshal(tc.data, &out); unmarshalErr == nil {
				t.Fatalf("the type was accepted: %#v", out.Presentation)
			}
		})
	}
	duplicate := strings.Replace(string(typeJSON), `"group":"custom"`, `"group":"custom","group":"other"`, 1)
	var out ResourceType
	if unmarshalErr := json.Unmarshal([]byte(duplicate), &out); unmarshalErr == nil {
		t.Error("a repeated member was accepted")
	}
}

func TestPresentationRoleAndCellSetsAreClosed(t *testing.T) {
	roles := []string{
		StatusRoleHealthy, StatusRoleRunning, StatusRoleProgress, StatusRoleAttention, StatusRoleError,
		StatusRoleStopped, StatusRoleInfo,
	}
	for _, role := range roles {
		p := &TypePresentation{StatusRoles: map[string]string{"word": role}}
		if err := p.Validate(); err != nil {
			t.Errorf("role %s: %v", role, err)
		}
	}
	for _, cell := range []CellKind{
		CellKindText, CellKindNumber, CellKindBool, CellKindAge, CellKindTime, CellKindStatus,
	} {
		p := &TypePresentation{
			StatusRoles: map[string]string{"word": StatusRoleInfo},
			Columns:     []ColumnHint{{ID: "c", Title: "C", Path: FieldPath{"a"}, Cell: cell}},
		}
		if err := p.Validate(); err != nil {
			t.Errorf("cell %s: %v", cell, err)
		}
	}
}

func TestAPresentationWithALeavingFieldIsReadBackAndOwnedByItsClone(t *testing.T) {
	original := fullPresentation()
	original.LeavingField = FieldPath{"metadata", "deletionTimestamp"}
	encoded, err := json.Marshal(presentationCatalog(original))
	if err != nil {
		t.Fatal(err)
	}
	var decoded Catalog
	if err = json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(decoded.Types[0].Presentation.LeavingField, original.LeavingField) {
		t.Errorf("read back %v", decoded.Types[0].Presentation.LeavingField)
	}

	clone := original.Clone()
	original.LeavingField[0] = "changed"
	if clone.LeavingField[0] != "metadata" {
		t.Errorf("the clone shares the path: %v", clone.LeavingField)
	}
}
