package plugin

import (
	"slices"
	"strings"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
)

func conditionedPresentation() *resourcev2.TypePresentation {
	p := typePresentation()
	p.StatusConditions = []resourcev2.StatusCondition{
		{Type: "Ready", True: "Ready", False: "Broken"},
		{Type: "Available", True: "Ready"},
	}
	return p
}

func conditionedCatalog() resourcev2.Catalog {
	catalog := presentationCatalog()
	catalog.Types[0].Presentation = conditionedPresentation()
	return catalog
}

// sentPresentation is the presentation of the first type as a server of this catalog sends it on a call that
// announced these features.
func sentPresentation(t *testing.T, catalog resourcev2.Catalog, announced string) *resourcepb.TypePresentation {
	t.Helper()
	s := &server{impl: &mixedAuthorityProvider{catalog: catalog}}
	out, err := s.Call(announcing(announced), environmentCatalogRequest())
	if err != nil {
		t.Fatal(err)
	}
	return out.GetCatalog().GetTypes()[0].GetPresentation()
}

// A host that reads type presentation from before the member refuses a catalog that carries it, so it is sent the
// bytes that the same plugin would send with no status conditions.
func TestStatusConditionsReachOnlyHostsThatAnnouncedThem(t *testing.T) {
	if !strings.Contains(thisSDKAnnounces, "statusConditions") {
		t.Fatal("the client of this SDK does not announce status conditions")
	}
	for name, tc := range map[string]struct {
		announced string
		want      int
	}{
		"a host of SDK v0.62.0":       {beforeStatusConditionsAnnounces, 0},
		"a host of typePresentation":  {"typePresentation", 0},
		"this SDK's client":           {thisSDKAnnounces, 2},
		"the two features alone":      {"typePresentation,statusConditions", 2},
		"another case of the new one": {"typePresentation,STATUSCONDITIONS", 0},
	} {
		got := sentPresentation(t, conditionedCatalog(), tc.announced)
		if len(got.GetStatusConditions()) != tc.want {
			t.Errorf("%s: %d status conditions sent, want %d", name, len(got.GetStatusConditions()), tc.want)
		}
		if tc.want != 0 {
			continue
		}
		plain := sentPresentation(t, presentationCatalog(), tc.announced)
		if !proto.Equal(got, plain) || proto.Size(got) != proto.Size(plain) {
			t.Errorf("%s: sent %v, without the member %v", name, got, plain)
		}
	}
	if got := sentPresentation(t, conditionedCatalog(), "statusConditions"); got != nil {
		t.Errorf("a host that reads no presentation was sent one: %v", got)
	}
}

// beforeStatusConditions is the response schema of an SDK that reads type presentation from before the member.
func beforeStatusConditions(t *testing.T) protoreflect.MessageDescriptor {
	t.Helper()
	fdp := protodesc.ToFileDescriptorProto(resourcepb.File_proto_resource_v2_domain_proto)
	removed := false
	for _, message := range fdp.GetMessageType() {
		if message.GetName() != "TypePresentation" {
			continue
		}
		message.Field = slices.DeleteFunc(message.GetField(), func(field *descriptorpb.FieldDescriptorProto) bool {
			if field.GetName() != "status_conditions" {
				return false
			}
			removed = true
			return true
		})
	}
	if !removed {
		t.Fatal("the schema before status conditions still has them")
	}
	file, err := protodesc.NewFile(fdp, new(protoregistry.Files))
	if err != nil {
		t.Fatal(err)
	}
	return file.Messages().ByName("Response")
}

func TestAHostThatPredatesStatusConditionsAdmitsWhatAPluginSends(t *testing.T) {
	old := beforeStatusConditions(t)
	s := &server{impl: &mixedAuthorityProvider{catalog: conditionedCatalog()}}
	admit := func(announced string) error {
		out, err := s.Call(announcing(announced), environmentCatalogRequest())
		if err != nil {
			t.Fatal(err)
		}
		encoded, err := proto.Marshal(out)
		if err != nil {
			t.Fatal(err)
		}
		return ValidateWire(encoded, old)
	}
	if err := admit(beforeStatusConditionsAnnounces); err != nil {
		t.Errorf("a host of SDK v0.62.0 refused the catalog: %v", err)
	}
	if err := admit(thisSDKAnnounces); err == nil {
		t.Error("the check does not tell a catalog with the member from one without it")
	}
}

