package eval_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/omniviewdev/plugin-sdk/pkg/check"
	"github.com/omniviewdev/plugin-sdk/pkg/check/eval"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

func evaluateOn(t *testing.T, data check.Check, subject eval.Subject, others ...check.Check) []eval.Evaluation {
	t.Helper()
	lib, refused := eval.Compile(owner, pack(append([]check.Check{data}, others...)...))
	compiled, ok := lib.Check(data.ID)
	if !ok {
		t.Fatalf("the check is not in the library: %v", refused)
	}
	program, issues := compiled.Program(eval.Env{})
	if program == nil {
		t.Fatal(issues)
	}
	evaluator := eval.NewEvaluator(nil)
	evaluator.Reset(subject)
	out, _, err := evaluator.Evaluate(context.Background(), program, eval.Request{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// The key of an element is the name of its part, which no Redactor sees: on a sensitive subject it is read
// from no data of the subject.
func TestAKeyOfSubjectDataGivesASensitiveSubjectNoParts(t *testing.T) {
	alerts := check.Binding{Events: &check.Events{Window: "15m"}}
	subject := eval.Subject{
		Facts: factMap{"names": resourcev2.StringsFact([]string{"s3cr3t"})},
		Body: func(context.Context) (resourcev2.Value, error) {
			return resourcev2.Value{Kind: "map", Map: map[string]resourcev2.Value{
				"name": {Kind: "string", String: "s3cr3t"},
			}}, nil
		},
		Bindings: &bound{values: map[string]eval.BindingValue{"alerts": {
			Events: []check.EventValue{{At: at(), Message: "s3cr3t"}},
		}}},
	}
	for name, each := range map[string]check.Each{
		"a binding, through the variable": {In: "alerts", As: "e", Key: "e.message"},
		"a fact, through the variable":    {In: "self.facts.names", As: "p", Key: "p"},
		"a fact, directly":                {In: `["x"]`, As: "p", Key: "self.facts.names[0]"},
		"the body":                        {In: `["x"]`, As: "p", Key: "self.body.name"},
		"a binding, directly":             {In: `["x"]`, As: "p", Key: "alerts[0].message"},
		"a variable of a macro":           {In: `[1].map(i, self.facts.names[0])`, As: "p", Key: "p"},
	} {
		data := boundCheck("alerts", alerts, "true")
		if name == "the body" {
			data.Needs = []check.Need{check.NeedBody}
		}
		data.Each = &each
		open := subject
		if out := evaluateOn(t, data, open); len(out) != 1 || out[0].Part == nil || out[0].Part.Name != "s3cr3t" {
			t.Errorf("%s: not sensitive: %+v", name, out)
		}
		closed := subject
		closed.Sensitive, closed.Body = true, nil
		out := evaluateOn(t, data, closed)
		if len(out) != 1 || out[0].Part != nil || out[0].Result.Reason != check.ReasonForbidden ||
			out[0].Result.Detail != "the key of each reads data of a sensitive subject" {
			t.Errorf("%s: sensitive: %+v", name, out)
		}
	}
	constant := widgetCheck()
	constant.When = "true"
	constant.Each = &check.Each{In: `["x"]`, As: "self_", Key: "self_"}
	if out := evaluateOn(t, constant, eval.Subject{Sensitive: true}); len(out) != 1 || out[0].Part == nil {
		t.Errorf("a key of the pack's own text: %+v", out)
	}
	// A binding that is named as a type is no variable: the name is the type's.
	typed := boundCheck("int", metric(), "true")
	typed.Each = &check.Each{In: `["x"]`, As: "p", Key: `type(1) == int ? "a" : "b"`}
	out := evaluateOn(t, typed, eval.Subject{Sensitive: true, Bindings: &bound{values: map[string]eval.BindingValue{
		"int": {Metric: &check.MetricValue{Value: 1, At: at()}},
	}}})
	if len(out) != 1 || out[0].Part == nil || out[0].Part.Name != "a" {
		t.Errorf("a key that names a type: %+v", out)
	}
}

// A fix is not run with the verdict, so what only a fix names is not needed to judge.
func TestOnlyWhatJudgesOrDescribesNamesABinding(t *testing.T) {
	rollback := fix(map[string]string{"a": "1"})
	rollback[0].Rollback = &check.Rollback{
		Action: &check.ActionRef{Plugin: owner, ID: "scale"}, Params: map[string]string{"a": "owners.size()"},
	}
	for name, row := range map[string]struct {
		change func(*check.Check)
		want   check.Outcome
	}{
		"a fix":      {func(c *check.Check) { c.Fixes = fix(map[string]string{"a": "owners.size()"}) }, check.OutcomeFire},
		"a rollback": {func(c *check.Check) { c.Fixes = rollback }, check.OutcomeFire},
		"a disabled fix": {func(c *check.Check) {
			c.Fixes = fix(map[string]string{"a": "owners.size()", "b": "nope"})
		}, check.OutcomeFire},
		"evidence": {func(c *check.Check) {
			c.Evidence = map[string]string{"n": "owners.size()"}
		}, check.OutcomeUnknown},
		"explains": {func(c *check.Check) {
			c.Class, c.Explains = "a.cause", []check.Explain{{Class: "a.b", Via: "owners", Reason: "it owns them"}}
		}, check.OutcomeFire},
	} {
		data := boundCheck("owners", related(), "true")
		row.change(&data)
		// The class that the link of explains names.
		effect := widgetCheck()
		effect.ID, effect.Class = owner+"/widget.effect", "a.b"
		if got := evaluateOn(t, data, stringSubject("a"), effect)[0].Result; got.Outcome != row.want {
			t.Errorf("%s: %+v", name, got)
		}
	}
}

// A host loads a check whatever its fixes say, so an expression of a fix that does not compile disables the fix
// and is an author's to mend.
func TestABrokenFixDoesNotRefuseItsCheck(t *testing.T) {
	long := `"` + strings.Repeat("a", 16383) + `"`
	for _, expression := range []string{
		"nope", "owners[0].nmae", "evidence.cnt", `evidence.count + "a"`, "self.body", "now", "[self].size()",
		"1 +", long,
	} {
		data := boundCheck("owners", related(), `owners.size() == 0`)
		data.Evidence = map[string]string{"count": "owners.size()"}
		data.Fixes = fix(map[string]string{"a": expression})
		data.Fixes = append(data.Fixes, data.Fixes[0])
		data.Fixes[1].ID, data.Fixes[1].Params = "good", map[string]string{"a": "owners.size()"}
		data.Fixes = append(data.Fixes, data.Fixes[1])
		data.Fixes[2].ID = "undo"
		data.Fixes[2].Rollback = &check.Rollback{
			Action: &check.ActionRef{Plugin: owner, ID: "scale"}, Params: map[string]string{"a": expression},
		}
		lib, issues := eval.Compile(owner, pack(data))
		compiled, ok := lib.Check(data.ID)
		if !ok || len(issues) != 2 || !issues[0].AuthorOnly || !issues[1].AuthorOnly ||
			issues[0].Field != "fixes[0].params.*" || issues[1].Field != "fixes[2].rollback.params.*" {
			t.Errorf("%.20s: %v, %+v", expression, ok, issues)
			continue
		}
		program, problems := compiled.Program(eval.Env{})
		disabled := []string{"scale", "undo"}
		if len(problems) != 2 || !problems[0].AuthorOnly || !slices.Equal(program.DisabledFixes(), disabled) {
			t.Errorf("%.20s: %v, disabled %v", expression, problems, program.DisabledFixes())
		}
	}
}

// A binding that is named as a CEL type leaves the name to the type, which is what an expression meant by it
// when bindings were not declared.
func TestABindingNamedAsATypeDoesNotRefuseItsCheck(t *testing.T) {
	for _, name := range []string{"string", "int", "list", "map", "bool", "type"} {
		data := boundCheck(name, metric(), `type(self.facts.status) == string || type(1) == int`)
		if name == "type" {
			data.When = `type(self.facts.status) == string`
		}
		lib, issues := eval.Compile(owner, pack(data))
		if len(lib.Checks()) != 1 || slices.ContainsFunc(issues, func(i check.Issue) bool { return !i.AuthorOnly }) {
			t.Errorf("%s: %+v", name, issues)
		}
	}
}

func TestWithNoReaderOnlyANamedBindingIsUnavailable(t *testing.T) {
	for when, want := range map[string]check.Outcome{
		`self.facts.status == "a"`:                                 check.OutcomeFire,
		`self.facts.status == "a" && ["a"].exists(cpu, cpu != "")`: check.OutcomeFire,
		`self.facts.status == "a" && cpu.value > 1.0`:              check.OutcomeUnknown,
		`self.facts.status == "a" && [1].all(i, .cpu.value > 1.0)`: check.OutcomeUnknown,
	} {
		data := boundCheck("cpu", metric(), when)
		got := evaluateOn(t, data, stringSubject("a"))[0].Result
		if got.Outcome != want || (want == check.OutcomeUnknown && got.Reason != check.ReasonUnavailable) {
			t.Errorf("%s: %+v", when, got)
		}
	}
}

func TestAResponseOfAnotherKindIsInvalid(t *testing.T) {
	history := func(kind check.HistoryKind) check.Binding {
		return check.Binding{History: &check.History{Of: "self", Field: "a", Window: "1h", Kind: kind}}
	}
	events := check.Binding{Events: &check.Events{Window: "15m"}}
	point := &check.MetricValue{Value: 1, At: at()}
	findings := check.Binding{Findings: &check.FindingsBinding{Of: "self", Classes: []string{"a.*"}}}
	for name, row := range map[string]struct {
		binding check.Binding
		value   eval.BindingValue
		reason  check.Reason
	}{
		"a metric for events": {events, eval.BindingValue{Metric: point}, check.ReasonInvalid},
		"events for a metric": {
			metric(), eval.BindingValue{Metric: point, Events: make([]check.EventValue, 1)}, check.ReasonInvalid,
		},
		"a count for changes": {history(check.HistoryChanges), eval.BindingValue{Count: 1}, check.ReasonInvalid},
		"changes for a count": {
			history(check.HistoryCount),
			eval.BindingValue{Changes: make([]check.HistoryChange, 1)}, check.ReasonInvalid,
		},
		"nodes for findings": {findings, eval.BindingValue{Related: make([]check.RelatedNode, 1)}, check.ReasonInvalid},
		"a detector for nodes": {
			related(), eval.BindingValue{Detector: &resourcev2.Value{Kind: "bool"}}, check.ReasonInvalid,
		},
		"no nodes for events":    {events, eval.BindingValue{Related: []check.RelatedNode{}}, check.ReasonInvalid},
		"no changes for events":  {events, eval.BindingValue{Changes: []check.HistoryChange{}}, check.ReasonInvalid},
		"no versions for events": {events, eval.BindingValue{Versions: []check.HistoryVersion{}}, check.ReasonInvalid},
		"no findings for events": {events, eval.BindingValue{Findings: []check.FindingValue{}}, check.ReasonInvalid},
		"no events for nodes":    {related(), eval.BindingValue{Events: []check.EventValue{}}, check.ReasonInvalid},
		"no events":              {events, eval.BindingValue{}, ""},
		"an empty list":          {events, eval.BindingValue{Events: []check.EventValue{}}, ""},
		"no changes of a count":  {history(check.HistoryCount), eval.BindingValue{}, ""},
	} {
		data := boundCheck("x", row.binding, `x != 1`)
		if row.binding.History != nil && row.binding.History.Kind == check.HistoryCount {
			data.When = `x == 0`
		}
		if row.binding.Metric != nil {
			data.When = `x.value > 0.0`
		}
		if row.binding.Events != nil || row.binding.Related != nil || row.binding.Findings != nil ||
			(row.binding.History != nil && row.binding.History.Kind == check.HistoryChanges) {
			data.When = `x.size() == 0`
		}
		got := judge(t, data, &bound{values: map[string]eval.BindingValue{"x": row.value}})
		if got.Reason != row.reason || (row.reason == "" && got.Outcome != check.OutcomeFire) {
			t.Errorf("%s: %+v", name, got)
		}
	}
}

// Evidence is data: it keeps the characters of what a binding gave, and whoever shows it escapes them.
func TestEvidenceKeepsTheValueOfABinding(t *testing.T) {
	data := boundCheck("alerts", check.Binding{Events: &check.Events{Window: "15m"}}, "true")
	data.Evidence = map[string]string{"m": "alerts[0].message"}
	reader := &bound{values: map[string]eval.BindingValue{"alerts": {
		Events: []check.EventValue{{At: at(), Message: "a\u202eb"}},
	}}}
	var kept string
	if err := json.Unmarshal(judge(t, data, reader).Evidence[0].Value, &kept); err != nil || kept != "a\u202eb" {
		t.Fatalf("%q, %v", kept, err)
	}
}
