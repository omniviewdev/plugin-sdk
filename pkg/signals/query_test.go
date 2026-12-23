package signals_test

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	"github.com/omniviewdev/plugin-sdk/pkg/signals/unit"
)

// validRequest returns a request for the current value of one signal of one pod that Validate accepts.
func validRequest() signals.QueryRequest {
	return signals.QueryRequest{
		Connection: "prod",
		Subjects:   []signals.QuerySubject{subject(0)},
		Signals:    []string{"cpu_usage"},
		Window:     signals.ReadWindow{Current: &signals.CurrentRead{At: testStart, MaxSampleAge: time.Minute}},
		Deadline:   5 * time.Second,
	}
}

// requestWith returns a valid request that the change has altered.
func requestWith(change func(*signals.QueryRequest)) signals.QueryRequest {
	r := validRequest()
	change(&r)
	return r
}

func windowOf(w signals.ReadWindow) func(*signals.QueryRequest) {
	return func(r *signals.QueryRequest) { r.Window = w }
}

func rowsWindow(change func(*signals.RowsRead)) func(*signals.QueryRequest) {
	rows := signals.RowsRead{Since: testStart, Until: testStart + testStep, Limit: 100, Order: signals.OrderNewestFirst}
	change(&rows)
	return windowOf(signals.ReadWindow{Rows: &rows})
}

func rangeWindow(from, to, step int64) func(*signals.QueryRequest) {
	return windowOf(signals.ReadWindow{Range: &signals.Window{From: from, To: to, Step: step}})
}

func subjectsOf(count int) []signals.QuerySubject {
	out := make([]signals.QuerySubject, count)
	for i := range out {
		out[i] = subject(i)
	}
	return out
}

func signalsOf(count int) []string {
	out := make([]string, count)
	for i := range out {
		out[i] = "s" + strconv.Itoa(i)
	}
	return out
}

type requestCase struct {
	name   string
	rule   signals.Rule
	field  string
	row    int
	change func(*signals.QueryRequest)
}

