package plugin

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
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

// presentationField is ResourceType.presentation on the wire. 16 carries the
// history declarations, 17 the keys and 18 to 20 the search metadata.
const presentationField protowire.Number = 21

// beforePresentationAnnounces is what a host announces when it reads everything this
// SDK reads but type presentation.
const beforePresentationAnnounces = searchMetadataAnnounces

func typePresentation() *resourcev2.TypePresentation {
	return &resourcev2.TypePresentation{
		Columns: []resourcev2.ColumnHint{
			{
				ID:    "state",
				Title: "State",
				Path:  resourcev2.FieldPath{"status", "phase"},
				Cell:  resourcev2.CellKindStatus,
			},
			{
				ID:       "size",
				Title:    "Size",
				Path:     resourcev2.FieldPath{"spec", "size"},
				Cell:     resourcev2.CellKindNumber,
				Priority: 1,
			},
		},
		CreatedField: resourcev2.FieldPath{"metadata", "created"},
		StatusField:  resourcev2.FieldPath{"status", "phase"},
		StatusRoles:  map[string]string{"Ready": resourcev2.StatusRoleHealthy, "Broken": resourcev2.StatusRoleError},
		ConditionsField: &resourcev2.ConditionsHint{
			Path:   resourcev2.FieldPath{"status", "conditions"},
			Type:   "type",
			Status: "status",
		},
		ReadOnlyPaths: []resourcev2.FieldPath{{"metadata", "version"}},
		Group:         "custom",
		List:          resourcev2.ListModeNone,
	}
}

// presentationCatalog declares a presentation on two of three types, with the
// facts, links and history of the other gated declarations beside them, so a test
// can tell what the gate withholds from what it keeps.
func presentationCatalog() resourcev2.Catalog {
	catalog := historyCatalog()
	catalog.Types[0].Presentation = typePresentation()
	catalog.Types[1].Presentation = &resourcev2.TypePresentation{Group: "built-in"}
	return catalog
}

// A host that predates type presentation refuses a catalog carrying it, so a
// plugin states it only to a host that announced it reads it, whatever else the
// host announced, and the SDK client announces it.
func TestTypePresentationReachesOnlyHostsThatAnnouncedIt(t *testing.T) {
	provider := &mixedAuthorityProvider{catalog: presentationCatalog()}
	s := &server{impl: provider}
	suffix := ",typePresentation"
	for _, tc := range []struct {
		name      string
		announced []string
		want      bool
	}{
		{"a host built before extension traits", nil, false},
		{"a host that announces an empty list", []string{""}, false},
		{"a host of SDK v0.58.0", []string{v058Announces}, false},
		{"a host that reads all but presentation", []string{beforePresentationAnnounces}, false},
		{"a host of SDK v0.58.0 on two headers", []string{"pointReads", "linkKeys,historyDeclarations"}, false},
		{"a host that announces only presentation", []string{"typePresentation"}, true},
		{"the earlier presentation trait is not it", []string{"presentation"}, false},
		{"this SDK's client", []string{thisSDKAnnounces}, true},
		{"a second header", []string{"pointReads", "typePresentation"}, true},
		{"another case", []string{"TYPEPRESENTATION"}, false},
		{"at the cap of 1024 bytes", []string{strings.Repeat("x", 1024-len(suffix)) + suffix}, true},
		{"a byte over the cap", []string{strings.Repeat("x", 1025-len(suffix)) + suffix}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requirePresentationSent(t, s, provider.catalog, tc.announced, tc.want)
		})
	}
	if own := provider.catalog.Types[0].Presentation; own == nil || len(own.Columns) != 2 {
		t.Fatalf("the plugin's own catalog was rewritten: %#v", own)
	}
}

// requirePresentationSent fails unless a call that announced these headers was sent the presentation of exactly the
// types that declare one, when sent is true, and of none otherwise.
func requirePresentationSent(
	t *testing.T, s *server, catalog resourcev2.Catalog, announced []string, sent bool,
) {
	t.Helper()
	out, err := s.Call(announcing(announced...), environmentCatalogRequest())
	if err != nil {
		t.Fatal(err)
	}
	types := out.GetCatalog().GetTypes()
	if len(types) != len(catalog.Types) {
		t.Fatalf("catalog of %d types", len(types))
	}
	for i, resourceType := range types {
		encoded, marshalErr := proto.Marshal(resourceType)
		if marshalErr != nil {
			t.Fatal(marshalErr)
		}
		want := sent && catalog.Types[i].Presentation != nil
		if got := slices.Contains(fieldNumbers(t, encoded), presentationField); got != want {
			t.Errorf("type %s: presentation on the wire = %v, want %v", resourceType.GetType(), got, want)
		}
		if got := resourceType.GetPresentation() != nil; got != want {
			t.Errorf("type %s: presentation decoded = %v, want %v", resourceType.GetType(), got, want)
		}
	}
}

