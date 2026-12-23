package signalstest

import (
	"context"
	"slices"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	"github.com/omniviewdev/plugin-sdk/pkg/signals/promql/recipe"
	"github.com/omniviewdev/plugin-sdk/pkg/signals/unit"
)

// What the source of an evaluator holds: each series has one sample, sampleAge before the read, of firstValue and up,
// and the series of no subject of the read has notAsked.
const (
	firstValue = 1.5
	notAsked   = 99
	sampleAge  = 1_000_000
)

// evaluate checks an evaluator against its recipe: a current read of the recipe of the subjects of the fixtures, of a
// source that holds a series for each but the last of them and one of none of them.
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

	held := q.holds(e, compiled)
	response, ok := q.ask(ctx, signals.QueryRequest{
		Connection: q.fx.Connection, Subjects: q.fx.Subjects, Signals: []string{e.Recipe.ID},
		Recipes: []signals.Recipe{e.Recipe}, Datasource: ev.Source.DatasourceUID,
		Window: signals.ReadWindow{Current: &signals.CurrentRead{At: q.fx.At}}, Deadline: queryDeadline,
	})
	if !ok {
		return
	}
	if sent := e.Sent(); len(sent) != 1 || sent[0] != compiled.Query {
		q.add(RuleEvaluate, "the source was not sent the one query that the recipe compiles to")
	}
	q.evaluated(response, e.Recipe, ev.Source, held)
}

// holds has the source of the evaluator hold its series, and returns the value that each subject of the fixtures has.
func (q *queries) holds(e *Evaluation, compiled *recipe.Compiled) map[int]float64 {
	held := map[int]float64{}
	var series []EvaluatedSeries
	for i := range compiled.Subjects {
		// The last has none, where there is another.
		if i > 0 && i == len(compiled.Subjects)-1 {
			break
		}
		value := float64(i) + firstValue
		series = append(series, EvaluatedSeries{Labels: compiled.Labels(i), Value: value, At: q.fx.At - sampleAge})
		if at := slices.IndexFunc(q.fx.Subjects, func(s signals.QuerySubject) bool {
			return identity(s.PluginID, s.Subject) == identity(compiled.Subjects[i].PluginID, compiled.Subjects[i].Subject)
		}); at >= 0 {
			held[at] = value
		}
	}
	other := compiled.Labels(0)
	for i := range other {
		other[i].Value += "-not-asked"
	}
	series = append(series, EvaluatedSeries{Labels: other, Value: notAsked, At: q.fx.At - sampleAge})
	e.Give(series)
	return held
}

// evaluated checks the answer of the read: one row for each subject, with what the source holds for it, in the unit of
// the recipe and with the source of the evaluator.
func (q *queries) evaluated(
	response signals.QueryResponse, r signals.Recipe, source signals.Source, held map[int]float64,
) {
	want := r.Unit
	if want == "" {
		want = unit.None
	}
	rows := make([]int, len(q.fx.Subjects))
	for i := range response.Frames {
		f := &response.Frames[i]
		if f.Meta.Kind != signals.KindNumeric || f.Meta.Status != signals.StatusOK {
			q.add(RuleEvaluate, "a current read of a recipe is not answered by numeric frames")
			return
		}
		if f.Meta.Source != source {
			q.add(RuleEvaluate, "a frame does not say the source of the evaluator")
		}
		if f.Fields[valueField].Name != r.ID || f.Fields[valueField].Unit != want {
			q.add(RuleEvaluate, "a frame is not of the signal of the recipe in the unit of the recipe")
		}
		q.evaluatedRows(f, held, rows)
	}
	if slices.ContainsFunc(rows, func(n int) bool { return n != 1 }) {
		q.add(RuleEvaluate, "a subject is not answered once")
	}
}

// evaluatedRows checks the rows of one frame, and counts them for their subjects.
func (q *queries) evaluatedRows(f *signals.Frame, held map[int]float64, rows []int) {
	value, status := &f.Fields[valueField], &f.Fields[statusField]
	for row, ref := range f.Fields[subjectField].Refs {
		at, known := q.subjectIndex(&f.Meta.Subjects[ref])
		if !known {
			q.add(RuleEvaluate, "a row is of a subject that was not asked")
			continue
		}
		rows[at]++
		has, ok := held[at]
		switch answered := signals.StatusFromCode(int(status.Codes[row])) == signals.StatusOK; {
		case ok && (!answered || value.Numbers[row] != has):
			q.add(RuleEvaluate, "a subject is not answered with the value that the source holds for it")
		case !ok && answered:
			q.add(RuleEvaluate, "a subject that the source holds no series of is answered with a value")
		}
	}
}
