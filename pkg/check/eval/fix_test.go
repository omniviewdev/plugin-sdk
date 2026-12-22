package eval_test

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"

	"github.com/omniviewdev/plugin-sdk/pkg/action"
	"github.com/omniviewdev/plugin-sdk/pkg/check"
	"github.com/omniviewdev/plugin-sdk/pkg/check/eval"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

// The text that a pack wrote is escaped as what a subject holds is.
func TestTheTextOfAMessageIsEscaped(t *testing.T) {
	for message, want := range map[string]string{
		"a\u202eb\nc":                      `a\u202eb\u000ac`,
		"a\u202eb\n{self.facts.status}\tz": `a\u202eb\u000ax\u0009z`,
	} {
		data := widgetCheck()
		data.When = "true"
		data.Message = message
		// The rule on the characters of a message is an author's: the check loads.
		lib, _ := eval.Compile(owner, pack(data))
		program, _ := lib.Checks()[0].Program(eval.Env{})
		evaluator := eval.NewEvaluator(keepAll{})
		evaluator.Reset(stringSubject("x"))
		out, _, err := evaluator.Evaluate(context.Background(), program, eval.Request{}, nil)
		if err != nil || out[0].Result.Message != want {
			t.Errorf("%q = %+v, %v, want %q", message, out, err, want)
		}
	}
}

func bodyCheck() check.Check {
	data := widgetCheck()
	data.Needs = []check.Need{check.NeedBody}
	data.When = `self.body != null`
	return data
}

func bodySubject(value resourcev2.Value) eval.Subject {
	return eval.Subject{Body: func(context.Context) (resourcev2.Value, error) { return value, nil }}
}

// A body beyond what the protocol carries is not converted.
func TestABodyOverTheBudgetIsUnknown(t *testing.T) {
	deep := resourcev2.Value{Kind: "null"}
	for range resourcev2.MaxValueDepth + 1 {
		deep = resourcev2.Value{Kind: "list", List: []resourcev2.Value{deep}}
	}
	wide := resourcev2.Value{Kind: "list", List: make([]resourcev2.Value, resourcev2.MaxValueNodes)}
	for i := range wide.List {
		wide.List[i].Kind = "null"
	}
	long := resourcev2.Value{Kind: "string", String: strings.Repeat("s", resourcev2.MaxDocumentBytes+1)}
	cycle := map[string]resourcev2.Value{}
	cycle["a"] = resourcev2.Value{Kind: "map", Map: cycle}
	for name, value := range map[string]resourcev2.Value{
		"deep": deep, "wide": wide, "long": long, "cyclic": {Kind: "map", Map: cycle},
	} {
		got := run(t, bodyCheck(), bodySubject(value))
		if got.Reason != check.ReasonOverBudget || got.Detail != "the body is larger than an evaluation reads" {
			t.Errorf("%s: %s %q", name, got.Reason, got.Detail)
		}
	}
}

