package plugin

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
)

// environmentField is ResourceType.environment on the wire. 13 and 14 carry the
// derived facts and links that SDK v0.30.0 added.
const environmentField protowire.Number = 15

// environmentCatalog declares an environment on the cluster type and none on the
// local one, and derived facts on both, so a test can tell what the gate withholds
// from what it keeps.
func environmentCatalog() resourcev2.Catalog {
	cluster := []resourcev2.EnvironmentIdentity{
		{Scheme: "kubernetes.namespace-uid.v1", ID: "cluster-uid", Strength: resourcev2.EnvironmentStrong, Exclusive: true},
		{Scheme: "kubernetes.root-ca.v1", ID: "ca-1", Strength: resourcev2.EnvironmentStrong},
		{Scheme: "aws.eks-cluster-arn.v1", ID: "arn:aws:eks:us-east-1:111122223333:cluster/c", Strength: resourcev2.EnvironmentWeak},
	}
	descriptor := func(name string, environment []resourcev2.EnvironmentIdentity) resourcev2.ResourceType {
		return resourcev2.ResourceType{
			Type: name, IdentityDimensions: []resourcev2.Dimension{}, QueryDimensions: []resourcev2.Dimension{},
			Representations: []resourcev2.Representation{testRepresentation()}, Capabilities: []resourcev2.Capability{},
			Facts:       []resourcev2.FactField{{Name: "kind", Kind: resourcev2.FactKindString}},
			Links:       []string{resourcev2.LinkRelationOwns},
			Environment: environment,
		}
	}
	return resourcev2.Catalog{
		Provider: "mixed", Revision: "mixed-1", Coverage: resourcev2.Coverage{Kind: "complete", Paths: []string{}},
		Types: []resourcev2.ResourceType{descriptor("cluster/pod", cluster), descriptor("localHelm/chart", nil)},
	}
}

func environmentCatalogRequest() *resourcepb.Request {
	return &resourcepb.Request{Version: contract.ResourceWire, Operation: &resourcepb.Request_CatalogRequest{
		CatalogRequest: &resourcepb.CatalogRequest{Route: &resourcepb.AccessRoute{Connection: "route"}},
	}}
}

// announcing is the context of a call from a host that sent these announcement headers.
func announcing(values ...string) context.Context {
	return metadata.NewIncomingContext(context.Background(), metadata.MD{featureExtensionsMetadata: values})
}

// fieldNumbers lists the top-level field numbers of an encoded message.
func fieldNumbers(t *testing.T, encoded []byte) []protowire.Number {
	t.Helper()
	var numbers []protowire.Number
	for len(encoded) > 0 {
		number, wire, n := protowire.ConsumeTag(encoded)
		if n < 0 {
			t.Fatal(protowire.ParseError(n))
		}
		encoded = encoded[n:]
		size := protowire.ConsumeFieldValue(number, wire, encoded)
		if size < 0 {
			t.Fatal(protowire.ParseError(size))
		}
		encoded = encoded[size:]
		numbers = append(numbers, number)
	}
	return numbers
}

// A host that predates environment fingerprints refuses a catalog carrying them,
// so a plugin states them only to a host that announced it reads them, whatever
// else the host announced, and the SDK client announces it.
func TestEnvironmentIdentityReachesOnlyHostsThatAnnouncedIt(t *testing.T) {
	provider := &mixedAuthorityProvider{catalog: environmentCatalog()}
	s := &server{impl: provider}
	suffix := ",environmentIdentity"
	for _, tc := range []struct {
		name                 string
		announced            []string
		derived, environment bool
	}{
		{"a host built before extension traits", nil, false, false},
		{"a host of SDK v0.30 or v0.31", []string{"scopeValuesWatch,derivedFacts"}, true, false},
		{"a host that announces only the environment", []string{"environmentIdentity"}, false, true},
		{"this SDK's client", []string{"scopeValuesWatch,derivedFacts,environmentIdentity"}, true, true},
		{"two headers", []string{"derivedFacts", "environmentIdentity"}, true, true},
		{"another case", []string{"ENVIRONMENTIDENTITY"}, false, false},
		{"at the cap of 1024 bytes", []string{strings.Repeat("x", 1024-len(suffix)) + suffix}, false, true},
		{"a byte over the cap", []string{strings.Repeat("x", 1025-len(suffix)) + suffix}, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := s.Call(announcing(tc.announced...), environmentCatalogRequest())
			if err != nil {
				t.Fatal(err)
			}
			types := out.GetCatalog().GetTypes()
			if len(types) != 2 {
				t.Fatalf("catalog of %d types", len(types))
			}
			for i, resourceType := range types {
				encoded, marshalErr := proto.Marshal(resourceType)
				if marshalErr != nil {
					t.Fatal(marshalErr)
				}
				wantEnvironment := tc.environment && i == 0
				if got := slices.Contains(fieldNumbers(t, encoded), environmentField); got != wantEnvironment {
					t.Errorf("type %s: environment on the wire = %v, want %v", resourceType.Type, got, wantEnvironment)
				}
				wantFingerprints := 0
				if wantEnvironment {
					wantFingerprints = len(provider.catalog.Types[i].Environment)
				}
				if got := len(resourceType.Environment); got != wantFingerprints {
					t.Errorf("type %s was sent %d fingerprints, want %d", resourceType.Type, got, wantFingerprints)
				}
				if got := len(resourceType.Facts) == 1 && len(resourceType.Links) == 1; got != tc.derived {
					t.Errorf("type %s: derived facts sent = %v, want %v", resourceType.Type, got, tc.derived)
				}
			}
		})
	}
	if got := provider.catalog.Types[0].Environment; len(got) != 3 {
		t.Fatalf("the plugin's own catalog was rewritten: %v", got)
	}
}

