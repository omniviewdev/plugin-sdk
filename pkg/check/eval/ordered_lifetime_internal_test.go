package eval

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/action"
	"github.com/omniviewdev/plugin-sdk/pkg/check"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

type metricReader struct{}

func (metricReader) Binding(context.Context, *Subject, BindingRequest) (BindingValue, error) {
	return BindingValue{Metric: &check.MetricValue{Value: 1, At: epoch()}}, nil
}

// A wrapped map lives as long as the value it wraps. The map of a binding is that of one evaluation, so evaluating one
// subject again and again holds no more of them than evaluating it once.
func TestTheWrappersOfAnEvaluationGoWithIt(t *testing.T) {
	data := widgetCheck()
	data.Needs = []check.Need{check.NeedBody}
	data.Bind = map[string]check.Binding{"m": {Metric: &check.Metric{Signal: "cpu"}}}
	data.When = `m.value > 0 && self.body.spec.a == "x"`
	p, issues := load(t, data).Program(Env{})
	require.Empty(t, issues)
	b := newBinding(passthrough{})
	text := resourcev2.Value{Kind: "string", String: "x"}
	spec := resourcev2.Value{Kind: "map", Map: map[string]resourcev2.Value{"a": text, "b": text}}
	b.reset(Subject{Bindings: metricReader{}, Body: func(context.Context) (resourcev2.Value, error) {
		return resourcev2.Value{Kind: "map", Map: map[string]resourcev2.Value{"spec": spec, "other": text}}, nil
	}})
	var once int
	for i := range 1000 {
		out, _, err := b.evaluate(context.Background(), p, request{now: epoch()}, nil)
		require.NoError(t, err)
		require.Equal(t, check.OutcomeFire, out[0].Result.Outcome)
		if i == 0 {
			once = len(b.memo) + len(b.evalMemo)
		}
	}
	require.Positive(t, once)
	require.Equal(t, once, len(b.memo)+len(b.evalMemo))
}

// A param that is an object is wrapped as it is bound, so every evaluation of the program reads one map, sorted once.
func TestAParamMapIsWrappedAsItIsBound(t *testing.T) {
	data := widgetCheck()
	data.Params = map[string]check.Param{"limits": {
		Schema:  action.SchemaProperty{Type: action.SchemaObject},
		Default: json.RawMessage(`{"b": 1, "a": {"d": 1, "c": 2}}`),
	}}
	data.When = `params.limits.map(k, k)[0] == "a" && params.limits.a.map(k, k)[0] == "c"`
	compiled := load(t, data)
	limits, ok := compiled.params.defaults["limits"].(*ordered)
	require.True(t, ok, "%T", compiled.params.defaults["limits"])
	p, issues := compiled.Program(Env{})
	require.Empty(t, issues)
	bound := request{params: compiled.params.defaults, now: epoch()}
	out, _, err := newBinding(passthrough{}).evaluate(context.Background(), p, bound, nil)
	require.NoError(t, err)
	require.Equal(t, check.OutcomeFire, out[0].Result.Outcome, "%+v", out[0].Result)
	require.NotNil(t, limits.keys.Load(), "the evaluation sorted the map that was bound")
}
