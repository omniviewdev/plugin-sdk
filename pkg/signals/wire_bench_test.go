package signals_test

import (
	"bytes"
	"slices"
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	signalspb "github.com/omniviewdev/plugin-sdk/proto/v1/signals"
)

// The benchmarks of the wire. The bytes that they report are the size of the messages, which is the same on every
// machine, and the times are what a container of two CPUs says. Nothing here asserts a number.

// currentQuery256 is the request that the hub sends most: the current value of one signal of 256 pods.
func currentQuery256() signals.QueryRequest {
	r := validRequest()
	r.Subjects = subjectsOf(signals.MaxSubjects)
	return r
}

// largeResponse is a response that holds almost MaxResponseBytes: four log lines of a million bytes.
func largeResponse(tb testing.TB) signals.QueryResponse {
	tb.Helper()
	b := signals.NewLogs(signals.LogsSpec{Rows: 4})
	pod, err := b.AddSubject(testPlugin, resource("api-1"))
	require.NoError(tb, err)
	source, err := b.AddSource("api-1/main", pod, true)
	require.NoError(tb, err)
	body := bytes.Repeat([]byte("x"), 1_000_000)
	for i := range 4 {
		b.Line(signals.Line{Source: source, Time: int64(testStart + i), Body: body})
	}
	frame, err := b.Frame()
	return signals.QueryResponse{Frames: []signals.Frame{mustFrame(tb, frame, err)}}
}

// BenchmarkQueryWire is the bytes of a current query of 256 subjects and of its numeric answer, and what it costs to
// make each message and to read it back: admission, the runtime's decoder and the conversion.
func BenchmarkQueryWire(b *testing.B) {
	request := currentQuery256()
	response := signals.QueryResponse{Frames: []signals.Frame{numericFrame(b, signals.MaxSubjects)}}
	requestBytes := marshal(b, request.ToProto())
	responseBytes := marshal(b, response.ToProto())
	b.Run("request", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			require.NoError(b, signals.AdmitWire(wirePackage+"QueryRequest", requestBytes))
			var m signalspb.QueryRequest
			require.NoError(b, proto.Unmarshal(requestBytes, &m))
			_, err := signals.QueryRequestFromProto(&m)
			require.NoError(b, err)
		}
		b.ReportMetric(float64(len(requestBytes)), "bytes")
	})
	b.Run("response", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			require.NoError(b, signals.AdmitWire(wirePackage+"QueryResponse", responseBytes))
			var m signalspb.QueryResponse
			require.NoError(b, proto.Unmarshal(responseBytes, &m))
			_, err := signals.QueryResponseFromProto(&m)
			require.NoError(b, err)
		}
		b.ReportMetric(float64(len(responseBytes)), "bytes")
	})
}

