package signals_test

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	"github.com/omniviewdev/plugin-sdk/pkg/signals/unit"
)

// validDescriptor returns a descriptor of a series signal that Validate accepts.
func validDescriptor() signals.Descriptor {
	return signals.Descriptor{
		ID:      "cpu_usage",
		Kind:    signals.KindSeries,
		Unit:    unit.Cores,
		Display: "CPU usage",
		Applies: signals.Applies{
			Connection: true,
			Targets:    []signals.Target{{Provider: "alpha", Type: "core/v1/Pod"}},
		},
		Source:      signals.Source{PluginID: "alpha", ConnectionID: "prod", Native: true},
		MinInterval: 30 * time.Second,
	}
}

// validRecipe returns a recipe that Validate accepts.
func validRecipe() signals.Recipe {
	return signals.Recipe{
		ID:         "rate",
		Evaluator:  "beta",
		Expression: "sum(rate(x[5m]))",
		Params:     []signals.RecipeParam{{Name: "window", Value: "5m"}},
	}
}

// descriptorWith returns a valid descriptor that the change has altered.
func descriptorWith(change func(*signals.Descriptor)) signals.Descriptor {
	d := validDescriptor()
	change(&d)
	return d
}

// targets returns count targets of the provider, each of a type of its own.
func targets(count int) []signals.Target {
	out := make([]signals.Target, count)
	for i := range out {
		out[i] = signals.Target{Provider: "alpha", Type: "type" + strconv.Itoa(i)}
	}
	return out
}

// params returns count params, each of a name of its own.
func params(count int) []signals.RecipeParam {
	out := make([]signals.RecipeParam, count)
	for i := range out {
		out[i] = signals.RecipeParam{Name: "p" + strconv.Itoa(i), Value: "v"}
	}
	return out
}

type descriptorCase struct {
	name   string
	rule   signals.Rule
	change func(*signals.Descriptor)
}

