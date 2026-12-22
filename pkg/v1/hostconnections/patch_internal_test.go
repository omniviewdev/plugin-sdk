package hostconnections

import (
	"context"
	"net"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	rp "github.com/omniviewdev/plugin-sdk/pkg/resource/v2/plugin"
	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/hostconnections"
)

func dialService(t *testing.T, service Service) *grpc.ClientConn {
	t.Helper()
	listener := bufconn.Listen(1024 * 1024)
	server := grpc.NewServer()
	RegisterServer(server, service)
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)
	conn, err := grpc.NewClient("passthrough:///patch", grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return listener.DialContext(ctx)
		}))
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

// A delegated update is a whole-object update. An owner plugin on an SDK from before the patch refuses the field,
// or writes nothing of what it says, so neither the client nor the host's server carries one.
func TestADelegatedUpdateNeverCarriesAPatch(t *testing.T) {
	service := &updateCounter{}
	conn := dialService(t, service)
	binding := &Binding{}
	require.NoError(t, binding.Bind(conn))
	route := resourcev2.AccessRoute{Connection: "route"}
	ctx, err := binding.Context(context.Background(), "owner", route, []byte("token"))
	require.NoError(t, err)
	client, err := FromContext(ctx)
	require.NoError(t, err)

	revision := "1"
	reference := resourcev2.ResourceReference{Address: resourcev2.ResourceAddress{
		Provider: "example", Authority: "authority", Type: "document", ID: "fixture", Scope: []resourcev2.ScopeEntry{},
	}}
	whole := resourcev2.MutationRequest{
		Route: route, Reference: reference, Operation: "update",
		Input: resourcev2.Value{Kind: "map", Map: map[string]resourcev2.Value{}}, ExpectedRevision: &revision,
	}
	service.record = resourcev2.Record{
		Reference: reference, Representation: resourcev2.Representation{ID: "document", Revision: revision},
		Body: whole.Input, Coverage: resourcev2.Coverage{Kind: "complete"},
	}
	patch := whole
	patch.Input = resourcev2.Value{}
	patch.Patch = []resourcev2.FieldChange{{
		Path: resourcev2.FieldPath{"spec", "replicas"}, Value: &resourcev2.Value{Kind: "int64", Int: "3"},
	}}

	_, err = client.Update(ctx, "owner", "target", patch)
	require.Equal(t, "INVALID_REQUEST", resourcev2.ErrorCode(err))
	require.Zero(t, service.updates.Load(), "a patch reached the host service through the client")

	// A caller that skips the client and sends the field itself is refused by the server.
	p, err := resourcev2.ToProtoMutationRequest(patch)
	require.NoError(t, err)
	_, err = pb.NewHostConnectionsClient(conn).Call(ctx, &pb.CallRequest{
		OwnerPlugin: "owner", TargetId: "target", DelegationToken: []byte("token"),
		Operation: &pb.CallRequest_Resource{Resource: &resourcepb.Request{
			Version: contract.ResourceWire, Operation: &resourcepb.Request_Mutate{Mutate: p},
		}},
	})
	require.Error(t, err)
	require.Zero(t, service.updates.Load(), "a patch reached the host service through the server")

	_, err = client.Update(ctx, "owner", "target", whole)
	require.NoError(t, err)
	require.EqualValues(t, 1, service.updates.Load())
}

// beforeFieldPatch is the response schema of SDK v0.58.0: the current one without Capability.dry_run and
// Capability.patch, rebuilt in a private registry. Its strict decoder refuses a field it does not know.
func beforeFieldPatch(t *testing.T) protoreflect.MessageDescriptor {
	t.Helper()
	fdp := protodesc.ToFileDescriptorProto(resourcepb.File_proto_resource_v2_domain_proto)
	removed := 0
	for _, message := range fdp.GetMessageType() {
		if message.GetName() != "Capability" {
			continue
		}
		message.Field = slices.DeleteFunc(message.GetField(), func(field *descriptorpb.FieldDescriptorProto) bool {
			gone := field.GetNumber() == 4 || field.GetNumber() == 5
			if gone {
				removed++
			}
			return gone
		})
	}
	require.Equal(t, 2, removed, "the schema before patches still has a field of Capability to remove")
	file, err := protodesc.NewFile(fdp, new(protoregistry.Files))
	require.NoError(t, err)
	return file.Messages().ByName("Response")
}

// A delegated update has no patch, so the catalog a consumer is sent over the callback never declares one: a
// consumer built on SDK v0.58.0 refuses a field it does not know, and so loses discovery.
func TestADelegatedCatalogCarriesNoPatch(t *testing.T) {
	conn := dialService(t, &catalogService{catalog: resourcev2.Catalog{
		Provider: "example", Revision: "catalog-1", Coverage: resourcev2.Coverage{Kind: "complete"},
		Types: []resourcev2.ResourceType{{
			Type:               "document",
			IdentityDimensions: []resourcev2.Dimension{},
			QueryDimensions:    []resourcev2.Dimension{},
			Representations:    []resourcev2.Representation{{ID: "document", Revision: "1"}},
			Capabilities: []resourcev2.Capability{{
				Operation: resourcev2.OperationMutationUpdate, Scope: resourcev2.QueryScope{}, Patch: true, DryRun: true,
			}},
		}},
	}})
	reply, err := pb.NewHostConnectionsClient(conn).Call(context.Background(), &pb.CallRequest{
		OwnerPlugin: "owner", DelegationToken: []byte("token"),
		Operation: &pb.CallRequest_Resource{Resource: &resourcepb.Request{
			Version: contract.ResourceWire,
			Operation: &resourcepb.Request_CatalogRequest{CatalogRequest: &resourcepb.CatalogRequest{
				Route: &resourcepb.AccessRoute{Connection: "route"},
			}},
		}},
	})
	require.NoError(t, err)
	capabilities := reply.GetResource().GetCatalog().GetTypes()[0].GetCapabilities()
	require.Len(t, capabilities, 1)
	require.False(t, capabilities[0].GetPatch(), "the delegated catalog declares a patch")
	require.False(t, capabilities[0].GetDryRun(), "the delegated catalog declares a dry run")
	encoded, err := proto.Marshal(reply.GetResource())
	require.NoError(t, err)
	old := beforeFieldPatch(t)
	require.NoError(t, rp.ValidateWire(encoded, old), "a consumer built before patches refuses the catalog")
}
