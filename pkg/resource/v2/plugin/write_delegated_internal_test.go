package plugin

import (
	"testing"

	"github.com/stretchr/testify/require"

	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
)

// A consumer plugin of an older SDK announces nothing, and refuses a member that it does not know.
func TestADelegatedCatalogCarriesNoWrites(t *testing.T) {
	out := &resourcepb.Response{
		Result: &resourcepb.Response_Catalog{
			Catalog: &resourcepb.Catalog{
				Types: []*resourcepb.ResourceType{
					{Type: "note", DeletesContents: true, Writes: []*resourcepb.WriteDeclaration{{Verb: "create"}}},
				},
			},
		},
	}
	ProjectDelegatedCatalog(t.Context(), out)
	require.False(t, out.GetCatalog().GetTypes()[0].GetDeletesContents())
	require.Empty(t, out.GetCatalog().GetTypes()[0].GetWrites())
}
