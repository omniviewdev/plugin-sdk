package hostconnections

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/hostconnections"
)

// gatedCatalogService answers every catalog request with a catalog whose one type declares the search metadata and a
// type presentation, the two sets of members that travel only to a consumer that announced them.
type gatedCatalogService struct{ testService }

func (*gatedCatalogService) Catalog(
	context.Context, []byte, string, resourcev2.CatalogRequest,
) (resourcev2.Catalog, error) {
	return resourcev2.Catalog{
		Provider: "owner", Revision: "r1", Coverage: resourcev2.Coverage{Kind: "complete", Paths: []string{}},
		Types: []resourcev2.ResourceType{{
			Type: "widgets", IdentityDimensions: []resourcev2.Dimension{}, QueryDimensions: []resourcev2.Dimension{},
			Representations: []resourcev2.Representation{{ID: "json", Revision: "1"}},
			Capabilities: []resourcev2.Capability{
				{Operation: resourcev2.OperationMutationUpdate, Scope: resourcev2.QueryScope{}, DryRun: true},
			},
			ShortNames: []string{"wd"}, Categories: []string{"all"}, Keywords: []string{"widget"},
			Presentation: &resourcev2.TypePresentation{Group: "custom"},
		}},
	}, nil
}

// rawCatalogCall is the call of a consumer plugin that announces the traits in announced and no others: an older
// consumer announces none, because the SDK it is built on has none of them.
func rawCatalogCall(t *testing.T, conn *grpc.ClientConn, announced string) *resourcepb.ResourceType {
	t.Helper()
	ctx := context.Background()
	if announced != "" {
		ctx = metadata.AppendToOutgoingContext(ctx, "omniview-resource-feature-extensions", announced)
	}
	request := &pb.CallRequest{
		OwnerPlugin: "owner", DelegationToken: []byte("token"),
		Operation: &pb.CallRequest_Resource{Resource: &resourcepb.Request{
			Version: contract.ResourceWire,
			Operation: &resourcepb.Request_CatalogRequest{CatalogRequest: &resourcepb.CatalogRequest{
				Route: &resourcepb.AccessRoute{Connection: "route"},
			}},
		}},
	}
	var out pb.CallResponse
	require.NoError(t, conn.Invoke(ctx, pb.HostConnections_Call_FullMethodName, request, &out))
	types := out.GetResource().GetCatalog().GetTypes()
	require.Len(t, types, 1)
	return types[0]
}

// A delegated catalog carries only what the consumer announced: a consumer built on an older SDK refuses a member it
// does not know, so the host never sends it one.
func TestDelegatedCatalogCarriesOnlyWhatTheConsumerAnnounced(t *testing.T) {
	_, conn, _ := schemaFixtureClient(t, func(s *grpc.Server) { RegisterServer(s, &gatedCatalogService{}) })
	for _, tc := range []struct {
		name         string
		announced    string
		search, bloc bool
	}{
		{"an older consumer", "", false, false},
		{"a consumer with other traits", "pointReads,linkKeys", false, false},
		{"search metadata only", "searchMetadata", true, false},
		{"type presentation only", "typePresentation", false, true},
		{"both", "searchMetadata,typePresentation", true, true},
		{"a consumer that announces mutation dry runs", "mutationDryRun", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := rawCatalogCall(t, conn, tc.announced)
			require.Equal(t, "widgets", got.GetType())
			require.Equal(t, tc.search, len(got.GetShortNames()) > 0, "short names")
			require.Equal(t, tc.search, len(got.GetCategories()) > 0, "categories")
			require.Equal(t, tc.search, len(got.GetKeywords()) > 0, "keywords")
			require.Equal(t, tc.bloc, got.GetPresentation() != nil, "presentation")
			// A delegated update has no dry run, so the capability never carries one, even for a consumer that
			// announced it.
			require.Len(t, got.GetCapabilities(), 1)
			require.False(t, got.GetCapabilities()[0].GetDryRun(), "dry run")
		})
	}
}

// The SDK's own delegated client announces what this SDK reads, so a consumer built on it is sent both.
func TestDelegatedClientReadsTheSearchMetadataAndThePresentation(t *testing.T) {
	client, _, ctx := schemaFixtureClient(t, func(s *grpc.Server) { RegisterServer(s, &gatedCatalogService{}) })
	request := resourcev2.CatalogRequest{Route: resourcev2.AccessRoute{Connection: "route"}}
	catalog, err := client.Catalog(ctx, "owner", request)
	require.NoError(t, err)
	require.Equal(t, []string{"wd"}, catalog.Types[0].ShortNames)
	require.NotNil(t, catalog.Types[0].Presentation)
	require.Equal(t, "custom", catalog.Types[0].Presentation.Group)
}
