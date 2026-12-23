package eval_test

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/omniviewdev/plugin-sdk/pkg/action"
	"github.com/omniviewdev/plugin-sdk/pkg/check"
	"github.com/omniviewdev/plugin-sdk/pkg/check/eval"
)

// reading is a check of a metric over a window of a param, of events over a window of its own and of a related binding.
func reading(t *testing.T, param check.Param) *eval.Check {
	t.Helper()
	data := widgetCheck()
	data.Bind = map[string]check.Binding{
		"cpu":    {Metric: &check.Metric{Signal: "cpu.usage", Aggregate: check.AggregateMax, Window: "params.window"}},
		"events": {Events: &check.Events{Window: "15m"}},
		"owners": related(),
	}
	data.Params = map[string]check.Param{"window": param}
	data.When = `cpu.value > 1.0 && events.size() > 0 && owners.size() > 0`
	return compileOne(t, data)
}

// window is a param of a window whose default is ten minutes.
func window() check.Param {
	return check.Param{
		Schema: action.SchemaProperty{Type: action.SchemaString}, Default: json.RawMessage(`"10m"`),
	}
}

func TestTheReadsOfACheckHaveTheWindowsOfItsParams(t *testing.T) {
	compiled := reading(t, window())
	bind := compiled.Data().Bind
	want := func(metric time.Duration) []eval.Read {
		return []eval.Read{
			{Name: "cpu", Binding: bind["cpu"], Window: metric},
			{Name: "events", Binding: bind["events"], Window: 15 * time.Minute},
			{Name: "owners", Binding: bind["owners"]},
		}
	}
	if got := compiled.Reads(eval.Params{}); !reflect.DeepEqual(got, want(10*time.Minute)) {
		t.Errorf("the defaults: %+v", got)
	}
	params, err := compiled.BindParams(map[string]json.RawMessage{"window": json.RawMessage(`"30m"`)})
	if err != nil {
		t.Fatal(err)
	}
	if got := compiled.Reads(params); !reflect.DeepEqual(got, want(30*time.Minute)) {
		t.Errorf("an override: %+v", got)
	}
}

// A param that a binding's window cannot be read from gives the reason that evaluating the check gives.
func TestAReadOfABadParamHasTheReasonOfEvaluation(t *testing.T) {
	for override, want := range map[string]check.Reason{
		`"2h"`: check.ReasonOverBudget, `"soon"`: check.ReasonInvalid, `"-1m"`: check.ReasonInvalid,
	} {
		compiled := reading(t, window())
		params, err := compiled.BindParams(map[string]json.RawMessage{"window": json.RawMessage(override)})
		if err != nil {
			t.Fatal(err)
		}
		program, _ := compiled.Program(eval.Env{})
		evaluator := eval.NewEvaluator(keepAll{})
		evaluator.Reset(eval.Subject{Bindings: &bound{}})
		out, _, err := evaluator.Evaluate(context.Background(), program, eval.Request{Params: params}, nil)
		if err != nil || out[0].Result.Reason != want {
			t.Fatalf("%s: evaluation gives %+v, %v", override, out, err)
		}
		got := compiled.Reads(params)
		if len(got) != 3 || got[0].Reason != want || got[0].Window != 0 || got[1].Reason != "" {
			t.Errorf("%s: %+v, want %s for the metric alone", override, got, want)
		}
	}
}

func TestParamsOfAnotherCheckReadNothing(t *testing.T) {
	one, other := reading(t, window()), reading(t, window())
	params, err := other.BindParams(nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, read := range one.Reads(params) {
		if read.Reason != check.ReasonInvalid || read.Window != 0 {
			t.Errorf("%+v", read)
		}
	}
	if got := len(one.Reads(params)); got != 3 {
		t.Errorf("%d reads", got)
	}
}
