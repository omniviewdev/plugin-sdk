package hostgraphtest_test

import (
	"context"
	"io"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/v1/hostgraph"
	"github.com/omniviewdev/plugin-sdk/pkg/v1/hostgraph/hostgraphtest"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/hostgraph"
)

const prod = hostgraphtest.Connection

func standardHost(t *testing.T) *hostgraphtest.Host {
	t.Helper()
	host := hostgraphtest.New(t, hostgraphtest.Plugin)
	host.Load(hostgraphtest.Standard())
	return host
}

func widgetTarget(host *hostgraphtest.Host) hostgraph.Target {
	reference := host.Reference(hostgraphtest.Ref{Connection: prod, Type: "widgets", Name: "w1"})
	return hostgraph.Target{Connection: prod, Reference: &reference}
}

func TestCountsNeedWholePopulationAuthority(t *testing.T) {
	host := standardHost(t)
	graph := host.Client()
	around, err := graph.Neighbourhood(t.Context(), hostgraph.NeighbourhoodRequest{
		Target: widgetTarget(host), Counts: true, Down: 1,
	})
	require.NoError(t, err)
	require.Equal(t, &hostgraph.Counts{Reason: hostgraph.CountNotCounted}, around.Counts)
	require.Zero(t, around.Settled)
	found, err := graph.Find(t.Context(), hostgraph.FindRequest{
		Target: hostgraph.Target{Connection: prod}, Count: &hostgraph.FindCount{Types: []string{"widgets"}},
	})
	require.NoError(t, err)
	require.Len(t, found.Counts, 1)
	require.Nil(t, found.Counts[0].Count)
	require.Equal(t, hostgraph.CountNotCounted, found.Counts[0].Reason)
	require.Zero(t, found.Settled)
}

func TestCountsOnACertifiedHostAreScoped(t *testing.T) {
	host := hostgraphtest.New(t, hostgraphtest.Plugin, hostgraphtest.WithCertifiedCounts())
	host.Load(hostgraphtest.Standard())
	around, err := host.Client().Neighbourhood(t.Context(), hostgraph.NeighbourhoodRequest{
		Target: widgetTarget(host), Counts: true, CountBy: "mode",
	})
	require.NoError(t, err)
	require.Equal(t, &hostgraph.Count{N: 1}, around.Counts.Total)
	require.Len(t, around.Counts.ByAttribute, 1)
	require.JSONEq(t, `"fast"`, string(around.Counts.ByAttribute[0].Value))
	require.NotZero(t, around.Settled)
	scope := []resourcev2.ScopeEntry{{Dimension: "ns", Value: "one"}}
	host.Put(hostgraphtest.Resource{Ref: hostgraphtest.Ref{Connection: prod, Type: "widgets", Name: "w3", Scope: scope}})
	host.Commit()
	found, err := host.Client().Find(t.Context(), hostgraph.FindRequest{
		Target: hostgraph.Target{Connection: prod}, Scope: scope,
		Count: &hostgraph.FindCount{Types: []string{"widgets", "widgets"}},
	})
	require.NoError(t, err)
	require.Len(t, found.Counts, 1)
	require.Equal(t, &hostgraph.Count{N: 1}, found.Counts[0].Count)
}

func TestRunNamesAreProcessLocalAndRollbackTargetsNeedAdmission(t *testing.T) {
	var lastID string
	for range 2 {
		host := standardHost(t)
		widget := hostgraphtest.Standard().Steps[0].Put[0].Ref
		host.RecordRun(hostgraphtest.Run{
			ID: "private-id", Target: widget, Origin: &hostgraph.ActionOrigin{Kind: "rollback", OfRun: "run-1"},
		})
		all := hostgraph.ActionRunsRequest{Target: hostgraph.Target{Connection: prod}}
		runs, err := host.Client().ActionRuns(t.Context(), all)
		require.NoError(t, err)
		original := runs.Runs[0].RunID
		rollback := runs.Runs[len(runs.Runs)-1]
		require.NotEqual(t, "run-1", original)
		require.NotEqual(t, lastID, original)
		require.NotEqual(t, original, rollback.RunID)
		require.Equal(t, original, rollback.Origin.OfRun)
		lastID = original
		other := hostgraphtest.Ref{Connection: prod, Type: "sprockets", Name: "s1"}
		host.RecordRun(hostgraphtest.Run{
			ID: "elsewhere", Target: other, Origin: &hostgraph.ActionOrigin{Kind: "rollback", OfRun: "run-1"},
		})
		all.Units = []hostgraph.Unit{{Type: other.Type}}
		runs, err = host.Client().ActionRuns(t.Context(), all)
		require.NoError(t, err)
		require.Empty(t, runs.Runs[len(runs.Runs)-1].Origin.OfRun)
	}
}

