package plugin

import (
	"context"
	"encoding/json"
	"testing"

	"google.golang.org/grpc"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
)

var undeclaredDangerousCatalog = []resourcev2.ActionDescriptor{
	{ID: "restart", Label: "Restart", Scope: resourcev2.ActionScopeInstance, Streaming: true, Dangerous: true},
}

type dangerousCatalogProvider struct{ ancillaryFixtureProvider }

func (*dangerousCatalogProvider) GetActions(
	context.Context,
	resourcev2.AccessRoute,
	string,
) ([]resourcev2.ActionDescriptor, error) {
	return undeclaredDangerousCatalog, nil
}

// v034CatalogServer answers actions the way a v0.34 plugin does: no catalog rule ran on its side.
type v034CatalogServer struct {
	resourcepb.UnimplementedResourceAncillaryServer
}

func (*v034CatalogServer) Call(context.Context, *resourcepb.AncillaryRequest) (*resourcepb.AncillaryResponse, error) {
	data, err := json.Marshal(undeclaredDangerousCatalog)
	if err != nil {
		return nil, err
	}
	return &resourcepb.AncillaryResponse{
		Version: resourcev2.WireVersion,
		Result:  &resourcepb.AncillaryResponse_Json{Json: data},
	}, nil
}

func TestServerRefusesCatalogThatBreaksAuthoringRules(t *testing.T) {
	s := grpc.NewServer()
	RegisterServer(s, &dangerousCatalogProvider{})
	c := NewClient(pipe(t, s))
	ctx := acceptedRelationshipContext(context.Background(), t, c, relationshipFixtureRequest())
	actions, err := c.GetActions(ctx, testGet().Route, "opaque/type")
	if resourcev2.ErrorCode(err) != "INVALID_REQUEST" || len(actions) != 0 {
		t.Fatalf("a dangerous action without confirmation was served: %v %v", actions, err)
	}
}

func TestClientStillDecodesCatalogThatBreaksAuthoringRules(t *testing.T) {
	s := grpc.NewServer()
	resourcepb.RegisterResourceAncillaryServer(s, &v034CatalogServer{})
	c := NewClient(pipe(t, s))
	actions, err := c.GetActions(context.Background(), testGet().Route, "opaque/type")
	if err != nil || len(actions) != 1 || !actions[0].Dangerous || actions[0].Confirmation != nil {
		t.Fatalf("a v0.34 catalog did not decode: %v %v", actions, err)
	}
}

func TestActionCatalogTargetForms(t *testing.T) {
	server := &ancillaryServer{owner: &server{impl: &ancillaryFixtureProvider{}}}
	ctx := context.Background()
	connection := resourcev2.AccessRoute{Connection: "c"}
	// A type needs a route.
	_, err := server.actionCatalog(ctx, &resourcepb.AncillaryRequest{Type: "opaque/type"}, resourcev2.AccessRoute{})
	if resourcev2.ErrorCode(err) != "INVALID_REQUEST" {
		t.Fatalf("a type without a route was discovered: %v", err)
	}
	// An empty type is discovery of a connection's actions, and with no route of the plugin's.
	for name, route := range map[string]resourcev2.AccessRoute{"plugin": {}, "connection": connection} {
		response, err := server.actionCatalog(ctx, &resourcepb.AncillaryRequest{}, route)
		if err != nil || len(response.GetJson()) == 0 {
			t.Fatalf("%s discovery was refused: %v", name, err)
		}
	}
	response, err := server.actionCatalog(ctx, &resourcepb.AncillaryRequest{Type: "opaque/type"}, connection)
	if err != nil || len(response.GetJson()) == 0 {
		t.Fatalf("type discovery was refused: %v", err)
	}
}
