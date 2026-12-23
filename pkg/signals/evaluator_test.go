package signals_test

import (
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	signalspb "github.com/omniviewdev/plugin-sdk/proto/v1/signals"
)

func promql(datasource string) signals.Evaluator {
	return signals.Evaluator{
		Name: "promql", RangeReuse: true, RangeToCurrent: true,
		Source: signals.Source{
			PluginID: testPlugin, ProviderID: "grafana", DatasourceUID: datasource, DatasourceKind: "prometheus",
		},
	}
}

func evaluatorsOf(count int) signals.Catalog {
	c := signals.Catalog{Epoch: "e1"}
	for i := range count {
		c.Evaluators = append(c.Evaluators, promql("d"+strconv.Itoa(i)))
	}
	return c
}

// ruleIs asserts that the error is a refusal of the rule.
func ruleIs(t *testing.T, rule signals.Rule, err error, name string) {
	t.Helper()
	var refusal *signals.Error
	require.ErrorAs(t, err, &refusal, name)
	require.Equal(t, rule, refusal.Rule, name)
}

func TestEvaluatorsAreHeldToTheirCaps(t *testing.T) {
	require.NoError(t, evaluatorsOf(signals.MaxDatasources).Validate())
	ruleIs(t, signals.RuleCatalog, evaluatorsOf(signals.MaxDatasources+1).Validate(), "too many")
	with := func(change func(*signals.Evaluator)) signals.Catalog {
		c := evaluatorsOf(1)
		change(&c.Evaluators[0])
		return c
	}
	for name, catalog := range map[string]signals.Catalog{
		"no name":           with(func(e *signals.Evaluator) { e.Name = "" }),
		"a long name":       with(func(e *signals.Evaluator) { e.Name = strings.Repeat("p", signals.MaxIDBytes+1) }),
		"a name of no text": with(func(e *signals.Evaluator) { e.Name = "\xff" }),
		"a long datasource": with(func(e *signals.Evaluator) {
			e.Source.DatasourceUID = strings.Repeat("d", signals.MaxDatasourceIDBytes+1)
		}),
		"a long source": with(func(e *signals.Evaluator) {
			e.Source.PluginID = strings.Repeat("p", signals.MaxIDBytes+1)
		}),
		"a native of a uid":  with(func(e *signals.Evaluator) { e.Source.Native = true }),
		"one name, a source": {Evaluators: []signals.Evaluator{promql("a"), promql("a")}},
	} {
		require.Error(t, catalog.Validate(), name)
	}
	other := promql("a")
	other.Name = "logql"
	require.NoError(t, signals.Catalog{Evaluators: []signals.Evaluator{promql("a"), other, promql("b")}}.Validate())

	// The texts of the evaluators are of the catalog's bytes.
	grown := catalogOfSize(t, signals.MaxCatalogBytes)
	require.NoError(t, grown.Validate())
	grown.Evaluators = []signals.Evaluator{promql("a")}
	ruleIs(t, signals.RuleCatalog, grown.Validate(), "past the bytes of a catalog")

	// And the count is checked before the list is made.
	over := &signalspb.Catalog{Evaluators: make([]*signalspb.Evaluator, signals.MaxDatasources+1)}
	for i := range over.GetEvaluators() {
		over.Evaluators[i] = &signalspb.Evaluator{}
	}
	_, err := signals.CatalogFromProto(over)
	ruleIs(t, signals.RuleWire, err, "over the wire")
	raw, err := proto.Marshal(over)
	require.NoError(t, err)
	require.Error(t, admit("Catalog", raw), "before it is decoded")
}

func recipeDescriptor() signals.Descriptor {
	recipe := validRecipe()
	recipe.ID = "cpu.usage"
	return descriptorWith(func(d *signals.Descriptor) { d.ID, d.Recipe = "cpu.usage", &recipe })
}

func TestARecipeNamedOtherThanItsSignalIsRefused(t *testing.T) {
	c := published(func(*signals.Descriptor) {})
	require.NoError(t, c.ValidatePublished())
	c.Descriptors[0].Recipe.ID = "cpu.other"
	ruleIs(t, signals.RuleRecipe, c.ValidatePublished(), "another id")

	numeric := published(func(d *signals.Descriptor) {
		d.Kind = signals.KindNumeric
		d.RangeReuse, d.RangeToCurrent = false, false
	})
	require.NoError(t, numeric.ValidatePublished(), "a numeric signal has one too")
}

func logsDescriptor(change func(*signals.Descriptor)) signals.Descriptor {
	d := signals.Descriptor{
		ID: "logs", Kind: signals.KindLogs, Display: "Logs", Applies: signals.Applies{Connection: true},
		Source: signals.Source{PluginID: testPlugin, ConnectionID: "prod", Native: true},
	}
	change(&d)
	return d
}

func TestALogsSignalHasNoRecipe(t *testing.T) {
	for _, kind := range []signals.Kind{signals.KindLogs, signals.KindEvents} {
		recipe := validRecipe()
		recipe.ID = "logs"
		d := logsDescriptor(func(d *signals.Descriptor) { d.Kind, d.Recipe = kind, &recipe })
		c := signals.Catalog{Descriptors: []signals.Descriptor{d}}
		ruleIs(t, signals.RuleRecipe, c.ValidatePublished(), string(kind))
	}
}