func TestMaskPreservesRunRelationshipsButNotHostValues(t *testing.T) {
	message := &pb.ActionRunsResponse{Runs: []*pb.ActionRun{
		{RunId: "opaque-A"}, {RunId: "opaque-B", Origin: &pb.ActionOrigin{OfRun: "opaque-A"}},
	}}
	hostgraphtest.Mask(message, false)
	require.NotEqual(t, "opaque-A", message.GetRuns()[0].GetRunId())
	require.NotEqual(t, message.GetRuns()[0].GetRunId(), message.GetRuns()[1].GetRunId())
	require.Equal(t, message.GetRuns()[0].GetRunId(), message.GetRuns()[1].GetOrigin().GetOfRun())
	info := &pb.InfoResponse{Version: "local", Promptness: "economy"}
	hostgraphtest.Mask(info, false)
	require.Empty(t, info.GetVersion())
	require.Empty(t, info.GetPromptness())
}

func TestAnUnsuccessfulSearchDistinguishesDepthFromExhaustion(t *testing.T) {
	host := standardHost(t)
	to := host.Reference(hostgraphtest.Ref{Connection: prod, Type: "sprockets", Name: "s1"})
	r := hostgraph.PathRequest{
		From: widgetTarget(host), To: hostgraph.Target{Connection: prod, Reference: &to},
		Hops: 1, Direction: hostgraph.PathDown,
	}
	path, err := host.Client().Path(t.Context(), r)
	require.NoError(t, err)
	require.False(t, path.Found)
	require.Contains(t, path.Truncation.Causes, hostgraph.CauseDepth)
	explained, err := host.Client().Explain(t.Context(), hostgraph.ExplainRequest{From: r.From, To: r.To})
	require.NoError(t, err)
	require.Contains(t, explained.Truncation.Causes, hostgraph.CauseDepth)
	r.Relationships = []string{"owns"}
	path, err = host.Client().Path(t.Context(), r)
	require.NoError(t, err)
	require.False(t, path.Found)
	require.False(t, path.Truncation.Truncated)
}

func TestARecreationDoesNotRetargetAReferenceOrHandle(t *testing.T) {
	host := standardHost(t)
	graph := host.Client()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	around, err := graph.Neighbourhood(ctx, hostgraph.NeighbourhoodRequest{Target: widgetTarget(host), Down: 1})
	require.NoError(t, err)
	original := around.Nodes[0].Resource
	other := around.Nodes[1].Resource.Target()
	conn := &observedConn{ClientConnInterface: host.Conn()}
	stream, err := hostgraph.NewClient(conn).Watch(ctx, hostgraph.WatchRequest{
		Root: &hostgraph.WatchRoot{Target: original.Target()},
	})
	require.NoError(t, err)
	defer stream.Close()
	widget := hostgraphtest.Standard().Steps[0].Put[0]
	widget.Incarnation = "replacement"
	host.Put(widget)
	at := host.Commit()
	for _, stale := range []hostgraph.Target{original.Target(), {Handle: original.Handle}} {
		_, err = graph.Neighbourhood(ctx, hostgraph.NeighbourhoodRequest{Target: stale})
		require.Equal(t, "NOT_FOUND", resourcev2.ErrorCode(err))
		_, err = graph.History(ctx, hostgraph.HistoryRequest{Target: stale})
		require.Equal(t, "NOT_FOUND", resourcev2.ErrorCode(err))
		_, err = graph.Changes(ctx, hostgraph.ChangesRequest{Target: stale})
		require.Equal(t, "NOT_FOUND", resourcev2.ErrorCode(err))
		_, err = graph.Diff(ctx, hostgraph.DiffRequest{Target: stale, From: hostgraphtest.Epoch()})
		require.Equal(t, "NOT_FOUND", resourcev2.ErrorCode(err))
		_, err = graph.Path(ctx, hostgraph.PathRequest{From: other, To: stale, Direction: hostgraph.PathAny})
		require.Equal(t, "NOT_FOUND", resourcev2.ErrorCode(err))
		_, err = graph.Explain(ctx, hostgraph.ExplainRequest{From: stale, To: other})
		require.Equal(t, "NOT_FOUND", resourcev2.ErrorCode(err))
		_, err = graph.Watch(ctx, hostgraph.WatchRequest{Root: &hostgraph.WatchRoot{Target: stale}})
		require.Equal(t, "NOT_FOUND", resourcev2.ErrorCode(err))
		past, readErr := graph.Neighbourhood(ctx, hostgraph.NeighbourhoodRequest{Target: stale, At: hostgraphtest.Epoch()})
		require.NoError(t, readErr)
		require.Equal(t, original.Reference, past.Nodes[0].Resource.Reference)
		history, historyErr := graph.History(ctx, hostgraph.HistoryRequest{Target: stale, To: at})
		require.NoError(t, historyErr)
		require.Equal(t, *original.Reference.Incarnation, history.Versions[0].Incarnation)
	}
	_, err = stream.Recv()
	require.Equal(t, "NOT_FOUND", resourcev2.ErrorCode(err))
	conn.requireReleased(t)
	foreign := hostgraph.HistoryRequest{Target: hostgraph.Target{Handle: original.Handle}}
	_, err = standardHost(t).Client().History(ctx, foreign)
	require.Equal(t, "NOT_FOUND", resourcev2.ErrorCode(err))
}

