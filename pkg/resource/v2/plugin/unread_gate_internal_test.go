package plugin

import (
	"slices"
	"testing"

	"google.golang.org/grpc"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
)

func unreadGroup() []string { return []string{"acme:widgets.example/*"} }

func unreadCatalogOf() resourcev2.Catalog {
	catalog := linkCatalog()
	catalog.Unread = unreadGroup()
	return catalog
}

// A host that predates the member refuses a catalog that carries it.
func TestUnreadReachesOnlyHostsThatAnnouncedIt(t *testing.T) {
	for announced, want := range map[string][]string{
		"":                           nil,
		"linkKeys,statusConditions":  nil,
		beforeCatalogUnreadAnnounces: nil,
		"catalogUnread":              unreadGroup(),
		thisSDKAnnounces:             unreadGroup(),
	} {
		s := &server{impl: &mixedAuthorityProvider{catalog: unreadCatalogOf()}}
		out, err := s.Call(announcing(announced), environmentCatalogRequest())
		if err != nil {
			t.Fatal(err)
		}
		if got := out.GetCatalog().GetUnread(); !slices.Equal(got, want) {
			t.Errorf("announcing %q: sent %v, want %v", announced, got, want)
		}

		wire, err := resourcev2.ToProtoCatalog(unreadCatalogOf())
		if err != nil {
			t.Fatal(err)
		}
		delegated := &resourcepb.Response{Result: &resourcepb.Response_Catalog{Catalog: wire}}
		ProjectDelegatedCatalog(announcing(announced), delegated)
		if got := delegated.GetCatalog().GetUnread(); !slices.Equal(got, want) {
			t.Errorf("delegated, announcing %q: sent %v, want %v", announced, got, want)
		}
	}
}

func TestAClientReadsTheGroupAProviderCouldNotRead(t *testing.T) {
	s := grpc.NewServer()
	RegisterServer(s, &mixedAuthorityProvider{catalog: unreadCatalogOf()})
	client := NewClient(pipe(t, s))
	request := resourcev2.CatalogRequest{Route: resourcev2.AccessRoute{Connection: "route"}}
	// Twice: the second answer is a confirmation of the first, from the client's copy.
	for range 2 {
		got, err := client.Catalog(t.Context(), request)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(got.Unread, unreadGroup()) {
			t.Fatalf("the client read %v", got.Unread)
		}
		got.Unread[0] = "changed by the caller"
	}
}
