package signals_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/severity"
	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	"github.com/omniviewdev/plugin-sdk/pkg/signals/unit"
)

// handBuilt is a frame of each kind written out column by column, as a reader that has only this document of the model
// sees it. Each is valid, and each is the frame that its builder makes, byte for byte, so that neither the builder
// nor Validate can come to agree on a layout that the model does not have.
type handBuilt struct {
	name  string
	frame signals.Frame
	build func(t *testing.T, subjects []uint32, sources []uint32) signals.Frame
}

func handBuiltFrames(t *testing.T) []handBuilt {
	keyOf := func(subject resourcev2.Subject) string {
		key, err := resourcev2.AddressKey(subject.Reference.Address)
		require.NoError(t, err)
		return key
	}
	source := signals.Source{PluginID: testPlugin, ConnectionID: "prod", Native: true}
	header := func(kind signals.Kind) signals.Meta {
		return signals.Meta{Kind: kind, Version: signals.CurrentVersion(), Source: source, Status: signals.StatusOK}
	}
	api1, api2 := resource("api-1"), resource("api-2")
	entries := []signals.SubjectEntry{
		{N: 0, PluginID: testPlugin, Subject: api1, AddressKey: keyOf(api1)},
		{N: 1, PluginID: testPlugin, Subject: api2, AddressKey: keyOf(api2)},
	}
	rank := func(s severity.Severity) uint16 { return uint16(s.Rank()) }

	series := header(signals.KindSeries)
	series.IdentityScope = signals.ScopeIncarnation
	series.Window = &signals.Window{From: 1_000_000, To: 5_000_000, Step: 1_000_000}
	series.Subjects = entries[:1]

	numeric := header(signals.KindNumeric)
	numeric.IdentityScope = signals.ScopeName
	numeric.Subjects = entries

	logs := header(signals.KindLogs)
	logs.Subjects = entries[:1]
	logs.Sources = []signals.SourceEntry{{
		N: 0, ID: "api-1/main", Subject: 0, Labels: []signals.Label{{Key: "container", Value: "main"}}, TimesAreSource: true,
	}}

	events := header(signals.KindEvents)
	events.Subjects = entries[:1]

	return []handBuilt{
		{
			name: "a series on a grid with a gap",
			frame: signals.Frame{
				Meta: series, Rows: 5,
				Fields: []signals.Field{
					{Name: "time", Type: signals.TypeTime, Grid: signals.Grid{From: 1_000_000, Step: 1_000_000}},
					{
						Name: "cpu_usage", Display: "CPU", Type: signals.TypeNumber, Unit: unit.Cores,
						Labels:  []signals.Label{{Key: "pod", Value: "api-1"}},
						Numbers: []float64{0.5, 0, 0.7, 0.8, 0.9}, Valid: []byte{0b11101},
					},
				},
			},
			build: func(t *testing.T, subjects, _ []uint32) signals.Frame {
				b := signals.NewGridSeries(signals.SeriesSpec{
					Source: source, Signal: "cpu_usage", Display: "CPU", Unit: unit.Cores,
					Labels:        []signals.Label{{Key: "pod", Value: "api-1"}},
					IdentityScope: signals.ScopeIncarnation,
				}, signals.Grid{From: 1_000_000, Step: 1_000_000})
				subjects[0] = addSubject(t, b, api1)
				b.Point(0.5)
				b.Gap()
				b.Point(0.7)
				b.Point(0.8)
				b.Point(0.9)
				frame, err := b.Frame()
				return mustFrame(t, frame, err)
			},
		},
		{
			name: "the current values of two pods, one of them missing",
			frame: signals.Frame{
				Meta: numeric, Rows: 2,
				Fields: []signals.Field{
					{Name: "subject", Type: signals.TypeSubject, Refs: []uint32{0, 1}},
					{
						Name: "cpu_usage", Type: signals.TypeNumber, Unit: unit.Cores,
						Numbers: []float64{0.25, 0}, Valid: []byte{0b01},
					},
					{Name: "status", Type: signals.TypeEnum, Codes: []uint16{1, 2}},
					{Name: "observedAt", Type: signals.TypeTime, Times: []int64{2_000_000, 0}, Valid: []byte{0b01}},
				},
			},
			build: func(t *testing.T, subjects, _ []uint32) signals.Frame {
				b := signals.NewNumeric(signals.NumericSpec{
					Source: source, Signal: "cpu_usage", Unit: unit.Cores, IdentityScope: signals.ScopeName,
				})
				subjects[0], subjects[1] = addSubject(t, b, api1), addSubject(t, b, api2)
				b.Value(subjects[0], 0.25, 2_000_000)
				b.NoValue(subjects[1], signals.StatusMissing, 0)
				frame, err := b.Frame()
				return mustFrame(t, frame, err)
			},
		},
		{
			name: "three log lines, one of them with no time and no severity",
			frame: signals.Frame{
				Meta: logs, Rows: 3,
				Fields: []signals.Field{
					{Name: "time", Type: signals.TypeTime, Times: []int64{1_000_000, 0, 3_000_000}},
					{
						Name: "body", Type: signals.TypeString,
						Blob: []byte("startedcontinuedstopped"), Offsets: []uint32{0, 7, 16, 23},
					},
					{
						Name: "severity", Type: signals.TypeEnum,
						Codes: []uint16{rank(severity.Info), 0, rank(severity.Error)}, Valid: []byte{0b101},
					},
					{Name: "source", Type: signals.TypeSource, Refs: []uint32{0, 0, 0}},
					{Name: "origin", Type: signals.TypeEnum, Codes: []uint16{1, 1, 1}},
					{Name: "replay", Type: signals.TypeBool, Bits: []byte{0b001}},
				},
			},
			build: func(t *testing.T, subjects, sources []uint32) signals.Frame {
				b := signals.NewLogs(signals.LogsSpec{Source: source})
				subjects[0] = addSubject(t, b, api1)
				var err error
				sources[0], err = b.AddSource("api-1/main", subjects[0], true, signals.Label{Key: "container", Value: "main"})
				require.NoError(t, err)
				b.Line(signals.Line{
					Source: sources[0], Time: 1_000_000, Body: []byte("started"), Severity: severity.Info, Replay: true,
				})
				b.Line(signals.Line{Source: sources[0], Body: []byte("continued")})
				b.Line(signals.Line{Source: sources[0], Time: 3_000_000, Body: []byte("stopped"), Severity: severity.Error})
				frame, err := b.Frame()
				return mustFrame(t, frame, err)
			},
		},
		{
			name: "two events, the newest first, one of them repeated",
			frame: signals.Frame{
				Meta: events, Rows: 2,
				Fields: []signals.Field{
					{Name: "time", Type: signals.TypeTime, Times: []int64{5_000_000, 2_000_000}},
					{Name: "last", Type: signals.TypeTime, Times: []int64{6_000_000, 0}, Valid: []byte{0b01}},
					{Name: "severity", Type: signals.TypeEnum, Codes: []uint16{rank(severity.Warning), rank(severity.Info)}},
					{Name: "reason", Type: signals.TypeString, Blob: []byte("BackOffPulled"), Offsets: []uint32{0, 7, 13}},
					{Name: "message", Type: signals.TypeString, Blob: []byte("restartingimage"), Offsets: []uint32{0, 10, 15}},
					{Name: "subject", Type: signals.TypeSubject, Refs: []uint32{0, 0}},
					{Name: "count", Type: signals.TypeInt, Unit: unit.Count, Ints: []int64{4, 0}, Valid: []byte{0b01}},
					{Name: "id", Type: signals.TypeString, Blob: []byte("e-2e-1"), Offsets: []uint32{0, 3, 6}},
					{Name: "origin", Type: signals.TypeString, Blob: []byte("kubeletkubelet"), Offsets: []uint32{0, 7, 14}},
				},
			},
			build: func(t *testing.T, subjects, _ []uint32) signals.Frame {
				b := signals.NewEvents(signals.EventsSpec{Source: source})
				subjects[0] = addSubject(t, b, api1)
				b.Event(signals.Event{
					Time: 5_000_000, Last: 6_000_000, Severity: severity.Warning, Reason: "BackOff", Message: "restarting",
					Subject: subjects[0], Count: 4, ID: "e-2", Origin: "kubelet",
				})
				b.Event(signals.Event{
					Time: 2_000_000, Severity: severity.Info, Reason: "Pulled", Message: "image",
					Subject: subjects[0], ID: "e-1", Origin: "kubelet",
				})
				frame, err := b.Frame()
				return mustFrame(t, frame, err)
			},
		},
	}
}

