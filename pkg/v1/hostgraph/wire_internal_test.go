package hostgraph

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/known/timestamppb"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/hostgraph"
)

// samples are the values of the types that a filled value cannot take from a rule of its kind: the words of a known
// set, JSON, and the types that the resource package checks.
func sampleReference() resourcev2.ResourceReference {
	incarnation := "inc"
	return resourcev2.ResourceReference{
		Address: resourcev2.ResourceAddress{
			Provider: "acme", Authority: "prod", Type: "widgets", ID: "w1",
			Scope: []resourcev2.ScopeEntry{{Dimension: "ns", Value: "a"}},
		},
		Incarnation: &incarnation,
	}
}

func samples() map[reflect.Type]any {
	values := []string{"a"}
	return map[reflect.Type]any{
		reflect.TypeFor[Cause]():             CauseScan,
		reflect.TypeFor[SkipReason]():        SkipNotPermitted,
		reflect.TypeFor[UnreadReason]():      UnreadRefused,
		reflect.TypeFor[NodeState]():         NodeRemoved,
		reflect.TypeFor[Sense]():             SenseInverse,
		reflect.TypeFor[Origin]():            OriginLive,
		reflect.TypeFor[CountDirection]():    CountUp,
		reflect.TypeFor[CountReason]():       CountReason(""), // A count with a total carries no reason.
		reflect.TypeFor[ChangeKind]():        ChangeModified,
		reflect.TypeFor[EndReason]():         EndRecreated,
		reflect.TypeFor[ExplainReason]():     ExplainNotRecorded,
		reflect.TypeFor[ResetCause]():        ResetOverflow,
		reflect.TypeFor[UnavailableReason](): ReasonNotInBuild,
		reflect.TypeFor[PathDirection]():     PathAny,
		reflect.TypeFor[json.RawMessage]():   json.RawMessage(`{"a":1}`),
		reflect.TypeFor[time.Time]():         time.Date(2026, time.March, 4, 5, 6, 7, 8000, time.UTC),
		reflect.TypeFor[resourcev2.QueryScope](): resourcev2.QueryScope{
			{Dimension: "ns", Match: resourcev2.ScopeOneOf, Values: &values},
		},
		reflect.TypeFor[resourcev2.ResourceReference](): sampleReference(),
	}
}

// fill sets every exported member of a value to something other than its zero: so that a member that a codec forgets
// fails the round trip. A list has two entries, which is enough for an edge to name nodes.
func fill(value reflect.Value) {
	if sample, ok := samples()[value.Type()]; ok {
		value.Set(reflect.ValueOf(sample))
		return
	}
	switch value.Kind() { //nolint:exhaustive // The filler fills the kinds the types of this package are made of.
	case reflect.String:
		value.SetString("x")
	case reflect.Bool:
		value.SetBool(true)
	case reflect.Int:
		value.SetInt(1)
	case reflect.Pointer:
		value.Set(reflect.New(value.Type().Elem()))
		fill(value.Elem())
	case reflect.Slice:
		const entries = 2
		value.Set(reflect.MakeSlice(value.Type(), entries, entries))
		for i := range entries {
			fill(value.Index(i))
		}
	case reflect.Map:
		key, entry := reflect.New(value.Type().Key()).Elem(), reflect.New(value.Type().Elem()).Elem()
		fill(key)
		fill(entry)
		value.Set(reflect.MakeMap(value.Type()))
		value.SetMapIndex(key, entry)
	case reflect.Struct:
		for i := range value.NumField() {
			if value.Type().Field(i).IsExported() {
				fill(value.Field(i))
				if value.Type().Field(i).Name == "To" && value.Field(i).Type() == reflect.TypeFor[time.Time]() {
					// A window's bounds may not collapse at history precision.
					value.Field(i).Set(reflect.ValueOf(time.Date(2026, time.March, 4, 5, 6, 8, 0, time.UTC)))
				}
			}
		}
	default:
		panic("the test cannot fill " + value.Type().String())
	}
}