func TestStatusConditionsOverTheTransport(t *testing.T) {
	s := grpc.NewServer()
	RegisterServer(s, &mixedAuthorityProvider{catalog: conditionedCatalog()})
	got, err := NewClient(pipe(t, s)).Catalog(
		t.Context(), resourcev2.CatalogRequest{Route: resourcev2.AccessRoute{Connection: "route"}},
	)
	if err != nil {
		t.Fatal(err)
	}
	if want := conditionedPresentation(); !equalPresentation(got.Types[0].Presentation, want) {
		t.Errorf("the client read %#v, want %#v", got.Types[0].Presentation, want)
	}
}

func TestADelegatedCatalogCarriesStatusConditionsOnlyToAConsumerThatAnnouncedThem(t *testing.T) {
	for announced, want := range map[string]int{beforeStatusConditionsAnnounces: 0, thisSDKAnnounces: 2} {
		wire, err := resourcev2.ToProtoCatalog(conditionedCatalog())
		if err != nil {
			t.Fatal(err)
		}
		out := &resourcepb.Response{Result: &resourcepb.Response_Catalog{Catalog: wire}}
		ProjectDelegatedCatalog(announcing(announced), out)
		block := out.GetCatalog().GetTypes()[0].GetPresentation()
		if len(block.GetStatusConditions()) != want || block.GetConditionsField() == nil {
			t.Errorf("announcing %q: %v", announced, block)
		}
	}
}

// A plugin that declares status conditions and no conditions field is told so: its catalog is not served.
func TestAPluginThatDeclaresStatusConditionsWithoutTheConditionsFieldIsRefused(t *testing.T) {
	catalog := conditionedCatalog()
	catalog.Types[0].Presentation.ConditionsField = nil
	s := &server{impl: &mixedAuthorityProvider{catalog: catalog}}
	_, err := s.Call(announcing(thisSDKAnnounces), environmentCatalogRequest())
	if got := status.Code(err); got != codes.InvalidArgument {
		t.Errorf("code %s (%v), want InvalidArgument", got, err)
	}
}

// Every list and string of the member is bounded on the raw bytes, before the generated decoder builds it.
func TestStatusConditionsAreBoundedOnTheWire(t *testing.T) {
	response := (&resourcepb.Response{}).ProtoReflect().Descriptor()
	frame := func(mutate func(p *resourcepb.TypePresentation)) []byte {
		t.Helper()
		catalog := conditionedCatalog()
		catalog.Types = catalog.Types[:1]
		wire, err := resourcev2.ToProtoCatalog(catalog)
		if err != nil {
			t.Fatal(err)
		}
		mutate(wire.GetTypes()[0].GetPresentation())
		encoded, err := proto.Marshal(
			&resourcepb.Response{Version: contract.ResourceWire, Result: &resourcepb.Response_Catalog{Catalog: wire}},
		)
		if err != nil {
			t.Fatal(err)
		}
		return encoded
	}
	add := func(p *resourcepb.TypePresentation, n int) {
		for len(p.GetStatusConditions()) < n {
			p.StatusConditions = append(p.StatusConditions, &resourcepb.StatusCondition{Type: "a", TrueWord: "b"})
		}
	}
	if err := ValidateWire(frame(func(p *resourcepb.TypePresentation) {
		add(p, resourcev2.MaxPresentationStatusConditions)
		word := strings.Repeat("w", resourcev2.MaxStatusWordBytes)
		p.StatusConditions[0] = &resourcepb.StatusCondition{Type: word, TrueWord: word, FalseWord: word}
	}), response); err != nil {
		t.Fatalf("a member at its bounds: %v", err)
	}
	long := strings.Repeat("w", resourcev2.MaxStatusWordBytes+1)
	for name, mutate := range map[string]func(p *resourcepb.TypePresentation){
		"five entries":      func(p *resourcepb.TypePresentation) { add(p, resourcev2.MaxPresentationStatusConditions+1) },
		"a long type":       func(p *resourcepb.TypePresentation) { p.StatusConditions[0].Type = long },
		"a long true word":  func(p *resourcepb.TypePresentation) { p.StatusConditions[0].TrueWord = long },
		"a long false word": func(p *resourcepb.TypePresentation) { p.StatusConditions[0].FalseWord = long },
	} {
		if got := resourcev2.ErrorCode(ValidateWire(frame(mutate), response)); got != "RESOURCE_LIMIT" {
			t.Errorf("%s: code %q, want RESOURCE_LIMIT", name, got)
		}
	}
}