func controls() ([]signals.Dimension, []signals.LogOption) {
	return []signals.Dimension{{Key: "part", Label: "Part"}, {Key: "container", Label: "Container"}},
		[]signals.LogOption{
			{Kind: signals.LogOptionSince, Label: "Since"}, {Kind: signals.LogOptionPrevious, Label: "Previous"},
			{Kind: signals.LogOptionTail, Label: "Tail"},
		}
}

func TestOnlyALogsSignalHasDimensionsAndOptions(t *testing.T) {
	dimensions, options := controls()
	whole := logsDescriptor(func(d *signals.Descriptor) { d.Dimensions, d.Options = dimensions, options })
	require.NoError(t, whole.Validate())
	for _, kind := range []signals.Kind{signals.KindEvents, signals.KindSeries, signals.KindNumeric} {
		for name, change := range map[string]func(*signals.Descriptor){
			"dimensions": func(d *signals.Descriptor) { d.Dimensions = dimensions },
			"options":    func(d *signals.Descriptor) { d.Options = options },
		} {
			d := logsDescriptor(change)
			d.Kind = kind
			if kind == signals.KindSeries || kind == signals.KindNumeric {
				d.Unit = validDescriptor().Unit
			}
			ruleIs(t, signals.RuleKind, d.Validate(), string(kind)+" "+name)
		}
	}
	tooMany := make([]signals.Dimension, signals.MaxFacets+1)
	for i := range tooMany {
		tooMany[i] = signals.Dimension{Key: "k" + strconv.Itoa(i)}
	}
	for name, change := range map[string]func(*signals.Descriptor){
		"too many dimensions": func(d *signals.Descriptor) { d.Dimensions = tooMany },
		"no key":              func(d *signals.Descriptor) { d.Dimensions = []signals.Dimension{{Label: "x"}} },
		"a long key": func(d *signals.Descriptor) {
			d.Dimensions = []signals.Dimension{{Key: strings.Repeat("k", signals.MaxSourceLabelKeyBytes+1)}}
		},
		"a repeated key": func(d *signals.Descriptor) { d.Dimensions = []signals.Dimension{{Key: "a"}, {Key: "a"}} },
		"a long label": func(d *signals.Descriptor) {
			d.Dimensions = []signals.Dimension{{Key: "a", Label: strings.Repeat("l", signals.MaxDisplayBytes+1)}}
		},
		"a label of no text": func(d *signals.Descriptor) { d.Dimensions = []signals.Dimension{{Key: "a", Label: "\xff"}} },
		"no kind of option":  func(d *signals.Descriptor) { d.Options = []signals.LogOption{{Kind: "other"}} },
		"an option twice": func(d *signals.Descriptor) {
			d.Options = []signals.LogOption{{Kind: signals.LogOptionTail}, {Kind: signals.LogOptionTail}}
		},
		"a long option": func(d *signals.Descriptor) {
			d.Options = []signals.LogOption{{Kind: signals.LogOptionTail, Label: strings.Repeat("l", signals.MaxDisplayBytes+1)}}
		},
	} {
		require.Error(t, logsDescriptor(change).Validate(), name)
	}
	// Their texts are of the descriptor's bytes.
	bare := logsDescriptor(func(*signals.Descriptor) {})
	require.Equal(t, bare.Size()+len("partPartcontainerContainerSincePreviousTail"), whole.Size())
}

func TestTheNewMembersSurviveTheWire(t *testing.T) {
	dimensions, options := controls()
	logs := logsDescriptor(func(d *signals.Descriptor) { d.Dimensions, d.Options = dimensions, options })
	catalog := signals.Catalog{
		Epoch: "e2", Evaluators: []signals.Evaluator{promql("a"), promql("b")},
		Descriptors: []signals.Descriptor{logs},
	}
	raw, err := proto.Marshal(catalog.ToProto())
	require.NoError(t, err)
	var message signalspb.Catalog
	require.NoError(t, admit("Catalog", raw))
	require.NoError(t, proto.Unmarshal(raw, &message))
	decoded, err := signals.CatalogFromProto(&message)
	require.NoError(t, err)
	require.Equal(t, catalog, decoded)

	request := validRequest()
	recipe := validRecipe()
	recipe.ID = request.Signals[0]
	request.Recipes, request.Datasource = []signals.Recipe{recipe}, "a"
	require.NoError(t, request.Validate())
	raw, err = proto.Marshal(request.ToProto())
	require.NoError(t, err)
	var asked signalspb.QueryRequest
	require.NoError(t, admit("QueryRequest", raw))
	require.NoError(t, proto.Unmarshal(raw, &asked))
	got, err := signals.QueryRequestFromProto(&asked)
	require.NoError(t, err)
	require.Equal(t, request, got)

	request.Datasource = strings.Repeat("d", signals.MaxDatasourceIDBytes+1)
	ruleIs(t, signals.RuleRequest, request.Validate(), "a long datasource")
	request.Datasource = "\xff"
	ruleIs(t, signals.RuleRequest, request.Validate(), "a datasource of no text")
}

// A catalog that a plugin built before this contract sends has no evaluator, and nothing for a view of its logs.
func TestACatalogOfTheEarlierContractHasNoEvaluator(t *testing.T) {
	decoded, err := signals.CatalogFromProto(&signalspb.Catalog{Epoch: "e1", Configure: true})
	require.NoError(t, err)
	require.Nil(t, decoded.Evaluators)
}
