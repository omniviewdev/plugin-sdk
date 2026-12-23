package signals_test

import (
	"os"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	"github.com/omniviewdev/plugin-sdk/pkg/signals/unit"
	signalspb "github.com/omniviewdev/plugin-sdk/proto/v1/signals"
)

// published is a catalog of one descriptor with a recipe that a new publisher may serve, altered by the change.
func published(change func(*signals.Descriptor)) signals.Catalog {
	d := recipeDescriptor()
	d.Recipe.Unit = d.Unit
	change(&d)
	return signals.Catalog{Descriptors: []signals.Descriptor{d}}
}

func TestAPublishedRecipeIsOfItsSignalInItsUnit(t *testing.T) {
	whole := published(func(*signals.Descriptor) {})
	require.NoError(t, whole.ValidatePublished())
	require.True(t, whole.Descriptors[0].RecipeUsable())
	for name, change := range map[string]func(*signals.Descriptor){
		"no unit":      func(d *signals.Descriptor) { d.Recipe.Unit = "" },
		"another unit": func(d *signals.Descriptor) { d.Recipe.Unit = unit.Bytes },
		"another id":   func(d *signals.Descriptor) { d.Recipe.ID = "cpu.other" },
		"of logs":      func(d *signals.Descriptor) { d.Kind, d.Unit = signals.KindLogs, "" },
		"of events":    func(d *signals.Descriptor) { d.Kind, d.Unit = signals.KindEvents, "" },
	} {
		c := published(change)
		ruleIs(t, signals.RuleRecipe, c.ValidatePublished(), name)
		// What an installed plugin sends is not refused for it: only its recipe cannot be evaluated.
		require.NoError(t, c.Validate(), name)
		require.False(t, c.Descriptors[0].RecipeUsable(), name)
	}
	require.False(t, validDescriptor().RecipeUsable(), "no recipe")
	unknown := published(func(d *signals.Descriptor) { d.Recipe.Unit = "furlongs" })
	ruleIs(t, signals.RuleRecipe, unknown.Validate(), "no unit of the registry")

	raw, err := proto.Marshal(whole.ToProto())
	require.NoError(t, err)
	var message signalspb.Catalog
	require.NoError(t, admit("Catalog", raw))
	require.NoError(t, proto.Unmarshal(raw, &message))
	decoded, err := signals.CatalogFromProto(&message)
	require.NoError(t, err)
	require.Equal(t, whole.Descriptors[0].Unit, decoded.Descriptors[0].Recipe.Unit)
}

// The bytes are the golden catalog of revision 3, whose recipe is named "rate" under a signal "cpu.recipe".
func TestTheCatalogOfRevision3KeepsEverySignal(t *testing.T) {
	raw, err := os.ReadFile("testdata/revision3/catalog.pb")
	require.NoError(t, err)
	require.NoError(t, admit("Catalog", raw))
	var message signalspb.Catalog
	require.NoError(t, proto.Unmarshal(raw, &message))
	c, err := signals.CatalogFromProto(&message)
	require.NoError(t, err)
	require.NoError(t, c.Validate())
	require.Len(t, c.Descriptors, 3)
	for i := range c.Descriptors {
		require.False(t, c.Descriptors[i].RecipeUsable())
	}
}

func TestTwoEvaluatorsThatAQueryCannotTellApartAreRefused(t *testing.T) {
	for name, change := range map[string]func(*signals.Source){
		"another kind":     func(s *signals.Source) { s.DatasourceKind = "mimir" },
		"another provider": func(s *signals.Source) { s.ProviderID = "other" },
	} {
		other := promql("d1")
		change(&other.Source)
		ruleIs(t, signals.RuleCatalog, signals.Catalog{Evaluators: []signals.Evaluator{promql("d1"), other}}.Validate(), name)
	}
	unaddressed := signals.Evaluator{Name: "promql"}
	ruleIs(t, signals.RuleSource, signals.Catalog{Evaluators: []signals.Evaluator{unaddressed}}.Validate(), "no source")
}

func TestAQueryNamesItsRecipesAfterItsSignals(t *testing.T) {
	recipe := validRecipe()
	recipe.ID = "cpu_usage"
	request := func(change func(*signals.QueryRequest)) error {
		r := validRequest()
		r.Recipes, r.Datasource = []signals.Recipe{recipe}, "d1"
		change(&r)
		return r.Validate()
	}
	require.NoError(t, request(func(*signals.QueryRequest) {}))
	require.NoError(t, request(func(r *signals.QueryRequest) { r.Datasource = "" }))
	for name, change := range map[string]func(*signals.QueryRequest){
		"a recipe of no signal of the request": func(r *signals.QueryRequest) { r.Recipes[0].ID = "other" },
		"two recipes of one signal": func(r *signals.QueryRequest) {
			r.Recipes = []signals.Recipe{recipe, recipe}
		},
		"a datasource with no recipe": func(r *signals.QueryRequest) { r.Recipes = nil },
	} {
		ruleIs(t, signals.RuleRecipe, request(change), name)
		// A request with no datasource and no unit is what a host from before them sends, and is taken as it was.
		r := validRequest()
		r.Recipes = []signals.Recipe{recipe}
		change(&r)
		require.NoError(t, r.Validate(), name)
		if len(r.Recipes) > 0 {
			ruleIs(t, signals.RuleRecipe, r.ValidatePublished(), name)
			r.Recipes[0].Unit = unit.Cores
			ruleIs(t, signals.RuleRecipe, r.Validate(), "for an evaluator: "+name)
		}
	}
}

// The bytes are the golden queries of revision 3, whose recipe is named "rate" and no signal is.
func TestTheQueriesOfRevision3AreStillTaken(t *testing.T) {
	for _, name := range []string{"query-current", "query-range", "query-rows"} {
		raw, err := os.ReadFile("testdata/revision3/" + name + ".pb")
		require.NoError(t, err)
		require.NoError(t, admit("QueryRequest", raw))
		var message signalspb.QueryRequest
		require.NoError(t, proto.Unmarshal(raw, &message))
		r, err := signals.QueryRequestFromProto(&message)
		require.NoError(t, err)
		require.NoError(t, r.Validate(), name)
		require.Len(t, r.Recipes, 1)
		require.NotContains(t, r.Signals, r.Recipes[0].ID)
	}
}

func TestADimensionIsNotAKeyThatASourcePageRefuses(t *testing.T) {
	for _, key := range []string{"__proto__", "constructor", "prototype"} {
		d := logsDescriptor(func(d *signals.Descriptor) { d.Dimensions = []signals.Dimension{{Key: key}} })
		ruleIs(t, signals.RuleLabels, d.Validate(), key)
	}
}