// Over a real connection a host that announces what SDK v0.31.0 announces is told
// everything that release reads, and no more.
func TestEnvironmentIdentityIsWithheldOverTheTransport(t *testing.T) {
	provider := &mixedAuthorityProvider{catalog: environmentCatalog()}
	s := grpc.NewServer()
	RegisterServer(s, provider)
	conn := pipe(t, s)
	for _, tc := range []struct {
		announced   string
		environment bool
	}{
		{"scopeValuesWatch,derivedFacts", false},
		{"scopeValuesWatch,derivedFacts,environmentIdentity", true},
	} {
		ctx := metadata.AppendToOutgoingContext(context.Background(), featureExtensionsMetadata, tc.announced)
		var out resourcepb.Response
		if err := conn.Invoke(ctx, resourcepb.ResourceProvider_Call_FullMethodName, environmentCatalogRequest(), &out); err != nil {
			t.Fatal(err)
		}
		types := out.GetCatalog().GetTypes()
		if len(types) != 2 {
			t.Fatalf("catalog of %d types", len(types))
		}
		if sent := len(types[0].Environment) > 0; sent != tc.environment || len(types[1].Environment) != 0 {
			t.Fatalf("a host that announced %q was sent environments %v and %v", tc.announced, types[0].Environment, types[1].Environment)
		}
		if len(types[0].Facts) != 1 {
			t.Fatalf("a host that announced %q lost the derived facts it announced", tc.announced)
		}
	}
}

// beforeEnvironment is the response schema of every SDK that predates environment
// fingerprints: ResourceType as SDK v0.31.0 ships it, with fields 1 to 14, rebuilt
// in a private registry so it can live beside the current one under the same
// names. A field added after it is as unknown to such a host as the environment.
func beforeEnvironment(t *testing.T) protoreflect.MessageDescriptor {
	t.Helper()
	fdp := protodesc.ToFileDescriptorProto(resourcepb.File_proto_resource_v2_domain_proto)
	var removed []int32
	for _, message := range fdp.GetMessageType() {
		if message.GetName() != "ResourceType" {
			continue
		}
		message.Field = slices.DeleteFunc(message.Field, func(field *descriptorpb.FieldDescriptorProto) bool {
			if field.GetNumber() <= 14 {
				return false
			}
			removed = append(removed, field.GetNumber())
			return true
		})
	}
	if !slices.Contains(removed, int32(environmentField)) {
		t.Fatalf("the schema before environment fingerprints still has them: removed %v", removed)
	}
	file, err := protodesc.NewFile(fdp, new(protoregistry.Files))
	if err != nil {
		t.Fatal(err)
	}
	return file.Messages().ByName("Response")
}

// A host built on an SDK that predates environment fingerprints rejects any field
// it does not know, and one that fails to validate a plugin's catalog does not
// start the plugin. Whatever the plugin declares, such a host is sent a catalog it
// admits.
func TestAHostThatPredatesEnvironmentFingerprintsAdmitsWhatAPluginSends(t *testing.T) {
	old := beforeEnvironment(t)
	s := &server{impl: &mixedAuthorityProvider{catalog: environmentCatalog()}}
	admit := func(announced ...string) error {
		out, err := s.Call(announcing(announced...), environmentCatalogRequest())
		if err != nil {
			t.Fatal(err)
		}
		encoded, err := proto.Marshal(out)
		if err != nil {
			t.Fatal(err)
		}
		return ValidateWire(encoded, old)
	}
	if err := admit("environmentIdentity"); resourcev2.ErrorCode(err) != "UNSUPPORTED" {
		t.Fatalf("the old reader no longer refuses an environment, so this proves nothing: %v", err)
	}
	for _, announced := range [][]string{nil, {"scopeValuesWatch,derivedFacts"}} {
		if err := admit(announced...); err != nil {
			t.Fatalf("a host built before environment fingerprints refuses the catalog it is sent (announced %v): %v", announced, err)
		}
	}
}