func filled[T any]() T {
	var value T
	fill(reflect.ValueOf(&value).Elem())
	if delta, ok := any(&value).(*Delta); ok {
		// A reset and changes are mutually exclusive. Exercise the reset separately.
		delta.Reset = nil
	}
	return value
}

// roundTrip holds a codec to its contract for a value of every member set: what a plugin sends is what the host
// reads, and what the host answers is what a plugin reads, whether the message goes through bytes or not.
func roundTrip[G any, W proto.Message](
	t *testing.T,
	name string,
	encode func(G) (W, error),
	decode func(W) (G, error),
) {
	t.Helper()
	t.Run(name, func(t *testing.T) {
		want := filled[G]()
		message, err := encode(want)
		require.NoError(t, err)
		got, err := decode(message)
		require.NoError(t, err)
		require.Equal(t, want, got, "a member was lost between the value and the message")

		data, err := proto.MarshalOptions{Deterministic: true}.Marshal(message)
		require.NoError(t, err)
		again := message.ProtoReflect().New().Interface()
		require.NoError(t, proto.Unmarshal(data, again))
		require.True(t, proto.Equal(message, again), "the message changed on the wire")
		decodedAgain, ok := again.(W)
		require.True(t, ok)
		got, err = decode(decodedAgain)
		require.NoError(t, err)
		require.Equal(t, want, got)
	})
}

func TestEveryRequestAndEveryAnswerRoundTripsWithEveryMemberSet(t *testing.T) {
	roundTrip(t, "InfoRequest", infallible(InfoRequest.proto), infallibleFrom(infoRequestFrom))
	roundTrip(t, "NeighbourhoodRequest", infallible(NeighbourhoodRequest.proto), neighbourhoodRequestFrom)
	roundTrip(t, "HistoryRequest", infallible(HistoryRequest.proto), historyRequestFrom)
	roundTrip(t, "ChangesRequest", ChangesRequest.proto, changesRequestFrom)
	roundTrip(t, "DiffRequest", infallible(DiffRequest.proto), diffRequestFrom)
	roundTrip(t, "FindRequest", infallible(FindRequest.proto), findRequestFrom)
	roundTrip(t, "PathRequest", infallible(PathRequest.proto), pathRequestFrom)
	roundTrip(t, "ExplainRequest", infallible(ExplainRequest.proto), explainRequestFrom)
	roundTrip(t, "CoverageRequest", infallible(CoverageRequest.proto), coverageRequestFrom)
	roundTrip(t, "CatalogRequest", infallible(CatalogRequest.proto), catalogRequestFrom)
	roundTrip(t, "ActionRunsRequest", infallible(ActionRunsRequest.proto), actionRunsRequestFrom)
	roundTrip(t, "WatchRequest", WatchRequest.proto, watchRequestFrom)
	roundTrip(t, "Info", infallible(Info.proto), infoFrom)
	roundTrip(t, "Neighbourhood", infallible(Neighbourhood.proto), neighbourhoodFrom)
	roundTrip(t, "HistoryResult", infallible(HistoryResult.proto), historyResultFrom)
	roundTrip(t, "Changes", infallible(Changes.proto), changesFrom)
	roundTrip(t, "Matches", infallible(Matches.proto), matchesFrom)
	roundTrip(t, "Path", infallible(Path.proto), pathFrom)
	roundTrip(t, "Explanation", infallible(Explanation.proto), explanationFrom)
	roundTrip(t, "CoverageResult", infallible(CoverageResult.proto), coverageResultFrom)
	roundTrip(t, "CatalogResult", infallible(CatalogResult.proto), catalogResultFrom)
	roundTrip(t, "ActionRunsResult", infallible(ActionRunsResult.proto), actionRunsResultFrom)
	roundTrip(t, "Delta", infallible(Delta.proto), deltaFrom)
	reset := Delta{Reset: &Reset{Cause: ResetExpired, Connections: []WatchedConnection{{Plugin: "p", Connection: "c"}}}}
	decoded, err := deltaFrom(reset.proto())
	require.NoError(t, err)
	require.Equal(t, reset, decoded)
}

