package signals_test

import (
	"math"
	"runtime"
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	signalspb "github.com/omniviewdev/plugin-sdk/proto/v1/signals"
)

// allocatedBytes returns the bytes that a function allocated, counted by the runtime for the whole process. It is for a
// bound that has room, and never for an equality.
func allocatedBytes(f func()) uint64 {
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	f()
	runtime.ReadMemStats(&after)
	return after.TotalAlloc - before.TotalAlloc
}

// leastAllocatedBytes returns the bytes that a function allocates itself, for a bound that is tight: the least that
// the process allocated over several runs of it. The function allocates as much on every run, and what other
// goroutines allocate in the meantime, which the runtime counts with it, only adds to a run.
func leastAllocatedBytes(f func()) uint64 {
	least := uint64(math.MaxUint64)
	for range 5 {
		least = min(least, allocatedBytes(f))
	}
	return least
}

// decodeProto decodes the bytes of a protobuf message to a frame, as a receiver does: the runtime makes the message,
// and FromProto makes the frame of it.
func decodeProto(t testing.TB, data []byte) signals.Frame {
	t.Helper()
	var msg signalspb.Frame
	if err := proto.Unmarshal(data, &msg); err != nil {
		t.Fatal(err)
	}
	frame, err := signals.FromProto(&msg)
	if err != nil {
		t.Fatal(err)
	}
	return frame
}

// A logs frame is columns and a blob, so decoding one makes each column once, and the number of allocations does not
// grow with the number of lines: 100 lines and 10,000 allocate as often, whichever wire they came by.
func TestDecodingALogsFrameAllocatesTheSameAtAnyLength(t *testing.T) {
	skipUnderRace(t)
	for name, decode := range map[string]func(t testing.TB, f signals.Frame) func(){
		"protobuf": func(t testing.TB, f signals.Frame) func() {
			data := marshal(t, f.ToProto())
			return func() { decodeProto(t, data) }
		},
		"window JSON": func(t testing.TB, f signals.Frame) func() {
			data := jsonOf(t, f)
			return func() {
				if _, err := signals.FromJSON(data); err != nil {
					t.Fatal(err)
				}
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			short, long := allocs(decode(t, logsFrame(t, 100))), allocs(decode(t, logsFrame(t, signals.MaxRows)))
			require.Equal(t, short, long, "100 lines and 10,000 lines allocate as often")
			t.Logf("decoding a logs frame, from %s: %d allocations at any number of lines", name, long)
		})
	}
}

func TestDecodingASeriesAllocatesTheSameAtAnyLength(t *testing.T) {
	skipUnderRace(t)
	builds := map[string]func(testing.TB, int) signals.Frame{"grid": gridSeries, "off grid": irregularSeries}
	for name, build := range builds {
		t.Run(name, func(t *testing.T) {
			proto100, proto10k := marshal(t, build(t, 100).ToProto()), marshal(t, build(t, signals.MaxPoints).ToProto())
			require.Equal(t, allocs(func() { decodeProto(t, proto100) }), allocs(func() { decodeProto(t, proto10k) }))
			json100, json10k := jsonOf(t, build(t, 100)), jsonOf(t, build(t, signals.MaxPoints))
			decode := func(data []byte) func() {
				return func() {
					if _, err := signals.FromJSON(data); err != nil {
						t.Fatal(err)
					}
				}
			}
			require.Equal(t, allocs(decode(json100)), allocs(decode(json10k)))
		})
	}
}

// Encoding to protobuf copies what the wire holds as the frame does, so what it allocates is the message, and a time
// column and the enum codes, which the wire holds in another form: a series on a grid allocates the same at any
// length, and holds no time column.
func TestEncodingAGridSeriesToProtobufAllocatesTheSameAtAnyLength(t *testing.T) {
	short, long := gridSeries(t, 100), gridSeries(t, signals.MaxPoints)
	require.Equal(t, allocs(func() { short.ToProto() }), allocs(func() { long.ToProto() }))
}

// The bytes that a decoder allocates are bounded by what the caps allow and by the input, whatever the input says.
// This is the bound that the fuzz targets hold every input to, and these are the inputs that come closest to it: the
// largest tables, with the most labels, and the most rows.
func TestADecoderAllocatesWithinTheBoundForTheWorstInput(t *testing.T) {
	skipUnderRace(t)
	b := signals.NewLogs(signals.LogsSpec{})
	pod, err := b.AddSubject(testPlugin, resource("api-1"))
	require.NoError(t, err)
	labels := make([]signals.Label, signals.MaxLabels)
	for i := range labels {
		labels[i] = signals.Label{Key: string(rune('a' + i)), Value: "v"}
	}
	for i := range signals.MaxTableEntries {
		// The ids differ by their digits: a rune that is a control character is repaired, and two repaired ids are one.
		_, err = b.AddSource("source-"+strconv.Itoa(i), pod, true, labels...)
		require.NoError(t, err)
	}
	frame, err := b.Frame()
	require.NoError(t, err)

	data := marshal(t, frame.ToProto())
	var msg signalspb.Frame
	require.NoError(t, proto.Unmarshal(data, &msg))
	bytes := allocatedBytes(func() {
		if _, decodeErr := signals.FromProto(&msg); decodeErr != nil {
			t.Fatal(decodeErr)
		}
	})
	require.LessOrEqual(t, bytes, decodeBound(len(data)))
	t.Logf("%d bytes of input, %d bytes allocated by FromProto, bound %d", len(data), bytes, decodeBound(len(data)))

	window := jsonOf(t, frame)
	bytes = allocatedBytes(func() {
		if _, decodeErr := signals.FromJSON(window); decodeErr != nil {
			t.Fatal(decodeErr)
		}
	})
	require.LessOrEqual(t, bytes, decodeBound(len(window)))
	t.Logf("%d bytes of input, %d bytes allocated by FromJSON, bound %d", len(window), bytes, decodeBound(len(window)))
}

// The most that a decoder allocates for an input of n bytes: what the caps allow whatever the input, and a few times
// the input. The caps allow two tables of MaxTableEntries entries, and the columns of the most rows that a frame has,
// which are less than 4 MiB. The input costs as many bytes again, and an input of empty messages costs the most: a
// message of two bytes becomes a struct of 32 to 72 bytes, so that the bound for the input is 40 bytes a byte.
func decodeBound(n int) uint64 {
	const (
		capsAllow  = 4 << 20
		perByteOfN = 40
	)
	return capsAllow + perByteOfN*uint64(n)
}
