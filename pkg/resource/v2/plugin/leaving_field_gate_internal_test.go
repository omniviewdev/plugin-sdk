package plugin

import (
	"slices"
	"strings"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
)

func leavingCatalog() resourcev2.Catalog {
	catalog := presentationCatalog()
	p := typePresentation()
	p.LeavingField = resourcev2.FieldPath{"metadata", "deletionTimestamp"}
	catalog.Types[0].Presentation = p
	return catalog
}

func TestTheLeavingFieldReachesOnlyHostsThatAnnouncedIt(t *testing.T) {
	if !strings.Contains(thisSDKAnnounces, "leavingField") {
		t.Fatal("the client of this SDK does not announce the leaving field")
	}
	for name, tc := range map[string]struct {
		announced string
		want      []string
	}{
		"a host of an earlier SDK":   {beforeStatusConditionsAnnounces, nil},
		"a host of typePresentation": {"typePresentation", nil},
		"this SDK's client":          {thisSDKAnnounces, []string{"metadata", "deletionTimestamp"}},
		"the two features alone":     {"typePresentation,leavingField", []string{"metadata", "deletionTimestamp"}},
	} {
		got := sentPresentation(t, leavingCatalog(), tc.announced)
		if segments := got.GetLeavingField().GetSegments(); !slices.Equal(segments, tc.want) {
			t.Errorf("%s: sent %v, want %v", name, segments, tc.want)
		}
		if tc.want == nil && !proto.Equal(got, sentPresentation(t, presentationCatalog(), tc.announced)) {
			t.Errorf("%s: sent %v, not what it is sent without the field", name, got)
		}
	}
}

func TestAHostThatPredatesTheLeavingFieldAdmitsWhatAPluginSends(t *testing.T) {
	fdp := protodesc.ToFileDescriptorProto(resourcepb.File_proto_resource_v2_domain_proto)
	removed := false
	for _, message := range fdp.GetMessageType() {
		if message.GetName() == "TypePresentation" {
			message.Field = slices.DeleteFunc(message.GetField(), func(field *descriptorpb.FieldDescriptorProto) bool {
				removed = removed || field.GetName() == "leaving_field"
				return field.GetName() == "leaving_field"
			})
		}
	}
	if !removed {
		t.Fatal("the schema has no leaving field to take out")
	}
	file, err := protodesc.NewFile(fdp, new(protoregistry.Files))
	if err != nil {
		t.Fatal(err)
	}
	old := file.Messages().ByName("Response")
	s := &server{impl: &mixedAuthorityProvider{catalog: leavingCatalog()}}
	admit := func(announced string) error {
		out, callErr := s.Call(announcing(announced), environmentCatalogRequest())
		if callErr != nil {
			t.Fatal(callErr)
		}
		encoded, encodeErr := proto.Marshal(out)
		if encodeErr != nil {
			t.Fatal(encodeErr)
		}
		return ValidateWire(encoded, old)
	}
	if refused := admit(beforeStatusConditionsAnnounces); refused != nil {
		t.Errorf("an earlier host refused the catalog: %v", refused)
	}
	if admit(thisSDKAnnounces) == nil {
		t.Error("the check does not tell a catalog with the field from one without it")
	}
}

func TestTheLeavingFieldOverTheTransportAndToAConsumer(t *testing.T) {
	s := grpc.NewServer()
	RegisterServer(s, &mixedAuthorityProvider{catalog: leavingCatalog()})
	request := resourcev2.CatalogRequest{Route: resourcev2.AccessRoute{Connection: "route"}}
	got, err := NewClient(pipe(t, s)).Catalog(t.Context(), request)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.Types[0].Presentation.LeavingField, resourcev2.FieldPath{"metadata", "deletionTimestamp"}) {
		t.Errorf("the client read %#v", got.Types[0].Presentation)
	}
	for announced, want := range map[string]int{beforeStatusConditionsAnnounces: 0, thisSDKAnnounces: 2} {
		wire, wireErr := resourcev2.ToProtoCatalog(leavingCatalog())
		if wireErr != nil {
			t.Fatal(wireErr)
		}
		out := &resourcepb.Response{Result: &resourcepb.Response_Catalog{Catalog: wire}}
		ProjectDelegatedCatalog(announcing(announced), out)
		block := out.GetCatalog().GetTypes()[0].GetPresentation()
		if segments := block.GetLeavingField().GetSegments(); len(segments) != want {
			t.Errorf("announcing %q: %v", announced, segments)
		}
	}
}

func TestALeavingFieldIsAPath(t *testing.T) {
	p := typePresentation()
	p.LeavingField = resourcev2.FieldPath{"metadata", ""}
	if err := p.Validate(); err == nil {
		t.Error("a path with an empty segment was admitted")
	}
}