func descriptorCases() []descriptorCase {
	withTarget := func(typ string) func(*signals.Descriptor) {
		return func(d *signals.Descriptor) { d.Applies.Targets = []signals.Target{{Provider: "alpha", Type: typ}} }
	}
	withRecipe := func(change func(*signals.Recipe)) func(*signals.Descriptor) {
		return func(d *signals.Descriptor) {
			r := validRecipe()
			change(&r)
			d.Recipe = &r
		}
	}
	return []descriptorCase{
		{"an unknown kind", signals.RuleKind, func(d *signals.Descriptor) { d.Kind = "gauge" }},
		{"no kind", signals.RuleKind, func(d *signals.Descriptor) { d.Kind = "" }},
		{"a unit that is not in the registry", signals.RuleUnit, func(d *signals.Descriptor) { d.Unit = "furlongs" }},
		{"no unit on a series", signals.RuleUnit, func(d *signals.Descriptor) { d.Unit = "" }},
		{"a unit on a logs signal", signals.RuleUnit, func(d *signals.Descriptor) {
			d.Kind, d.RangeReuse, d.RangeToCurrent = signals.KindLogs, false, false
		}},
		{"an empty id", signals.RuleFieldName, func(d *signals.Descriptor) { d.ID = "" }},
		{"an id that is not UTF-8", signals.RuleFieldName, func(d *signals.Descriptor) { d.ID = "a\xff" }},
		{"a display that is not UTF-8", signals.RuleDisplay, func(d *signals.Descriptor) { d.Display = "\xc3\x28" }},
		{"a native source of a datasource", signals.RuleSource, func(d *signals.Descriptor) {
			d.Source.DatasourceUID = "ds-1"
		}},
		{"a source text that is not UTF-8", signals.RuleSource, func(d *signals.Descriptor) {
			d.Source.ProviderID = "\xff"
		}},
		{"applies to nothing", signals.RuleApplies, func(d *signals.Descriptor) { d.Applies = signals.Applies{} }},
		{"a target with no type", signals.RuleApplies, withTarget("")},
		{"a target with a wildcard in the middle", signals.RuleApplies, withTarget("a*b")},
		{"a target with a star after no slash", signals.RuleApplies, withTarget("ab*")},
		{"a target that is only a slash and a star", signals.RuleApplies, withTarget("/*")},
		{"a target with two stars", signals.RuleApplies, withTarget("**")},
		{"a target with a wildcard provider", signals.RuleApplies, func(d *signals.Descriptor) {
			d.Applies.Targets = []signals.Target{{Provider: "al*", Type: "*"}}
		}},
		{"a target that is repeated", signals.RuleApplies, func(d *signals.Descriptor) {
			d.Applies.Targets = []signals.Target{{Provider: "alpha", Type: "*"}, {Provider: "alpha", Type: "*"}}
		}},
		{"a negative minimum interval", signals.RuleDuration, func(d *signals.Descriptor) { d.MinInterval = -1 }},
		{"a range reuse of a numeric signal", signals.RuleKind, func(d *signals.Descriptor) {
			d.Kind, d.RangeReuse = signals.KindNumeric, true
		}},
		{"a range to current of an events signal", signals.RuleKind, func(d *signals.Descriptor) {
			d.Kind, d.Unit, d.RangeToCurrent = signals.KindEvents, "", true
		}},
		{"a selection of the rows of a numeric signal", signals.RuleKind, func(d *signals.Descriptor) {
			d.Kind, d.SelectsRows = signals.KindNumeric, true
		}},
		{"a recipe with no evaluator", signals.RuleRecipe, withRecipe(func(r *signals.Recipe) { r.Evaluator = "" })},
		{"a recipe with no expression", signals.RuleRecipe, withRecipe(func(r *signals.Recipe) { r.Expression = "" })},
		{"a recipe with an id that is not UTF-8", signals.RuleRecipe, withRecipe(func(r *signals.Recipe) {
			r.ID = "\xff"
		})},
		{"a recipe with a param that has no name", signals.RuleRecipe, withRecipe(func(r *signals.Recipe) {
			r.Params = []signals.RecipeParam{{Value: "v"}}
		})},
		{"a recipe with a param name that is repeated", signals.RuleRecipe, withRecipe(func(r *signals.Recipe) {
			r.Params = []signals.RecipeParam{{Name: "a", Value: "1"}, {Name: "a", Value: "2"}}
		})},
		{"a recipe with a param value that is not UTF-8", signals.RuleRecipe, withRecipe(func(r *signals.Recipe) {
			r.Params[0].Value = "\xff"
		})},
	}
}

func TestADescriptorIsRefusedByItsRule(t *testing.T) {
	require.NoError(t, validDescriptor().Validate())
	for _, tc := range descriptorCases() {
		t.Run(tc.name, func(t *testing.T) {
			d := validDescriptor()
			tc.change(&d)
			err := d.Validate()
			requireRule(t, err, tc.rule)
			require.NotContains(t, err.Error(), "\xff", "a refusal holds no text that the provider sent")
		})
	}
}

func TestEveryKindOfSignalIsAccepted(t *testing.T) {
	for _, tc := range []struct {
		kind signals.Kind
		unit unit.ID
	}{
		{signals.KindSeries, unit.Bytes}, {signals.KindNumeric, unit.None},
		{signals.KindLogs, ""}, {signals.KindEvents, ""},
	} {
		d := validDescriptor()
		d.Kind, d.Unit = tc.kind, tc.unit
		require.NoError(t, d.Validate(), tc.kind)
	}
	series := validDescriptor()
	series.RangeReuse, series.RangeToCurrent = true, true
	require.NoError(t, series.Validate())
}

func TestADescriptorOfARecipeIsAcceptedWithItsRecipe(t *testing.T) {
	d := validDescriptor()
	r := validRecipe()
	d.Recipe = &r
	require.NoError(t, d.Validate())
}

