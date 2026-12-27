package hostconnections

import (
	"context"
	"net"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

// ownerOfOne answers as an owner that holds one object, or none: an exact read that names another incarnation than the
// held one answers RESET_REQUIRED, as Kubernetes does.
type ownerOfOne struct {
	catalogService
	held *resourcev2.Record
}

func (s *ownerOfOne) ResolveTarget(
	_ context.Context, _ []byte, _ string, in ResolveTargetRequest,
) (ResolvedTarget, error) {
	return ResolvedTarget{TargetID: "target", Target: resourcev2.ReadTarget{
		Route: in.Route, Provider: "example", Authority: "authority", Type: in.Type, Scope: in.Scope,
		Representation: in.Representation,
	}}, nil
}

func (s *ownerOfOne) Get(
	_ context.Context, _ []byte, _, _ string, in resourcev2.GetRequest,
) (resourcev2.Record, error) {
	switch {
	case s.held == nil:
		return resourcev2.Record{}, resourcev2.NewError("NOT_FOUND", "not there")
	case in.Reference.Incarnation != nil && *in.Reference.Incarnation != *s.held.Reference.Incarnation:
		return resourcev2.Record{}, resourcev2.NewError("RESET_REQUIRED", "another one")
	}
	return *s.held, nil
}

func TestChosenReadsTheObjectThatWasPickedAndNoOther(t *testing.T) {
	listener := bufconn.Listen(1024 * 1024)
	server := grpc.NewServer()
	service := &ownerOfOne{catalogService: catalogService{catalog: resourcev2.Catalog{
		Provider: "example", Revision: "catalog-1", Coverage: resourcev2.Coverage{Kind: "complete"},
		Types: []resourcev2.ResourceType{{
			Type: "document", IdentityDimensions: []resourcev2.Dimension{}, QueryDimensions: []resourcev2.Dimension{},
			Representations:       []resourcev2.Representation{{ID: "document", Revision: "1"}},
			DefaultRepresentation: "document",
			Capabilities: []resourcev2.Capability{
				{Operation: resourcev2.OperationGet, Scope: resourcev2.QueryScope{}},
			},
		}},
	}}}
	RegisterServer(server, service)
	go func() { _ = server.Serve(listener) }()
	defer server.Stop()
	conn, err := grpc.NewClient("passthrough:///chosen", grpc.WithTransportCredentials(insecure.NewCredentials()),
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

	incarnation, revision := "uid-1", "7"
	picked := resourcev2.ResourceReference{Address: resourcev2.ResourceAddress{
		Provider: "example", Authority: "authority", Type: "document", ID: "node-a", Scope: []resourcev2.ScopeEntry{},
	}, Incarnation: &incarnation}
	held := resourcev2.Record{
		Reference: picked, Representation: resourcev2.Representation{ID: "document", Revision: "1"},
		Body: resourcev2.Value{Kind: "map", Map: map[string]resourcev2.Value{
			"spec": {Kind: "map", Map: map[string]resourcev2.Value{"unschedulable": {Kind: "bool", Bool: true}}},
		}},
		Coverage: resourcev2.Coverage{Kind: "complete"}, SourceRevision: &revision,
	}
	service.held = &held
	record, err := Chosen(ctx, client, "owner", route, picked)
	require.NoError(t, err)
	require.Equal(t, "7", *record.SourceRevision)
	value, found := Field(record, "spec", "unschedulable")
	require.True(t, found)
	require.True(t, value.Bool)
	_, found = Field(record, "spec", "missing")
	require.False(t, found)

	replaced := held
	other := "uid-2"
	replaced.Reference.Incarnation = &other
	service.held = &replaced
	_, err = Chosen(ctx, client, "owner", route, picked)
	require.Equal(t, "CONFLICT", resourcev2.ErrorCode(err), "%v", err)

	service.held = nil
	_, err = Chosen(ctx, client, "owner", route, picked)
	require.Equal(t, "CONFLICT", resourcev2.ErrorCode(err), "%v", err)
}
