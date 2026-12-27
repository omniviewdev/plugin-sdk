package hostconnections

import (
	"context"
	"net"
	"slices"
	"sync/atomic"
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

// updateCounter counts the updates that reach the host service.
type updateCounter struct {
	recordService
	updates atomic.Int32
}

func (s *updateCounter) Update(
	ctx context.Context, token []byte, owner, target string, in resourcev2.MutationRequest,
) (resourcev2.Record, error) {
	s.updates.Add(1)
	return s.recordService.Update(ctx, token, owner, target, in)
}

// A delegated update has no dry run. An owner plugin on an SDK from before the field performs the write
// it was asked to only preview, so neither the client nor the host's server carries one.
func TestADelegatedUpdateNeverCarriesADryRun(t *testing.T) {
	listener := bufconn.Listen(1024 * 1024)
	server := grpc.NewServer()
	service := &updateCounter{}
	RegisterServer(server, service)
	go func() { _ = server.Serve(listener) }()
	defer server.Stop()
	conn, err := grpc.NewClient("passthrough:///dry-run", grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return listener.DialContext(ctx)
		}))
	require.NoError(t, err)
	defer conn.Close()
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
	request := resourcev2.MutationRequest{
		Route: route, Reference: reference, Operation: "update",
		Input: resourcev2.Value{Kind: "map", Map: map[string]resourcev2.Value{}}, ExpectedRevision: &revision,
	}
	service.record = resourcev2.Record{
		Reference: reference, Representation: resourcev2.Representation{ID: "document", Revision: revision},
		Body: request.Input, Coverage: resourcev2.Coverage{Kind: "complete"},
	}

	request.DryRun = true
	_, err = client.Update(ctx, "owner", "target", request)
	require.Equal(t, "INVALID_REQUEST", resourcev2.ErrorCode(err))
	require.Zero(t, service.updates.Load(), "a dry run reached the host service through the client")

	// A caller that skips the client and sends the field itself is refused by the server.
	p, err := resourcev2.ToProtoMutationRequest(request)
	require.NoError(t, err)
	_, err = pb.NewHostConnectionsClient(conn).Call(ctx, &pb.CallRequest{
		OwnerPlugin: "owner", TargetId: "target", DelegationToken: []byte("token"),
		Operation: &pb.CallRequest_Resource{Resource: &resourcepb.Request{
			Version: contract.ResourceWire, Operation: &resourcepb.Request_Mutate{Mutate: p},
		}},
	})
	require.Error(t, err)
	require.Zero(t, service.updates.Load(), "a dry run reached the host service through the server")

	request.DryRun = false
	_, err = client.Update(ctx, "owner", "target", request)
	require.NoError(t, err)
	require.EqualValues(t, 1, service.updates.Load())
}

// The connection a plan borrows reads, and nothing is written through it: the host writes what the plan says.
func TestAPlanWritesNothingThroughItsConnection(t *testing.T) {
	listener := bufconn.Listen(1024 * 1024)
	server := grpc.NewServer()
	service := &updateCounter{}
	RegisterServer(server, service)
	go func() { _ = server.Serve(listener) }()
	defer server.Stop()
	conn, err := grpc.NewClient("passthrough:///plan", grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return listener.DialContext(ctx)
		}))
	require.NoError(t, err)
	defer conn.Close()
	binding := &Binding{}
	require.NoError(t, binding.Bind(conn))
	route := resourcev2.AccessRoute{Connection: "route"}
	ctx, err := binding.PlanContext(context.Background(), "owner", route, []byte("token"))
	require.NoError(t, err)
	client, err := FromContext(ctx)
	require.NoError(t, err)

	revision := "1"
	_, err = client.Update(ctx, "owner", "target", resourcev2.MutationRequest{
		Route: route, Operation: "update", ExpectedRevision: &revision,
		Reference: resourcev2.ResourceReference{Address: resourcev2.ResourceAddress{
			Provider: "example", Authority: "authority", Type: "document", ID: "fixture", Scope: []resourcev2.ScopeEntry{},
		}},
		Input: resourcev2.Value{Kind: "map", Map: map[string]resourcev2.Value{}},
	})
	require.Equal(t, "UNSUPPORTED", resourcev2.ErrorCode(err))
	require.Zero(t, service.updates.Load())
}

// catalogService answers the delegated catalog with the owner's catalog, as the host does.
type catalogService struct {
	testService

	catalog resourcev2.Catalog
}

func (s *catalogService) Catalog(
	context.Context, []byte, string, resourcev2.CatalogRequest,
) (resourcev2.Catalog, error) {
	return s.catalog, nil
}

// beforeDryRun is the response schema of SDK v0.58.0: the current one without Capability.dry_run, rebuilt in a private
// registry. Its strict decoder refuses a field it does not know.
func beforeDryRun(t *testing.T) protoreflect.MessageDescriptor {
	t.Helper()
	fdp := protodesc.ToFileDescriptorProto(resourcepb.File_proto_resource_v2_domain_proto)
	removed := false
	for _, message := range fdp.GetMessageType() {
		if message.GetName() != "Capability" {
			continue
		}
		message.Field = slices.DeleteFunc(message.GetField(), func(field *descriptorpb.FieldDescriptorProto) bool {
			removed = removed || field.GetNumber() == 4
			return field.GetNumber() == 4
		})
	}
	require.True(t, removed, "the schema before dry runs still has Capability.dry_run")
	file, err := protodesc.NewFile(fdp, new(protoregistry.Files))
	require.NoError(t, err)
	return file.Messages().ByName("Response")
}

// A delegated update has no dry run, so the catalog a consumer is sent over the callback never declares one: a
// consumer built on SDK v0.58.0 refuses a field it does not know, and so loses discovery.
func TestADelegatedCatalogCarriesNoDryRun(t *testing.T) {
	listener := bufconn.Listen(1024 * 1024)
	server := grpc.NewServer()
	service := &catalogService{catalog: resourcev2.Catalog{
		Provider: "example", Revision: "catalog-1", Coverage: resourcev2.Coverage{Kind: "complete"},
		Types: []resourcev2.ResourceType{{
			Type:               "document",
			IdentityDimensions: []resourcev2.Dimension{},
			QueryDimensions:    []resourcev2.Dimension{},
			Representations:    []resourcev2.Representation{{ID: "document", Revision: "1"}},
			Capabilities: []resourcev2.Capability{
				{Operation: resourcev2.OperationMutationUpdate, Scope: resourcev2.QueryScope{}, DryRun: true},
			},
		}},
	}}
	RegisterServer(server, service)
	go func() { _ = server.Serve(listener) }()
	defer server.Stop()
	conn, err := grpc.NewClient("passthrough:///catalog", grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return listener.DialContext(ctx)
		}))
	require.NoError(t, err)
	defer conn.Close()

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
	require.False(t, capabilities[0].GetDryRun(), "the delegated catalog declares a dry run")
	encoded, err := proto.Marshal(reply.GetResource())
	require.NoError(t, err)
	require.NoError(t, rp.ValidateWire(encoded, beforeDryRun(t)), "a consumer built before dry runs refuses the catalog")
}