// legacyCatalogPlugin is a plugin built on an SDK that predates environment
// fingerprints: it declares none, ignores request metadata it does not know and
// records what the host announced.
type legacyCatalogPlugin struct {
	resourcepb.UnimplementedResourceProviderServer

	catalog   *resourcepb.Catalog
	announced chan []string
}

func (p *legacyCatalogPlugin) Call(ctx context.Context, r *resourcepb.Request) (*resourcepb.Response, error) {
	md, _ := metadata.FromIncomingContext(ctx)
	p.announced <- md.Get(featureExtensionsMetadata)
	if r.GetFeatures() != nil {
		return &resourcepb.Response{Version: contract.ResourceWire, Result: &resourcepb.Response_Features{
			Features: &resourcepb.FeatureSet{Traits: []string{"sourceSessions"}},
		}}, nil
	}
	return &resourcepb.Response{
		Version: contract.ResourceWire, Result: &resourcepb.Response_Catalog{Catalog: p.catalog},
	}, nil
}

// A host that reads environment fingerprints announces it on every call, and a
// plugin that predates them answers as it always did: the host reads its types
// with no environment and does not invent one.
func TestAnAnnouncingHostReadsAPluginThatPredatesEnvironmentFingerprints(t *testing.T) {
	catalog := environmentCatalog()
	for i := range catalog.Types {
		catalog.Types[i].Environment = nil
	}
	encoded, err := resourcev2.ToProtoCatalog(catalog)
	if err != nil {
		t.Fatal(err)
	}
	plugin := &legacyCatalogPlugin{catalog: encoded, announced: make(chan []string, 4)}
	s := grpc.NewServer()
	resourcepb.RegisterResourceProviderServer(s, plugin)
	got, err := NewClient(pipe(t, s)).Catalog(context.Background(), resourcev2.CatalogRequest{Route: resourcev2.AccessRoute{Connection: "route"}})
	if err != nil {
		t.Fatalf("a host that announces environment fingerprints refuses a plugin without them: %v", err)
	}
	for _, resourceType := range got.Types {
		if resourceType.Environment != nil {
			t.Fatalf("type %s was given an environment it did not declare: %v", resourceType.Type, resourceType.Environment)
		}
	}
	for range 2 { // the feature negotiation and the catalog
		if announced := awaitEvent(t, plugin.announced, "call"); !slices.Equal(announced, []string{thisSDKAnnounces}) {
			t.Fatalf("the host announced %v to the plugin", announced)
		}
	}
}

// The environment is bounded on the raw wire, before generated decoding allocates
// it, and its bound is its own: facts and links at their limits do not use it up.
func TestValidateWireBoundsEnvironmentFingerprints(t *testing.T) {
	resourceType := (&resourcepb.ResourceType{}).ProtoReflect().Descriptor()
	environment := func(n int) []*resourcepb.EnvironmentIdentity {
		out := make([]*resourcepb.EnvironmentIdentity, n)
		for i := range out {
			out[i] = &resourcepb.EnvironmentIdentity{Scheme: "s.v1", Id: fmt.Sprint("id", i), Strength: resourcev2.EnvironmentStrong}
		}
		return out
	}
	facts := make([]*resourcepb.FactField, resourcev2.MaxFactFields)
	for i := range facts {
		facts[i] = &resourcepb.FactField{Name: fmt.Sprint("f", i), Kind: "bool"}
	}
	for _, tc := range []struct {
		name  string
		input *resourcepb.ResourceType
		code  string
	}{
		{"at the limit", &resourcepb.ResourceType{Environment: environment(resourcev2.MaxEnvironmentIdentities)}, ""},
		{"above the limit", &resourcepb.ResourceType{Environment: environment(resourcev2.MaxEnvironmentIdentities + 1)}, "RESOURCE_LIMIT"},
		{"beside derived declarations", &resourcepb.ResourceType{
			Environment: environment(resourcev2.MaxEnvironmentIdentities), Facts: facts, Links: make([]string, resourcev2.MaxLinkRelations),
		}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			encoded, err := proto.Marshal(tc.input)
			if err != nil {
				t.Fatal(err)
			}
			if got := resourcev2.ErrorCode(ValidateWire(encoded, resourceType)); got != tc.code {
				t.Fatalf("error code %q, want %q", got, tc.code)
			}
		})
	}
}