func requestCases() []requestCase {
	other := resource("api-1")
	other.Route.Connection = "stage"
	connectionOnly := clusterWide()
	invalid := resource("api-1")
	invalid.Reference.Address.Type = ""

	return []requestCase{
		{"no connection", signals.RuleRequest, "", signals.NoRow, func(r *signals.QueryRequest) { r.Connection = "" }},
		{"a connection that is not UTF-8", signals.RuleRequest, "", signals.NoRow, func(r *signals.QueryRequest) {
			r.Connection = "\xff"
		}},
		{"no subject", signals.RuleRequest, "", signals.NoRow, func(r *signals.QueryRequest) { r.Subjects = nil }},
		{"a subject of another connection", signals.RuleSubjectEntry, signals.TableSubjects, 1,
			func(r *signals.QueryRequest) {
				r.Subjects = []signals.QuerySubject{subject(0), {PluginID: testPlugin, Subject: other}}
			}},
		{"a subject that is not valid", signals.RuleSubjectEntry, signals.TableSubjects, 0, func(r *signals.QueryRequest) {
			r.Subjects = []signals.QuerySubject{{PluginID: testPlugin, Subject: invalid}}
		}},
		{"a subject with no owner", signals.RuleSubjectEntry, signals.TableSubjects, 0, func(r *signals.QueryRequest) {
			r.Subjects[0].PluginID = ""
		}},
		{"a subject that is repeated", signals.RuleRequest, signals.TableSubjects, 1, func(r *signals.QueryRequest) {
			r.Subjects = []signals.QuerySubject{subject(0), subject(0)}
		}},
		{"a connection and a resource of one owner", signals.RuleRequest, signals.TableSubjects, 2,
			func(r *signals.QueryRequest) {
				r.Subjects = []signals.QuerySubject{
					subject(0), {PluginID: testPlugin, Subject: connectionOnly}, {PluginID: testPlugin, Subject: connectionOnly},
				}
			}},
		{"no signal", signals.RuleRequest, "", signals.NoRow, func(r *signals.QueryRequest) { r.Signals = nil }},
		{"a signal that is repeated", signals.RuleRequest, "", signals.NoRow, func(r *signals.QueryRequest) {
			r.Signals = []string{"a", "b", "a"}
		}},
		{"an empty signal id", signals.RuleFieldName, "", signals.NoRow, func(r *signals.QueryRequest) {
			r.Signals = []string{""}
		}},
		{"a signal id that is not UTF-8", signals.RuleFieldName, "", signals.NoRow, func(r *signals.QueryRequest) {
			r.Signals = []string{"\xff"}
		}},
		{"a window that reads nothing", signals.RuleWindow, "", signals.NoRow, windowOf(signals.ReadWindow{})},
		{"a window that reads two things", signals.RuleWindow, "", signals.NoRow,
			windowOf(signals.ReadWindow{
				Current: &signals.CurrentRead{At: testStart}, Range: &signals.Window{From: 1, To: 2},
			})},
		{"a current read beyond the safe integer", signals.RuleWindow, "", signals.NoRow,
			windowOf(signals.ReadWindow{Current: &signals.CurrentRead{At: signals.MaxSafeInt + 1}})},
		{"a negative sample age", signals.RuleDuration, "", signals.NoRow,
			windowOf(signals.ReadWindow{Current: &signals.CurrentRead{At: testStart, MaxSampleAge: -1}})},
		{"a range that goes backward", signals.RuleWindow, "", signals.NoRow, rangeWindow(testStart+1, testStart, testStep)},
		{"a range with a negative step", signals.RuleWindow, "", signals.NoRow, rangeWindow(testStart, testStart+1, -1)},
		{"a range with more points than a series holds", signals.RuleWindow, "", signals.NoRow,
			rangeWindow(testStart, testStart+signals.MaxPoints*testStep, testStep)},
		{"a read of rows with a negative start", signals.RuleWindow, "", signals.NoRow,
			rowsWindow(func(r *signals.RowsRead) { r.Since = -1 })},
		{"a read of rows that goes backward", signals.RuleWindow, "", signals.NoRow,
			rowsWindow(func(r *signals.RowsRead) { r.Until = r.Since - 1 })},
		{"a read of rows with no limit", signals.RuleWindow, "", signals.NoRow,
			rowsWindow(func(r *signals.RowsRead) { r.Limit = 0 })},
		{"a read of rows with a limit over the cap on rows", signals.RuleWindow, "", signals.NoRow,
			rowsWindow(func(r *signals.RowsRead) { r.Limit = signals.MaxRows + 1 })},
		{"a read of rows in no order", signals.RuleWindow, "", signals.NoRow,
			rowsWindow(func(r *signals.RowsRead) { r.Order = "" })},
		{"a cursor that is not UTF-8", signals.RuleCursor, "", signals.NoRow,
			rowsWindow(func(r *signals.RowsRead) { r.Cursor = "\xff" })},
		{"a recipe with no expression", signals.RuleRecipe, "", signals.NoRow, func(r *signals.QueryRequest) {
			bad := validRecipe()
			bad.Expression = ""
			r.Recipes = []signals.Recipe{bad}
		}},
		{"no deadline", signals.RuleDuration, "", signals.NoRow, func(r *signals.QueryRequest) { r.Deadline = 0 }},
		{"a negative deadline", signals.RuleDuration, "", signals.NoRow, func(r *signals.QueryRequest) {
			r.Deadline = -time.Second
		}},
	}
}

func TestARequestIsRefusedByItsRule(t *testing.T) {
	require.NoError(t, validRequest().Validate())
	for _, tc := range requestCases() {
		t.Run(tc.name, func(t *testing.T) {
			r := validRequest()
			tc.change(&r)
			err := r.Validate()
			refusal := requireRefusal(t, err, tc.rule)
			require.Equal(t, tc.field, refusal.Field)
			require.Equal(t, tc.row, refusal.Row)
			require.NotContains(t, err.Error(), "\xff", "a refusal holds no text that the caller sent")
		})
	}
}

