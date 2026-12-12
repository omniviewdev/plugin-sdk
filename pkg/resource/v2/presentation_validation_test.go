package resourcev2

import (
	"testing"

	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
	"github.com/stretchr/testify/require"
)

func TestPresentationLinksRequireExplicitCanonicalTypeSelection(t *testing.T) {
	valid := ResourceDefinition{
		ColumnDefs: []ColumnDefinition{
			{
				ID: "owner",
				ResourceLink: &ResourceLink{
					IDAccessor:     "metadata.ownerReferences[0].name",
					TypeAccessor:   "metadata.ownerReferences[0].kind",
					TypeMap:        map[string]string{"ReplicaSet": "apps/replicasets"},
					ScopeAccessors: []ScopeExtractor{{Dimension: "namespace", FieldPath: "metadata.namespace"}},
				},
			},
		},
	}
	require.NoError(t, ValidateResourceDefinition(valid))
	conflict := valid
	conflict.ColumnDefs = append([]ColumnDefinition{}, valid.ColumnDefs...)
	link := *valid.ColumnDefs[0].ResourceLink
	conflict.ColumnDefs[0].ResourceLink = &link
	link.Type = "apps/replicasets"
	require.Equal(t, "INVALID_REQUEST", ErrorCode(ValidateResourceDefinition(conflict)))
	link.Type = ""
	link.TypeMap = nil
	require.Equal(t, "INVALID_REQUEST", ErrorCode(ValidateResourceDefinition(conflict)))
	link.TypeMap = map[string]string{"ReplicaSet": "apps/replicasets"}
	link.ScopeAccessors = append(link.ScopeAccessors, link.ScopeAccessors[0])
	require.Equal(t, "INVALID_REQUEST", ErrorCode(ValidateResourceDefinition(conflict)))
}

func TestPresentationRejectsDuplicateResourceGroups(t *testing.T) {
	require.Equal(
		t,
		"INVALID_REQUEST",
		ErrorCode(ValidateResourceGroups([]ResourceGroup{{ID: "workloads"}, {ID: "workloads"}})),
	)
	require.Equal(
		t,
		"INVALID_REQUEST",
		ErrorCode(
			ValidateResourceGroups(
				[]ResourceGroup{{ID: "workloads", Resources: []string{"apps/deployments", "apps/deployments"}}},
			),
		),
	)
}

func TestActionSchemasRejectEmptyNames(t *testing.T) {
	route := AccessRoute{Connection: "connection"}
	for name, root := range map[string]sdkaction.Schema{
		"property name": {Properties: map[string]sdkaction.SchemaProperty{"": {Type: sdkaction.SchemaString}}},
		"required name": {Required: []string{""}},
	} {
		nested := sdkaction.Schema{
			Properties: map[string]sdkaction.SchemaProperty{
				"object": {Type: sdkaction.SchemaObject, Properties: root.Properties, Required: root.Required},
			},
		}
		for location, schema := range map[string]*sdkaction.Schema{"root": &root, "nested": &nested} {
			for _, descriptor := range []sdkaction.Descriptor{
				{ID: "params", Scope: sdkaction.ScopeInstance, Effect: sdkaction.EffectRead, ParamsSchema: schema},
				{ID: "output", Scope: sdkaction.ScopeInstance, Effect: sdkaction.EffectRead, OutputSchema: schema},
			} {
				t.Run(name+"/"+location+"/"+descriptor.ID, func(t *testing.T) {
					err := ValidateActionCatalogResponse(route, "type", []sdkaction.Descriptor{descriptor})
					require.Equal(t, "INVALID_REQUEST", ErrorCode(err), "%v", err)
				})
			}
		}
	}
}

func TestTypedNilProviderErrorDoesNotPanic(t *testing.T) {
	var typed *ResourceOperationError
	var err error = typed
	require.NotPanics(t, func() { require.Equal(t, "INTERNAL", ErrorCode(err)); require.NotEmpty(t, err.Error()) })
}
