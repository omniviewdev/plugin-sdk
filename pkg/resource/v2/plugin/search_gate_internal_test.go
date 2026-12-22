package plugin

import (
	"context"
	"reflect"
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

// The ResourceType fields of SDK v0.58.0 end at keys = 17. 18, 19 and 20 are the search metadata.
const (
	shortNamesField protowire.Number = 18
	categoriesField protowire.Number = 19
	keywordsField   protowire.Number = 20
)

func searchCatalog() resourcev2.Catalog {
	typed := func(name string, short, categories, keywords []string) resourcev2.ResourceType {
		return resourcev2.ResourceType{
			Type: name, IdentityDimensions: []resourcev2.Dimension{}, QueryDimensions: []resourcev2.Dimension{},
			Representations: []resourcev2.Representation{testRepresentation()}, Capabilities: []resourcev2.Capability{},
			ShortNames: short, Categories: categories, Keywords: keywords,
		}
	}
	return resourcev2.Catalog{
		Provider: "search", Revision: "search-1", Coverage: resourcev2.Coverage{Kind: "complete", Paths: []string{}},
		Types: []resourcev2.ResourceType{
			typed("cluster/pod", []string{"po"}, []string{"all"}, []string{"container"}),
			typed("cluster/service", []string{"svc", "service"}, nil, nil),
			typed("cluster/node", nil, nil, nil),
		},
	}
}

// A host that predates the search metadata refuses a catalog carrying fields it does not know, so a plugin states
// them only to a host that announced it reads them, whatever else the host announced.
func TestSearchMetadataReachesOnlyHostsThatAnnouncedIt(t *testing.T) {
	provider := &mixedAuthorityProvider{catalog: searchCatalog()}
	s := &server{impl: provider}
	for _, tc := range []struct {
		name      string
		announced []string
		sent      bool
	}{
		{"a host built before extension traits", nil, false},
		{"a host that announces an empty list", []string{""}, false},
		{"a host of SDK v0.58", []string{v058Announces}, false},
		{"a host that announces only search metadata", []string{"searchMetadata"}, true},
		{"this SDK's client", []string{thisSDKAnnounces}, true},
		{"two headers", []string{"derivedFacts", "searchMetadata"}, true},
		{"another case", []string{"SEARCHMETADATA"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := s.Call(announcing(tc.announced...), environmentCatalogRequest())
			if err != nil {
				t.Fatal(err)
			}
			types := out.GetCatalog().GetTypes()
			if len(types) != 3 {
				t.Fatalf("catalog of %d types", len(types))
			}
			for i, resourceType := range types {
				requireSearchMetadata(t, resourceType, provider.catalog.Types[i], tc.sent)
			}
		})
	}
	if !reflect.DeepEqual(provider.catalog, searchCatalog()) {
		t.Fatalf("the plugin's own catalog was rewritten: %#v", provider.catalog)
	}
}

// requireSearchMetadata fails unless an encoded type carries each member that its declaration holds exactly when sent
// is true, and carries nothing on the wire for a member it was not sent.
func requireSearchMetadata(t *testing.T, encoded *resourcepb.ResourceType, declared resourcev2.ResourceType, sent bool,
) {
	t.Helper()
	name := encoded.GetType()
	raw, err := proto.Marshal(encoded)
	if err != nil {
		t.Fatal(err)
	}
	onWire := fieldNumbers(t, raw)
	for _, member := range []struct {
		number   protowire.Number
		got      []string
		declared []string
	}{
		{shortNamesField, encoded.GetShortNames(), declared.ShortNames},
		{categoriesField, encoded.GetCategories(), declared.Categories},
		{keywordsField, encoded.GetKeywords(), declared.Keywords},
	} {
		want := sent && len(member.declared) != 0
		if got := slices.Contains(onWire, member.number); got != want {
			t.Errorf("type %s: field %d on the wire = %v, want %v", name, member.number, got, want)
		}
		if want && !slices.Equal(member.got, member.declared) {
			t.Errorf("type %s: field %d carried %v, want %v", name, member.number, member.got, member.declared)
		}
	}
}

// Over a real connection a host that announces what SDK v0.58.0 announces is told everything that release reads, and
// no more. A host that announces the metadata reads it back exactly as the plugin declared it.
func TestSearchMetadataIsWithheldOverTheTransport(t *testing.T) {
	want := searchCatalog()
	request := resourcev2.CatalogRequest{Route: resourcev2.AccessRoute{Connection: "route"}}

	current := grpc.NewServer()
	RegisterServer(current, &mixedAuthorityProvider{catalog: want})
	got, err := NewClient(pipe(t, current)).Catalog(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("catalog changed across gRPC:\ngot %#v\nwant %#v", got, want)
	}

	old := grpc.NewServer(withoutAnnounced(resourcev2.FeatureSearchMetadata)...)
	RegisterServer(old, &mixedAuthorityProvider{catalog: want})
	got, err = NewClient(pipe(t, old)).Catalog(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	for _, resourceType := range got.Types {
		if resourceType.ShortNames != nil || resourceType.Categories != nil || resourceType.Keywords != nil {
			t.Fatalf("a host that did not announce the metadata was sent it for %s: %#v", resourceType.Type, resourceType)
		}
	}
	pod, service := &got.Types[0], &got.Types[1]
	wantPod, wantService := want.Types[0], want.Types[1]
	pod.ShortNames, pod.Categories, pod.Keywords = wantPod.ShortNames, wantPod.Categories, wantPod.Keywords
	service.ShortNames = wantService.ShortNames
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("a host that did not announce the metadata lost something else:\ngot %#v\nwant %#v", got, want)
	}
}

// beforeSearchMetadata is the response schema of SDK v0.58.0: ResourceType with fields 1 to 17, rebuilt in a private
// registry so it can live beside the current one under the same names. A host built on it rejects the metadata.
func beforeSearchMetadata(t *testing.T) protoreflect.MessageDescriptor {
	t.Helper()
	fdp := protodesc.ToFileDescriptorProto(resourcepb.File_proto_resource_v2_domain_proto)
	var removed []int32
	for _, message := range fdp.GetMessageType() {
		if message.GetName() != "ResourceType" {
			continue
		}
		message.Field = slices.DeleteFunc(message.GetField(), func(field *descriptorpb.FieldDescriptorProto) bool {
			if field.GetNumber() < int32(shortNamesField) || field.GetNumber() > int32(keywordsField) {
				return false
			}
			removed = append(removed, field.GetNumber())
			return true
		})
	}
	if !slices.Equal(removed, []int32{int32(shortNamesField), int32(categoriesField), int32(keywordsField)}) {
		t.Fatalf("the schema before the search metadata still has fields %v", removed)
	}
	file, err := protodesc.NewFile(fdp, new(protoregistry.Files))
	if err != nil {
		t.Fatal(err)
	}
	return file.Messages().ByName("Response")
}

// A host built on an SDK that predates the search metadata rejects any field it does not know, and one that fails to
// validate a plugin's catalog does not start the plugin. Whatever the plugin declares, such a host is sent a catalog
// it admits.
func TestAHostThatPredatesSearchMetadataAdmitsWhatAPluginSends(t *testing.T) {
	old := beforeSearchMetadata(t)
	s := &server{impl: &mixedAuthorityProvider{catalog: searchCatalog()}}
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
	if err := admit(thisSDKAnnounces); resourcev2.ErrorCode(err) != "UNSUPPORTED" {
		t.Fatalf("the old reader no longer refuses the search metadata, so this proves nothing: %v", err)
	}
	for _, announced := range [][]string{nil, {v058Announces}, {v037Announces}} {
		if err := admit(announced...); err != nil {
			t.Fatalf("a host built before the search metadata refuses the catalog it is sent (announced %v): %v", announced, err)
		}
	}
}

// A catalog that a host was sent without the metadata is never confirmed to a host that announces it, and the other
// way round: a confirmation says "the projection you hold is current", so it holds only for the announcement that
// built the projection.
func TestCatalogConfirmationFollowsTheSearchMetadataAnnouncement(t *testing.T) {
	provider := snapshotFixture(1)
	catalog := *provider.current.Load()
	catalog.Types[0].ShortNames = []string{"wd"}
	catalog.Types[0].Keywords = []string{"widget"}
	provider.current.Store(&catalog)
	server := grpc.NewServer()
	RegisterServer(server, provider)
	conn := pipe(t, server)

	read := func(announced, offer string) (*resourcepb.Response, string) {
		t.Helper()
		ctx := metadata.AppendToOutgoingContext(
			context.Background(), featureExtensionsMetadata, announced, catalogSnapshotKey, offer,
		)
		var header metadata.MD
		var out resourcepb.Response
		request := &resourcepb.Request{Version: contract.ResourceWire, Operation: &resourcepb.Request_CatalogRequest{
			CatalogRequest: &resourcepb.CatalogRequest{Route: &resourcepb.AccessRoute{Connection: "route"}},
		}}
		method := resourcepb.ResourceProvider_Call_FullMethodName
		if err := conn.Invoke(ctx, method, request, &out, grpc.Header(&header)); err != nil {
			t.Fatal(err)
		}
		token := header.Get(catalogSnapshotKey)
		if len(token) != 1 {
			t.Fatalf("the server sent snapshot tokens %v", token)
		}
		return &out, token[0]
	}
	withMetadata, withoutMetadata := thisSDKAnnounces, v058Announces

	full, token := read(withMetadata, fullCatalog)
	if got := full.GetCatalog().GetTypes()[0].GetShortNames(); !slices.Equal(got, []string{"wd"}) {
		t.Fatalf("a host that announced the metadata was sent short names %v", got)
	}
	if confirmed, _ := read(withMetadata, token); confirmed.GetCatalog() != nil {
		t.Fatal("an unchanged catalog was resent to the host that holds it")
	}
	stale, staleToken := read(withoutMetadata, token)
	if stale.GetCatalog() == nil {
		t.Fatal("a host that does not announce the metadata was confirmed a projection that carries it")
	}
	if got := stale.GetCatalog().GetTypes()[0]; len(got.GetShortNames()) != 0 || len(got.GetKeywords()) != 0 {
		t.Fatalf("a host that does not announce the metadata was sent it: %v", got)
	}
	if again, _ := read(withMetadata, staleToken); again.GetCatalog() == nil {
		t.Fatal("a host that announces the metadata was confirmed a projection built without it")
	}
}

// longCatalog is the catalog of a plugin built on SDK v0.58.0 that wrote a long description: a first sentence of 310
// characters and 2,000 bytes in all.
func longCatalog() resourcev2.Catalog {
	sentence := strings.Repeat("a", 309) + "."
	catalog := searchCatalog()
	catalog.Types = catalog.Types[:1]
	catalog.Types[0].ShortNames, catalog.Types[0].Categories, catalog.Types[0].Keywords = nil, nil, nil
	catalog.Types[0].Description = sentence + " " + strings.Repeat("b", 2000-len(sentence)-1)
	return catalog
}

// A host reads the catalog of a plugin built before the limits on a description as it always did, and a plugin built
// on this SDK is refused when it declares one that breaks them: the author sees it, not the host's user.
func TestAHostAdmitsALongDescriptionAndAnAuthorIsRefused(t *testing.T) {
	catalog := longCatalog()
	encoded, err := resourcev2.ToProtoCatalog(catalog)
	if err != nil {
		t.Fatal(err)
	}
	old := &legacyCatalogPlugin{catalog: encoded, announced: make(chan []string, 4)}
	grpcServer := grpc.NewServer()
	resourcepb.RegisterResourceProviderServer(grpcServer, old)
	got, err := NewClient(pipe(t, grpcServer)).Catalog(context.Background(),
		resourcev2.CatalogRequest{Route: resourcev2.AccessRoute{Connection: "route"}})
	if err != nil {
		t.Fatalf("a host refuses the catalog of an installed plugin: %v", err)
	}
	if got.Types[0].Description != catalog.Types[0].Description {
		t.Fatal("the description was changed")
	}

	s := &server{impl: &mixedAuthorityProvider{catalog: catalog}}
	if _, err = s.Call(announcing(thisSDKAnnounces), environmentCatalogRequest()); err == nil {
		t.Fatal("a plugin built on this SDK sent a description that breaks the limits")
	}
}

// The raw wire admission bounds the lists of search words before the generated decoder builds them.
func TestWireBoundsSearchWordLists(t *testing.T) {
	response := func(set func(*resourcepb.ResourceType)) []byte {
		catalog, err := resourcev2.ToProtoCatalog(searchCatalog())
		if err != nil {
			t.Fatal(err)
		}
		set(catalog.GetTypes()[0])
		raw, err := proto.Marshal(&resourcepb.Response{
			Version: contract.ResourceWire, Result: &resourcepb.Response_Catalog{Catalog: catalog},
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
	schema := (&resourcepb.Response{}).ProtoReflect().Descriptor()
	if err := ValidateWire(response(func(*resourcepb.ResourceType) {}), schema); err != nil {
		t.Fatalf("a catalog inside the limits is refused: %v", err)
	}
	if err := ValidateWire(response(func(r *resourcepb.ResourceType) {
		r.ShortNames = many(8, strings.Repeat("a", 16))
		r.Categories = many(8, "a")
		r.Keywords = many(8, strings.Repeat("a", 128))
	}), schema); err != nil {
		t.Fatalf("a list at the limits is refused: %v", err)
	}
	for name, set := range map[string]func(*resourcepb.ResourceType){
		"nine short names":       func(r *resourcepb.ResourceType) { r.ShortNames = many(9, "a") },
		"a thousand short names": func(r *resourcepb.ResourceType) { r.ShortNames = many(1000, "a") },
		"a long short name":      func(r *resourcepb.ResourceType) { r.ShortNames = many(1, strings.Repeat("a", 17)) },
		"nine categories":        func(r *resourcepb.ResourceType) { r.Categories = many(9, "a") },
		"a long category":        func(r *resourcepb.ResourceType) { r.Categories = many(1, strings.Repeat("a", 129)) },
		"nine keywords":          func(r *resourcepb.ResourceType) { r.Keywords = many(9, "a") },
		"a thousand keywords":    func(r *resourcepb.ResourceType) { r.Keywords = many(1000, "a") },
		"a long keyword":         func(r *resourcepb.ResourceType) { r.Keywords = many(1, strings.Repeat("a", 129)) },
	} {
		t.Run(name, func(t *testing.T) {
			err := ValidateWire(response(set), schema)
			if resourcev2.ErrorCode(err) != "RESOURCE_LIMIT" {
				t.Fatalf("got %v, want RESOURCE_LIMIT", err)
			}
		})
	}
}
