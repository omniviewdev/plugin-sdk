package hostgraph

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/hostgraph"
)

// largestScope is the list of scope entries that takes the most bytes to encode of the lists that validScopeEntries
// admits: entries of a dimension of one or two letters and no value, which cost three or four bytes of the text that
// the bound counts and five or six of the encoding.
func largestScope(t *testing.T) []resourcev2.ScopeEntry {
	t.Helper()
	const letters = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_.~"
	var names []string
	for _, first := range letters {
		names = append(names, string(first))
	}
	for _, first := range letters {
		for _, second := range letters {
			names = append(names, string(first)+string(second))
		}
	}
	var scope []resourcev2.ScopeEntry
	for _, name := range names {
		next := append(slices.Clone(scope), resourcev2.ScopeEntry{Dimension: name})
		if validScopeEntries(next) != nil {
			break
		}
		scope = next
	}
	require.NoError(t, validScopeEntries(scope))
	return scope
}

// largestRequests holds the largest requests that the bounds of the parts of a request admit, one of each form, and
// says how many bytes each takes to encode. Each is valid.
type largestRequests struct {
	t     *testing.T
	sizes map[string]int
}

func (l *largestRequests) add(name string, request requestOf, message proto.Message) {
	l.t.Helper()
	require.NoError(l.t, request.validate(), "%s is not valid", name)
	l.sizes[name] = proto.Size(message)
}

// addFallible adds a request whose encoding can fail.
func addFallible[M proto.Message](l *largestRequests, name string, request requestOf, message M, err error) {
	l.t.Helper()
	require.NoError(l.t, err, name)
	l.add(name, request, message)
}

func measureLargestRequests(t *testing.T) map[string]int {
	t.Helper()
	text := strings.Repeat("a", MaxText)
	texts := func(n int) []string { return slices.Repeat([]string{text}, n) }
	scope := largestScope(t)
	reference := resourcev2.ResourceReference{
		Address:     resourcev2.ResourceAddress{Provider: text, Authority: text, Type: text, Scope: scope, ID: text},
		Incarnation: &text,
	}
	byReference := Target{PluginID: text, Connection: text, Reference: &reference}
	byHandle := Target{Handle: Handle(strings.Repeat("h", MaxHandleBytes))}
	connection := Target{PluginID: text, Connection: text}
	from := time.Unix(1, 0)
	to := from.Add(time.Second)
	units := slices.Repeat([]Unit{{Type: text, Scope: scope}}, MaxCoverageUnits)
	cursor := strings.Repeat("c", MaxCursorBytes)
	watchCursor := strings.Repeat("c", MaxWatchCursorBytes)
	attributes := texts(MaxAttributeNames)
	relationships := texts(MaxRelationshipFilters)
	labels := make(map[string]string)
	for i := range MaxFindLabels {
		labels[string(rune('a'+i))+text[1:]] = text
	}
	connections := slices.Repeat([]WatchConnection{{PluginID: text, Connection: text}}, MaxWatchTargets)
	l := &largestRequests{t: t, sizes: make(map[string]int)}

	for form, target := range map[string]Target{" by reference": byReference, " by handle": byHandle} {
		neighbourhood := NeighbourhoodRequest{
			Target: target, At: from, Up: MaxNeighbourhoodDepth, Down: MaxNeighbourhoodDepth,
			Relationships: relationships, Attributes: attributes, Counts: true, CountBy: text, MaxNodes: MaxNeighbourhoodNodes,
		}
		l.add("Neighbourhood"+form, neighbourhood, neighbourhood.proto())
		history := HistoryRequest{
			Target: target, From: from, To: to, Attributes: attributes, Limit: MaxHistoryVersions, Cursor: cursor,
		}
		l.add("History"+form, history, history.proto())
		changes := ChangesRequest{
			Target: target, Up: MaxNeighbourhoodDepth, Down: MaxNeighbourhoodDepth, Relationships: relationships,
			From: from, To: to, Runs: true, Limit: MaxChangeEntries, Cursor: watchCursor,
		}
		message, err := changes.proto()
		addFallible(l, "Changes"+form, changes, message, err)
		diff := DiffRequest{
			Target: target, Up: MaxNeighbourhoodDepth, Down: MaxNeighbourhoodDepth, Relationships: relationships,
			From: from, To: to, Runs: true,
		}
		l.add("Diff"+form, diff, diff.proto())
		path := PathRequest{
			From: target, To: target, Direction: PathAny, At: from, Hops: MaxPathHops, Relationships: relationships,
		}
		l.add("Path"+form, path, path.proto())
		explain := ExplainRequest{From: target, To: target, At: from, Hops: MaxPathHops}
		l.add("Explain"+form, explain, explain.proto())
		root := WatchRoot{
			Target: target, Up: MaxNeighbourhoodDepth, Down: MaxNeighbourhoodDepth, Relationships: relationships,
		}
		watch := WatchRequest{Root: &root, Cursor: watchCursor}
		watched, err := watch.proto()
		addFallible(l, "Watch of a root"+form, watch, watched, err)
	}

	info := InfoRequest{PluginID: text, Connection: text}
	l.add("Info", info, info.proto())
	catalog := CatalogRequest{Target: connection}
	l.add("Catalog", catalog, catalog.proto())
	populations := ChangesRequest{
		Connections: connections, From: from, To: to, Runs: true, Limit: MaxChangeEntries, Cursor: watchCursor,
	}
	message, err := populations.proto()
	addFallible(l, "Changes of populations", populations, message, err)
	watch := WatchRequest{Connections: connections, Cursor: watchCursor}
	watched, err := watch.proto()
	addFallible(l, "Watch of connections", watch, watched, err)
	find := FindRequest{
		Target: connection, Type: text, Scope: scope, Prefix: text, At: from, Limit: MaxFindResults, Cursor: cursor,
		IncludeRemoved: true, Name: text, Labels: labels, Attributes: attributes,
		Key: &FindKey{Kind: text, Value: strings.Repeat("v", MaxKeyValueBytes)},
	}
	l.add("Find", find, find.proto())
	count := FindRequest{Target: connection, Scope: scope, At: from, Count: &FindCount{Types: texts(MaxCountTypes)}}
	l.add("Find that counts", count, count.proto())
	coverage := CoverageRequest{Target: connection, Units: units, From: from, To: to}
	l.add("Coverage", coverage, coverage.proto())
	runs := ActionRunsRequest{Target: connection, Units: units, From: from, To: to, Limit: MaxActionRuns, Cursor: cursor}
	l.add("ActionRuns of populations", runs, runs.proto())
	return l.sizes
}

