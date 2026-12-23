package signalstest

import (
	"context"
	"slices"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	"github.com/omniviewdev/plugin-sdk/pkg/signals/promql/recipe"
	"github.com/omniviewdev/plugin-sdk/pkg/signals/unit"
)

// What the source of an evaluator holds: each series has one sample of firstValue and up, and the series of no subject
// of the read has notAsked. For a current read the samples are sampleAge before it and sampleApart from each other, so
// that each has a time of its own.
const (
	firstValue  = 1.5
	notAsked    = 99
	sampleAge   = 1_000_000
	sampleApart = 1_000
)

// evaluate checks an evaluator against its recipe: a current read and a range of the recipe of the subjects of the
// fixtures, of a source that holds a series for each but the last of them and one of none of them.
func (q *queries) evaluate(ctx context.Context) {
	e := q.fx.Evaluation
	switch {
	case len(q.catalog.Evaluators) == 0 && e == nil:
		return
	case len(q.catalog.Evaluators) == 0:
		q.add(RuleFixtures, "the fixtures have an Evaluation, and the catalog lists no evaluator")
		return
	case e == nil || e.Give == nil || e.Sent == nil:
		q.add(RuleFixtures, "the catalog lists an evaluator, and the fixtures have no Evaluation to drive it")
		return
	}
	at := slices.IndexFunc(q.catalog.Evaluators, func(o signals.Evaluator) bool { return o.Name == e.Recipe.Evaluator })
	if at < 0 {
		q.add(RuleFixtures, "the recipe of Evaluation is of no evaluator of the catalog")
		return
	}
	ev := q.catalog.Evaluators[at]
	compiled, err := recipe.Compile(e.Recipe, q.fx.Subjects)
	if err != nil || len(compiled.Subjects) == 0 {
		q.add(RuleFixtures, "the recipe of Evaluation does not compile for the subjects of the fixtures")
		return
	}

	q.evaluateCurrent(ctx, e, ev, compiled)
	q.evaluateRange(ctx, e, ev, compiled)
}

// expected is what a read of the recipe is due to say of one subject of the fixtures.
type expected struct {
	// status is ok for a subject that the source holds a series of, which held is, and labels its labels.
	status signals.Status
	held   EvaluatedSeries
}

// holds has the source of the evaluator hold a series, with a sample at or before the instant, for each subject that
// the recipe asks about but the last, and one of no subject. It returns what each subject of the fixtures is due.
func (q *queries) holds(e *Evaluation, compiled *recipe.Compiled, at func(i int) int64) []expected {
	due := make([]expected, len(q.fx.Subjects))
	index := func(s signals.QuerySubject) int {
		return slices.IndexFunc(q.fx.Subjects, func(o signals.QuerySubject) bool {
			return identity(o.PluginID, o.Subject) == identity(s.PluginID, s.Subject)
		})
	}
	for _, refusal := range compiled.Refused {
		if i := index(refusal.Subject); i >= 0 {
			due[i].status = refusal.Status
		}
	}
	var series []EvaluatedSeries
	for i, s := range compiled.Subjects {
		n := index(s)
		if n < 0 {
			continue
		}
		due[n].status = signals.StatusMissing
		// The last has none, where there is another.
		if i > 0 && i == len(compiled.Subjects)-1 {
			continue
		}
		held := EvaluatedSeries{Labels: compiled.Labels(i), Value: float64(i) + firstValue, At: at(i)}
		series = append(series, held)
		due[n].status, due[n].held = signals.StatusOK, held
	}
	// A series of no subject: its labels are made longer until the recipe says that they are of none.
	other := compiled.Labels(0)
	for matched := true; matched; _, matched = compiled.Match(other) {
		for i := range other {
			other[i].Value += "-not-asked"
		}
	}
	e.Give(append(series, EvaluatedSeries{Labels: other, Value: notAsked, At: at(0)}))
	return due
}

// askRecipe asks the evaluator for the recipe of the window, and checks the query that its source was sent.
func (q *queries) askRecipe(
	ctx context.Context, e *Evaluation, ev signals.Evaluator, compiled *recipe.Compiled, window signals.ReadWindow,
) (signals.QueryResponse, bool) {
	response, ok := q.ask(ctx, signals.QueryRequest{
		Connection: q.fx.Connection, Subjects: q.fx.Subjects, Signals: []string{e.Recipe.ID},
		Recipes: []signals.Recipe{e.Recipe}, Datasource: ev.Source.DatasourceUID,
		Window: window, Deadline: queryDeadline,
	})
	if !ok {
		return response, false
	}
	if sent := e.Sent(); len(sent) != 1 || sent[0] != compiled.Query {
		q.add(RuleEvaluate, "the source was not sent the one query that the recipe compiles to")
	}
	return response, true
}

// ofRecipe checks that a frame of data is of the signal of the recipe, in its unit and with the evaluator's source.
func (q *queries) ofRecipe(f *signals.Frame, r signals.Recipe, ev signals.Evaluator) {
	want := r.Unit
	if want == "" {
		want = unit.None
	}
	if f.Meta.Source != ev.Source {
		q.add(RuleEvaluate, "a frame does not say the source of the evaluator")
	}
	if f.Fields[valueField].Name != r.ID || f.Fields[valueField].Unit != want {
		q.add(RuleEvaluate, "a frame is not of the signal of the recipe in the unit of the recipe")
	}
}

