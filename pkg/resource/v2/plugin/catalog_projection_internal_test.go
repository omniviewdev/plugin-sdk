package plugin

import (
	"strings"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/proto"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
)

// gatedAnnouncements lists every combination of the announcements that gate a part of the catalog: point reads, search
// metadata, type presentation, status conditions, agent values and mutation dry runs. A feature is added here when its
// declarations are gated the same way.
func gatedAnnouncements() []string {
	traits := []string{
		"pointReads", "searchMetadata", "typePresentation", "statusConditions", "agentValues", "mutationDryRun",
		"deletesContents", "typePlural",
	}
	out := make([]string, 0, 1<<len(traits))
	for mask := range 1 << len(traits) {
		var announced []string
		for i, trait := range traits {
			if mask&(1<<i) != 0 {
				announced = append(announced, trait)
			}
		}
		out = append(out, strings.Join(announced, ","))
	}
	return out
}

// A catalog that a host was sent with some gated declarations is confirmed only to a host whose announcement gives the
// same declarations: for each pair of announcements, the token of the first is a confirmation for the second exactly
// when the two are equal. One rule holds for point reads, search metadata, type presentation, status conditions, agent
// values and mutation dry runs together. The provider states the dry run trait and its catalog declares one, so the
// flag is what the announcement of that feature gates.
func TestCatalogConfirmationHoldsOnlyForTheSameAnnouncementOfEveryGatedFeature(t *testing.T) {
	provider := &dryRunSnapshotProvider{}
	provider.stated.Store(true)
	catalog := *snapshotFixture(1).current.Load()
	catalog.Types[0].QueryDimensions = []resourcev2.Dimension{{Name: "namespace"}, {Name: "name", SelectsID: true}}
	catalog.Types[0].ShortNames = []string{"wd"}
	catalog.Types[0].Presentation = typePresentation()
	catalog.Types[0].AgentValues = resourcev2.AgentValuesHidden
	catalog.Types[0].DeletesContents = true
	catalog.Types[0].Plural = "Widgets"
	for i := range catalog.Types[0].Capabilities {
		if catalog.Types[0].Capabilities[i].Operation == resourcev2.OperationMutationUpdate {
			catalog.Types[0].Capabilities[i].DryRun = true
		}
	}
	provider.current.Store(&catalog)
	server := grpc.NewServer()
	RegisterServer(server, provider)
	conn := pipe(t, server)

	read := func(announced, offer string) (*resourcepb.Response, string) {
		t.Helper()
		ctx := metadata.AppendToOutgoingContext(
			t.Context(), featureExtensionsMetadata, announced, catalogSnapshotKey, offer,
		)
		var header metadata.MD
		var out resourcepb.Response
		err := conn.Invoke(
			ctx, resourcepb.ResourceProvider_Call_FullMethodName, environmentCatalogRequest(), &out, grpc.Header(&header),
		)
		if err != nil {
			t.Fatal(err)
		}
		token := header.Get(catalogSnapshotKey)
		if len(token) != 1 {
			t.Fatalf("the server sent snapshot tokens %v", token)
		}
		return &out, token[0]
	}
	// A host confirms only what it could have been sent in full, so every call announces the traits a catalog
	// confirmation needs besides the ones under test.
	const base = "derivedFacts,environmentIdentity,historyDeclarations,linkKeys,"
	for _, first := range gatedAnnouncements() {
		for _, second := range gatedAnnouncements() {
			t.Run(first+" then "+second, func(t *testing.T) {
				// The server keeps one slot, which a full read replaces: each pair starts from its own token.
				full, token := read(base+first, fullCatalog)
				if full.GetCatalog() == nil {
					t.Fatalf("announcing %q: no full catalog", first)
				}
				again, _ := read(base+second, token)
				confirmed := again.GetCatalog() == nil
				if want := first == second; confirmed != want {
					t.Fatalf("a token issued for %q confirmed a host that announces %q = %v, want %v",
						first, second, confirmed, want)
				}
			})
		}
	}
}

// The raw wire admission bounds the search word lists and the presentation of one catalog, whichever the frame
// carries first or alone, before the generated decoder builds them.
func TestWireBoundsSearchWordsAndPresentationTogether(t *testing.T) {
	schema := (&resourcepb.Response{}).ProtoReflect().Descriptor()
	response := func(set func(*resourcepb.ResourceType)) []byte {
		t.Helper()
		catalog := searchCatalog()
		catalog.Types[0].Presentation = typePresentation()
		wire, err := resourcev2.ToProtoCatalog(catalog)
		if err != nil {
			t.Fatal(err)
		}
		set(wire.GetTypes()[0])
		raw, err := proto.Marshal(&resourcepb.Response{
			Version: contract.ResourceWire, Result: &resourcepb.Response_Catalog{Catalog: wire},
		})
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	many := func(n int, item string) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = item
		}
		return out
	}
	if err := ValidateWire(response(func(r *resourcepb.ResourceType) {
		r.ShortNames = many(8, strings.Repeat("a", 16))
		r.Keywords = many(8, strings.Repeat("a", 128))
	}), schema); err != nil {
		t.Fatalf("both sets at their limits: %v", err)
	}
	for name, set := range map[string]func(*resourcepb.ResourceType){
		"nine keywords beside a presentation": func(r *resourcepb.ResourceType) { r.Keywords = many(9, "a") },
		"a long short name beside a presentation": func(r *resourcepb.ResourceType) {
			r.ShortNames = many(1, strings.Repeat("a", 17))
		},
		"33 columns beside search words": func(r *resourcepb.ResourceType) {
			for len(r.GetPresentation().GetColumns()) <= resourcev2.MaxPresentationColumns {
				r.Presentation.Columns = append(r.Presentation.Columns, &resourcepb.ColumnHint{
					Id: "c", Title: "T", Path: wirePath(1), Cell: "text",
				})
			}
		},
		"a long group beside search words": func(r *resourcepb.ResourceType) {
			r.Presentation.Group = strings.Repeat("g", resourcev2.MaxPresentationGroupBytes+1)
		},
	} {
		t.Run(name, func(t *testing.T) {
			if got := resourcev2.ErrorCode(ValidateWire(response(set), schema)); got != "RESOURCE_LIMIT" {
				t.Fatalf("code = %q, want RESOURCE_LIMIT", got)
			}
		})
	}
}
