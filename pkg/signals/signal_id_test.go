package signals_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	"github.com/omniviewdev/plugin-sdk/pkg/signals/unit"
)

type idCase struct {
	id       string
	accepted bool
}

func idCases() []idCase {
	return []idCase{
		{"cpu", true},
		{"cpu.usage", true},
		{"pod.memory_working_set", true},
		{"a.b.c.d", true},
		{"cpu1", true},
		{"cpu_", true},
		{"a_b.c_d", true},
		{strings.Repeat("a", signals.MaxNameBytes), true},
		{strings.Repeat("a", signals.MaxNameBytes+1), false},
		{"", false},
		{"CPU", false},
		{"Cpu", false},
		{"cpu.Usage", false},
		{"cpu..usage", false},
		{".cpu", false},
		{"cpu.", false},
		{".", false},
		{"1cpu", false},
		{"cpu.1usage", false},
		{"_cpu", false},
		{"cpu._usage", false},
		{"cpu-usage", false},
		{"cpu usage", false},
		{"cpu/usage", false},
		{"cpu:usage", false},
		{"cpu\x00", false},
		{"cpü", false},
		{"cpu\xff", false},
	}
}

func TestSignalIDGrammar(t *testing.T) {
	for _, tc := range idCases() {
		t.Run(tc.id, func(t *testing.T) {
			asDescriptor := descriptorWith(func(d *signals.Descriptor) { d.ID = tc.id }).Validate()
			asQuery := requestWith(func(r *signals.QueryRequest) { r.Signals = []string{tc.id} }).Validate()
			if tc.accepted {
				require.NoError(t, asDescriptor, "a descriptor")
				require.NoError(t, asQuery, "a query")
				return
			}
			requireRule(t, asDescriptor, signals.RuleFieldName)
			requireRule(t, asQuery, signals.RuleFieldName)
		})
	}
}

// The grammar is the grammar of a declared id and of an asked-for one. The name of a frame's field keeps its own rules,
// so a frame that a provider already built under another name is still a frame.
func TestAFrameFieldKeepsItsOwnNameRules(t *testing.T) {
	for _, name := range []string{"Cpu", "cpu-usage", "1cpu", "cpu..usage"} {
		spec := signals.SeriesSpec{Signal: name, Unit: unit.Cores}
		b := signals.NewGridSeries(spec, signals.Grid{From: testStart, Step: testStep})
		_, err := b.AddSubject(testPlugin, clusterWide())
		require.NoError(t, err)
		b.Point(1)
		frame, err := b.Frame()
		frame = mustFrame(t, frame, err)
		require.NoError(t, frame.Validate(nil), "a value field named %q", name)
	}
}

// An id that is refused is refused whole, however it is spelled, and the refusal holds none of its bytes.
func TestAnIDThatBreaksTheGrammarIsRefusedWithoutItsText(t *testing.T) {
	err := descriptorWith(func(d *signals.Descriptor) { d.ID = "Bad-Id\xff" }).Validate()
	refusal := requireRefusal(t, err, signals.RuleFieldName)
	require.NotContains(t, refusal.Error(), "Bad")
}

func TestDescriptorStreamIsNotRefusedAndMeansLive(t *testing.T) {
	for _, kind := range []signals.Kind{signals.KindSeries, signals.KindNumeric, signals.KindLogs, signals.KindEvents} {
		d := descriptorWith(func(d *signals.Descriptor) {
			d.Kind, d.RangeReuse, d.RangeToCurrent, d.Stream = kind, false, false, true
			if kind == signals.KindLogs || kind == signals.KindEvents {
				d.Unit = ""
			}
		})
		require.NoError(t, d.Validate(), "a %s signal that is served through Open", kind)
		d.Stream = false
		require.NoError(t, d.Validate(), "and one that is not")
	}
}

// Stream is the one fact that a kind does not say, so it changes the size of nothing and the reads that a kind takes.
func TestDescriptorStreamDoesNotChangeWhichReadsAKindTakes(t *testing.T) {
	d := validDescriptor()
	d.Stream = true
	plain := validDescriptor()
	for _, window := range []signals.ReadWindow{
		{Current: &signals.CurrentRead{}},
		{Range: &signals.Window{From: 1, To: 2}},
		{Rows: &signals.RowsRead{Limit: 1, Order: signals.OrderNewestFirst}},
	} {
		gotKind, gotOK := d.FrameKind(window)
		wantKind, wantOK := plain.FrameKind(window)
		require.Equal(t, wantKind, gotKind)
		require.Equal(t, wantOK, gotOK)
	}
	require.Equal(t, plain.Size(), d.Size())
}
