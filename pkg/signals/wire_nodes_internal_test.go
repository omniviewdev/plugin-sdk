package signals

import (
	"math"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/signals/unit"
)

func nodeSubject(name string) resourcev2.Subject {
	incarnation := "uid-" + name
	return resourcev2.Subject{
		Route: resourcev2.AccessRoute{Connection: "prod"},
		Reference: &resourcev2.ResourceReference{
			Address: resourcev2.ResourceAddress{
				Provider: "kubernetes", Authority: "auth-1", Type: "core/v1/Pod", ID: name,
				Scope: []resourcev2.ScopeEntry{{Dimension: "namespace", Value: "default"}, {Dimension: "zone", Value: "a"}},
			},
			Incarnation: &incarnation,
		},
		Part: &resourcev2.Part{Kind: "container", Name: "main"},
	}
}

func nodeFrames(t *testing.T) map[string]Frame {
	t.Helper()
	labels := []Label{{Key: "a", Value: "1"}, {Key: "b", Value: "2"}, {Key: "c", Value: "3"}}
	series := NewGridSeries(SeriesSpec{
		Source: Source{PluginID: "p", ConnectionID: "prod", Native: true}, Rows: 2, Signal: "cpu", Unit: unit.Cores,
		Labels: labels,
	}, Grid{From: 1_795_000_000_000_000, Step: 15_000_000})
	_, err := series.AddSubject("p", nodeSubject("api-1"))
	require.NoError(t, err)
	series.Point(1)
	series.Point(2)
	seriesFrame, err := series.Frame()
	require.NoError(t, err)

	logs := NewLogs(LogsSpec{Rows: 1})
	pod, err := logs.AddSubject("p", nodeSubject("api-2"))
	require.NoError(t, err)
	source, err := logs.AddSource("api-2/main", pod, true, labels...)
	require.NoError(t, err)
	logs.Line(Line{Source: source, Time: 1_795_000_000_000_000, Body: []byte("line")})
	logsFrame, err := logs.Frame()
	require.NoError(t, err)

	numeric := NewNumeric(NumericSpec{Signal: "cpu", Unit: unit.Cores})
	wide, err := numeric.AddSubject("p", resourcev2.Subject{Route: resourcev2.AccessRoute{Connection: "prod"}})
	require.NoError(t, err)
	numeric.Value(wide, 1, 1_795_000_000_000_000)
	numericFrame, err := numeric.Frame()
	require.NoError(t, err)

	return map[string]Frame{
		"series": seriesFrame, "logs": logsFrame, "numeric": numericFrame,
		"no data": NoData(KindNumeric, StatusMissing, "gone"),
	}
}

func marshalFrame(t *testing.T, frame *Frame) []byte {
	t.Helper()
	data, err := proto.MarshalOptions{Deterministic: true}.Marshal(frame.ToProto())
	require.NoError(t, err)
	return data
}

// What Validate counts of a response is what admission counts of its bytes, message for message, which is what makes
// the limits of the sender and of the wire one set.
func TestTheMemoryOfAFrameIsWhatAdmissionCounts(t *testing.T) {
	for name, frame := range nodeFrames(t) {
		t.Run(name, func(t *testing.T) {
			s := wireScan{maxStructs: math.MaxInt}
			require.Nil(t, s.message(marshalFrame(t, &frame), wireRoots[signalsPackage+"Frame"].msg))
			require.Equal(t, s.structs, frameStructCost(&frame))
		})
	}
}

// The bytes that a frame takes on the wire are counted before it is sent, as protobuf writes them.
func TestTheEncodedBytesOfAFrameAreWhatTheRuntimeWrites(t *testing.T) {
	for name, frame := range nodeFrames(t) {
		t.Run(name, func(t *testing.T) {
			require.Equal(t, len(marshalFrame(t, &frame)), frameEncodedBytes(&frame))
		})
	}
}

