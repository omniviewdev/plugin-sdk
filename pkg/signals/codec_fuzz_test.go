package signals_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	signalspb "github.com/omniviewdev/plugin-sdk/proto/v1/signals"
)

// The fuzz targets run their seeds as ordinary tests, so a plain `go test` holds every decoder to what it says. A
// longer run is by hand, for each target, in a container of two CPUs:
//
//	go test ./pkg/signals -run '^$' -fuzz '^FuzzFrameDecodeProto$' -fuzztime 60s
//	go test ./pkg/signals -run '^$' -fuzz '^FuzzFrameDecodeJSON$' -fuzztime 60s
//	go test ./pkg/signals -run '^$' -fuzz '^FuzzWindowJSONText$' -fuzztime 60s

// seedsOf returns the bytes of every golden file with the suffix.
func seedsOf(f *testing.F, suffix string) [][]byte {
	f.Helper()
	paths, err := filepath.Glob(filepath.Join(goldenDir, "*"+suffix))
	require.NoError(f, err)
	require.NotEmpty(f, paths, "the golden files are the seeds of the fuzz targets")
	var seeds [][]byte
	for _, path := range paths {
		if suffix == ".json" && strings.HasSuffix(path, ".values.json") {
			continue
		}
		data, readErr := os.ReadFile(path)
		require.NoError(f, readErr)
		seeds = append(seeds, data)
	}
	return seeds
}

// tablesOf returns the tables that a stream frame is checked with in these tests: a session that already holds the
// subjects and the sources of the golden stream frame's numbers below its own, and nothing for a query frame.
func tablesOf(f signals.Frame) signals.Tables {
	if f.Meta.Seq == nil {
		return nil
	}
	return sessionTables{subjects: 7, sources: 11}
}

// checkDecoded holds a frame that a decoder returned to what a decoder owes. Nothing may panic, whatever the frame
// holds, because a decoder's frame is data from another process: the check of a frame, and both encoders, read it. A
// frame that Validate accepts goes to the wire and comes back, by both, as the same frame.
func checkDecoded(t *testing.T, frame signals.Frame) {
	t.Helper()
	tables := tablesOf(frame)
	valid := frame.Validate(tables) == nil
	_ = frame.Size()
	_ = frame.ToProto()
	window, windowErr := frame.AppendJSON(nil)
	if !valid {
		return
	}
	require.Equal(t, frame, decodeProto(t, marshal(t, frame.ToProto())), "a valid frame goes to protobuf and comes back")
	if windowErr != nil {
		// Two times of a valid frame can be further apart than a window holds: they are within MaxSafeInt of zero, and not of
		// each other. That is the one thing that a valid frame is refused for.
		requireRule(t, windowErr, signals.RuleSafeInt)
		return
	}
	back, err := signals.FromJSON(window)
	require.NoError(t, err)
	require.Equal(t, windowView(frame), back, "a valid frame goes to the window JSON and comes back as a window sees it")
}

func FuzzFrameDecodeProto(f *testing.F) {
	for _, seed := range seedsOf(f, ".pb") {
		f.Add(seed)
	}
	for _, tc := range protoCases() {
		msg := freshMessage(f, tc.base(f))
		tc.change(msg)
		data, err := proto.MarshalOptions{Deterministic: true}.Marshal(msg)
		if err == nil {
			f.Add(data)
		}
	}
	f.Add([]byte{})
	f.Add([]byte{0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff})
	f.Add([]byte{0x08, 0x03, 0x72, 0xff, 0xff, 0xff, 0xff, 0x0f})
	f.Fuzz(func(t *testing.T, data []byte) {
		var msg signalspb.Frame
		if proto.Unmarshal(data, &msg) != nil {
			return
		}
		var (
			frame signals.Frame
			err   error
		)
		bytes := allocatedBytes(func() { frame, err = signals.FromProto(&msg) })
		require.LessOrEqual(t, bytes, decodeBound(len(data)), "a decoder allocates what the caps and the input allow")
		if err != nil {
			var refusal *signals.Error
			require.ErrorAs(t, err, &refusal, "a decoder refuses with a typed error")
			require.NotEmpty(t, refusal.Detail)
			return
		}
		checkDecoded(t, frame)
	})
}

func FuzzFrameDecodeJSON(f *testing.F) {
	for _, seed := range seedsOf(f, ".json") {
		f.Add(seed)
	}
	for _, tc := range jsonCases() {
		f.Add([]byte(strings.Replace(seriesDocument, tc.old, tc.new, 1)))
	}
	f.Add([]byte(`{"k":"series","v":[1,0],"r":10000,"f":[{"n":"cpu","t":"number","v":[1]}],"m":{"status":"ok"}}`))
	f.Add([]byte(strings.Repeat("[", 4096)))
	f.Fuzz(func(t *testing.T, data []byte) {
		var (
			frame signals.Frame
			err   error
		)
		bytes := allocatedBytes(func() { frame, err = signals.FromJSON(data) })
		require.LessOrEqual(t, bytes, decodeBound(len(data)), "a decoder allocates what the caps and the input allow")
		if err != nil {
			var refusal *signals.Error
			require.ErrorAs(t, err, &refusal, "a decoder refuses with a typed error")
			require.NotEmpty(t, refusal.Detail)
			return
		}
		checkDecoded(t, frame)
	})
}

// FuzzWindowJSONText holds the encoder to its rules for any bytes of a log line: what it writes is JSON, and the line
// comes back as the bytes with each byte that is not UTF-8 made U+FFFD, by the standard library's reader and by
// FromJSON.
func FuzzWindowJSONText(f *testing.F) {
	for _, seed := range []string{
		"", "plain", "\"\\\n\t\x00\x1f", "<&>\u2028", "\xff\xfe", "\xc3", "caf\u00e9 \U0001F600", "\xf0\x9f\x98",
		"\xed\xa0\x80\x7f",
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, body []byte) {
		b := signals.NewLogs(signals.LogsSpec{})
		pod, err := b.AddSubject(testPlugin, clusterWide())
		require.NoError(t, err)
		source, err := b.AddSource("s", pod, true)
		require.NoError(t, err)
		b.Line(signals.Line{Source: source, Body: body})
		frame, err := b.Frame()
		require.NoError(t, err)

		window := jsonOf(t, frame)
		want := string([]rune(string(body)))
		doc := parse(t, window)
		require.Equal(t, want, column(t, doc, "body", "v")[0], "the standard library reads the line as a window sees it")
		back, err := signals.FromJSON(window)
		require.NoError(t, err)
		require.Equal(t, []string{want}, stringsOfField(&back.Fields[logsBody], 1))
	})
}