func TestResourceRunsAreOfOneExactIncarnation(t *testing.T) {
	host := standardHost(t)
	widget := hostgraphtest.Standard().Steps[0].Put[0]
	ref := host.Reference(widget.Ref)
	original := widget.Incarnation
	widget.Incarnation = "replacement"
	host.Put(widget)
	host.Commit()
	host.RecordRun(hostgraphtest.Run{ID: "new", ActionID: "start", Target: widget.Ref})
	for uid, action := range map[string]string{original: "restart", widget.Incarnation: "start"} {
		ref.Incarnation = &uid
		result, err := host.Client().ActionRuns(t.Context(), hostgraph.ActionRunsRequest{
			Target: hostgraph.Target{Connection: prod, Reference: &ref},
		})
		require.NoError(t, err)
		require.NotEmpty(t, result.Runs)
		for _, run := range result.Runs {
			require.Equal(t, action, run.ActionID)
		}
	}
}

func TestAHiddenEndpointNeverOccupiesAPageOrReachesAStream(t *testing.T) {
	host := hostgraphtest.New(t, hostgraphtest.Plugin)
	makeRef := func(name, ns string) hostgraphtest.Ref {
		return hostgraphtest.Ref{Connection: prod, Type: "widgets", Name: name,
			Scope: []resourcev2.ScopeEntry{{Dimension: "ns", Value: ns}}}
	}
	hidden, visible := makeRef("hidden", "b"), makeRef("visible", "a")
	host.Put(hostgraphtest.Resource{Ref: hidden})
	host.Commit()
	values := []string{"a"}
	connections := []hostgraph.WatchConnection{{Connection: prod, Types: []string{"widgets"},
		Scope: resourcev2.QueryScope{{Dimension: "ns", Match: resourcev2.ScopeOneOf, Values: &values}},
	}}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	watch, err := host.Client().Watch(ctx, hostgraph.WatchRequest{Connections: connections})
	require.NoError(t, err)
	defer watch.Close()
	host.Put(hostgraphtest.Resource{Ref: hidden, Incarnation: "v2"})
	host.Put(hostgraphtest.Resource{Ref: visible, Incarnation: "v1"})
	host.Link(hostgraphtest.Link{From: visible, To: hidden, Relationship: "owns"})
	host.Commit()
	delta, err := watch.Recv()
	require.NoError(t, err)
	require.Len(t, delta.Nodes, 1)
	require.Empty(t, delta.Edges)
	require.Equal(t, visible.Name, delta.Nodes[0].Resource.Reference.Address.ID)
	host.RecordRun(hostgraphtest.Run{ID: "private", Target: hidden, Affected: []hostgraphtest.Ref{visible}})
	request := hostgraph.ChangesRequest{Connections: connections, Limit: 1, Runs: true}
	page, err := host.Client().Changes(ctx, request)
	require.NoError(t, err)
	require.Len(t, page.Nodes, 1)
	require.Empty(t, page.Edges)
	require.Equal(t, visible.Name, page.Nodes[0].Resource.Reference.Address.ID)
	if page.Next != "" {
		request.Cursor = page.Next
		page, err = host.Client().Changes(ctx, request)
		require.NoError(t, err)
		require.Empty(t, page.Nodes)
		require.Empty(t, page.Edges)
		require.Empty(t, page.Next)
	}
	require.Len(t, page.Runs, 1)
	delta, err = watch.Recv()
	require.NoError(t, err)
	require.Len(t, delta.Runs, 1)
	runs, err := host.Client().ActionRuns(ctx, hostgraph.ActionRunsRequest{
		Target: hostgraph.Target{Connection: prod}, Units: []hostgraph.Unit{{Type: visible.Type, Scope: visible.Scope}},
	})
	require.NoError(t, err)
	require.Len(t, runs.Runs, 1)
	require.NotEqual(t, "private", runs.Runs[0].RunID)
	require.Equal(t, runs.Runs[0].RunID, page.Runs[0].RunID)
	require.Equal(t, runs.Runs[0].RunID, delta.Runs[0].RunID)
	for _, links := range [][]hostgraph.RunLink{runs.Runs[0].Links, page.Runs[0].Links, delta.Runs[0].Links} {
		require.Len(t, links, 1)
		require.Equal(t, "affected", links[0].Role)
		require.Equal(t, visible.Name, links[0].Resource.Reference.Address.ID)
	}
}