// subjectAdder is what each builder has for a subject.
type subjectAdder interface {
	AddSubject(pluginID string, subject resourcev2.Subject) (uint32, error)
}

func addSubject(t *testing.T, b subjectAdder, subject resourcev2.Subject) uint32 {
	t.Helper()
	n, err := b.AddSubject(testPlugin, subject)
	require.NoError(t, err)
	return n
}

func TestAFrameWrittenByHandIsValid(t *testing.T) {
	for _, tc := range handBuiltFrames(t) {
		t.Run(tc.name, func(t *testing.T) {
			require.NoError(t, tc.frame.Validate(nil))
		})
	}
}

func TestTheBuilderMakesTheFrameThatIsWrittenByHand(t *testing.T) {
	for _, tc := range handBuiltFrames(t) {
		t.Run(tc.name, func(t *testing.T) {
			subjects, sources := make([]uint32, 2), make([]uint32, 1)
			built := tc.build(t, subjects, sources)
			require.Equal(t, []uint32{0, 1}[:len(tc.frame.Meta.Subjects)], subjects[:len(tc.frame.Meta.Subjects)],
				"the first subject added is entry 0, and the next is entry 1")
			require.Equal(t, tc.frame, built)
		})
	}
}

// A reader reads the hand-written frames through the accessors.
func TestTheAccessorsReadTheFramesWrittenByHand(t *testing.T) {
	frames := handBuiltFrames(t)

	series := frames[0].frame
	require.Equal(t, int64(1_000_000), series.Fields[0].TimeAt(0))
	require.Equal(t, int64(5_000_000), series.Fields[0].TimeAt(4), "a grid has no times: the time is From + i*Step")
	require.True(t, series.Fields[1].IsNull(1))
	require.False(t, series.Fields[1].IsNull(2))

	logs := frames[2].frame
	require.Equal(t, "continued", string(logs.Fields[1].Bytes(1)))
	require.True(t, logs.Fields[2].IsNull(1), "a line with no severity")
	require.True(t, logs.Fields[5].Bool(0))
	require.False(t, logs.Fields[5].Bool(1))
}
