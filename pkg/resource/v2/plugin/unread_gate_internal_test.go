package plugin

import (
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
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

func unreadSnapshot() *snapshotProvider {
	p := snapshotFixture(3)
	catalog := *p.current.Load()
	catalog.Unread = unreadGroup()
	p.current.Store(&catalog)
	return p
}

func TestAClientReadsTheGroupAProviderCouldNotReadAlsoFromAConfirmation(t *testing.T) {
	var size atomic.Int64
	client, _ := snapshotClient(t, unreadSnapshot(), &size)
	request := resourcev2.CatalogRequest{Route: resourcev2.AccessRoute{Connection: "one"}}
	for read := range 3 {
		got, err := client.Catalog(t.Context(), request)
		if err != nil {
			t.Fatal(err)
		}
		if confirmed := size.Load() <= 2; confirmed != (read > 0) {
			t.Fatalf("read %d: %d bytes", read, size.Load())
		}
		if !slices.Equal(got.Unread, unreadGroup()) {
			t.Fatalf("read %d: the client read %v", read, got.Unread)
		}
		got.Unread[0] = "changed by the caller"
	}
}

// What a caller that did not announce the member was sent is not confirmed to one that did.
func TestAConfirmationDoesNotCrossTheAnnouncementOfUnread(t *testing.T) {
	_, conn := snapshotClient(t, unreadSnapshot(), new(atomic.Int64))
	route := resourcev2.AccessRoute{Connection: "one"}
	request, err := resourcev2.ToProtoCatalogRequest(resourcev2.CatalogRequest{Route: route})
	if err != nil {
		t.Fatal(err)
	}
	read := func(announced, offer string) (*resourcepb.Response, string) {
		t.Helper()
		ctx := metadata.AppendToOutgoingContext(t.Context(), featureExtensionsMetadata, announced, catalogSnapshotKey, offer)
		var header metadata.MD
		reply := new(resourcepb.Response)
		if callErr := conn.Invoke(ctx, resourcepb.ResourceProvider_Call_FullMethodName, &resourcepb.Request{
			Version:   contract.ResourceWire,
			Operation: &resourcepb.Request_CatalogRequest{CatalogRequest: request},
		}, reply, grpc.Header(&header)); callErr != nil {
			t.Fatal(callErr)
		}
		return reply, strings.Join(header.Get(catalogSnapshotKey), "")
	}
	_, token := read(beforeCatalogUnreadAnnounces, fullCatalog)
	reply, _ := read(thisSDKAnnounces, token)
	if got := reply.GetCatalog().GetUnread(); !slices.Equal(got, unreadGroup()) {
		t.Errorf("sent %v", got)
	}
}