func TestEveryReadWindowIsAccepted(t *testing.T) {
	onGrid := signals.Window{From: testStart, To: testStart + (signals.MaxPoints-1)*testStep, Step: testStep}
	for name, change := range map[string]func(*signals.QueryRequest){
		"a current read":                 windowOf(signals.ReadWindow{Current: &signals.CurrentRead{At: testStart}}),
		"a range on a grid at its cap":   windowOf(signals.ReadWindow{Range: &onGrid}),
		"a range of the source's points": rangeWindow(testStart, testStart+testStep, 0),
		"the first page of rows":         rowsWindow(func(r *signals.RowsRead) { r.Since, r.Until = 0, 0 }),
		"a later page of rows": rowsWindow(func(r *signals.RowsRead) {
			r.Cursor, r.Order = "page-2", signals.OrderOldestFirst
		}),
	} {
		require.NoError(t, requestWith(change).Validate(), name)
	}
}

func TestAConnectionWideSubjectIsAcceptedAndKeptApartFromItsResources(t *testing.T) {
	r := validRequest()
	r.Subjects = []signals.QuerySubject{
		subject(0), {PluginID: testPlugin, Subject: clusterWide()}, {PluginID: "other", Subject: clusterWide()},
	}
	require.NoError(t, r.Validate(), "one connection of two owners is two subjects")
}

// recipesOfSize returns valid recipes that hold exactly size bytes, by their expressions.
func recipesOfSize(t testing.TB, size int) []signals.Recipe {
	t.Helper()
	each := signals.MaxRecipeExpressionBytes + len("r000") + len("beta")
	var out []signals.Recipe
	for i := range (size + each - 1) / each {
		r := validRecipe()
		r.ID, r.Params = "r"+strconv.Itoa(1000 + i)[1:], nil
		r.Expression = strings.Repeat("x", signals.MaxRecipeExpressionBytes)
		out = append(out, r)
	}
	total := 0
	for i := range out {
		total += out[i].Size()
	}
	excess := total - size
	for i := len(out) - 1; i >= 0 && excess > 0; i-- {
		cut := min(excess, signals.MaxRecipeExpressionBytes-1)
		out[i].Expression = out[i].Expression[cut:]
		excess -= cut
	}
	require.Zero(t, excess)
	return out
}

func smallRecipes(count int) []signals.Recipe {
	out := make([]signals.Recipe, count)
	for i := range out {
		out[i] = validRecipe()
		out[i].ID = "r" + strconv.Itoa(i)
	}
	return out
}

// valueCap is a cap of limits.go that a request, a catalog or a descriptor holds: a value that holds exactly what it
// allows and is valid, and a value that holds one more and breaks that cap and no other.
type valueCap struct {
	constant string
	rule     signals.Rule
	atCap    func(testing.TB) error
	overCap  func(testing.TB) error
}

func ofRequest(change func(*signals.QueryRequest)) func(testing.TB) error {
	return func(testing.TB) error { return requestWith(change).Validate() }
}

func ofCatalog(build func(testing.TB) signals.Catalog) func(testing.TB) error {
	return func(t testing.TB) error { return build(t).Validate() }
}

func ofDescriptor(change func(*signals.Descriptor)) func(testing.TB) error {
	return func(testing.TB) error { return descriptorWith(change).Validate() }
}

func ofRecipe(change func(*signals.Recipe)) func(testing.TB) error {
	return func(testing.TB) error {
		r := validRecipe()
		change(&r)
		return r.Validate()
	}
}

