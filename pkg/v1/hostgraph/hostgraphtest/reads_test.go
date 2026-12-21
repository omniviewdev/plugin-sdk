package hostgraphtest_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/v1/hostgraph"
	"github.com/omniviewdev/plugin-sdk/pkg/v1/hostgraph/hostgraphtest"
)

func nameOf(resource hostgraph.Resource) string { return resource.Reference.Address.ID }

func incarnationOf(resource hostgraph.Resource) string {
	if resource.Reference == nil || resource.Reference.Incarnation == nil {
		return ""
	}
	return *resource.Reference.Incarnation
}

func TestOnlyNodesNodeChangesAndVersionsNameTheIncarnationOfAResource(t *testing.T) {
	host := standardHost(t)
	ctx := t.Context()
	graph := host.Client()
	root := widgetTarget(host)

	around, err := graph.Neighbourhood(ctx, hostgraph.NeighbourhoodRequest{Target: root, Down: 1})
	require.NoError(t, err)
	require.Equal(t, "inc-1", incarnationOf(around.Nodes[0].Resource))
	history, err := graph.History(ctx, hostgraph.HistoryRequest{Target: root})
	require.NoError(t, err)
	require.Equal(t, "inc-1", history.Versions[0].Incarnation)

	changes, err := graph.Changes(ctx, hostgraph.ChangesRequest{Target: root, Down: 1})
	require.NoError(t, err)
	diff, err := graph.Diff(ctx, hostgraph.DiffRequest{Target: root, Down: 1, From: hostgraphtest.Epoch()})
	require.NoError(t, err)
	for _, answer := range []hostgraph.Changes{changes, diff} {
		require.NotEmpty(t, answer.Edges)
		for _, edge := range answer.Edges {
			require.Equal(t, "w1", nameOf(edge.Source), "the widget has an incarnation, and its end of the edge says none")
			require.Empty(t, incarnationOf(edge.Source))
			require.Empty(t, incarnationOf(edge.Target))
		}
		var widgetChanged bool
		for _, change := range answer.Nodes {
			if nameOf(change.Resource) == "w1" {
				widgetChanged = true
				require.Equal(t, "inc-1", incarnationOf(change.Resource))
			}
		}
		require.True(t, widgetChanged)
	}

	found, err := graph.Find(ctx, hostgraph.FindRequest{
		Target: hostgraph.Target{Connection: prod}, Type: "widgets", Prefix: "w1",
	})
	require.NoError(t, err)
	require.Len(t, found.Matches, 1)
	match := found.Matches[0].Resource
	require.Empty(t, incarnationOf(match))

	// The runs of one resource are the runs of one object: a node names it, and a match does not.
	for _, target := range []hostgraph.Target{match.Target(), {Handle: match.Handle}} {
		_, err = graph.ActionRuns(ctx, hostgraph.ActionRunsRequest{Target: target})
		require.Equal(t, "INVALID_REQUEST", resourcev2.ErrorCode(err))
	}
	runs, err := graph.ActionRuns(ctx, hostgraph.ActionRunsRequest{Target: around.Nodes[0].Resource.Target()})
	require.NoError(t, err)
	require.Len(t, runs.Runs, 1)
	require.Equal(t, "restart", runs.Runs[0].ActionID)

	// The link of a run is the resource as the run recorded it.
	all, err := graph.ActionRuns(ctx, hostgraph.ActionRunsRequest{Target: hostgraph.Target{Connection: prod}})
	require.NoError(t, err)
	require.Equal(t, "w1", nameOf(all.Runs[0].Links[0].Resource))
	require.Equal(t, "inc-1", incarnationOf(all.Runs[0].Links[0].Resource))
}

