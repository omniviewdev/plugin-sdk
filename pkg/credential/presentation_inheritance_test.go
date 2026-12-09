package credential //nolint:testpackage // Reads the effective schemas, which are not exported.

import (
	"context"
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"
)

const (
	baseTypeID = "registry.base/v1"
	subTypeID  = "registry.sub/v1"
)

func acceptAll(context.Context, Material) error { return nil }

// inheritanceOpts declares a base which extends a canonical type and a subtype of that base. The subtype
// declares what a test gives it.
func inheritanceOpts(sub Type) PluginOpts {
	sub.ID, sub.Extends, sub.Validate = subTypeID, baseTypeID, acceptAll
	return PluginOpts{Types: []Type{
		{
			ID: baseTypeID, Extends: TypeBasic, Validate: acceptAll,
			Groups: []FieldGroup{{Name: "connection", Title: "Connection"}, {Name: "advanced", Title: "Advanced", Collapsed: true}},
			Fields: []Field{
				{
					Name: "region", Label: "Region", Help: "Where it runs.", Placeholder: "us-east-1", Group: "connection",
					Default: "us-east-1", Order: 2,
					Choices: []Choice{{Value: "us-east-1", Label: "US East"}, {Value: "eu-west-1", Label: "EU West"}},
				},
				{Name: "username", Required: true, Label: "Robot name", Group: "connection", Order: 1},
			},
		},
		sub,
	}}
}

// effectiveField returns a field of a type as the schema holds it, after inheritance.
func effectiveField(t *testing.T, m *Manager, typeID, name string) Field {
	t.Helper()
	s := m.schemas[typeID]
	require.NotNil(t, s)
	for _, f := range s.fields {
		if f.Name == name {
			return f
		}
	}
	t.Fatalf("type %s has no field %s", typeID, name)
	return Field{}
}

func TestSubtypeInheritsWhatItStatesNone(t *testing.T) {
	m, err := NewManager(fixtureOwner, inheritanceOpts(Type{Fields: []Field{
		{Name: "region"},                   // Repeats the field to say nothing of it.
		{Name: "username", Required: true}, // Repeats a canonical field through the base.
		{Name: "zone", Label: "Zone"},      // A field of its own.
	}}))
	require.NoError(t, err)
	require.Equal(t, Field{
		Name: "region", Label: "Region", Help: "Where it runs.", Placeholder: "us-east-1", Group: "connection",
		Default: "us-east-1", Order: 2,
		Choices: []Choice{{Value: "us-east-1", Label: "US East"}, {Value: "eu-west-1", Label: "EU West"}},
	}, effectiveField(t, m, subTypeID, "region"))
	// The label comes from the base, the placeholder and the format from the canonical type beneath it.
	require.Equal(t, Field{
		Name: "username", Required: true, Format: FormatText, Label: "Robot name", Placeholder: "alice",
		Group: "connection", Order: 1,
	}, effectiveField(t, m, subTypeID, "username"))
	require.Equal(t, Field{Name: "zone", Label: "Zone"}, effectiveField(t, m, subTypeID, "zone"))
	// The password it never repeated is the canonical one, with its presentation.
	password := effectiveField(t, m, subTypeID, "password")
	require.Equal(t, "Password", password.Label)
	require.True(t, password.Secret)
	// The base is untouched by what its subtype did.
	require.Equal(t, "Robot name", effectiveField(t, m, baseTypeID, "username").Label)
}

func TestSubtypeInheritsEverythingWhenItRepeatsNothing(t *testing.T) {
	m, err := NewManager(fixtureOwner, inheritanceOpts(Type{Fields: []Field{{Name: "zone"}}}))
	require.NoError(t, err)
	for _, name := range []string{"region", "username", "password"} {
		require.Equal(t, effectiveField(t, m, baseTypeID, name), effectiveField(t, m, subTypeID, name), name)
	}
}

func TestSubtypeReplacesWhatItStates(t *testing.T) {
	m, err := NewManager(fixtureOwner, inheritanceOpts(Type{Fields: []Field{{
		Name: "region", Label: "Zone", Help: "Which zone.", Placeholder: "zone-1", Group: "advanced",
		Default: "zone-2", Order: 7, Choices: []Choice{{Value: "zone-1", Label: "Zone 1"}, {Value: "zone-2", Label: "Zone 2"}},
	}}}))
	require.NoError(t, err)
	require.Equal(t, Field{
		Name: "region", Label: "Zone", Help: "Which zone.", Placeholder: "zone-1", Group: "advanced",
		Default: "zone-2", Order: 7, Choices: []Choice{{Value: "zone-1", Label: "Zone 1"}, {Value: "zone-2", Label: "Zone 2"}},
	}, effectiveField(t, m, subTypeID, "region"), "each stated member replaces the base's, choices as a whole list")
}