// Over a real connection the SDK's own client reads the presentation back whole,
// and a host that announced everything but type presentation is told everything
// else it reads and no presentation.
func TestTypePresentationOverTheTransport(t *testing.T) {
	provider := &mixedAuthorityProvider{catalog: presentationCatalog()}
	s := grpc.NewServer()
	RegisterServer(s, provider)
	conn := pipe(t, s)

	got, err := NewClient(
		conn,
	).Catalog(t.Context(), resourcev2.CatalogRequest{Route: resourcev2.AccessRoute{Connection: "route"}})
	if err != nil {
		t.Fatal(err)
	}
	if want := typePresentation(); !equalPresentation(got.Types[0].Presentation, want) {
		t.Errorf("the client read %#v, want %#v", got.Types[0].Presentation, want)
	}
	if got.Types[2].Presentation != nil {
		t.Errorf("a type that declares none was read with %#v", got.Types[2].Presentation)
	}

	ctx := metadata.AppendToOutgoingContext(t.Context(), featureExtensionsMetadata, beforePresentationAnnounces)
	var out resourcepb.Response
	err = conn.Invoke(ctx, resourcepb.ResourceProvider_Call_FullMethodName, environmentCatalogRequest(), &out)
	if err != nil {
		t.Fatal(err)
	}
	for _, resourceType := range out.GetCatalog().GetTypes() {
		if resourceType.GetPresentation() != nil {
			t.Errorf("a host without type presentation was sent a presentation of %s", resourceType.GetType())
		}
		if len(resourceType.GetFacts()) != 4 || len(resourceType.GetEnvironment()) != 1 {
			t.Errorf("a host without type presentation lost what it announced on %s", resourceType.GetType())
		}
	}
}

func equalPresentation(a, b *resourcev2.TypePresentation) bool {
	left, errLeft := resourcev2.ToProtoCatalog(resourcev2.Catalog{
		Provider: "p", Revision: "r", Coverage: resourcev2.Coverage{Kind: "complete"},
		Types: []resourcev2.ResourceType{{
			Type: "t", Representations: []resourcev2.Representation{testRepresentation()}, Presentation: a,
		}},
	})
	right, errRight := resourcev2.ToProtoCatalog(resourcev2.Catalog{
		Provider: "p", Revision: "r", Coverage: resourcev2.Coverage{Kind: "complete"},
		Types: []resourcev2.ResourceType{{
			Type: "t", Representations: []resourcev2.Representation{testRepresentation()}, Presentation: b,
		}},
	})
	return errLeft == nil && errRight == nil &&
		proto.Equal(left.GetTypes()[0].GetPresentation(), right.GetTypes()[0].GetPresentation()) &&
		(left.GetTypes()[0].GetPresentation() != nil) == (right.GetTypes()[0].GetPresentation() != nil)
}

// beforePresentation is the response schema of every SDK that predates type
// presentation: ResourceType without field 21, rebuilt in a private registry so it
// can live beside the current one under the same names.
func beforePresentation(t *testing.T) protoreflect.MessageDescriptor {
	t.Helper()
	fdp := protodesc.ToFileDescriptorProto(resourcepb.File_proto_resource_v2_domain_proto)
	removed := false
	for _, message := range fdp.GetMessageType() {
		if message.GetName() != "ResourceType" {
			continue
		}
		message.Field = slices.DeleteFunc(message.GetField(), func(field *descriptorpb.FieldDescriptorProto) bool {
			if field.GetNumber() != int32(presentationField) {
				return false
			}
			removed = true
			return true
		})
	}
	if !removed {
		t.Fatal("the schema before type presentation still has it")
	}
	file, err := protodesc.NewFile(fdp, new(protoregistry.Files))
	if err != nil {
		t.Fatal(err)
	}
	return file.Messages().ByName("Response")
}

// A host built on an SDK that predates type presentation rejects any field it does
// not know, and one that fails to admit a plugin's catalog does not start the
// plugin. Whatever the plugin declares, such a host is sent a catalog it admits,
// and a host that does announce the trait is the only one that gets the block.
func TestAHostThatPredatesTypePresentationAdmitsWhatAPluginSends(t *testing.T) {
	old := beforePresentation(t)
	s := &server{impl: &mixedAuthorityProvider{catalog: presentationCatalog()}}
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
	for _, announced := range [][]string{nil, {v058Announces}, {beforePresentationAnnounces}, {"presentation"}} {
		if err := admit(announced...); err != nil {
			t.Errorf("a host that announced %q refused the catalog: %v", announced, err)
		}
	}
	if err := admit(thisSDKAnnounces); err == nil {
		t.Error("the check does not tell a catalog with the block from one without it")
	}
}