// valueCapCases are the rows of the cap table for the caps of limits.go that no frame can break: the caps of a request,
// a catalog, a descriptor and a recipe.
func valueCapCases() []valueCap {
	recipes := func(build func(testing.TB) []signals.Recipe) func(testing.TB) error {
		return func(t testing.TB) error {
			r := validRequest()
			r.Recipes = build(t)
			// A recipe is of a signal of the request.
			r.Signals = nil
			for _, recipe := range r.Recipes[:min(len(r.Recipes), signals.MaxSignals)] {
				r.Signals = append(r.Signals, recipe.ID)
			}
			return r.Validate()
		}
	}
	cursor := func(n int) func(testing.TB) error {
		return ofRequest(rowsWindow(func(r *signals.RowsRead) { r.Cursor = strings.Repeat("c", n) }))
	}
	interval := func(d time.Duration) func(testing.TB) error {
		return ofDescriptor(func(x *signals.Descriptor) { x.MinInterval = d })
	}
	return []valueCap{
		{"MaxSubjects", signals.RuleRequest,
			ofRequest(func(r *signals.QueryRequest) { r.Subjects = subjectsOf(signals.MaxSubjects) }),
			ofRequest(func(r *signals.QueryRequest) { r.Subjects = subjectsOf(signals.MaxSubjects + 1) })},
		{"MaxSignals", signals.RuleRequest,
			ofRequest(func(r *signals.QueryRequest) { r.Signals = signalsOf(signals.MaxSignals) }),
			ofRequest(func(r *signals.QueryRequest) { r.Signals = signalsOf(signals.MaxSignals + 1) })},
		{"MaxDescriptors", signals.RuleCatalog,
			ofCatalog(func(testing.TB) signals.Catalog { return catalogOf(signals.MaxDescriptors) }),
			ofCatalog(func(testing.TB) signals.Catalog { return catalogOf(signals.MaxDescriptors + 1) })},
		{"MaxCatalogBytes", signals.RuleCatalog,
			ofCatalog(func(t testing.TB) signals.Catalog { return catalogOfSize(t, signals.MaxCatalogBytes) }),
			ofCatalog(func(t testing.TB) signals.Catalog { return catalogOfSize(t, signals.MaxCatalogBytes+1) })},
		{"MaxTargets", signals.RuleApplies,
			ofDescriptor(func(d *signals.Descriptor) { d.Applies.Targets = targets(signals.MaxTargets) }),
			ofDescriptor(func(d *signals.Descriptor) { d.Applies.Targets = targets(signals.MaxTargets + 1) })},
		{"MaxRecipeExpressionBytes", signals.RuleRecipe,
			ofRecipe(func(r *signals.Recipe) { r.Expression = strings.Repeat("x", signals.MaxRecipeExpressionBytes) }),
			ofRecipe(func(r *signals.Recipe) { r.Expression = strings.Repeat("x", signals.MaxRecipeExpressionBytes+1) })},
		{"MaxRecipeParams", signals.RuleRecipe,
			ofRecipe(func(r *signals.Recipe) { r.Params = params(signals.MaxRecipeParams) }),
			ofRecipe(func(r *signals.Recipe) { r.Params = params(signals.MaxRecipeParams + 1) })},
		// A query holds one recipe for a signal at most, so MaxSignals is the most that a valid one holds.
		{"MaxRecipes", signals.RuleRecipe,
			recipes(func(testing.TB) []signals.Recipe { return smallRecipes(signals.MaxSignals) }),
			recipes(func(testing.TB) []signals.Recipe { return smallRecipes(signals.MaxRecipes + 1) })},
		{"MaxRecipesBytes", signals.RuleRecipe,
			recipes(func(t testing.TB) []signals.Recipe { return recipesOfSize(t, signals.MaxRecipesBytes) }),
			recipes(func(t testing.TB) []signals.Recipe { return recipesOfSize(t, signals.MaxRecipesBytes+1) })},
		{"MaxCursorBytes", signals.RuleCursor, cursor(signals.MaxCursorBytes), cursor(signals.MaxCursorBytes + 1)},
		{"MaxInterval", signals.RuleDuration, interval(signals.MaxInterval), interval(signals.MaxInterval + 1)},
		{"MaxDeadline", signals.RuleDuration,
			ofRequest(func(r *signals.QueryRequest) { r.Deadline = signals.MaxDeadline }),
			ofRequest(func(r *signals.QueryRequest) { r.Deadline = signals.MaxDeadline + 1 })},
	}
}