func TestSubtypeFieldMustAgreeWithItself(t *testing.T) {
	for _, tc := range []struct {
		name   string
		fields []Field
		member string // Empty when the subtype is accepted.
	}{
		{"choices which keep the inherited default", []Field{{
			Name: "region", Choices: []Choice{{Value: "us-east-1", Label: "US East"}, {Value: "us-west-2", Label: "US West"}},
		}}, ""},
		{"choices which lose the inherited default", []Field{{
			Name: "region", Choices: []Choice{{Value: "eu-west-1", Label: "EU West"}},
		}}, "types[1].fields[0].default"},
		{"choices with a default of their own", []Field{{
			Name: "region", Default: "eu-west-1", Choices: []Choice{{Value: "eu-west-1", Label: "EU West"}},
		}}, ""},
		{"a default which is not among the inherited choices", []Field{{
			Name: "region", Default: "ap-south-1",
		}}, "types[1].fields[0].default"},
		{"an inherited default on a field made multiline", []Field{{Name: "region", Multiline: true}}, ""},
		{"a group of the base", []Field{{Name: "region", Group: "advanced"}}, ""},
		{"a group which nobody declared", []Field{{Name: "region", Group: "nowhere"}}, "types[1].fields[0].group"},
		{"a default stated for an inherited secret field", []Field{{Name: "password", Secret: true, Default: "x"}},
			"types[1].fields[0].default"},
		{"a default stated where the secret flag is dropped", []Field{{Name: "password", Default: "x"}},
			"types[1].fields[0].secret"},
		{"choices on an inherited secret field", []Field{{
			Name: "password", Secret: true, Choices: []Choice{{Value: "v", Label: "V"}},
		}}, "types[1].fields[0].default"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := NewManager(fixtureOwner, inheritanceOpts(Type{Fields: tc.fields}))
			if tc.member == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tc.member)
		})
	}
}

func TestSubtypeWhichMakesAFieldSecretOrMultilineInheritsNoHints(t *testing.T) {
	m, err := NewManager(fixtureOwner, inheritanceOpts(Type{Fields: []Field{{Name: "region", Multiline: true}}}))
	require.NoError(t, err)
	region := effectiveField(t, m, subTypeID, "region")
	require.True(t, region.Multiline)
	require.Empty(t, region.Default, "a multiline field has no control for a default")
	require.Empty(t, region.Choices)
	require.Equal(t, "Region", region.Label, "the rest of the presentation is still inherited")
	require.Equal(t, "us-east-1", effectiveField(t, m, baseTypeID, "region").Default, "the base keeps its own")
}

func TestCanonicalFieldMayBeMadeSecretOrMultilineBySubtypeWhichStatesNoPresentation(t *testing.T) {
	// Valid before presentation existed, and token_type has a canonical default since.
	m, err := NewManager(fixtureOwner, PluginOpts{Types: []Type{
		{ID: "registry.sealed/v1", Extends: TypeOAuthTokenSet, Validate: acceptAll, Fields: []Field{
			{Name: "token_type", Required: true, Secret: true},
		}},
		{ID: "registry.pasted/v1", Extends: TypeOAuthTokenSet, Validate: acceptAll, Fields: []Field{
			{Name: "token_type", Required: true, Multiline: true},
		}},
	}})
	require.NoError(t, err)
	for _, id := range []string{"registry.sealed/v1", "registry.pasted/v1"} {
		tokenType := effectiveField(t, m, id, "token_type")
		require.Empty(t, tokenType.Default, id)
		require.Empty(t, tokenType.Choices, id)
		require.Equal(t, "Token type", tokenType.Label, id)
	}

	_, err = NewManager(fixtureOwner, PluginOpts{Types: []Type{{
		ID: "registry.stated/v1", Extends: TypeOAuthTokenSet, Validate: acceptAll, Fields: []Field{
			{Name: "token_type", Required: true, Secret: true, Default: "Bearer"},
		},
	}}})
	require.ErrorContains(t, err, "types[0].fields[0].default", "what the subtype states for such a field stays refused")
}