func infallibleFrom[W, G any](decode func(W) G) func(W) (G, error) {
	return func(message W) (G, error) { return decode(message), nil }
}

func TestAnAnswerThatBreaksTheContractIsNotAccepted(t *testing.T) {
	mutations := map[string]func(*pb.NeighbourhoodResponse){
		"an edge off the end": func(m *pb.NeighbourhoodResponse) { m.Edges[0].Target = int64(len(m.GetNodes())) },
		"a negative edge":     func(m *pb.NeighbourhoodResponse) { m.Edges[0].Source = -1 },
		"a negative count":    func(m *pb.NeighbourhoodResponse) { m.Counts.Total.N = -1 },
		"missing page":        func(m *pb.NeighbourhoodResponse) { m.Page = nil },
		"missing coverage":    func(m *pb.NeighbourhoodResponse) { m.Page.Coverage = nil },
		"missing truncation":  func(m *pb.NeighbourhoodResponse) { m.Page.Truncation = nil },
		"missing total":       func(m *pb.NeighbourhoodResponse) { m.Counts.Total = nil },
		"total and reason":    func(m *pb.NeighbourhoodResponse) { m.Counts.Reason = string(CountNotCounted) },
		"missing relationship count": func(m *pb.NeighbourhoodResponse) {
			m.Counts.ByRelationship[0].Count = nil
		},
		"missing attribute count": func(m *pb.NeighbourhoodResponse) { m.Counts.ByAttribute[0].Count = nil },
		"groups without total": func(m *pb.NeighbourhoodResponse) {
			m.Counts.Total, m.Counts.Reason = nil, string(CountNotCounted)
		},
		"facts that are no JSON": func(m *pb.NeighbourhoodResponse) {
			m.Nodes[0].Attributes = "{not json"
		},
		"an instant out of range": func(m *pb.NeighbourhoodResponse) { m.Page.Settled.Seconds = 1 << 60 },
	}
	for name, mutate := range mutations {
		t.Run(name, func(t *testing.T) {
			broken := filled[Neighbourhood]().proto()
			mutate(broken)
			_, err := neighbourhoodFrom(broken)
			require.ErrorIs(t, err, errWire)
			require.Equal(t, "INTERNAL", resourcev2.ErrorCode(answerError(err)))
		})
	}
}

func TestNewResponseWordsDoNotInventFactsOrDiscardAnAnswer(t *testing.T) {
	const future = "future"
	around := filled[Neighbourhood]().proto()
	around.Page.Truncation.Causes = []string{future, string(CauseDepth)}
	around.Page.Coverage.Skipped[0].Reason = future
	around.Page.Coverage.Unread[0].Reason = future
	around.Nodes[0].State = future
	around.Edges[0].Sense, around.Edges[0].Origin = future, future
	group := around.GetCounts().GetByRelationship()[0]
	group.Sense, group.Direction = future, future
	got, err := neighbourhoodFrom(around)
	require.NoError(t, err)
	require.True(t, got.Truncation.Truncated)
	require.Equal(t, []Cause{"", CauseDepth}, got.Truncation.Causes)
	require.Empty(t, got.Coverage.Skipped[0].Reason)
	require.Empty(t, got.Coverage.Unread[0].Reason)
	require.Empty(t, got.Nodes[0].State)
	require.Empty(t, got.Edges[0].Sense)
	require.Empty(t, got.Edges[0].Origin)
	require.Empty(t, got.Counts.ByRelationship[0].Sense)
	require.Empty(t, got.Counts.ByRelationship[0].Direction)
	require.Equal(t, 1, got.Counts.ByRelationship[0].Count.N)

	matches := filled[Matches]().proto()
	matches.Matches[0].State = future
	matches.Counts[0].Count, matches.Counts[0].Reason = nil, future
	found, err := matchesFrom(matches)
	require.NoError(t, err)
	require.Empty(t, found.Matches[0].State)
	require.Nil(t, found.Counts[0].Count)
	require.Equal(t, CountNotCounted, found.Counts[0].Reason)
	_, err = countRowFrom(&pb.CountRow{Count: &pb.Count{}, Reason: future})
	require.ErrorIs(t, err, errWire)

	info, err := infoFrom(&pb.InfoResponse{Reason: future})
	require.NoError(t, err)
	require.False(t, info.Available)
	require.Empty(t, info.Reason)
}