// The costs that the tables carry are lower bounds of what the generated types take, so that a type that grows leaves
// the budget honest and a type that shrinks, or a table that is written too small, fails here.
func TestTheCostOfAMessageIsWhatItsGeneratedTypeTakes(t *testing.T) {
	for _, m := range wireMessages() {
		mt, err := protoregistry.GlobalTypes.FindMessageByName(protoreflect.FullName(m.name))
		require.NoError(t, err, m.name)
		size := int(reflect.TypeOf(mt.Zero().Interface()).Elem().Size())
		require.LessOrEqual(t, m.cost, size, "%s: the cost is a lower bound", m.name)
		require.LessOrEqual(t, size, 2*m.cost, "%s: and an honest one", m.name)
	}
	var smallest int
	for _, m := range wireMessages() {
		mt, _ := protoregistry.GlobalTypes.FindMessageByName(protoreflect.FullName(m.name))
		size := int(reflect.TypeOf(mt.Zero().Interface()).Elem().Size())
		if smallest == 0 || size < smallest {
			smallest = size
		}
	}
	require.Equal(t, messageHeaderBytes, smallest, "the header is what the smallest message takes")
}

// A response whose subject tables are many and small is little by Size and about as much by memory as the budget holds,
// and its bytes on the wire are many: it is the frame count where the encoded size passes the cap of a message that
// separates what the sender accepts from what it refuses, with Size and memory inside their bounds on both sides.
func TestAResponseThatIsOnlyTooManyBytesOnTheWireIsRefusedByItsEncodedSize(t *testing.T) {
	b := NewLogs(LogsSpec{})
	for i := range MaxTableEntries {
		wide := resourcev2.Subject{Route: resourcev2.AccessRoute{Connection: "c" + strconv.Itoa(i)}}
		_, err := b.AddSubject(strings.Repeat("p", 10), wide)
		require.NoError(t, err)
	}
	frame, err := b.Frame()
	require.NoError(t, err)
	one := QueryResponse{Frames: []Frame{frame}}
	_, _, per := responseCosts(&one)
	edge := MaxWireMessageBytes/per + 1

	over := QueryResponse{Frames: slices.Repeat([]Frame{frame}, edge)}
	size, structs, encoded := responseCosts(&over)
	t.Logf("%d frames: size %d, memory %d, encoded %d", edge, size, structs, encoded)
	require.Greater(t, encoded, MaxWireMessageBytes)
	require.LessOrEqual(t, size, MaxResponseBytes, "Size is not what refuses it")
	require.LessOrEqual(t, structs, maxWireStructBytes, "memory is not what refuses it")
	requireRule(t, over.Validate(), RuleSize)
	require.Error(t, AdmitWire(signalsPackage+"QueryResponse", marshalResponse(t, &over)))

	under := QueryResponse{Frames: slices.Repeat([]Frame{frame}, edge-1)}
	require.NoError(t, under.Validate())
	require.NoError(t, AdmitWire(signalsPackage+"QueryResponse", marshalResponse(t, &under)))
}

func marshalResponse(t *testing.T, r *QueryResponse) []byte {
	t.Helper()
	data, err := proto.MarshalOptions{Deterministic: true}.Marshal(r.ToProto())
	require.NoError(t, err)
	return data
}

func requireRule(t *testing.T, err error, rule Rule) {
	t.Helper()
	var refusal *Error
	require.ErrorAs(t, err, &refusal)
	require.Equal(t, rule, refusal.Rule)
}

// A subject's texts are read against what is left of its budget, and the string that is over it is refused before its
// bytes are copied.
func TestAStringOverTheBudgetIsRefusedWhileItIsRead(t *testing.T) {
	d := jsonDecoder{data: []byte(`"` + strings.Repeat("a", 1<<20) + `"`)}
	d.strWithin(100)
	require.NotNil(t, d.err)
	require.Equal(t, RuleSubjectEntry, d.err.Rule)
	require.Zero(t, cap(d.scratch), "nothing of the string was copied")

	escaped := jsonDecoder{data: []byte(`"` + strings.Repeat(`\n`, 1<<10) + `"`)}
	escaped.strWithin(100)
	require.NotNil(t, escaped.err)
	require.LessOrEqual(t, cap(escaped.scratch), 100+utf8.UTFMax*2+64, "an escape is held to the budget too")
}