// Capture the RPC lifetime, not the transport's own child context.
type observedConn struct {
	grpc.ClientConnInterface
	done <-chan struct{}
}

func (c *observedConn) NewStream(
	ctx context.Context, desc *grpc.StreamDesc, method string, opts ...grpc.CallOption,
) (grpc.ClientStream, error) {
	c.done = ctx.Done()
	return c.ClientConnInterface.NewStream(ctx, desc, method, opts...)
}

func TestTerminalReceiveReleasesTheClientContext(t *testing.T) {
	host := standardHost(t)
	conn := &observedConn{ClientConnInterface: host.Conn()}
	watch, err := hostgraph.NewClient(conn).Watch(t.Context(), hostgraph.WatchRequest{})
	require.NoError(t, err)
	defer watch.Close()
	host.Retire()
	_, err = watch.Recv()
	require.ErrorIs(t, err, io.EOF)
	conn.requireReleased(t)
}

func (c *observedConn) requireReleased(t *testing.T) {
	t.Helper()
	select {
	case <-c.done:
	default:
		t.Fatal("terminal receive left the RPC context attached to its parent")
	}
}

func TestWatchBudgetIsSharedByTheProcessAndReleasedOnClose(t *testing.T) {
	host := standardHost(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var last hostgraph.Stream
	for range 16 {
		watch, err := host.Service().Watch(ctx, hostgraph.WatchRequest{})
		require.NoError(t, err)
		defer watch.Close()
		last = watch
	}
	_, err := host.Client().Watch(ctx, hostgraph.WatchRequest{})
	require.Equal(t, "RESOURCE_LIMIT", resourcev2.ErrorCode(err))
	require.NoError(t, last.Close())
	taken, err := host.Client().Watch(ctx, hostgraph.WatchRequest{})
	require.NoError(t, err)
	require.NoError(t, taken.Close())
}

func TestWatchIgnoresUnrecordedPopulations(t *testing.T) {
	for _, typ := range []string{"", "widgets"} {
		host := standardHost(t)
		host.SetRecorded(prod, typ, false)
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		info, err := host.Client().Info(ctx, hostgraph.InfoRequest{Connection: prod})
		require.NoError(t, err)
		require.Equal(t, typ != "", info.Available)
		if typ != "" {
			coverage, readErr := host.Client().Coverage(ctx, hostgraph.CoverageRequest{
				Target: hostgraph.Target{Connection: prod}, Units: []hostgraph.Unit{{Type: typ}},
			})
			require.NoError(t, readErr)
			require.Zero(t, coverage.Populations[0].ObservedSince)
		}
		watch, watchErr := host.Client().Watch(ctx, hostgraph.WatchRequest{
			Connections: []hostgraph.WatchConnection{{Connection: prod, Types: []string{"widgets"}}},
		})
		require.NoError(t, watchErr)
		widget := hostgraphtest.Standard().Steps[0].Put[0]
		host.Put(widget)
		host.Commit()
		host.RecordRun(hostgraphtest.Run{ID: "hidden", Target: widget.Ref})
		host.Retire()
		_, err = watch.Recv()
		cancel()
		require.ErrorIs(t, err, io.EOF)
	}
}

func TestEnablingRecordingDoesNotBackfillWatchChangesOrRunLinks(t *testing.T) {
	host := standardHost(t)
	ref := hostgraphtest.Standard().Steps[0].Put[0].Ref
	start := host.Now()
	host.Advance(time.Second)
	host.SetRecorded(prod, ref.Type, false)
	host.Put(hostgraphtest.Resource{Ref: ref, Incarnation: "unrecorded"})
	host.Commit()
	host.RecordRun(hostgraphtest.Run{ID: "unrecorded", Target: ref})
	host.SetRecorded(prod, ref.Type, true)
	page, err := host.Client().Changes(t.Context(), hostgraph.ChangesRequest{From: start, Runs: true})
	require.NoError(t, err)
	require.Empty(t, page.Nodes)
	require.Empty(t, page.Runs)
}

func TestSlowReaderGetsResetInsteadOfAnUnboundedBacklog(t *testing.T) {
	host := standardHost(t)
	stream, err := host.Service().Watch(t.Context(), hostgraph.WatchRequest{})
	require.NoError(t, err)
	defer stream.Close()
	widget := hostgraphtest.Standard().Steps[0].Put[0]
	for i := range 1024 {
		widget.Facts = map[string]any{"size": strconv.Itoa(i)}
		host.Put(widget)
		host.Commit()
	}
	delta, err := stream.Recv()
	require.NoError(t, err)
	require.NotNil(t, delta.Reset)
	require.Empty(t, delta.Nodes)
	require.Empty(t, delta.Edges)
	require.Empty(t, delta.Runs)
}