func TestTheTargetGrammar(t *testing.T) {
	for _, tc := range []struct {
		typ, match string
		want       bool
	}{
		{"core/v1/Pod", "core/v1/Pod", true},
		{"core/v1/Pod", "core/v1/Node", false},
		{"ec2/*", "ec2/Instance", true},
		{"ec2/*", "ec2/", true},
		{"ec2/*", "ec2", false},
		{"ec2/*", "ec22/Instance", false},
		{"ec2/*", "s3/Bucket", false},
		{"*", "anything", true},
		{"*", "", true},
	} {
		target := signals.Target{Provider: "alpha", Type: tc.typ}
		require.Equal(t, tc.want, target.Matches("alpha", tc.match), "%s matches %s", tc.typ, tc.match)
		require.False(t, target.Matches("beta", tc.match), "another provider is never matched")
		d := validDescriptor()
		d.Applies.Targets = []signals.Target{target}
		require.NoError(t, d.Validate(), "%s is a type of the grammar", tc.typ)
	}
}

func TestAppliesCoversASubjectByItsResourceOrItsConnection(t *testing.T) {
	pod := resource("api-1")
	podPart := container("api-1", "main")
	connection := clusterWide()
	other := resource("api-1")
	other.Reference.Address.Provider = "beta"

	both := signals.Applies{Connection: true, Targets: []signals.Target{{Provider: "kubernetes", Type: "core/v1/*"}}}
	require.True(t, both.Covers(pod))
	require.True(t, both.Covers(podPart), "a part is covered by what covers its resource")
	require.True(t, both.Covers(connection))
	require.False(t, both.Covers(other), "another provider's resource")

	resources := signals.Applies{Targets: []signals.Target{{Provider: "kubernetes", Type: "*"}}}
	require.False(t, resources.Covers(connection), "the connection is covered only when it says so")
	require.True(t, resources.Covers(pod))

	onlyConnection := signals.Applies{Connection: true}
	require.True(t, onlyConnection.Covers(connection))
	require.False(t, onlyConnection.Covers(pod))
}

func TestFrameKindIsTheKindThatAnswersAReadOfASignal(t *testing.T) {
	current := signals.ReadWindow{Current: &signals.CurrentRead{At: testStart}}
	span := signals.ReadWindow{Range: &signals.Window{From: testStart, To: testStart + testStep, Step: testStep}}
	rows := signals.ReadWindow{Rows: &signals.RowsRead{Limit: 1, Order: signals.OrderNewestFirst}}
	none := signals.ReadWindow{}
	both := signals.ReadWindow{Current: current.Current, Range: span.Range}

	type answer struct {
		kind signals.Kind
		ok   bool
	}
	for _, tc := range []struct {
		kind                signals.Kind
		current, span, rows answer
	}{
		{
			signals.KindSeries,
			answer{signals.KindNumeric, true}, answer{signals.KindSeries, true}, answer{signals.KindSeries, false},
		},
		{
			signals.KindNumeric,
			answer{signals.KindNumeric, true}, answer{signals.KindSeries, false}, answer{signals.KindNumeric, false},
		},
		{
			signals.KindLogs,
			answer{signals.KindNumeric, false}, answer{signals.KindSeries, false}, answer{signals.KindLogs, true},
		},
		{
			signals.KindEvents,
			answer{signals.KindNumeric, false}, answer{signals.KindSeries, false}, answer{signals.KindEvents, true},
		},
	} {
		d := signals.Descriptor{Kind: tc.kind}
		for name, want := range map[string]struct {
			window signals.ReadWindow
			answer answer
		}{
			"current": {current, tc.current}, "range": {span, tc.span}, "rows": {rows, tc.rows},
		} {
			kind, ok := d.FrameKind(want.window)
			require.Equal(t, want.answer.ok, ok, "%s takes a %s read", tc.kind, name)
			if ok {
				require.Equal(t, want.answer.kind, kind, "%s answers a %s read", tc.kind, name)
			}
		}
		_, ok := d.FrameKind(none)
		require.False(t, ok, "a window that reads nothing is taken by no signal")
		_, ok = d.FrameKind(both)
		require.False(t, ok, "a window that reads two things is taken by no signal")
	}
}