// An old plugin never sends the block: a catalog built without it decodes on this
// SDK's host side with none.
func TestACatalogFromAPluginBeforeTypePresentationHasNone(t *testing.T) {
	catalog := historyCatalog()
	wire, err := resourcev2.ToProtoCatalog(catalog)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := proto.Marshal(
		&resourcepb.Response{Version: contract.ResourceWire, Result: &resourcepb.Response_Catalog{Catalog: wire}},
	)
	if err != nil {
		t.Fatal(err)
	}
	response := resourcepb.File_proto_resource_v2_domain_proto.Messages().ByName("Response")
	if err = ValidateWire(encoded, response); err != nil {
		t.Fatal(err)
	}
	var out resourcepb.Response
	if err = proto.Unmarshal(encoded, &out); err != nil {
		t.Fatal(err)
	}
	decoded, err := resourcev2.FromProtoCatalog(out.GetCatalog())
	if err != nil {
		t.Fatal(err)
	}
	for _, resourceType := range decoded.Types {
		if resourceType.Presentation != nil {
			t.Errorf("%s gained %#v", resourceType.Type, resourceType.Presentation)
		}
	}
}

// presentationWire encodes a catalog response whose first type carries the
// presentation, for a check of the raw bytes.
func presentationWire(t *testing.T, mutate func(p *resourcepb.TypePresentation)) []byte {
	t.Helper()
	catalog := presentationCatalog()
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

func wirePath(n int) *resourcepb.FieldPath {
	path := &resourcepb.FieldPath{}
	for i := range n {
		path.Segments = append(path.Segments, "k"+strconv.Itoa(i))
	}
	return path
}

// Every list, string and count of the block is bounded on the raw bytes, before
// the generated decoder builds it.
func TestTypePresentationIsBoundedOnTheWire(t *testing.T) {
	response := resourcepb.File_proto_resource_v2_domain_proto.Messages().ByName("Response")
	if err := ValidateWire(presentationWire(t, func(*resourcepb.TypePresentation) {}), response); err != nil {
		t.Fatalf("a declaration within its bounds: %v", err)
	}
	for _, tc := range []struct {
		name   string
		mutate func(p *resourcepb.TypePresentation)
		code   string
	}{
		{"33 columns", func(p *resourcepb.TypePresentation) {
			for len(p.GetColumns()) <= resourcev2.MaxPresentationColumns {
				p.Columns = append(p.Columns, &resourcepb.ColumnHint{
					Id: "c" + strconv.Itoa(len(p.GetColumns())), Title: "T", Path: wirePath(1), Cell: "text",
				})
			}
		}, "RESOURCE_LIMIT"},
		{"65 status words", func(p *resourcepb.TypePresentation) {
			for i := range resourcev2.MaxPresentationStatusRoles + 1 {
				p.StatusRoles = append(p.StatusRoles, &resourcepb.StatusRole{Word: "w" + strconv.Itoa(i), Role: "info"})
			}
		}, "RESOURCE_LIMIT"},
		{"65 read-only paths", func(p *resourcepb.TypePresentation) {
			for len(p.GetReadOnlyPaths()) <= resourcev2.MaxPresentationReadOnlyPaths {
				p.ReadOnlyPaths = append(p.ReadOnlyPaths, wirePath(1))
			}
		}, "RESOURCE_LIMIT"},
		{"a path of 17 segments", func(p *resourcepb.TypePresentation) {
			p.StatusField = wirePath(resourcev2.MaxFieldPathSegments + 1)
		}, "RESOURCE_LIMIT"},
		{"a path segment of 257 bytes", func(p *resourcepb.TypePresentation) {
			p.StatusField = &resourcepb.FieldPath{Segments: []string{strings.Repeat("s", resourcev2.MaxFieldPathSegmentBytes+1)}}
		}, "RESOURCE_LIMIT"},
		{"a column id of 65 bytes", func(p *resourcepb.TypePresentation) {
			p.Columns[0].Id = strings.Repeat("i", resourcev2.MaxColumnIDBytes+1)
		}, "RESOURCE_LIMIT"},
		{"a column title of 65 bytes", func(p *resourcepb.TypePresentation) {
			p.Columns[0].Title = strings.Repeat("t", resourcev2.MaxColumnTitleBytes+1)
		}, "RESOURCE_LIMIT"},
		{"a column description of 257 bytes", func(p *resourcepb.TypePresentation) {
			p.Columns[0].Description = strings.Repeat("d", resourcev2.MaxColumnDescriptionBytes+1)
		}, "RESOURCE_LIMIT"},
		{"a status word of 129 bytes", func(p *resourcepb.TypePresentation) {
			p.StatusRoles[0].Word = strings.Repeat("w", resourcev2.MaxStatusWordBytes+1)
		}, "RESOURCE_LIMIT"},
		{"a status role of 17 bytes", func(p *resourcepb.TypePresentation) {
			p.StatusRoles[0].Role = strings.Repeat("r", 17)
		}, "RESOURCE_LIMIT"},
		{"a group of 65 bytes", func(p *resourcepb.TypePresentation) {
			p.Group = strings.Repeat("g", resourcev2.MaxPresentationGroupBytes+1)
		}, "RESOURCE_LIMIT"},
		{"a list mode of 17 bytes", func(p *resourcepb.TypePresentation) {
			p.List = strings.Repeat("l", 17)
		}, "RESOURCE_LIMIT"},
		{"a cell of 17 bytes", func(p *resourcepb.TypePresentation) {
			p.Columns[0].Cell = strings.Repeat("c", 17)
		}, "RESOURCE_LIMIT"},
		{"a condition member of 257 bytes", func(p *resourcepb.TypePresentation) {
			p.ConditionsField.Reason = strings.Repeat("m", resourcev2.MaxFieldPathSegmentBytes+1)
		}, "RESOURCE_LIMIT"},
		{"a status word twice", func(p *resourcepb.TypePresentation) {
			p.StatusRoles = append(p.StatusRoles, &resourcepb.StatusRole{Word: p.GetStatusRoles()[0].GetWord(), Role: "info"})
		}, "INVALID_REQUEST"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateWire(presentationWire(t, func(p *resourcepb.TypePresentation) {
				tc.mutate(p)
			}), response)
			if err == nil {
				t.Fatal("the frame was admitted")
			}
			if got := resourcev2.ErrorCode(err); got != tc.code {
				t.Errorf("code = %s, want %s (%v)", got, tc.code, err)
			}
		})
	}
}