// BenchmarkAdmitWire is what admission alone costs, which is what every message pays before it is decoded.
func BenchmarkAdmitWire(b *testing.B) {
	for name, tc := range map[string]struct {
		root string
		data []byte
	}{
		"request256":   {"QueryRequest", marshal(b, currentQuery256().ToProto())},
		"response4MiB": {"QueryResponse", marshal(b, largeResponse(b).ToProto())},
	} {
		b.Run(name, func(b *testing.B) {
			b.SetBytes(int64(len(tc.data)))
			b.ReportAllocs()
			for b.Loop() {
				if err := signals.AdmitWire(wirePackage+tc.root, tc.data); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// BenchmarkDecodeResponse4MiB is the decode of a response of almost the largest size: admission, the runtime's decoder
// and the conversion.
func BenchmarkDecodeResponse4MiB(b *testing.B) {
	data := marshal(b, largeResponse(b).ToProto())
	b.SetBytes(int64(len(data)))
	b.ReportAllocs()
	for b.Loop() {
		require.NoError(b, signals.AdmitWire(wirePackage+"QueryResponse", data))
		var m signalspb.QueryResponse
		require.NoError(b, proto.Unmarshal(data, &m))
		if _, err := signals.QueryResponseFromProto(&m); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkDecodeFlood is the decode of the largest flood of the smallest frames that admission lets through: what its
// B/op says is what a decoder and a conversion allocate for the memory budget, to be read against the lower bound that
// the budget counts. The bytes that it reports are the size of the message on the wire.
func BenchmarkDecodeFlood(b *testing.B) {
	status := signals.NoData(signals.KindNumeric, signals.StatusMissing, "")
	response := signals.QueryResponse{Frames: slices.Repeat([]signals.Frame{status}, 150_000)}
	require.NoError(b, response.Validate())
	data := marshal(b, response.ToProto())
	b.ReportAllocs()
	for b.Loop() {
		require.NoError(b, signals.AdmitWire(wirePackage+"QueryResponse", data))
		var m signalspb.QueryResponse
		require.NoError(b, proto.Unmarshal(data, &m))
		if _, err := signals.QueryResponseFromProto(&m); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(len(data)), "bytes")
}

// What the caps of Validate allow is what the raw wire admits, at the largest of each: a request would be refused by
// the other side for a value that its own provider's tests accept otherwise.
func TestTheLargestValidValuesAreAdmitted(t *testing.T) {
	t.Run("a query", func(t *testing.T) {
		request := validRequest()
		request.Subjects = nil
		for i := range signals.MaxSubjects {
			s := subject(i)
			s.Subject.Reference.Address.ID = strconv.Itoa(i) + "-" + padding(signals.MaxSubjectEntryBytes-300)
			request.Subjects = append(request.Subjects, s)
		}
		request.Signals = nil
		for i := range signals.MaxSignals {
			request.Signals = append(request.Signals, padding(signals.MaxNameBytes-3)+strconv.Itoa(100+i))
		}
		recipe := validRecipe()
		recipe.Expression = padding(signals.MaxRecipeExpressionBytes)
		request.Recipes = nil
		for i := range signals.MaxRecipesBytes/signals.MaxRecipeExpressionBytes - 1 {
			recipe.ID = "r" + strconv.Itoa(i)
			request.Recipes = append(request.Recipes, recipe)
		}
		require.NoError(t, request.Validate())
		data := marshal(t, request.ToProto())
		require.Less(t, len(data), signals.MaxWireMessageBytes)
		require.NoError(t, admit("QueryRequest", data))
	})
	t.Run("a selection", func(t *testing.T) {
		open := validOpen()
		open.Selection = signals.Selection{}
		for i := range signals.MaxSelectionBytes / signals.MaxSourceIDBytes {
			number := strconv.Itoa(i)
			open.Selection.Include = append(open.Selection.Include, number+padding(signals.MaxSourceIDBytes-len(number)))
		}
		require.NoError(t, open.Validate())
		in := &signalspb.OpenInput{Session: 1, Input: &signalspb.OpenInput_Open{Open: open.ToProto()}}
		require.NoError(t, admit("OpenInput", marshal(t, in)))
		update := &signalspb.OpenInput{Session: 1, Input: &signalspb.OpenInput_Update{
			Update: &signalspb.UpdateInput{Call: 1, Selection: open.Selection.ToProto()},
		}}
		require.NoError(t, admit("OpenInput", marshal(t, update)))
	})
	t.Run("a catalog", func(t *testing.T) {
		var catalog signals.Catalog
		for i := range 150 {
			d := validDescriptor()
			d.ID = padding(signals.MaxNameBytes-3) + strconv.Itoa(100+i)
			d.Display = padding(signals.MaxDisplayBytes)
			catalog.Descriptors = append(catalog.Descriptors, d)
		}
		require.NoError(t, catalog.Validate())
		require.NoError(t, admit("Catalog", marshal(t, catalog.ToProto())))
	})
	t.Run("a response", func(t *testing.T) {
		response := largeResponse(t)
		require.NoError(t, response.Validate())
		data := marshal(t, response.ToProto())
		require.Less(t, len(data), signals.MaxWireMessageBytes)
		require.NoError(t, admit("QueryResponse", data))
	})
}