// catalogOf returns a catalog of count valid descriptors, each with an id of its own.
func catalogOf(count int) signals.Catalog {
	c := signals.Catalog{Epoch: "e1"}
	for i := range count {
		d := validDescriptor()
		d.ID = "s" + strconv.Itoa(i)
		c.Descriptors = append(c.Descriptors, d)
	}
	return c
}

// catalogOfSize returns a catalog of valid descriptors that holds exactly size bytes, by the display names, which it
// shortens from the end until the size is right.
func catalogOfSize(t testing.TB, size int) signals.Catalog {
	t.Helper()
	c := catalogOf(1)
	each := c.Descriptors[0].Size() - len(c.Descriptors[0].Display) + signals.MaxDisplayBytes
	c = catalogOf((size + each - 1) / each)
	for i := range c.Descriptors {
		c.Descriptors[i].Display = strings.Repeat("d", signals.MaxDisplayBytes)
	}
	excess := c.Size() - size
	for i := len(c.Descriptors) - 1; i >= 0 && excess > 0; i-- {
		cut := min(excess, signals.MaxDisplayBytes)
		c.Descriptors[i].Display = c.Descriptors[i].Display[cut:]
		excess -= cut
	}
	require.Zero(t, excess)
	require.Equal(t, size, c.Size())
	require.LessOrEqual(t, len(c.Descriptors), signals.MaxDescriptors, "the catalog is built under the cap on descriptors")
	return c
}

func TestACatalogIsAcceptedOrRefusedByItsRule(t *testing.T) {
	require.NoError(t, signals.Catalog{}.Validate(), "a provider that serves nothing")
	require.NoError(t, catalogOf(3).Validate())

	duplicate := catalogOf(2)
	duplicate.Descriptors[1].ID = duplicate.Descriptors[0].ID
	requireRule(t, duplicate.Validate(), signals.RuleCatalog)

	sameIDOtherSource := duplicate
	sameIDOtherSource.Descriptors = []signals.Descriptor{duplicate.Descriptors[0], duplicate.Descriptors[1]}
	sameIDOtherSource.Descriptors[1].Source = signals.Source{PluginID: "alpha", DatasourceUID: "ds-1", DatasourceKind: "x"}
	require.NoError(t, sameIDOtherSource.Validate(), "one signal of two sources is two descriptors")

	longEpoch := catalogOf(1)
	longEpoch.Epoch = strings.Repeat("e", signals.MaxNameBytes+1)
	requireRule(t, longEpoch.Validate(), signals.RuleCatalog)

	invalid := catalogOf(3)
	invalid.Descriptors[2].Kind = "gauge"
	requireRule(t, invalid.Validate(), signals.RuleKind)
}

func TestADescribeRequestNeedsAConnection(t *testing.T) {
	require.NoError(t, signals.DescribeRequest{Connection: "prod"}.Validate())
	requireRule(t, signals.DescribeRequest{}.Validate(), signals.RuleRequest)
	requireRule(t, signals.DescribeRequest{Connection: "\xff"}.Validate(), signals.RuleRequest)
	requireRule(t, signals.DescribeRequest{Connection: strings.Repeat("c", signals.MaxIDBytes+1)}.Validate(),
		signals.RuleRequest)
}

func TestASizeIsTheBytesOfTheTexts(t *testing.T) {
	d := validDescriptor()
	r := validRecipe()
	d.Recipe = &r
	want := len("cpu_usage") + len(unit.Cores) + len("CPU usage") + // the id, the unit and the display
		len("alpha") + len("prod") + // the source
		len("alpha") + len("core/v1/Pod") + // the target
		len("rate") + len("beta") + len("sum(rate(x[5m]))") + len("window") + len("5m") // the recipe
	require.Equal(t, want, d.Size())
	require.Equal(t, want+len("e1"), signals.Catalog{Descriptors: []signals.Descriptor{d}, Epoch: "e1"}.Size())
}

// subject returns a numbered pod of the connection, for tests of a request.
func subject(i int) signals.QuerySubject {
	return signals.QuerySubject{PluginID: testPlugin, Subject: resource("pod-" + strconv.Itoa(i))}
}
