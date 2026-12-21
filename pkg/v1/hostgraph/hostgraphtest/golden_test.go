package hostgraphtest_test

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/omniviewdev/plugin-sdk/pkg/v1/hostgraph/hostgraphtest"
	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/hostgraph"
)

const fixtureMode = 0o644

func target(typeName, name string) *pb.Target {
	return &pb.Target{
		Connection: hostgraphtest.Connection,
		Reference: &resourcepb.ResourceReference{Address: &resourcepb.ResourceAddress{
			Provider: hostgraphtest.Plugin, Authority: hostgraphtest.Connection, Type: typeName, Id: name,
		}},
	}
}

func targetWithIncarnation(typeName, name, incarnation string) *pb.Target {
	held := target(typeName, name)
	held.Reference.Incarnation = proto.String(incarnation)
	return held
}

func connectionTarget() *pb.Target { return &pb.Target{Connection: hostgraphtest.Connection} }

type spec struct {
	name    string
	method  string
	request proto.Message
}

// specs are the calls the golden fixtures hold. The fixtures hold the answers: they are written from the in-memory
// host, and read by every host that is held to them.
func specs() []spec {
	first := timestamppb.New(hostgraphtest.InstantOf(0))
	return []spec{
		{"info_connection", "Info", &pb.InfoRequest{Connection: hostgraphtest.Connection}},
		{"info_whole", "Info", &pb.InfoRequest{}},
		{"neighbourhood_down", "Neighbourhood", &pb.NeighbourhoodRequest{
			Target: target("widgets", "w1"), Down: 2, Attributes: []string{"size"}, Counts: true,
		}},
		{
			"neighbourhood_both",
			"Neighbourhood",
			&pb.NeighbourhoodRequest{Target: target("gadgets", "g1"), Up: 1, Down: 1},
		},
		{
			"neighbourhood_at_first_commit",
			"Neighbourhood",
			&pb.NeighbourhoodRequest{Target: target("widgets", "w1"), Down: 1, At: first},
		},
		{"history_widget", "History", &pb.HistoryRequest{Target: target("widgets", "w1")}},
		{"history_count", "History", &pb.HistoryRequest{Target: target("widgets", "w1"), Count: true}},
		{"changes_resource", "Changes", &pb.ChangesRequest{Target: target("widgets", "w1"), Down: 1}},
		{"changes_populations", "Changes", &pb.ChangesRequest{
			Connections: []*pb.WatchConnection{
				{Connection: hostgraphtest.Connection, Types: []string{"gadgets"}},
			}, Runs: true,
		}},
		{"find_prefix", "Find", &pb.FindRequest{Target: connectionTarget(), Type: "widgets", Prefix: "w"}},
		{"find_labels", "Find", &pb.FindRequest{Target: connectionTarget(), Labels: map[string]string{"app": "alpha"}}},
		{"find_removed", "Find", &pb.FindRequest{Target: connectionTarget(), Type: "gadgets", IncludeRemoved: true}},
		{
			"find_count",
			"Find",
			&pb.FindRequest{Target: connectionTarget(), Count: &pb.FindCount{Types: []string{"widgets", "gadgets"}}},
		},
		{
			"path_down",
			"Path",
			&pb.PathRequest{From: target("widgets", "w1"), To: target("sprockets", "s1"), Direction: "down"},
		},
		{
			"path_not_found",
			"Path",
			&pb.PathRequest{From: target("widgets", "w2"), To: target("sprockets", "s1"), Direction: "down"},
		},
		{"diff_widget", "Diff", &pb.DiffRequest{Target: target("widgets", "w1"), Down: 1, From: first}},
		{"explain_related", "Explain", &pb.ExplainRequest{From: target("widgets", "w1"), To: target("gadgets", "g1")}},
		{
			"explain_unrelated",
			"Explain",
			&pb.ExplainRequest{From: target("widgets", "w1"), To: target("sprockets", "s1")},
		},
		{"coverage_discover", "Coverage", &pb.CoverageRequest{Target: connectionTarget()}},
		{"catalog", "Catalog", &pb.CatalogRequest{Target: connectionTarget()}},
		{
			"action_runs_resource",
			"ActionRuns",
			&pb.ActionRunsRequest{Target: targetWithIncarnation("widgets", "w1", "inc-1")},
		},
		{"action_runs_populations", "ActionRuns", &pb.ActionRunsRequest{Target: connectionTarget()}},
	}
}

func invoke(t *testing.T, host *hostgraphtest.Host, held spec) proto.Message {
	t.Helper()
	_, response, err := hostgraphtest.Messages(held.method)
	require.NoError(t, err)
	require.NoError(
		t,
		host.Conn().
			Invoke(context.Background(), "/omniview.hostgraph.v1.HostGraph/"+held.method, held.request, response),
	)
	return response
}

// TestTheGoldenFixturesAreTheAnswersOfTheInMemoryHost writes the fixtures when the update variable is set, and
// otherwise holds the in-memory host to them: the corpus that a host is held to is one the double can serve.
func TestTheGoldenFixturesAreTheAnswersOfTheInMemoryHost(t *testing.T) {
	host := hostgraphtest.New(t, hostgraphtest.Plugin)
	host.Load(hostgraphtest.Standard())
	if os.Getenv(hostgraphtest.UpdateEnvironment) != "" {
		for _, held := range specs() {
			response := invoke(t, host, held)
			hostgraphtest.Mask(response, false)
			data, err := hostgraphtest.EncodeCase(held.method, held.request, response)
			require.NoError(t, err)
			require.NoError(
				t,
				os.WriteFile(filepath.Join("fixtures", held.name+".json"), append(data, '\n'), fixtureMode),
			)
		}
		return
	}
	names, err := hostgraphtest.Names()
	require.NoError(t, err)
	var wanted []string
	for _, held := range specs() {
		wanted = append(wanted, held.name)
	}
	slices.Sort(wanted)
	require.Equal(
		t,
		wanted,
		names,
		"a fixture was added or removed: run `%s=1 go test ./pkg/v1/hostgraph/hostgraphtest`",
		hostgraphtest.UpdateEnvironment,
	)
	hostgraphtest.Conform(t, host.Conn(), false, host)
}
