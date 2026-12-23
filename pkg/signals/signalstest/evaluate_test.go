package signalstest_test

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	"github.com/omniviewdev/plugin-sdk/pkg/signals/promql/recipe"
	"github.com/omniviewdev/plugin-sdk/pkg/signals/signalstest"
	"github.com/omniviewdev/plugin-sdk/pkg/signals/unit"
)

// evaluator is a provider that evaluates promql recipes against a source in memory, and is broken by its members.
type evaluator struct {
	mu   sync.Mutex
	held []signalstest.EvaluatedSeries
	sent []string

	// edit, when not nil, changes the query that is sent, and answer the frames that come back.
	edit   func(string) string
	answer func([]signals.Frame) []signals.Frame
}

func (e *evaluator) source(connection string) signals.Source {
	return signals.Source{PluginID: "beta", ConnectionID: connection, ProviderID: "beta", DatasourceUID: "d1"}
}

func (e *evaluator) Describe(_ context.Context, r signals.DescribeRequest) (signals.Catalog, error) {
	return signals.Catalog{
		Epoch: "1", Evaluators: []signals.Evaluator{{Name: "promql", Source: e.source(r.Connection)}},
	}, nil
}

func (e *evaluator) Query(_ context.Context, r signals.QueryRequest) (signals.QueryResponse, error) {
	var out signals.QueryResponse
	if len(r.Recipes) == 0 {
		return out, nil
	}
	subjects := r.Subjects
	compiled, err := recipe.Compile(r.Recipes[0], subjects)
	if err != nil {
		return out, err
	}
	query := compiled.Query
	if e.edit != nil {
		query = e.edit(query)
	}
	e.mu.Lock()
	e.sent = append(e.sent, query)
	body, err := vector(e.held)
	e.mu.Unlock()
	if err != nil {
		return out, err
	}
	frames, err := compiled.Decode(body, e.source(r.Connection), r.Window)
	if err != nil {
		return out, err
	}
	if e.answer != nil {
		frames = e.answer(frames)
	}
	out.Frames = frames
	return out, nil
}

func vector(series []signalstest.EvaluatedSeries) ([]byte, error) {
	type sample struct {
		Metric map[string]string `json:"metric"`
		Value  [2]any            `json:"value"`
	}
	result := make([]sample, len(series))
	for i, s := range series {
		metric := map[string]string{}
		for _, l := range s.Labels {
			metric[l.Key] = l.Value
		}
		result[i] = sample{metric, [2]any{float64(s.At) / 1e6, strconv.FormatFloat(s.Value, 'g', -1, 64)}}
	}
	return json.Marshal(map[string]any{
		"status": "success", "data": map[string]any{"resultType": "vector", "result": result},
	})
}

func evaluated(id string) signals.QuerySubject {
	return signals.QuerySubject{PluginID: "alpha", Subject: resourcev2.Subject{
		Route: resourcev2.AccessRoute{Connection: "prod"},
		Reference: &resourcev2.ResourceReference{Address: resourcev2.ResourceAddress{
			Provider: "alpha", Authority: "a", Type: "core/v1/Machine", ID: id,
		}},
	}}
}

func (e *evaluator) fixtures() signalstest.Fixtures {
	const at = 1_700_000_000_000_000
	return signalstest.Fixtures{
		Connection: "prod", At: at,
		Subjects: []signals.QuerySubject{evaluated("one"), evaluated("two"), evaluated("three")},
		Window:   signals.Window{From: at - 60_000_000, To: at, Step: 30_000_000},
		Hold:     func() func() { return func() {} },
		Evaluation: &signalstest.Evaluation{
			Recipe: signals.Recipe{
				ID: "cpu.usage", Evaluator: "promql", Unit: unit.Cores, Expression: `load{machine=~"{{machine}}"}`,
				Params: []signals.RecipeParam{{Name: "machine", Value: recipe.SubjectID}},
			},
			Give: func(series []signalstest.EvaluatedSeries) {
				e.mu.Lock()
				defer e.mu.Unlock()
				e.held, e.sent = series, nil
			},
			Sent: func() []string {
				e.mu.Lock()
				defer e.mu.Unlock()
				return slices.Clone(e.sent)
			},
		},
	}
}

func rules(violations []signalstest.Violation) []signalstest.Rule {
	var out []signalstest.Rule
	for _, v := range violations {
		if !slices.Contains(out, v.Rule) {
			out = append(out, v.Rule)
		}
	}
	return out
}

func TestAnEvaluatorThatCompilesItsRecipePasses(t *testing.T) {
	e := &evaluator{}
	require.Empty(t, signalstest.Check(t, e, e.fixtures()))
}

func TestAnEvaluatorThatDoesNotKeepItsRecipeFails(t *testing.T) {
	for name, e := range map[string]*evaluator{
		"another query": {edit: func(q string) string { return q + " or vector(1)" }},
		"no answer":     {answer: func([]signals.Frame) []signals.Frame { return nil }},
		"another unit": {answer: func(frames []signals.Frame) []signals.Frame {
			frames[0].Fields[1].Unit = unit.Bytes
			return frames
		}},
		"another source": {answer: func(frames []signals.Frame) []signals.Frame {
			frames[0].Meta.Source.DatasourceUID = "d2"
			return frames
		}},
		"another value": {answer: func(frames []signals.Frame) []signals.Frame {
			frames[0].Fields[1].Numbers[0]++
			return frames
		}},
		"each subject twice": {answer: func(frames []signals.Frame) []signals.Frame { return append(frames, frames...) }},
	} {
		require.Equal(t, []signalstest.Rule{signalstest.RuleEvaluate}, rules(signalstest.Check(t, e, e.fixtures())), name)
	}
}

func TestAnEvaluatorHasFixturesForItsRecipe(t *testing.T) {
	e := &evaluator{}
	without := e.fixtures()
	without.Evaluation = nil
	require.Equal(t, []signalstest.Rule{signalstest.RuleFixtures}, rules(signalstest.Check(t, e, without)))
	unnamed := e.fixtures()
	unnamed.Evaluation.Recipe.Evaluator = "other"
	require.Equal(t, []signalstest.Rule{signalstest.RuleFixtures}, rules(signalstest.Check(t, e, unnamed)))
}
