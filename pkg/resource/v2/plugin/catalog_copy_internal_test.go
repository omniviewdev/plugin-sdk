package plugin

import (
	"testing"

	"github.com/stretchr/testify/require"

	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
	"github.com/omniviewdev/plugin-sdk/pkg/link"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

func sampleTransportCatalog() resourcev2.Catalog {
	vals := []string{"a", "b"}
	empty := []string{}
	required := []string{"name"}
	return resourcev2.Catalog{
		Provider:       "p",
		Revision:       "r1",
		Coverage:       resourcev2.Coverage{Kind: "partial", Paths: []string{"/x"}, Reason: "why"},
		Dropped:        resourcev2.DroppedDeclarations{Presentation: 2},
		KeyKinds:       []link.KindSpec{{Name: "p.kind"}},
		ConnectionKeys: []link.ConnectionKey{{Kind: "k", Value: "v"}},
		Types: []resourcev2.ResourceType{
			{
				Type:               "t1",
				IdentityDimensions: []resourcev2.Dimension{{Name: "ns"}},
				QueryDimensions:    []resourcev2.Dimension{{Name: "q"}, {Name: "r", AllowEmpty: true}},
				Representations:    []resourcev2.Representation{{ID: "json", Revision: "1"}},
				Capabilities: []resourcev2.Capability{
					{Operation: resourcev2.OperationGet, Scope: resourcev2.QueryScope{
						{Dimension: "q", Match: resourcev2.ScopeOneOf, Values: &vals},
						{Dimension: "r", Match: resourcev2.ScopeOneOf, Values: &empty},
						{Dimension: "s", Match: resourcev2.ScopeAny},
					}},
					{Operation: resourcev2.OperationEnumerate},
					{Operation: resourcev2.OperationDelete, Scope: resourcev2.QueryScope{}},
				},
				NativeQueries: []resourcev2.NativeQueryDescriptor{
					{Language: "l", InputSchema: sdkaction.Schema{Required: required}},
				},
				NativeAuthorityHint: &resourcev2.NativeAuthorityHint{Scheme: "s", ID: "i"},
				Facts:               []resourcev2.FactField{{Name: "f"}},
				Links:               []string{"owns"},
				Environment:         []resourcev2.EnvironmentIdentity{{Scheme: "s", ID: "i"}},
				History:             &resourcev2.HistoryPolicy{WithholdLabelValues: []string{"owner"}},
				Presentation: &resourcev2.TypePresentation{
					Columns: []resourcev2.ColumnHint{
						{ID: "c", Title: "C", Path: resourcev2.FieldPath{"a", "b"}, Cell: resourcev2.CellKindStatus},
					},
					CreatedField:    resourcev2.FieldPath{"m", "created"},
					StatusField:     resourcev2.FieldPath{},
					StatusRoles:     map[string]string{"Ready": resourcev2.StatusRoleHealthy},
					ConditionsField: &resourcev2.ConditionsHint{Path: resourcev2.FieldPath{"s", "c"}, Type: "t", Status: "s"},
					ReadOnlyPaths:   []resourcev2.FieldPath{{"x"}, {"y", "z"}},
				},
				Keys: []link.KeyField{
					{Kind: "k", Path: "a", When: &link.KeyCondition{Path: "kind", Values: []string{"X", "Y"}}},
					{Kind: "k", Path: "b"},
				},
				ShortNames: []string{"t", "tt"},
				Categories: []string{"all"},
				Keywords:   []string{"kw", "other"},
			},
			{Type: "t2", Representations: []resourcev2.Representation{}, Facts: []resourcev2.FactField{}},
		},
	}
}

func TestCloneTransportCatalogPreservesValueAndNilEmpty(t *testing.T) {
	in := sampleTransportCatalog()
	out := cloneTransportCatalog(in)
	require.Equal(t, in, out)

	t2 := out.Types[1]
	require.Nil(t, t2.IdentityDimensions)
	require.Nil(t, t2.Capabilities)
	require.NotNil(t, t2.Representations)
	require.Empty(t, t2.Representations)
	require.NotNil(t, t2.Facts)
	require.Nil(t, t2.Keys)
	require.Nil(t, t2.ShortNames)
	require.Nil(t, t2.Categories)
	require.Nil(t, t2.Keywords)
	require.Nil(t, t2.History)
	require.Nil(t, t2.Presentation)

	c := out.Types[0].Capabilities
	require.Nil(t, c[1].Scope)
	require.NotNil(t, c[2].Scope)
	require.NotNil(t, c[0].Scope[1].Values)
	require.Empty(t, *c[0].Scope[1].Values)
	require.Nil(t, c[0].Scope[2].Values)

	empty := cloneTransportCatalog(resourcev2.Catalog{})
	require.Nil(t, empty.Types)
	require.Nil(t, empty.KeyKinds)
	got := cloneTransportCatalog(resourcev2.Catalog{Types: []resourcev2.ResourceType{}})
	require.NotNil(t, got.Types)
}

func TestCloneTransportCatalogIsDeeplyIndependent(t *testing.T) {
	in := sampleTransportCatalog()
	out := cloneTransportCatalog(in)
	want := sampleTransportCatalog()

	src := &in.Types[0]
	in.Provider = "mut"
	in.Coverage.Paths[0] = "mut"
	in.KeyKinds[0].Name = "mut"
	in.ConnectionKeys[0].Value = "mut"
	src.IdentityDimensions[0].Name = "mut"
	src.QueryDimensions[1].Name = "mut"
	src.Representations[0].ID = "mut"
	src.Capabilities[0].Scope[0].Dimension = "mut"
	(*src.Capabilities[0].Scope[0].Values)[0] = "mut"
	src.NativeQueries[0].InputSchema.Required[0] = "mut"
	src.NativeAuthorityHint.ID = "mut"
	src.Facts[0].Name = "mut"
	src.Links[0] = "mut"
	src.Environment[0].ID = "mut"
	src.History.WithholdLabelValues[0] = "mut"
	src.Presentation.Columns[0].Path[0] = "mut"
	src.Presentation.CreatedField[0] = "mut"
	src.Presentation.StatusRoles["Ready"] = "mut"
	src.Presentation.ConditionsField.Path[0] = "mut"
	src.Presentation.ConditionsField.Type = "mut"
	src.Presentation.ReadOnlyPaths[1][0] = "mut"
	src.Keys[0].When.Values[0] = "mut"
	src.Keys[0].When.Path = "mut"
	src.Keys[1].Path = "mut"
	src.ShortNames[0] = "mut"
	src.Categories[0] = "mut"
	src.Keywords[1] = "mut"
	in.Types[1].Type = "mut"

	require.Equal(t, want, out)
}

func TestCloneTransportCatalogSubslicesAreCapped(t *testing.T) {
	out := cloneTransportCatalog(sampleTransportCatalog())
	ty := out.Types[0]
	before := sampleTransportCatalog()

	_ = append(ty.IdentityDimensions, resourcev2.Dimension{Name: "extra"})
	_ = append(ty.Representations, resourcev2.Representation{ID: "extra"})
	_ = append(ty.Capabilities, resourcev2.Capability{Operation: "extra"})
	_ = append(ty.Capabilities[0].Scope, resourcev2.ScopeConstraint{Dimension: "extra"})
	_ = append(ty.ShortNames, "extra")
	_ = append(ty.Categories, "extra")
	_ = append(ty.Keywords, "extra")
	_ = append(ty.Presentation.Columns[0].Path, "extra")
	_ = append(ty.Presentation.CreatedField, "extra")
	_ = append(ty.Presentation.ReadOnlyPaths[0], "extra")
	_ = append(ty.Presentation.ConditionsField.Path, "extra")
	_ = append(out.Coverage.Paths, "extra")

	require.Equal(t, before, out)
}