func TestUnknownEndReasonDoesNotMakeAnEndedVersionCurrent(t *testing.T) {
	ended, err := versionFrom(&pb.Version{To: timestamppb.New(time.Unix(123, 0)), EndReason: "future"})
	require.NoError(t, err)
	require.NotZero(t, ended.To)
	require.Equal(t, EndUnknown, ended.EndReason)
	current, err := versionFrom(&pb.Version{})
	require.NoError(t, err)
	require.Empty(t, current.EndReason)
}

func TestUnknownExplanationDoesNotImplyARelationship(t *testing.T) {
	response := &pb.ExplainResponse{Page: Page{}.proto(), Reason: "future"}
	explanation, err := explanationFrom(response)
	require.NoError(t, err)
	require.False(t, explanation.Related)
	require.Equal(t, ExplainNotRecorded, explanation.Reason)
	response.Related = true
	related, err := explanationFrom(response)
	require.NoError(t, err)
	require.Empty(t, related.Reason)
}

func TestNewChangeKindsAreStillChanges(t *testing.T) {
	message := filled[Delta]().proto()
	message.Nodes[0].Kind = "future"
	edge := message.GetEdges()[0]
	edge.Kind, edge.Sense, edge.Origin = "future", "future", "future"
	got, err := deltaFrom(message)
	require.NoError(t, err)
	require.NotEmpty(t, got.Cursor)
	require.Empty(t, got.Nodes[0].Kind)
	require.Empty(t, got.Edges[0].Kind)
	require.Empty(t, got.Edges[0].Sense)
	require.Empty(t, got.Edges[0].Origin)
}

func TestMissingMarksAndContradictoryCountsAreNotExactZero(t *testing.T) {
	for _, row := range []*pb.CountRow{{}, {Count: &pb.Count{}, Reason: string(CountNotCounted)}} {
		_, err := countRowFrom(row)
		require.ErrorIs(t, err, errWire)
	}
	row, err := countRowFrom(&pb.CountRow{Reason: string(CountNotCounted)})
	require.NoError(t, err)
	require.Nil(t, row.Count)
	require.Equal(t, CountNotCounted, row.Reason)
	zero, err := countRowFrom(&pb.CountRow{Count: &pb.Count{}})
	require.NoError(t, err)
	require.Equal(t, &Count{}, zero.Count)
	for _, delta := range []*pb.WatchDelta{
		{Coverage: &pb.Coverage{}}, {Truncation: &pb.Truncation{}},
		{Coverage: &pb.Coverage{}, Truncation: &pb.Truncation{}, Resync: &pb.Resync{Cause: "expired"},
			Nodes: []*pb.NodeChange{{Kind: "added"}}},
	} {
		_, decodeErr := deltaFrom(delta)
		require.ErrorIs(t, decodeErr, errWire)
	}
}

