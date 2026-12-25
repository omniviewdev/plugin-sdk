package plugin

import (
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
)

func catalogWithoutStatus() resourcev2.Catalog {
	catalog := presentationCatalog()
	p := typePresentation()
	p.ConditionsField = &resourcev2.ConditionsHint{
		Path: resourcev2.FieldPath{"status", "conditions"}, Type: "type", Message: "message", WithoutStatus: true,
	}
	catalog.Types[0].Presentation = p
	return catalog
}

// v0700Announces is what a host of SDK v0.70.0 announces of presentation.
const v0700Announces = "typePresentation,statusConditions"

// A host from before conditions could have no status member refuses the whole catalog that carries the field, so it is
// sent the block without the hint and keeps the columns and the status.
func TestConditionsWithoutStatusReachOnlyHostsThatAnnouncedThem(t *testing.T) {
	old := sentPresentation(t, catalogWithoutStatus(), v0700Announces)
	if old.GetConditionsField() != nil || len(old.GetColumns()) == 0 || len(old.GetStatusField().GetSegments()) == 0 {
		t.Errorf("a host of SDK v0.70.0 was sent %v", old)
	}
	got := sentPresentation(t, catalogWithoutStatus(), thisSDKAnnounces)
	if !got.GetConditionsField().GetWithoutStatus() {
		t.Errorf("this SDK's client was sent %v", got)
	}
	named := sentPresentation(t, presentationCatalog(), v0700Announces)
	if named.GetConditionsField().GetStatus() == "" {
		t.Errorf("conditions with a status member were withheld: %v", named)
	}
}

func TestADelegatedCatalogWithholdsConditionsWithoutStatusTheSameWay(t *testing.T) {
	for announced, want := range map[string]bool{v0700Announces: false, thisSDKAnnounces: true} {
		wire, err := resourcev2.ToProtoCatalog(catalogWithoutStatus())
		if err != nil {
			t.Fatal(err)
		}
		out := &resourcepb.Response{Result: &resourcepb.Response_Catalog{Catalog: wire}}
		ProjectDelegatedCatalog(announcing(announced), out)
		block := out.GetCatalog().GetTypes()[0].GetPresentation()
		if (block.GetConditionsField() != nil) != want {
			t.Errorf("announcing %q: %v", announced, block)
		}
	}
}

func TestConditionsWithoutStatusOverTheTransport(t *testing.T) {
	s := grpc.NewServer()
	RegisterServer(s, &mixedAuthorityProvider{catalog: catalogWithoutStatus()})
	got, err := NewClient(pipe(t, s)).Catalog(
		t.Context(), resourcev2.CatalogRequest{Route: resourcev2.AccessRoute{Connection: "route"}},
	)
	if err != nil {
		t.Fatal(err)
	}
	if want := catalogWithoutStatus().Types[0].Presentation; !equalPresentation(got.Types[0].Presentation, want) {
		t.Errorf("the client read %#v, want %#v", got.Types[0].Presentation, want)
	}
}

// Status conditions read a status, so an author who declares them beside conditions that have none is told so.
func TestStatusConditionsBesideConditionsWithoutStatusAreRefused(t *testing.T) {
	catalog := catalogWithoutStatus()
	catalog.Types[0].Presentation.StatusConditions = []resourcev2.StatusCondition{{Type: "Ready", True: "Ready"}}
	s := &server{impl: &mixedAuthorityProvider{catalog: catalog}}
	_, err := s.Call(announcing(thisSDKAnnounces), environmentCatalogRequest())
	if got := status.Code(err); got != codes.InvalidArgument {
		t.Errorf("code %s (%v), want InvalidArgument", got, err)
	}
}
