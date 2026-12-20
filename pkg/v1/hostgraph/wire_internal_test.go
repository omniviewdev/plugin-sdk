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

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/hostgraph"
)

// samples are the values of the types that a filled value cannot take from a rule of its kind: the words of a closed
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
		reflect.TypeFor[CountReason]():       CountNotCounted,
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
			}
		}
	default:
		panic("the test cannot fill " + value.Type().String())
	}
}

func filled[T any]() T {
	var value T
	fill(reflect.ValueOf(&value).Elem())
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
}

func infallibleFrom[W, G any](decode func(W) G) func(W) (G, error) {
	return func(message W) (G, error) { return decode(message), nil }
}

func TestAnAnswerThatBreaksTheContractIsNotAccepted(t *testing.T) {
	mutations := map[string]func(*pb.NeighbourhoodResponse){
		"an unknown word":     func(m *pb.NeighbourhoodResponse) { m.Nodes[0].State = "elsewhere" },
		"an edge off the end": func(m *pb.NeighbourhoodResponse) { m.Edges[0].Target = int64(len(m.GetNodes())) },
		"a negative edge":     func(m *pb.NeighbourhoodResponse) { m.Edges[0].Source = -1 },
		"a negative count":    func(m *pb.NeighbourhoodResponse) { m.Counts.Total.N = -1 },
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