// A client that confirms a catalog it has already read must not take the
// confirmation for the full catalog when the caller's announcement changed what
// the full catalog holds: a token issued to a host that did not announce type
// presentation is no confirmation for one that does.
func TestACatalogConfirmationHoldsOnlyForTheSameAnnouncementOfPresentation(t *testing.T) {
	provider := &snapshotProvider{}
	catalog := presentationCatalog()
	provider.current.Store(&catalog)
	var size atomic.Int64
	server := grpc.NewServer(grpc.UnaryInterceptor(func(
		ctx context.Context, req any, _ *grpc.UnaryServerInfo, next grpc.UnaryHandler,
	) (any, error) {
		resp, err := next(ctx, req)
		if response, ok := resp.(*resourcepb.Response); ok && err == nil {
			size.Store(int64(proto.Size(response)))
		}
		return resp, err
	}))
	RegisterServer(server, provider)
	conn := pipe(t, server)

	call := func(announced, offer string) (*resourcepb.Response, string) {
		t.Helper()
		ctx := metadata.AppendToOutgoingContext(
			t.Context(),
			featureExtensionsMetadata,
			announced,
			catalogSnapshotKey,
			offer,
		)
		var header metadata.MD
		var out resourcepb.Response
		err := conn.Invoke(
			ctx, resourcepb.ResourceProvider_Call_FullMethodName, environmentCatalogRequest(), &out, grpc.Header(&header),
		)
		if err != nil {
			t.Fatal(err)
		}
		token := ""
		if values := header.Get(catalogSnapshotKey); len(values) == 1 {
			token = values[0]
		}
		return &out, token
	}

	first, token := call(beforePresentationAnnounces, fullCatalog)
	if token == "" || first.GetCatalog().GetTypes()[0].GetPresentation() != nil {
		t.Fatalf("the first read: token %q, presentation %v", token, first.GetCatalog().GetTypes()[0].GetPresentation())
	}
	confirmed, _ := call(beforePresentationAnnounces, token)
	if confirmed.GetCatalog() != nil || size.Load() > 2 {
		t.Fatalf("the same announcement was not confirmed: %d bytes", size.Load())
	}
	changed, _ := call(thisSDKAnnounces, token)
	if types := changed.GetCatalog().GetTypes(); len(types) == 0 || types[0].GetPresentation() == nil {
		t.Fatal("a host that announced type presentation was told its catalog is unchanged, and has none of it")
	}
}