func TestInstantsMustSurviveConversionToHistoryMicroseconds(t *testing.T) {
	for _, at := range []time.Time{time.Unix(-1, 0), time.Unix(0, 0), time.Unix(0, 999), {}} {
		_, err := findRequestFrom(&pb.FindRequest{At: timestamppb.New(at)})
		require.ErrorIs(t, err, errWire)
		require.Equal(t, "INVALID_REQUEST", resourcev2.ErrorCode(requestError(err)))
	}
	from := time.Unix(1, 150)
	to := from.Add(time.Nanosecond)
	_, decodeErr := changesRequestFrom(&pb.ChangesRequest{From: timestamppb.New(from), To: timestamppb.New(to)})
	require.ErrorIs(t, decodeErr, errWire)
	var classification *resourcev2.ResourceOperationError
	require.ErrorAs(t, requestError(decodeErr), &classification)
	require.Equal(t, "The request is not valid.", classification.Message)
	for _, r := range []requestOf{
		ChangesRequest{From: from, To: from},
		ChangesRequest{From: from, To: to},
		DiffRequest{Target: Target{Handle: "h"}, From: from, To: to},
		HistoryRequest{Target: Target{Handle: "h"}, From: time.Unix(0, 0)},
		FindRequest{Target: Target{Connection: "prod"}, Type: "widgets", At: time.Unix(0, 1)},
		NeighbourhoodRequest{Target: Target{Handle: "h"}, At: time.Unix(-1, 0)},
	} {
		require.Equal(t, "INVALID_REQUEST", resourcev2.ErrorCode(r.validate()), "%T", r)
	}
	require.NoError(t, (ChangesRequest{From: from, To: from.Add(time.Microsecond)}).validate())
}

func TestOpaqueTokenTransportLimitsAllowLargerHostEncodings(t *testing.T) {
	single := strings.Repeat("c", 8192)
	double := strings.Repeat("c", 16384)
	history := HistoryRequest{Target: Target{Handle: Handle(strings.Repeat("h", 10960))}, Cursor: single}
	find := FindRequest{Target: Target{Connection: "prod"}, Type: "widgets", Cursor: single}
	require.NoError(t, find.validate())
	find.Cursor += "x"
	require.Error(t, find.validate())
	require.NoError(t, history.validate())
	history.Cursor += "x"
	require.Error(t, history.validate())
	history.Cursor = ""
	history.Target.Handle = Handle(strings.Repeat("h", 16384))
	require.NoError(t, history.validate())
	history.Target.Handle += "x"
	require.Error(t, history.validate())
	require.NoError(t, (WatchRequest{Cursor: double}).validate())
	require.NoError(t, (ChangesRequest{Cursor: double}).validate())
	require.Error(t, (WatchRequest{Cursor: double + "x"}).validate())
	require.Error(t, (ChangesRequest{Cursor: double + "x"}).validate())
}

func TestFindBoundsMatchTheHistory(t *testing.T) {
	target := Target{Connection: "prod"}
	text := strings.Repeat("a", 512)
	for _, value := range []string{"", text, "é"} {
		require.NoError(t, (FindRequest{Target: target, Labels: map[string]string{"app": value}}).validate())
	}
	for _, value := range []string{"a\nb", "\x7f", "\x1f", text + "x"} {
		err := (FindRequest{Target: target, Labels: map[string]string{"app": value}}).validate()
		require.Equal(t, "INVALID_REQUEST", resourcev2.ErrorCode(err))
	}
	require.NoError(t, (FindRequest{Target: target, Identifier: text}).validate())
	require.Error(t, (FindRequest{Target: target, Identifier: text + "a"}).validate())
	key := &FindKey{Kind: "aws.arn", Value: strings.Repeat("a", 2048)}
	require.NoError(t, (FindRequest{Target: target, Key: key}).validate())
	key.Value += "a"
	require.Error(t, (FindRequest{Target: target, Key: key}).validate())
	count := FindRequest{
		Target: target, Count: &FindCount{Types: []string{"widgets"}}, Scope: sampleReference().Address.Scope,
	}
	require.NoError(t, count.validate())
	count.Type = "widgets"
	require.Error(t, count.validate())
	count.Type, count.Limit = "", 1
	require.Error(t, count.validate())
}

