package eval_test

import (
	"context"
	"encoding/json"
	"math"
	"reflect"
	"strings"
	"testing"

	"github.com/omniviewdev/plugin-sdk/pkg/check"
	"github.com/omniviewdev/plugin-sdk/pkg/check/eval"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

type factMap map[string]resourcev2.FactValue

func (f factMap) Lookup(name string) (resourcev2.FactValue, bool) {
	value, ok := f[name]
	return value, ok
}

type keepAll struct{}

func (keepAll) Redact(
	_ context.Context,
	_ *eval.Subject,
	_ string,
	v json.RawMessage,
) (json.RawMessage, error) {
	return v, nil
}

// run compiles a check, evaluates it on a subject through the exported API and returns its one result.
func run(t *testing.T, data check.Check, subject eval.Subject, request eval.Request) check.Result {
	t.Helper()
	program, issues := compileOne(t, data).Program(eval.Env{})
	if len(issues) != 0 {
		t.Fatal(issues)
	}
	evaluator := eval.NewEvaluator(keepAll{})
	evaluator.Reset(subject)
	defer evaluator.Release()
	out, _, err := evaluator.Evaluate(context.Background(), program, request, nil)
	if err != nil || len(out) != 1 {
		t.Fatalf("evaluate = %v, %v", out, err)
	}
	return out[0].Result
}

func stringSubject(value string) eval.Subject {
	return eval.Subject{Facts: factMap{"status": resourcev2.StringFact(value)}}
}

func TestTheExportedAPIBindsParams(t *testing.T) {
	data := widgetCheck()
	data.Params = map[string]check.Param{"limit": integerParam()}
	data.When = `int(self.facts.status) > params.limit`
	compiled := compileOne(t, data)
	over, err := compiled.BindParams(map[string]json.RawMessage{"limit": json.RawMessage("10")})
	if err != nil {
		t.Fatal(err)
	}
	// The zero Params are the defaults.
	if got := run(t, data, stringSubject("5"), eval.Request{}); got.Outcome != check.OutcomeFire {
		t.Fatalf("defaults: %+v", got)
	}
	if got := run(
		t,
		data,
		stringSubject("5"),
		eval.Request{Params: over},
	); got.Outcome != check.OutcomeClear {
		t.Fatalf("override: %+v", got)
	}
}

func TestAnOverrideLargerThanAPackIsRefused(t *testing.T) {
	data := widgetCheck()
	data.Params = map[string]check.Param{"limit": integerParam()}
	compiled := compileOne(t, data)
	huge := json.RawMessage(strings.Repeat(" ", check.MaxPackBytes) + "5")
	_, err := compiled.BindParams(map[string]json.RawMessage{"limit": huge})
	if err == nil {
		t.Fatal("an override larger than a pack is bound")
	}
}

func TestAMissingOrMistypedFactIsNeverAClear(t *testing.T) {
	text, number := "x", 1.0
	for name, facts := range map[string]factMap{
		"missing":   {},
		"no kind":   {"status": {}},
		"two kinds": {"status": {String: &text, Number: &number}},
		"a number":  {"status": resourcev2.NumberFact(math.NaN())},
		"a list":    {"status": resourcev2.StringsFact(nil)},
	} {
		data := widgetCheck()
		data.When = `self.facts.status.startsWith("x")`
		got := run(t, data, eval.Subject{Facts: facts}, eval.Request{})
		want := check.ReasonMissing
		if name == "a number" || name == "a list" {
			want = check.ReasonInvalid
		}
		if got.Outcome != check.OutcomeUnknown || got.Reason != want {
			t.Errorf("%s: %+v, want unknown (%s)", name, got, want)
		}
	}
}

func TestAHugeStringOfASubjectIsNotKept(t *testing.T) {
	data := widgetCheck()
	data.When = `self.facts.status != ""`
	data.Evidence = map[string]string{
		"status": "self.facts.status",
		"bytes":  "bytes(self.facts.status)",
	}
	data.Message = "status {self.facts.status}"
	got := run(t, data, stringSubject(strings.Repeat("s", 1<<14)), eval.Request{})
	// A larger one costs more than an evaluation may spend.
	over := run(t, data, stringSubject(strings.Repeat("s", 1<<20)), eval.Request{})
	if over.Outcome != check.OutcomeUnknown || over.Reason != check.ReasonOverBudget {
		t.Fatalf("a megabyte: %+v", over)
	}
	if got.Outcome != check.OutcomeFire || got.Message != "status ?" {
		t.Fatalf("%s %q", got.Outcome, got.Message)
	}
	for _, item := range got.Evidence {
		if item.Value != nil || item.Reason != check.ReasonOverBudget {
			t.Errorf("%s: reason %q, %d bytes", item.Name, item.Reason, len(item.Value))
		}
	}
}

func TestADeeplyNestedBodyIsNotFollowed(t *testing.T) {
	nest := func(depth int) eval.Subject {
		nested := resourcev2.Value{Kind: "string", String: "bottom"}
		for range depth {
			nested = resourcev2.Value{Kind: "list", List: []resourcev2.Value{nested}}
		}
		return eval.Subject{
			Body: func(context.Context) (resourcev2.Value, error) { return nested, nil },
		}
	}
	data := widgetCheck()
	data.Needs = []check.Need{check.NeedBody}
	data.When = `self.body != null`
	data.Evidence = map[string]string{"body": "self.body"}
	got := run(t, data, nest(2), eval.Request{})
	want := []check.EvidenceItem{{Name: "body", Value: json.RawMessage(`[["bottom"]]`)}}
	if got.Outcome != check.OutcomeFire || !reflect.DeepEqual(got.Evidence, want) {
		t.Fatalf("%+v", got)
	}
	// The memory limit of the profile stops a body before it is followed to its end.
	for _, depth := range []int{100, 10000} {
		if got = run(t, data, nest(depth), eval.Request{}); got.Reason != check.ReasonOverBudget {
			t.Fatalf("depth %d: %+v", depth, got)
		}
	}
}

// A message is one line that a person reads: what it quotes from a subject cannot break the line or reorder it.
func TestAMessageEscapesTheControlCharactersOfASubject(t *testing.T) {
	const hostile = "a\nb\u202ec\x1bd\u2028e\x7ff"
	const escaped = `a\u000ab\u202ec\u001bd\u2028e\u007ff`
	data := widgetCheck()
	data.When = `self.facts.status != ""`
	data.Evidence = map[string]string{"status": "self.facts.status", "list": "[self.facts.status]"}
	data.Message = "{self.facts.status}|{evidence.status}|{evidence.list}"
	got := run(t, data, stringSubject(hostile), eval.Request{})
	// The list is canonical JSON, which escapes the line feed and the escape itself.
	want := escaped + "|" + escaped + `|["a\nb\u202ec\u001bd\u2028e\u007ff"]`
	if got.Message != want {
		t.Fatalf("message = %q, want %q", got.Message, want)
	}
	// Evidence is data: it keeps the value.
	var kept string
	if err := json.Unmarshal(got.Evidence[1].Value, &kept); err != nil || kept != hostile {
		t.Fatalf("evidence = %s, %v", got.Evidence[1].Value, err)
	}
}

func TestADetailEscapesTheControlCharactersOfAFactName(t *testing.T) {
	data := widgetCheck()
	data.When = `self.facts["a\x1bb\u202e"] == ""`
	got := run(t, data, eval.Subject{}, eval.Request{})
	if want := `the fact a\u001bb\u202e is absent`; got.Detail != want {
		t.Fatalf("detail = %q, want %q", got.Detail, want)
	}
}

// The bounds of a list of each and of its keys are the host's.
func TestTheBoundsOfEach(t *testing.T) {
	list := func(n int, size int) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = strings.Repeat(
				"k",
				size-4,
			) + string(
				[]byte{'0' + byte(i/1000), '0' + byte(i/100%10),
					'0' + byte(i/10%10), '0' + byte(i%10)},
			)
		}
		return out
	}
	data := widgetCheck()
	data.Each = &check.Each{In: "self.facts.items", As: "i", Key: "i"}
	data.When = "false"
	program, issues := compileOne(t, data).Program(eval.Env{})
	if len(issues) != 0 {
		t.Fatal(issues)
	}
	evaluator := eval.NewEvaluator(keepAll{})
	for _, row := range []struct {
		items   []string
		results int
		reason  check.Reason
	}{
		{list(eval.MaxEachElements, 8), eval.MaxEachElements, ""},
		{list(eval.MaxEachElements+1, 8), 1, check.ReasonOverBudget},
		{list(1, resourcev2.MaxPartTextBytes), 1, ""},
		{list(1, resourcev2.MaxPartTextBytes+1), 1, check.ReasonInvalid},
	} {
		evaluator.Reset(eval.Subject{Facts: factMap{"items": resourcev2.StringsFact(row.items)}})
		out, _, err := evaluator.Evaluate(context.Background(), program, eval.Request{}, nil)
		if err != nil || len(out) != row.results || out[0].Result.Reason != row.reason {
			t.Errorf(
				"%d items of %d bytes: %d results, %v",
				len(row.items),
				len(row.items[0]),
				len(out),
				err,
			)
		}
	}
}
