package eval_test

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/action"
	"github.com/omniviewdev/plugin-sdk/pkg/check"
	"github.com/omniviewdev/plugin-sdk/pkg/check/eval"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

// eachCheck fires on each name of the subject that starts with bad.
func eachCheck() check.Check {
	data := widgetCheck()
	data.Each = &check.Each{In: "self.facts.names", As: "n", Key: "n"}
	data.When = `n.startsWith("bad")`
	data.Params = map[string]check.Param{"limit": {
		Schema: action.SchemaProperty{Type: action.SchemaInteger}, Default: []byte("3"),
	}}
	data.Evidence = map[string]string{"name": "n", "count": "self.facts.count"}
	return data
}

func scale(id string, params, rollback map[string]string) check.Fix {
	out := check.Fix{ID: id, Title: id, Action: &check.ActionRef{Plugin: owner, ID: "scale"}, Params: params}
	if rollback != nil {
		out.Rollback = &check.Rollback{Action: &check.ActionRef{Plugin: owner, ID: "scale"}, Params: rollback}
	}
	return out
}

func offerSubject(status string) eval.Subject {
	return eval.Subject{Facts: factMap{
		"status": resourcev2.StringFact(status),
		"names":  resourcev2.StringsFact([]string{"ok", "bad1", "bad2"}),
		"count":  resourcev2.NumberFact(3),
		"big":    resourcev2.StringFact(strings.Repeat("x", 5000)),
		"wide":   resourcev2.StringFact(strings.Repeat("x", 4000)),
	}}
}

// offered is the offer of the part of the check for the subject.
func offered(t *testing.T, data check.Check, subject eval.Subject, request eval.Request, name string) eval.Offer {
	t.Helper()
	// A fix that is disabled is advice to the author: the check loads.
	lib, _ := eval.Compile(owner, pack(data))
	require.Len(t, lib.Checks(), 1)
	program, _ := lib.Checks()[0].Program(eval.Env{})
	require.NotNil(t, program)
	evaluator := eval.NewEvaluator(keepAll{})
	evaluator.Reset(subject)
	var part *resourcev2.Part
	if name != "" {
		part = &resourcev2.Part{Kind: data.Each.PartKind(), Name: name}
	}
	offer, err := evaluator.Offer(context.Background(), program, request, part)
	require.NoError(t, err)
	return offer
}

// The params and those of the rollback are bound from the one evaluation that judged the part.
func TestAFixIsBoundFromTheEvaluationOfItsPart(t *testing.T) {
	data := eachCheck()
	data.Fixes = []check.Fix{scale("scale", map[string]string{
		"evidence": "evidence.name", "self": "self.facts.status", "param": "params.limit", "element": "n",
		"double": "evidence.count * 2.0",
	}, map[string]string{"was": "evidence.count", "name": "evidence.name"})}
	offer := offered(t, data, offerSubject("failed"), eval.Request{}, "bad2")
	require.Equal(t, check.OutcomeFire, offer.Evaluation.Result.Outcome)
	require.Equal(t, "bad2", offer.Evaluation.Part.Name)
	require.Len(t, offer.Calls, 1)
	call := offer.Calls[0]
	require.Empty(t, call.Reason)
	require.Equal(t, "scale", call.ID)
	// The bytes are the contract: a whole number is written with no fraction.
	params := `{"double":6,"element":"bad2","evidence":"bad2","param":3,"self":"failed"}`
	require.Equal(t, params, string(call.Params))                      //nolint:testifylint // The bytes.
	require.Equal(t, `{"name":"bad2","was":3}`, string(call.Rollback)) //nolint:testifylint // The bytes.
}

func TestAFixThatCannotBeBoundSaysWhyAndAloneDoes(t *testing.T) {
	data := eachCheck()
	data.Fixes = []check.Fix{
		scale("absent", map[string]string{"v": "self.facts.nothing"}, nil),
		scale("too-big", map[string]string{"v": "self.facts.big"}, nil),
		scale("too-many", map[string]string{
			"a": "self.facts.wide", "b": "self.facts.wide", "c": "self.facts.wide", "d": "self.facts.wide",
			"e": "self.facts.wide",
		}, nil),
		scale("rollback", map[string]string{"v": "n"}, map[string]string{"v": "self.facts.big"}),
		{ID: "manual", Title: "manual", Steps: "steps.md"},
		scale("disabled", map[string]string{"v": `1 + "a"`}, nil),
		scale("fine", map[string]string{"v": "n"}, nil),
	}
	offer := offered(t, data, offerSubject("failed"), eval.Request{}, "bad1")
	got := map[string]check.Reason{}
	for _, call := range offer.Calls {
		got[call.ID] = call.Reason
		if call.Reason != "" {
			require.Nil(t, call.Params, call.ID)
			require.Nil(t, call.Rollback, call.ID)
		}
	}
	require.Equal(t, map[string]check.Reason{
		"absent": check.ReasonMissing, "too-big": check.ReasonOverBudget, "too-many": check.ReasonOverBudget,
		"rollback": check.ReasonOverBudget, "fine": "",
	}, got)
}

// Nothing is bound for a part that does not fire, and a part that has gone is answered as an evaluation answers it.
func TestOnlyAFiringPartHasCalls(t *testing.T) {
	data := eachCheck()
	data.Fixes = []check.Fix{scale("scale", map[string]string{"v": "n"}, nil)}
	offer := offered(t, data, offerSubject("x"), eval.Request{}, "ok")
	require.Equal(t, check.OutcomeClear, offer.Evaluation.Result.Outcome)
	require.Empty(t, offer.Calls)

	gone := eval.Request{Fired: []resourcev2.Part{{Kind: data.Each.PartKind(), Name: "bad9"}}}
	offer = offered(t, data, offerSubject("x"), gone, "bad9")
	require.Equal(t, check.OutcomeClear, offer.Evaluation.Result.Outcome)
	require.Empty(t, offer.Calls)

	offer = offered(t, data, eval.Subject{Facts: factMap{}}, eval.Request{}, "bad1")
	require.Equal(t, check.OutcomeUnknown, offer.Evaluation.Result.Outcome)
	require.Empty(t, offer.Calls)
}

func TestACheckWithNoPartsBindsItsOwnSubject(t *testing.T) {
	data := widgetCheck()
	data.Fixes = []check.Fix{scale("scale", map[string]string{"v": "self.facts.status"}, nil)}
	offer := offered(t, data, offerSubject("failed"), eval.Request{}, "")
	require.Equal(t, `{"v":"failed"}`, string(offer.Calls[0].Params)) //nolint:testifylint // The bytes are the contract.
	require.Nil(t, offer.Calls[0].Rollback)
}