// The bound that a host is told for the size of a request holds every request that the bounds of the parts admit, and
// it is derived from them: the largest is a coverage or a read of the runs of populations that names as many
// populations as it may, and the bound is not more than twice the largest.
func TestNoRequestThatTheBoundsAdmitIsLargerThanTheBoundThatAHostIsTold(t *testing.T) {
	var largest int
	for name, size := range measureLargestRequests(t) {
		require.LessOrEqual(t, size, MaxRequestBytes, name)
		largest = max(largest, size)
	}
	require.Greater(
		t, largest, MaxRequestBytes/2,
		"the bound is more than twice the largest request: derive it from the bounds again",
	)
}

// recordingClient is the client of a host that notes the request it is sent.
type recordingClient struct {
	pb.HostGraphClient
	sent *bool
}

func (c recordingClient) Neighbourhood(
	context.Context, *pb.NeighbourhoodRequest, ...grpc.CallOption,
) (*pb.NeighbourhoodResponse, error) {
	*c.sent = true
	return nil, errors.New("sent")
}

func (c recordingClient) Watch(
	context.Context, *pb.WatchRequest, ...grpc.CallOption,
) (pb.HostGraph_WatchClient, error) {
	*c.sent = true
	return nil, errors.New("sent")
}

// recordingService is a host service that notes the read it is asked.
type recordingService struct {
	Service
	asked *bool
}

func (s recordingService) Neighbourhood(context.Context, NeighbourhoodRequest) (Neighbourhood, error) {
	*s.asked = true
	return Neighbourhood{}, nil
}

func (s recordingService) Watch(context.Context, WatchRequest) (Stream, error) {
	*s.asked = true
	return nil, errors.New("asked")
}

// A part of a request that the bounds of the parts leave open, such as the identifier in the reference of a resource,
// is held by the size of the whole: a client refuses a request over it before it sends it, and a server refuses one
// that arrives, whether it is a read or a watch.
func TestARequestOverTheSizeBoundIsRefusedOnBothSides(t *testing.T) {
	long := strings.Repeat("a", MaxRequestBytes)
	reference := resourcev2.ResourceReference{
		Address: resourcev2.ResourceAddress{Provider: "p", Authority: "c", Type: "t", ID: long},
	}
	target := Target{Connection: "c", Reference: &reference}
	read := NeighbourhoodRequest{Target: target}
	watch := WatchRequest{Root: &WatchRoot{Target: target}}
	require.NoError(t, read.validate(), "the bounds of the parts do not hold the identifier in a reference")
	require.NoError(t, watch.validate())
	readMessage := read.proto()
	watchMessage, err := watch.proto()
	require.NoError(t, err)
	require.Greater(t, proto.Size(readMessage), MaxRequestBytes)

	var sent, asked bool
	graph := &Client{rpc: recordingClient{sent: &sent}}
	_, err = graph.Neighbourhood(t.Context(), read)
	require.Equal(t, "INVALID_REQUEST", resourcev2.ErrorCode(err))
	_, err = graph.Watch(t.Context(), watch)
	require.Equal(t, "INVALID_REQUEST", resourcev2.ErrorCode(err))
	require.False(t, sent, "a request over the bound was sent")

	server := &graphServer{service: recordingService{asked: &asked}}
	_, err = server.Neighbourhood(t.Context(), readMessage)
	require.Equal(t, codes.InvalidArgument, status.Code(err))
	require.Equal(t, codes.InvalidArgument, status.Code(server.Watch(watchMessage, nil)))
	require.False(t, asked, "a request over the bound reached the service")
}