func TestAChangeIsAsFarFromTheRootAsTheNearerInstantHasIt(t *testing.T) {
	host := standardHost(t)
	ctx := t.Context()
	graph := host.Client()
	depths := func(changes hostgraph.Changes) map[string]int {
		out := make(map[string]int)
		for _, change := range changes.Nodes {
			out[nameOf(change.Resource)] = change.Depth
		}
		return out
	}

	// The gadget g2 was removed since the earlier instant: only that instant reaches it, at the distance it had there.
	diff, err := graph.Diff(ctx, hostgraph.DiffRequest{Target: widgetTarget(host), Down: 1, From: hostgraphtest.Epoch()})
	require.NoError(t, err)
	require.Equal(t, map[string]int{"w1": 0, "g2": 1}, depths(diff))

	// A shortcut puts s1 one relationship from the widget, where it was two: the diff gives the nearer of the two.
	widget := hostgraphtest.Ref{Connection: prod, Type: "widgets", Name: "w1"}
	sprocket := hostgraphtest.Ref{Connection: prod, Type: "sprockets", Name: "s1"}
	require.NoError(t, host.Link(hostgraphtest.Link{From: widget, To: sprocket, Relationship: "uses"}))
	host.Put(hostgraphtest.Resource{Ref: sprocket, Facts: map[string]any{"teeth": 13}})
	host.Commit()
	diff, err = graph.Diff(ctx, hostgraph.DiffRequest{Target: widgetTarget(host), Down: 2, From: hostgraphtest.Epoch()})
	require.NoError(t, err)
	require.Equal(t, map[string]int{"w1": 0, "g2": 1, "s1": 1}, depths(diff))
	for _, edge := range diff.Edges {
		require.Zero(t, edge.Depth, "an edge of the widget is as far as the widget")
	}

	// An edge is as far as its nearer end, with the sign of that end: the ends of an edge above the root are negative.
	owner := hostgraphtest.Ref{Connection: prod, Type: "widgets", Name: "x"}
	host.Put(hostgraphtest.Resource{Ref: owner})
	require.NoError(t, host.Link(hostgraphtest.Link{From: owner, To: widget, Relationship: "owns"}))
	host.Commit()
	gadget := host.Reference(hostgraphtest.Ref{Connection: prod, Type: "gadgets", Name: "g1"})
	above, err := graph.Changes(ctx, hostgraph.ChangesRequest{
		Target: hostgraph.Target{Connection: prod, Reference: &gadget}, Up: 2,
	})
	require.NoError(t, err)
	edges := make(map[string]int)
	for _, edge := range above.Edges {
		edges[nameOf(edge.Source)] = edge.Depth
	}
	require.Equal(t, map[string]int{"w1": 0, "x": -1}, edges)
}

func TestANodeAndAMatchSayHowTheyStandNowWhateverInstantWasRead(t *testing.T) {
	host := standardHost(t)
	ctx := t.Context()
	graph := host.Client()
	at := hostgraphtest.Epoch()
	root := widgetTarget(host)
	states := func(nodes []hostgraph.Node) map[string]hostgraph.NodeState {
		out := make(map[string]hostgraph.NodeState)
		for _, node := range nodes {
			out[nameOf(node.Resource)] = node.State
		}
		return out
	}
	foundStates := func(matches []hostgraph.Match) map[string]hostgraph.NodeState {
		out := make(map[string]hostgraph.NodeState)
		for _, match := range matches {
			out[nameOf(match.Resource)] = match.State
		}
		return out
	}
	find := hostgraph.FindRequest{Target: hostgraph.Target{Connection: prod}, Type: "gadgets", At: at}

	// At the first commit both gadgets exist. One of them is gone now.
	around, err := graph.Neighbourhood(ctx, hostgraph.NeighbourhoodRequest{Target: root, Down: 1, At: at})
	require.NoError(t, err)
	require.Equal(t, map[string]hostgraph.NodeState{
		"w1": hostgraph.NodeLive, "g1": hostgraph.NodeLive, "g2": hostgraph.NodeRemoved,
	}, states(around.Nodes))
	found, err := graph.Find(ctx, find)
	require.NoError(t, err)
	require.Equal(t, map[string]hostgraph.NodeState{
		"g1": hostgraph.NodeLive, "g2": hostgraph.NodeRemoved,
	}, foundStates(found.Matches))
	require.False(t, found.Matches[1].Removed, "g2 existed at the instant that was read")

	// The name of the widget comes back as another object.
	widget := hostgraphtest.Standard().Steps[0].Put[0]
	widget.Incarnation = "replacement"
	host.Put(widget)
	host.Commit()
	around, err = graph.Neighbourhood(ctx, hostgraph.NeighbourhoodRequest{Target: root, Down: 1, At: at})
	require.NoError(t, err)
	require.Equal(t, hostgraph.NodeHistorical, states(around.Nodes)["w1"])
	find.Type = "widgets"
	found, err = graph.Find(ctx, find)
	require.NoError(t, err)
	require.Equal(t, map[string]hostgraph.NodeState{
		"w1": hostgraph.NodeHistorical, "w2": hostgraph.NodeLive,
	}, foundStates(found.Matches))
	gadget := host.Reference(hostgraphtest.Ref{Connection: prod, Type: "gadgets", Name: "g1"})
	path, err := graph.Path(ctx, hostgraph.PathRequest{
		From: root, To: hostgraph.Target{Connection: prod, Reference: &gadget}, Direction: hostgraph.PathDown, At: at,
	})
	require.NoError(t, err)
	require.True(t, path.Found)
	require.Equal(t, map[string]hostgraph.NodeState{
		"w1": hostgraph.NodeHistorical, "g1": hostgraph.NodeLive,
	}, states(path.Nodes))

	// A read of now says the same of what is there now.
	around, err = graph.Neighbourhood(ctx, hostgraph.NeighbourhoodRequest{Target: root, Down: 1})
	require.NoError(t, err)
	require.Equal(t, hostgraph.NodeLive, states(around.Nodes)["w1"])
}
