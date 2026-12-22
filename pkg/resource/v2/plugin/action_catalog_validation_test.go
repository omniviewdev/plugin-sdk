package plugin

import (
	"context"
	"strconv"
	"testing"

	"google.golang.org/grpc"

	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
)

type invalidActionCatalogProvider struct{ ancillaryFixtureProvider }

func (*invalidActionCatalogProvider) GetActions(
	context.Context,
	resourcev2.AccessRoute,
	string,
) ([]sdkaction.Descriptor, error) {
	return []sdkaction.Descriptor{{
		ID: "restart", Label: "Restart", Scope: sdkaction.ScopeInstance, Streaming: true,
		Effect: sdkaction.EffectDestructive, Hidden: true,
	}}, nil
}

// uncheckedActionCatalogServer bypasses SDK admission to test the client's own checks.
type uncheckedActionCatalogServer struct {
	resourcepb.UnimplementedResourceAncillaryServer
	version uint32
	catalog string
}

func (s *uncheckedActionCatalogServer) Call(context.Context, *resourcepb.AncillaryRequest) (*resourcepb.AncillaryResponse, error) {
	return &resourcepb.AncillaryResponse{
		Version: s.version,
		Result:  &resourcepb.AncillaryResponse_Json{Json: []byte(s.catalog)},
	}, nil
}

func TestServerRefusesCatalogThatBreaksAuthoringRules(t *testing.T) {
	s := grpc.NewServer()
	RegisterServer(s, &invalidActionCatalogProvider{})
	c := NewClient(pipe(t, s))
	ctx := acceptedCatalogContext(context.Background(), t, c, testGet().Route)
	actions, err := c.GetActions(ctx, testGet().Route, "opaque/type")
	if resourcev2.ErrorCode(err) != "INVALID_REQUEST" || len(actions) != 0 {
		t.Fatalf("a hidden destructive action without confirmation was served: %v %v", actions, err)
	}
}

// ownedAction is a one-action catalog whose action names a connection owner.
func ownedAction(scope string, streaming bool, preview string) string {
	member := ""
	if preview != "" {
		member = `,"preview":"` + preview + `"`
	}
	return `[{"id":"restart","scope":"` + scope + `","streaming":` + strconv.FormatBool(streaming) +
		`,"effect":"write"` + member + `,"connectionOwner":"owner"}]`
}

func TestClientRefusesCatalogThatBreaksAuthoringRules(t *testing.T) {
	const typ = "opaque/type"
	const legacy = `[{"id":"restart","scope":"instance","streaming":false,"dangerous":true}]`
	const valid = `{"id":"restart","scope":"instance","streaming":false,"effect":"write"}`
	for _, tc := range []struct {
		name    string
		target  string
		version uint32
		catalog string
		code    string
	}{
		{"old peer", typ, 3, legacy, "UNSUPPORTED"},
		{"legacy descriptor", typ, contract.ResourceWire, legacy, "INVALID_REQUEST"},
		{"missing effect", typ, contract.ResourceWire, `[{"id":"restart","scope":"instance","streaming":false}]`,
			"INVALID_REQUEST"},
		{"legacy member despite explicit effect", typ, contract.ResourceWire,
			`[{"id":"restart","scope":"instance","streaming":false,"effect":"write","dangerous":true}]`, "INVALID_REQUEST"},
		{"legacy schema root", typ, contract.ResourceWire,
			`[{"id":"restart","scope":"instance","streaming":false,"effect":"write",` +
				`"paramsSchema":{"properties":{"name":{"type":"string"}}}}]`,
			"INVALID_REQUEST"},
		{"unsupported nested schema assertion", typ, contract.ResourceWire,
			`[{"id":"restart","scope":"instance","streaming":false,"effect":"write",` +
				`"paramsSchema":{"type":"object","properties":{"name":{"type":"string","format":"hostname"}}}}]`,
			"INVALID_REQUEST"},
		{"destructive confirmation missing", typ, contract.ResourceWire,
			`[{"id":"restart","scope":"instance","streaming":false,"effect":"destructive","hidden":true}]`, "INVALID_REQUEST"},
		{"duplicate IDs", typ, contract.ResourceWire, "[" + valid + "," + valid + "]", "INVALID_REQUEST"},
		{"wrong scope", typ, contract.ResourceWire,
			`[{"id":"restart","scope":"plugin","streaming":false,"effect":"write"}]`, "INVALID_REQUEST"},
		{"owner on an instance action", typ, contract.ResourceWire, ownedAction("instance", false, ""), "INVALID_REQUEST"},
		{"owner on a plugin action", "", contract.ResourceWire, ownedAction("plugin", false, ""), "INVALID_REQUEST"},
		{"owner on a streaming action", "", contract.ResourceWire, ownedAction("connection", true, ""), "INVALID_REQUEST"},
		{"owner with a preview", "", contract.ResourceWire, ownedAction("connection", false, "dryRun"), "INVALID_REQUEST"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := grpc.NewServer()
			resourcepb.RegisterResourceAncillaryServer(s, &uncheckedActionCatalogServer{version: tc.version, catalog: tc.catalog})
			c := NewClient(pipe(t, s))
			actions, err := c.GetActions(t.Context(), testGet().Route, tc.target)
			if resourcev2.ErrorCode(err) != tc.code || actions != nil {
				t.Fatalf("action catalog = %v, error = %v; want %s", actions, err, tc.code)
			}
		})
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