func TestTheLastElementCanPassTheCostLimit(t *testing.T) {
	data := widgetCheck()
	data.Each = &check.Each{In: "self.facts.pods", As: "p", Key: "p"}
	data.When = `self.facts.names.all(a, self.facts.names.all(b, self.facts.names.all(c, a + b + c != p)))`
	program, _ := compileOne(t, data).Program(eval.Env{})
	evaluator := eval.NewEvaluator(keepAll{})
	evaluate := func(names, pods int) []eval.Evaluation {
		list := make([]string, pods)
		for i := range list {
			list[i] = strconv.Itoa(i)
		}
		evaluator.Reset(eval.Subject{Facts: factMap{
			"pods":  resourcev2.StringsFact(list),
			"names": resourcev2.StringsFact(strings.Split(strings.Repeat("n,", names-1)+"n", ",")),
		}})
		request := eval.Request{Fired: []resourcev2.Part{{Kind: "p", Name: "gone"}}}
		out, _, err := evaluator.Evaluate(context.Background(), program, request, nil)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	// The longest list of names with which one element is judged, so that a second passes the limit.
	names := 1
	for evaluate(names+1, 1)[0].Result.Outcome == check.OutcomeFire {
		names++
	}
	got := evaluate(names, 2)
	if len(got) != 1 || got[0].Part != nil || got[0].Result.Reason != check.ReasonOverBudget {
		t.Fatalf("%d names: %d results, the first %+v", names, len(got), got[0].Result)
	}
}

// cancels is a Redactor that ends the context of the evaluation at the first value.
type cancels struct{ cancel context.CancelFunc }

func (c cancels) Redact(_ context.Context, _ *eval.Subject, _ string, v json.RawMessage) (json.RawMessage, error) {
	c.cancel()
	return v, nil
}

func TestACancellationDuringAnEvaluationGivesNoVerdict(t *testing.T) {
	whole := widgetCheck()
	whole.When = "true"
	whole.Evidence = map[string]string{"a": `"a"`}
	each := whole
	each.Each = &check.Each{In: `["x"]`, As: "p", Key: "p"}
	message := widgetCheck()
	message.When = "true"
	message.Message = "{self.facts.status}"
	for name, data := range map[string]check.Check{"whole": whole, "each": each, "message": message} {
		program, _ := compileOne(t, data).Program(eval.Env{})
		ctx, cancel := context.WithCancel(context.Background())
		evaluator := eval.NewEvaluator(cancels{cancel: cancel})
		evaluator.Reset(stringSubject("x"))
		out, _, err := evaluator.Evaluate(ctx, program, eval.Request{}, nil)
		if !errors.Is(err, context.Canceled) || len(out) != 0 {
			t.Errorf("%s: %d results, %v", name, len(out), err)
		}
	}
}

func TestParamsOfAnotherCheckAreRefused(t *testing.T) {
	data := widgetCheck()
	data.Params = map[string]check.Param{"limit": integerParam()}
	other := data
	other.ID = owner + "/widget.other"
	bound, err := compileOne(t, other).BindParams(nil)
	if err != nil {
		t.Fatal(err)
	}
	program, _ := compileOne(t, data).Program(eval.Env{})
	evaluator := eval.NewEvaluator(keepAll{})
	evaluator.Reset(stringSubject("failed"))
	out, _, err := evaluator.Evaluate(context.Background(), program, eval.Request{Params: bound}, nil)
	if err == nil || err.Error() != "the params were bound for another check" || len(out) != 0 {
		t.Fatalf("%d results, %v", len(out), err)
	}
}

// An override binds up to the size that the reader of the schema dialect takes.
func TestAnOverrideBindsUpToTheLimitOfTheSchemaReader(t *testing.T) {
	data := widgetCheck()
	data.Params = map[string]check.Param{"limit": {Schema: action.SchemaProperty{Type: action.SchemaString}}}
	compiled := compileOne(t, data)
	const wrapping = len(`{"limit":}`)
	sized := func(n int) map[string]json.RawMessage {
		return map[string]json.RawMessage{"limit": json.RawMessage(`"` + strings.Repeat("a", n-2) + `"`)}
	}
	if _, err := compiled.BindParams(sized(1<<20 - wrapping)); err != nil {
		t.Fatalf("at the limit: %v", err)
	}
	if _, err := compiled.BindParams(sized(1<<20 - wrapping + 1)); err == nil {
		t.Fatal("over the limit: bound")
	}
}

func TestANilRedactorWithholdsEverything(t *testing.T) {
	data := widgetCheck()
	data.When = "true"
	data.Evidence = map[string]string{"x": "self.facts.status"}
	data.Message = "{self.facts.status}"
	program, _ := compileOne(t, data).Program(eval.Env{})
	evaluator := eval.NewEvaluator(nil)
	evaluator.Reset(stringSubject("s3cr3t"))
	out, _, err := evaluator.Evaluate(context.Background(), program, eval.Request{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := out[0].Result
	if got.Message != "?" || got.Evidence[0].Reason != check.ReasonForbidden || got.Evidence[0].Value != nil {
		t.Fatalf("%+v", got)
	}
}

func TestABodyIsForgottenBetweenSubjects(t *testing.T) {
	data := bodyCheck()
	data.When = `self.body.name == "first"`
	program, _ := compileOne(t, data).Program(eval.Env{})
	evaluator := eval.NewEvaluator(keepAll{})
	named := func(name string) eval.Subject {
		return bodySubject(resourcev2.Value{Kind: "map", Map: map[string]resourcev2.Value{
			"name": {Kind: "string", String: name},
		}})
	}
	for i, row := range []struct {
		subject eval.Subject
		outcome check.Outcome
		reason  check.Reason
	}{
		{named("first"), check.OutcomeFire, ""},
		{named("second"), check.OutcomeClear, ""},
		{eval.Subject{}, check.OutcomeUnknown, check.ReasonMissing},
	} {
		evaluator.Reset(row.subject)
		out, _, err := evaluator.Evaluate(context.Background(), program, eval.Request{}, nil)
		if err != nil || out[0].Result.Outcome != row.outcome || out[0].Result.Reason != row.reason {
			t.Errorf("subject %d: %+v, %v", i, out, err)
		}
	}
}
