package eval_test

import (
	"context"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/check"
	"github.com/omniviewdev/plugin-sdk/pkg/check/eval"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

// Each fix has a budget of its own: what one spends does not take from the next.
func TestAnExpensiveFixDoesNotSpendTheBudgetOfTheNext(t *testing.T) {
	data := widgetCheck()
	data.Fixes = []check.Fix{
		scale("expensive", map[string]string{
			"v": `self.facts.names.all(a, self.facts.names.all(b, self.facts.names.all(c, a + b + c != "")))`,
		}, nil),
		scale("cheap", map[string]string{"v": "1"}, nil),
	}
	subject := offerSubject("failed")
	facts, held := subject.Facts.(factMap)
	require.True(t, held)
	facts["names"] = resourcev2.StringsFact(strings.Split(strings.Repeat("n,", 200)+"n", ","))
	offer := offered(t, data, subject, eval.Request{}, "")
	require.Equal(t, check.ReasonOverBudget, offer.Calls[0].Reason)
	require.Empty(t, offer.Calls[1].Reason)
	require.Equal(t, `{"v":1}`, string(offer.Calls[1].Params))
}

// A person approves values, so the same subject gives the same offer, verdict and texts every time, however a map is
// walked: that of a fact, of the body and one that the pack wrote.
func TestAMapIsWalkedInTheOrderOfItsKeys(t *testing.T) {
	labels := map[string]string{}
	body := map[string]resourcev2.Value{}
	for i := range 12 {
		name := "k" + strconv.Itoa(10+i)
		labels[name] = "v"
		body[name] = resourcev2.Value{Kind: "string", String: "v"}
	}
	literal := `{"m": 1, "d": 2, "a": 3, "z": 4, "c": 5, "q": 6, "b": 7}`
	data := widgetCheck()
	data.Needs = []check.Need{check.NeedBody}
	data.When = `self.facts.labels.map(k, k)[0] == "k10" && self.body.map(k, k)[0] == "k10" && ` +
		literal + `.map(k, k)[0] == "a"`
	data.Evidence = map[string]string{"first": "self.facts.labels.map(k, k)", "written": literal + ".map(k, k)"}
	data.Message = "{evidence.first} {evidence.written}"
	data.Fixes = []check.Fix{scale("scale", map[string]string{
		"fact": "self.facts.labels.map(k, k)[0]", "body": "self.body.map(k, k)[0]",
		"written": literal + ".map(k, k)[0]", "list": "[self.body].map(m, m.map(k, k))",
	}, nil)}
	program, issues := compileOne(t, data).Program(eval.Env{})
	require.Empty(t, issues)
	var first eval.Offer
	for i := range 50 {
		evaluator := eval.NewEvaluator(keepAll{})
		evaluator.Reset(eval.Subject{
			Facts: factMap{"labels": resourcev2.StringMapFact(labels)},
			Body: func(context.Context) (resourcev2.Value, error) {
				return resourcev2.Value{Kind: "map", Map: body}, nil
			},
		})
		offer, err := evaluator.Offer(context.Background(), program, eval.Request{}, nil)
		require.NoError(t, err)
		require.Equal(t, check.OutcomeFire, offer.Evaluation.Result.Outcome, "offer %d", i)
		require.Len(t, offer.Calls, 1)
		require.Empty(t, offer.Calls[0].Reason)
		if i == 0 {
			first = offer
			require.JSONEq(t, `["a","b","c","d","m","q","z"]`, string(offer.Evaluation.Result.Evidence[1].Value))
			continue
		}
		require.Equal(t, first.Evaluation.Result.Message, offer.Evaluation.Result.Message)
		require.Equal(t, first.Evaluation.Result.Evidence, offer.Evaluation.Result.Evidence)
		require.Equal(t, string(first.Calls[0].Params), string(offer.Calls[0].Params))
	}
}

// A map that an expression writes with constants is still folded once when the program is made, so reading it in a loop
// costs what it did.
func TestAConstantMapIsStillFolded(t *testing.T) {
	data := widgetCheck()
	data.Needs = []check.Need{check.NeedBody}
	data.When = `self.body.all(x, x in {1: true, 2: true})`
	data.Evidence = nil
	data.Message = "all of them"
	list := make([]resourcev2.Value, 4000)
	for i := range list {
		list[i] = resourcev2.Value{Kind: "int64", Int: "1"}
	}
	evaluator := eval.NewEvaluator(keepAll{})
	evaluator.Reset(eval.Subject{Body: func(context.Context) (resourcev2.Value, error) {
		return resourcev2.Value{Kind: "list", List: list}, nil
	}})
	program, issues := compileOne(t, data).Program(eval.Env{})
	require.Empty(t, issues)
	out, _, err := evaluator.Evaluate(context.Background(), program, eval.Request{}, nil)
	require.NoError(t, err)
	require.Equal(t, check.OutcomeFire, out[0].Result.Outcome, "%+v", out[0].Result)
}