func TestARequestOutsideItsBoundsIsRefusedBeforeItIsSent(t *testing.T) {
	reference := sampleReference()
	resource := Target{Connection: "prod", Reference: &reference}
	connection := Target{Connection: "prod"}
	long := strings.Repeat("x", MaxText+1)
	cases := map[string]interface{ validate() error }{
		"a walk deeper than the bound": NeighbourhoodRequest{Target: resource, Down: MaxNeighbourhoodDepth + 1},
		"no resource":                  NeighbourhoodRequest{Target: connection},
		"a handle with a connection":   NeighbourhoodRequest{Target: Target{Handle: "h", Connection: "prod"}},
		"text that is too long":        FindRequest{Target: connection, Type: long},
		"a find that names nothing":    FindRequest{Target: connection},
		"an identifier with a name":    FindRequest{Target: connection, Identifier: "i", Name: "n"},
		"a count with a prefix": FindRequest{
			Target: connection,
			Prefix: "p",
			Count:  &FindCount{Types: []string{"widgets"}},
		},
		"a window that ends first": ChangesRequest{Target: resource, From: time.Unix(2, 0), To: time.Unix(1, 0)},
		"populations with a depth": ChangesRequest{Up: 1},
		"a resource with connections": ChangesRequest{
			Target:      resource,
			Connections: []WatchConnection{{Connection: "prod"}},
		},
		"a path with no direction": PathRequest{From: resource, To: resource},
		"a path across two connections": PathRequest{
			From:      resource,
			To:        Target{Connection: "dev", Reference: &reference},
			Direction: PathDown,
		},
		"a diff with no start": DiffRequest{Target: resource},
		"runs of a resource with no uid": ActionRunsRequest{
			Target: Target{Connection: "prod", Reference: &resourcev2.ResourceReference{Address: reference.Address}},
		},
		"a page larger than the bound": HistoryRequest{Target: resource, Limit: MaxHistoryVersions + 1},
		"a count with a cursor":        HistoryRequest{Target: resource, Count: true, Cursor: "c"},
		"a watch of a root and of more": WatchRequest{
			Root:        &WatchRoot{Target: resource},
			Connections: []WatchConnection{{Connection: "prod"}},
		},
		"a watch of too many connections": WatchRequest{
			Connections: slicesOf(MaxWatchTargets+1, WatchConnection{Connection: "prod"}),
		},
		"a catalog of a resource":        CatalogRequest{Target: resource},
		"a coverage of units and a type": CoverageRequest{Target: connection, Type: "t", Units: []Unit{{Type: "u"}}},
	}
	for name, request := range cases {
		t.Run(name, func(t *testing.T) {
			err := request.validate()
			require.Error(t, err)
			require.Equal(t, "INVALID_REQUEST", resourcev2.ErrorCode(err))
		})
	}
}

// The SDK does not know the id of its own plugin, so it cannot say whether an explicit plugin on an end of a path or
// of an explanation is the plugin's own: it holds the two ends to one connection and leaves the plugin of each to the
// host.
func TestTheEndsOfAPathMayLeaveOutOrNameThePlugin(t *testing.T) {
	reference := sampleReference()
	end := func(plugin, connection string) Target {
		return Target{PluginID: plugin, Connection: connection, Reference: &reference}
	}
	for name, tc := range map[string]struct {
		from, to Target
		valid    bool
	}{
		"neither names the plugin":           {end("", "prod"), end("", "prod"), true},
		"both name it":                       {end("acme", "prod"), end("acme", "prod"), true},
		"the first names it":                 {end("acme", "prod"), end("", "prod"), true},
		"the second names it":                {end("", "prod"), end("acme", "prod"), true},
		"one names another plugin":           {end("", "prod"), end("another", "prod"), true},
		"two other plugins":                  {end("one", "prod"), end("two", "prod"), true},
		"two connections":                    {end("", "prod"), end("acme", "dev"), false},
		"two connections of the same plugin": {end("acme", "prod"), end("acme", "dev"), false},
	} {
		t.Run(name, func(t *testing.T) {
			for _, request := range []interface{ validate() error }{
				PathRequest{From: tc.from, To: tc.to, Direction: PathDown},
				ExplainRequest{From: tc.from, To: tc.to},
			} {
				err := request.validate()
				if tc.valid {
					require.NoError(t, err)
					continue
				}
				require.Equal(t, "INVALID_REQUEST", resourcev2.ErrorCode(err))
			}
		})
	}
}

func slicesOf[T any](n int, value T) []T {
	out := make([]T, n)
	for i := range out {
		out[i] = value
	}
	return out
}