// evaluateCurrent checks a current read: one row for each subject, with what the source holds for it.
func (q *queries) evaluateCurrent(
	ctx context.Context, e *Evaluation, ev signals.Evaluator, compiled *recipe.Compiled,
) {
	due := q.holds(e, compiled, func(i int) int64 { return q.fx.At - sampleAge - int64(i)*sampleApart })
	window := signals.ReadWindow{Current: &signals.CurrentRead{At: q.fx.At}}
	response, ok := q.askRecipe(ctx, e, ev, compiled, window)
	if !ok {
		return
	}
	rows := make([]int, len(q.fx.Subjects))
	for i := range response.Frames {
		f := &response.Frames[i]
		if f.Meta.Kind != signals.KindNumeric || f.Meta.Status != signals.StatusOK {
			q.add(RuleEvaluate, "a current read of a recipe is not answered by numeric frames")
			return
		}
		q.ofRecipe(f, e.Recipe, ev)
		q.evaluatedRows(f, due, rows)
	}
	if slices.ContainsFunc(rows, func(n int) bool { return n != 1 }) {
		q.add(RuleEvaluate, "a subject is not answered once")
	}
}

// evaluatedRows checks the rows of one numeric frame, and counts them for their subjects.
func (q *queries) evaluatedRows(f *signals.Frame, due []expected, rows []int) {
	value, status, observed := &f.Fields[valueField], &f.Fields[statusField], &f.Fields[observedField]
	for row, ref := range f.Fields[subjectField].Refs {
		at, known := q.subjectIndex(&f.Meta.Subjects[ref])
		if !known {
			q.add(RuleEvaluate, "a row is of a subject that was not asked")
			continue
		}
		rows[at]++
		want := due[at]
		switch {
		case signals.StatusFromCode(int(status.Codes[row])) != want.status:
			q.add(RuleEvaluate, "a subject does not have the status that is due: ok with a series, missing with none")
		case want.status != signals.StatusOK:
		case value.Numbers[row] != want.held.Value:
			q.add(RuleEvaluate, "a subject is not answered with the value that the source holds for it")
		case observed.IsNull(row) || observed.Times[row] != want.held.At:
			q.add(RuleEvaluate, "a value does not say the time of its sample as the time that it was observed")
		}
	}
}

// evaluateRange checks a range on the grid of the fixtures' window: one series for each subject that the source holds
// one of, with its sample at its place and gaps elsewhere, and a frame of each status that is due.
func (q *queries) evaluateRange(
	ctx context.Context, e *Evaluation, ev signals.Evaluator, compiled *recipe.Compiled,
) {
	w := q.fx.Window
	if w.Step <= 0 || w.From+w.Step > w.To {
		q.add(RuleFixtures, "the window of the fixtures has no second point of a grid")
		return
	}
	// A response holds at most signals.MaxPoints points of all its series, so a window that is long for them is read in
	// part.
	w.To = min(w.To, w.From+int64(signals.MaxPoints/len(compiled.Subjects)-1)*w.Step)
	due := q.holds(e, compiled, func(int) int64 { return w.From + w.Step })
	response, ok := q.askRecipe(ctx, e, ev, compiled, signals.ReadWindow{Range: &w})
	if !ok {
		return
	}
	series := make([]int, len(q.fx.Subjects))
	var said []signals.Status
	for i := range response.Frames {
		f := &response.Frames[i]
		switch {
		case f.Meta.Status != signals.StatusOK:
			said = append(said, f.Meta.Status)
		case f.Meta.Kind != signals.KindSeries || len(f.Meta.Subjects) != 1:
			q.add(RuleEvaluate, "a range of a recipe is not answered by series frames")
		default:
			q.ofRecipe(f, e.Recipe, ev)
			if at, known := q.subjectIndex(&f.Meta.Subjects[0]); known {
				series[at]++
				q.evaluatedSeries(f, due[at], w)
			} else {
				q.add(RuleEvaluate, "a series is of a subject that was not asked")
			}
		}
	}
	var owed []signals.Status
	for i, want := range due {
		held := 0
		if want.status == signals.StatusOK {
			held = 1
		} else {
			owed = append(owed, want.status)
		}
		if series[i] != held {
			q.add(RuleEvaluate, "a subject does not have one series where the source holds one, and none where it does not")
		}
	}
	if !slices.Equal(distinct(said), distinct(owed)) {
		q.add(RuleEvaluate, "the statuses of a range are not those that are due: missing for a subject with no series")
	}
}

// distinct returns the statuses, sorted, each once.
func distinct(statuses []signals.Status) []signals.Status {
	slices.Sort(statuses)
	return slices.Compact(statuses)
}

// evaluatedSeries checks one series frame against what the source holds for its subject.
func (q *queries) evaluatedSeries(f *signals.Frame, want expected, w signals.Window) {
	if want.status != signals.StatusOK {
		return
	}
	times, value := &f.Fields[timeField], &f.Fields[valueField]
	if times.Grid != (signals.Grid{From: w.From, Step: w.Step}) || f.Rows != int((w.To-w.From)/w.Step)+1 {
		q.add(RuleEvaluate, "a series is not on the grid that was asked")
		return
	}
	if !slices.Equal(value.Labels, want.held.Labels) {
		q.add(RuleEvaluate, "a series does not have the labels of the series of the source")
	}
	for row := range f.Rows {
		switch {
		case row == 1 && (value.IsNull(row) || value.Numbers[row] != want.held.Value):
			q.add(RuleEvaluate, "a point of a series is not the sample that the source holds")
		case row != 1 && !value.IsNull(row):
			q.add(RuleEvaluate, "a point that the source has no sample for is a value")
		}
	}
}