// A cap holds a value that has exactly what it allows, and breaks for the value that has one more.
func TestEachValueCapIsHeldAndBroken(t *testing.T) {
	for _, tc := range valueCapCases() {
		t.Run(tc.constant, func(t *testing.T) {
			require.NoError(t, tc.atCap(t), "a value at the cap")
			requireRule(t, tc.overCap(t), tc.rule)
		})
	}
}

// providerRules returns the rules that the tables of the provider types break.
func providerRules() []signals.Rule {
	var rules []signals.Rule
	for _, tc := range descriptorCases() {
		rules = append(rules, tc.rule)
	}
	for _, tc := range requestCases() {
		rules = append(rules, tc.rule)
	}
	for _, tc := range valueCapCases() {
		rules = append(rules, tc.rule)
	}
	return rules
}

func TestAResponseIsRefusedByItsRule(t *testing.T) {
	require.NoError(t, signals.QueryResponse{}.Validate(), "a read that has no frame")
	require.NoError(t, signals.QueryResponse{Frames: []signals.Frame{numericFrame(t, 3)}, NextCursor: "next"}.Validate())

	cursor := signals.QueryResponse{NextCursor: strings.Repeat("c", signals.MaxCursorBytes+1)}
	requireRule(t, cursor.Validate(), signals.RuleCursor)

	// A frame at the cap is accepted alone, and with another it is over the bytes that one response holds.
	atCap := logsOfSize(signals.MaxResponseBytes)(t)
	require.NoError(t, signals.QueryResponse{Frames: []signals.Frame{atCap}}.Validate())
	over := signals.QueryResponse{Frames: []signals.Frame{atCap, numericFrame(t, 1)}}
	requireRule(t, over.Validate(), signals.RuleSize)

	broken := numericFrame(t, 2)
	broken.Meta.Kind = "gauge"
	requireRule(t, signals.QueryResponse{Frames: []signals.Frame{numericFrame(t, 1), broken}}.Validate(), signals.RuleKind)

	seq := uint64(1)
	stream := numericFrame(t, 1)
	stream.Meta.Seq = &seq
	requireRule(t, signals.QueryResponse{Frames: []signals.Frame{stream}}.Validate(), signals.RuleStream)
}

// fakeProvider serves one signal and answers a query with a numeric frame of the subjects that it was asked about.
type fakeProvider struct{ catalog signals.Catalog }

func (p fakeProvider) Describe(context.Context, signals.DescribeRequest) (signals.Catalog, error) {
	return p.catalog, nil
}

func (fakeProvider) Query(_ context.Context, r signals.QueryRequest) (signals.QueryResponse, error) {
	b := signals.NewNumeric(signals.NumericSpec{Rows: len(r.Subjects), Signal: r.Signals[0], Unit: unit.Cores})
	for i := range r.Subjects {
		n, err := b.AddSubject(r.Subjects[i].PluginID, r.Subjects[i].Subject)
		if err != nil {
			return signals.QueryResponse{}, err
		}
		b.Value(n, float64(i), r.Window.Current.At)
	}
	frame, err := b.Frame()
	return signals.QueryResponse{Frames: []signals.Frame{frame}}, err
}

var _ signals.Provider = fakeProvider{}

// What a provider returns for a request and a catalog that Validate accepts is accepted, so that a provider's own tests
// need nothing but Validate to see what the host sees.
func TestAProviderThatKeepsTheTypesIsAccepted(t *testing.T) {
	p := fakeProvider{catalog: catalogOf(2)}
	catalog, err := p.Describe(t.Context(), signals.DescribeRequest{Connection: "prod"})
	require.NoError(t, err)
	require.NoError(t, catalog.Validate())

	request := requestWith(func(r *signals.QueryRequest) { r.Subjects = subjectsOf(5) })
	require.NoError(t, request.Validate())
	response, err := p.Query(t.Context(), request)
	require.NoError(t, err)
	require.NoError(t, response.Validate())
	require.Len(t, response.Frames, 1)
	require.Equal(t, 5, response.Frames[0].Rows)
}