// goldenMessages reads the golden fixtures of the in-memory host: a request and its answer for each call.
func goldenMessages(t *testing.T) map[string][2]proto.Message {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join("hostgraphtest", "fixtures", "*.json"))
	require.NoError(t, err)
	require.NotEmpty(t, paths)
	out := make(map[string][2]proto.Message, len(paths))
	for _, path := range paths {
		data, readErr := os.ReadFile(path)
		require.NoError(t, readErr)
		var held struct {
			Method   string          `json:"method"`
			Request  json.RawMessage `json:"request"`
			Response json.RawMessage `json:"response"`
		}
		require.NoError(t, json.Unmarshal(data, &held))
		method := pb.File_proto_v1_hostgraph_host_graph_proto.Services().
			ByName("HostGraph").
			Methods().
			ByName(protoreflect.Name(held.Method))
		require.NotNil(t, method, path)
		request, findErr := protoregistry.GlobalTypes.FindMessageByName(method.Input().FullName())
		require.NoError(t, findErr)
		response, findErr := protoregistry.GlobalTypes.FindMessageByName(method.Output().FullName())
		require.NoError(t, findErr)
		in, answer := request.New().Interface(), response.New().Interface()
		require.NoError(t, protojson.Unmarshal(held.Request, in), path)
		require.NoError(t, protojson.Unmarshal(held.Response, answer), path)
		out[strings.TrimSuffix(filepath.Base(path), ".json")+"/"+held.Method] = [2]proto.Message{in, answer}
	}
	return out
}

// TestTheGoldenFixturesAreAcceptedAndWrittenBackUnchanged holds the wire to the fixtures a host is held to: each
// request is decoded and is valid, each answer is decoded and is written back to the message it was read from.
func TestTheGoldenFixturesAreAcceptedAndWrittenBackUnchanged(t *testing.T) {
	for name, pair := range goldenMessages(t) {
		t.Run(name, func(t *testing.T) {
			method := name[strings.Index(name, "/")+1:]
			request, response := reencode(t, method, pair[0], pair[1])
			require.True(t, proto.Equal(pair[0], request), "the request changed")
			require.True(t, proto.Equal(pair[1], response), "the answer changed")
		})
	}
}

// reencode reads a request and an answer of a method into Go values, checks the request, and writes both back.
func reencode(t *testing.T, method string, request, response proto.Message) (proto.Message, proto.Message) {
	t.Helper()
	switch method {
	case "Info":
		return codec(t, request, infallibleFrom(infoRequestFrom), infallible(InfoRequest.proto)),
			codec(t, response, infoFrom, infallible(Info.proto))
	case "Neighbourhood":
		return codec(t, request, neighbourhoodRequestFrom, infallible(NeighbourhoodRequest.proto)),
			codec(t, response, neighbourhoodFrom, infallible(Neighbourhood.proto))
	case "History":
		return codec(t, request, historyRequestFrom, infallible(HistoryRequest.proto)),
			codec(t, response, historyResultFrom, infallible(HistoryResult.proto))
	case "Changes":
		return codec(t, request, changesRequestFrom, ChangesRequest.proto),
			codec(t, response, changesFrom, infallible(Changes.proto))
	case "Find":
		return codec(t, request, findRequestFrom, infallible(FindRequest.proto)),
			codec(t, response, matchesFrom, infallible(Matches.proto))
	case "Path":
		return codec(t, request, pathRequestFrom, infallible(PathRequest.proto)),
			codec(t, response, pathFrom, infallible(Path.proto))
	case "Diff":
		return codec(t, request, diffRequestFrom, infallible(DiffRequest.proto)),
			codec(t, response, changesFrom, infallible(Changes.proto))
	case "Explain":
		return codec(t, request, explainRequestFrom, infallible(ExplainRequest.proto)),
			codec(t, response, explanationFrom, infallible(Explanation.proto))
	case "Coverage":
		return codec(t, request, coverageRequestFrom, infallible(CoverageRequest.proto)),
			codec(t, response, coverageResultFrom, infallible(CoverageResult.proto))
	case "Catalog":
		return codec(t, request, catalogRequestFrom, infallible(CatalogRequest.proto)),
			codec(t, response, catalogResultFrom, infallible(CatalogResult.proto))
	case "ActionRuns":
		return codec(t, request, actionRunsRequestFrom, infallible(ActionRunsRequest.proto)),
			codec(t, response, actionRunsResultFrom, infallible(ActionRunsResult.proto))
	}
	t.Fatalf("the fixtures hold a method the test does not know: %s", method)
	return nil, nil
}