func TestSubtypeInheritsFromACanonicalBase(t *testing.T) {
	m, err := NewManager(fixtureOwner, PluginOpts{Types: []Type{
		{ID: "registry.oauth/v1", Extends: TypeOAuthTokenSet, Validate: acceptAll, Fields: []Field{
			{Name: "token_type", Required: true},
			{Name: "refresh_token", Secret: true, Label: "Renewal token"},
		}},
		{ID: "registry.dpop/v1", Extends: TypeOAuthTokenSet, Validate: acceptAll, Fields: []Field{{
			Name: "token_type", Required: true,
			Choices: []Choice{{Value: "Bearer", Label: "Bearer"}, {Value: "DPoP", Label: "DPoP"}},
		}}},
	}})
	require.NoError(t, err)
	tokenType := effectiveField(t, m, "registry.oauth/v1", "token_type")
	require.Equal(t, "Token type", tokenType.Label)
	require.Equal(t, "Usually Bearer.", tokenType.Help)
	require.Equal(t, "Bearer", tokenType.Default)
	require.Equal(t, FormatOAuthTokenType, tokenType.Format)
	refresh := effectiveField(t, m, "registry.oauth/v1", "refresh_token")
	require.Equal(t, "Renewal token", refresh.Label, "a stated label replaces the canonical one")
	require.NotEmpty(t, refresh.Help, "the rest is inherited")
	require.Equal(t, []Choice{{Value: "Bearer", Label: "Bearer"}, {Value: "DPoP", Label: "DPoP"}},
		effectiveField(t, m, "registry.dpop/v1", "token_type").Choices)
	require.Equal(t, "Bearer", effectiveField(t, m, "registry.dpop/v1", "token_type").Default)

	_, err = NewManager(fixtureOwner, PluginOpts{Types: []Type{{
		ID: "registry.other/v1", Extends: TypeOAuthTokenSet, Validate: acceptAll, Fields: []Field{{
			Name: "token_type", Required: true, Choices: []Choice{{Value: "DPoP", Label: "DPoP"}},
		}},
	}}})
	require.ErrorContains(t, err, "types[0].fields[0].default", "the canonical default must still be one of the choices")
}

func TestGroupsAreInherited(t *testing.T) {
	groups := func(t *testing.T, m *Manager, typeID string) []FieldGroup {
		t.Helper()
		s := m.schemas[typeID]
		require.NotNil(t, s)
		return s.groups
	}
	t.Run("a subtype has its base's groups and its own", func(t *testing.T) {
		m, err := NewManager(fixtureOwner, inheritanceOpts(Type{
			Groups: []FieldGroup{{Name: "extra", Title: "Extra"}},
			Fields: []Field{{Name: "zone", Group: "extra"}, {Name: "mirror", Group: "connection"}},
		}))
		require.NoError(t, err)
		require.Equal(t, []FieldGroup{
			{Name: "connection", Title: "Connection"}, {Name: "advanced", Title: "Advanced", Collapsed: true},
			{Name: "extra", Title: "Extra"},
		}, groups(t, m, subTypeID))
		require.Len(t, groups(t, m, baseTypeID), 2, "the base keeps its own")
	})
	t.Run("a subtype replaces a group of the same name", func(t *testing.T) {
		m, err := NewManager(fixtureOwner, inheritanceOpts(Type{
			Groups: []FieldGroup{{Name: "advanced", Title: "Expert", Collapsed: false}},
		}))
		require.NoError(t, err)
		require.Equal(t, []FieldGroup{
			{Name: "connection", Title: "Connection"}, {Name: "advanced", Title: "Expert"},
		}, groups(t, m, subTypeID))
	})
	t.Run("the groups of a type, declared and inherited, are at most eight", func(t *testing.T) {
		opts := inheritanceOpts(Type{})
		for i := range 6 { // Two of the base and six more make eight.
			opts.Types[1].Groups = append(opts.Types[1].Groups, FieldGroup{Name: "extra" + strconv.Itoa(i), Title: "Extra"})
		}
		m, err := NewManager(fixtureOwner, opts)
		require.NoError(t, err)
		require.Len(t, groups(t, m, subTypeID), 8)

		opts.Types[1].Groups = append(opts.Types[1].Groups, FieldGroup{Name: "overflow", Title: "Overflow"})
		_, err = NewManager(fixtureOwner, opts)
		require.ErrorContains(t, err, "types[1].groups")
	})
}