// codec reads a message into a Go value, holds a request to its contract, and writes the value back.
func codec[W proto.Message, G any](
	t *testing.T,
	message proto.Message,
	decode func(W) (G, error),
	encode func(G) (W, error),
) proto.Message {
	t.Helper()
	typed, ok := message.(W)
	require.True(t, ok)
	value, err := decode(typed)
	require.NoError(t, err)
	if checked, isRequest := any(value).(requestOf); isRequest {
		require.NoError(t, checked.validate(), "a golden request is not valid")
	}
	back, err := encode(value)
	require.NoError(t, err)
	return back
}

// FuzzTheDecodingOfARequest feeds the decoders of the server bytes of every request, and holds what they accept to the
// contract: a request that decodes and is valid is written back to the request it was decoded from.
func FuzzTheDecodingOfARequest(f *testing.F) {
	seeds := []proto.Message{
		filled[NeighbourhoodRequest]().proto(), filled[HistoryRequest]().proto(), filled[DiffRequest]().proto(),
		filled[FindRequest]().proto(), filled[PathRequest]().proto(), filled[ExplainRequest]().proto(),
		filled[CoverageRequest]().proto(), filled[CatalogRequest]().proto(), filled[ActionRunsRequest]().proto(),
		filled[InfoRequest]().proto(),
	}
	for i, seed := range seeds {
		data, err := proto.Marshal(seed)
		require.NoError(f, err)
		f.Add(uint8(i), data)
	}
	f.Fuzz(func(t *testing.T, which uint8, data []byte) {
		switch which % 10 {
		case 0:
			settle(
				t,
				data,
				&pb.NeighbourhoodRequest{},
				neighbourhoodRequestFrom,
				infallible(NeighbourhoodRequest.proto),
			)
		case 1:
			settle(t, data, &pb.HistoryRequest{}, historyRequestFrom, infallible(HistoryRequest.proto))
		case 2:
			settle(t, data, &pb.DiffRequest{}, diffRequestFrom, infallible(DiffRequest.proto))
		case 3:
			settle(t, data, &pb.FindRequest{}, findRequestFrom, infallible(FindRequest.proto))
		case 4:
			settle(t, data, &pb.PathRequest{}, pathRequestFrom, infallible(PathRequest.proto))
		case 5:
			settle(t, data, &pb.ExplainRequest{}, explainRequestFrom, infallible(ExplainRequest.proto))
		case 6:
			settle(t, data, &pb.CoverageRequest{}, coverageRequestFrom, infallible(CoverageRequest.proto))
		case 7:
			settle(t, data, &pb.CatalogRequest{}, catalogRequestFrom, infallible(CatalogRequest.proto))
		case 8:
			settle(t, data, &pb.ActionRunsRequest{}, actionRunsRequestFrom, infallible(ActionRunsRequest.proto))
		default:
			settle(t, data, &pb.InfoRequest{}, infallibleFrom(infoRequestFrom), infallible(InfoRequest.proto))
		}
	})
}

func settle[W proto.Message, G requestOf](
	t *testing.T,
	data []byte,
	message W,
	decode func(W) (G, error),
	encode func(G) (W, error),
) {
	t.Helper()
	if proto.Unmarshal(data, message) != nil {
		return
	}
	request, err := decode(message)
	if err != nil || request.validate() != nil {
		return
	}
	back, err := encode(request)
	require.NoError(t, err)
	again, err := decode(back)
	require.NoError(t, err)
	require.Equal(t, request, again)
}
