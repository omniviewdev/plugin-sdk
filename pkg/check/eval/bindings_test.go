package eval_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/omniviewdev/plugin-sdk/pkg/action"
	"github.com/omniviewdev/plugin-sdk/pkg/check"
	"github.com/omniviewdev/plugin-sdk/pkg/check/eval"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/severity"
)

// bound is a BindingReader of fixed values, by name, that records what it is asked.
type bound struct {
	values map[string]eval.BindingValue
	err    error
	asked  []eval.BindingRequest
	during func()
}

func (b *bound) Binding(_ context.Context, _ *eval.Subject, r eval.BindingRequest) (eval.BindingValue, error) {
	b.asked = append(b.asked, r)
	if b.during != nil {
		b.during()
	}
	return b.values[r.Name], b.err
}

func related() check.Binding {
	return check.Binding{Related: &check.Related{Follow: []check.Hop{{Rel: "owns", Dir: check.DirectionIn}}}}
}

func metric() check.Binding { return check.Binding{Metric: &check.Metric{Signal: "cpu.usage"}} }

// at is the time of the values of the bindings.
func at() time.Time { return time.Date(2026, time.December, 14, 10, 0, 0, 0, time.UTC) }

func boundCheck(name string, binding check.Binding, when string) check.Check {
	data := widgetCheck()
	data.Bind = map[string]check.Binding{name: binding}
	data.When = when
	return data
}

// judge evaluates a check on a subject whose bindings are read from reader.
func judge(t *testing.T, data check.Check, reader eval.BindingReader) check.Result {
	t.Helper()
	program, issues := compileOne(t, data).Program(eval.Env{})
	if len(issues) != 0 {
		t.Fatal(issues)
	}
	evaluator := eval.NewEvaluator(keepAll{})
	evaluator.Reset(eval.Subject{Bindings: reader})
	out, _, err := evaluator.Evaluate(context.Background(), program, eval.Request{}, nil)
	if err != nil || len(out) != 1 {
		t.Fatalf("evaluate = %v, %v", out, err)
	}
	return out[0].Result
}

func node(name string) check.RelatedNode {
	return check.RelatedNode{
		Type: "apps::v1::Deployment", Name: name, Relation: "owns", Direction: check.DirectionIn,
		Facts: map[string]resourcev2.FactValue{"tags": resourcev2.StringsFact([]string{"a"})},
	}
}

func TestAnUnreadableBindingIsNeverAClear(t *testing.T) {
	data := boundCheck("cpu", metric(), `cpu.value > 1.0`)
	for name, row := range map[string]struct {
		reader eval.BindingReader
		reason check.Reason
	}{
		"a reason": {
			&bound{values: map[string]eval.BindingValue{"cpu": {Reason: check.ReasonUnavailable}}},
			check.ReasonUnavailable,
		},
		"forbidden": {
			&bound{values: map[string]eval.BindingValue{"cpu": {Reason: check.ReasonForbidden}}},
			check.ReasonForbidden,
		},
		"a reason of no name": {
			&bound{values: map[string]eval.BindingValue{"cpu": {Reason: "healthy"}}}, check.ReasonInvalid,
		},
		"an error":      {&bound{err: errors.New("s3cr3t")}, check.ReasonUnavailable},
		"nothing given": {&bound{}, check.ReasonMissing},
		"no reader":     {nil, check.ReasonUnavailable},
	} {
		got := judge(t, data, row.reader)
		if got.Outcome != check.OutcomeUnknown || got.Reason != row.reason ||
			got.Detail != "the binding cpu cannot be read" {
			t.Errorf("%s: %+v, want %s", name, got, row.reason)
		}
	}
}

func TestEveryKindOfBindingHasItsShape(t *testing.T) {
	history := func(kind check.HistoryKind) check.Binding {
		return check.Binding{History: &check.History{Of: "self", Field: "spec.replicas", Window: "24h", Kind: kind}}
	}
	for name, row := range map[string]struct {
		binding check.Binding
		value   eval.BindingValue
		uses    string
	}{
		"related": {related(), eval.BindingValue{Related: []check.RelatedNode{node("web")}},
			`x.all(n, n.type != "" && n.name != "" && n.relation != "" && n.direction == "in" && "tags" in n.facts)`},
		"changes": {history(check.HistoryChanges), eval.BindingValue{Changes: []check.HistoryChange{
			{At: at(), Before: json.RawMessage(`3`), After: json.RawMessage(`{"a":[1.5,null]}`)},
		}}, `x.all(c, c.at > timestamp(0) && c.before == 3 && c.after != null)`},
		"count": {history(check.HistoryCount), eval.BindingValue{Count: 4}, `x > 3`},
		"versions": {history(check.HistoryVersions), eval.BindingValue{Versions: []check.HistoryVersion{
			{At: at(), Value: nil},
		}}, `x.all(v, v.at > timestamp(0) && v.value == null)`},
		"metric": {metric(), eval.BindingValue{Metric: &check.MetricValue{Value: 2.5, At: at(), Unit: "cores"}},
			`x.value > 2.0 && x.unit == "cores" && x.at > timestamp(0)`},
		"events": {check.Binding{Events: &check.Events{Window: "15m"}}, eval.BindingValue{Events: []check.EventValue{
			{At: at(), Reason: "BackOff", Severity: severity.Warning, Message: "restarting", Count: 3},
		}}, `x.exists(e, e.reason == "BackOff" && e.severity == "warning" && e.count == 3 && e.message != "")`},
		"findings": {
			check.Binding{Findings: &check.FindingsBinding{Of: "self", Classes: []string{"nodes.*"}}},
			eval.BindingValue{Findings: []check.FindingValue{{
				Fingerprint: "f", Check: "demo/other", Class: "nodes.condition", Severity: severity.Error, Part: "",
			}}},
			`x.exists(f, f.fingerprint == "f" && f.check != "" && f.class != "" && f.severity == "error" && f.part == "")`,
		},
		"detector": {
			check.Binding{Detector: &check.Detector{Name: "drift"}},
			eval.BindingValue{Detector: &resourcev2.Value{Kind: "map", Map: map[string]resourcev2.Value{
				"drifted": {Kind: "bool", Bool: true}, "fields": {Kind: "int64", Int: "2"},
			}}},
			`x.drifted && x.fields == 2`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			data := boundCheck("x", row.binding, row.uses)
			data.Evidence = map[string]string{"x": "x"}
			got := judge(t, data, &bound{values: map[string]eval.BindingValue{"x": row.value}})
			if got.Outcome != check.OutcomeFire {
				t.Fatalf("%+v", got)
			}
			want, err := os.ReadFile("testdata/bindings/" + name + ".json")
			if err != nil || string(want) != string(got.Evidence[0].Value)+"\n" {
				t.Fatalf("shape = %s (%s), %v", got.Evidence[0].Value, got.Evidence[0].Reason, err)
			}
		})
	}
}

func TestAMisspeltMemberOfABindingIsACompileIssue(t *testing.T) {
	for _, row := range []struct {
		binding              check.Binding
		right, wrong, reason string
	}{
		{metric(), `x.value > 1.0`, `x.valu > 1.0`, "undefined field"},
		{related(), `x.exists(o, o.name == "a")`, `x.exists(o, o.nmae == "a")`, "undefined field"},
		{related(), `x.size() == 1`, `x == 1`, "found no matching overload"},
	} {
		good, bad := boundCheck("x", row.binding, row.right), boundCheck("x", row.binding, row.wrong)
		bad.ID = owner + "/widget.bad"
		lib, issues := eval.Compile(owner, pack(good, bad))
		if _, ok := lib.Check(good.ID); !ok || len(issues) != 1 || issues[0].Check != bad.ID ||
			!strings.HasPrefix(issues[0].Message, row.reason) {
			t.Errorf("%s: %v", row.wrong, issues)
		}
	}
}

func TestAHistoryOfABindingThatIsNotRelatedIsAnIssue(t *testing.T) {
	data := boundCheck("cpu", metric(), `true`)
	data.Bind["changes"] = check.Binding{History: &check.History{
		Of: "cpu", Field: "a", Window: "1h", Kind: check.HistoryCount,
	}}
	_, issues := eval.Compile(owner, pack(data))
	if len(issues) != 1 || issues[0].Field != "bind.*.history.of" {
		t.Fatalf("%v", issues)
	}
}

func TestAListBeyondItsCapIsOverBudget(t *testing.T) {
	small := related()
	small.Related.Max = 2
	history := check.Binding{History: &check.History{
		Of: "self", Field: "a", Window: "1h", Kind: check.HistoryChanges,
	}}
	events := check.Binding{Events: &check.Events{Window: "1h"}}
	findings := check.Binding{Findings: &check.FindingsBinding{Of: "self", Classes: []string{"nodes.*"}}}
	wide := node("a")
	wide.Facts = map[string]resourcev2.FactValue{
		"f": resourcev2.StringsFact(make([]string, resourcev2.MaxValueNodes)),
	}
	for name, row := range map[string]struct {
		binding check.Binding
		value   eval.BindingValue
	}{
		"251 nodes":          {related(), eval.BindingValue{Related: make([]check.RelatedNode, 251)}},
		"more than max":      {small, eval.BindingValue{Related: make([]check.RelatedNode, 3)}},
		"a node of many":     {related(), eval.BindingValue{Related: []check.RelatedNode{wide}}},
		"1001 changes":       {history, eval.BindingValue{Changes: make([]check.HistoryChange, 1001)}},
		"257 events":         {events, eval.BindingValue{Events: make([]check.EventValue, 257)}},
		"findings of no end": {findings, eval.BindingValue{Findings: make([]check.FindingValue, resourcev2.MaxValueNodes)}},
		"a change of no end": {history, eval.BindingValue{Changes: []check.HistoryChange{
			{At: at(), After: make(json.RawMessage, resourcev2.MaxDocumentBytes+1)},
		}}},
		"a string of no end": {events, eval.BindingValue{Events: []check.EventValue{
			{At: at(), Message: string(make([]byte, resourcev2.MaxDocumentBytes+1))},
		}}},
		"a value of the port": {metric(), eval.BindingValue{Reason: check.ReasonOverBudget}},
	} {
		got := judge(t, boundCheck("x", row.binding, `true`),
			&bound{values: map[string]eval.BindingValue{"x": row.value}})
		if got.Reason != check.ReasonOverBudget {
			t.Errorf("%s: %+v", name, got)
		}
	}
}

func TestAMalformedValueOfABindingIsInvalid(t *testing.T) {
	history := check.Binding{History: &check.History{Of: "self", Field: "a", Window: "1h", Kind: check.HistoryVersions}}
	detector := check.Binding{Detector: &check.Detector{Name: "d"}}
	for name, row := range map[string]struct {
		binding check.Binding
		value   eval.BindingValue
	}{
		"not JSON":        {history, eval.BindingValue{Versions: []check.HistoryVersion{{At: at(), Value: []byte(`{`)}}}},
		"not UTF-8":       {metric(), eval.BindingValue{Metric: &check.MetricValue{Value: 1, At: at(), Unit: "\xff"}}},
		"a detector list": {detector, eval.BindingValue{Detector: &resourcev2.Value{Kind: "list"}}},
		"a list in a map": {detector, eval.BindingValue{Detector: &resourcev2.Value{
			Kind: "map", Map: map[string]resourcev2.Value{"a": {Kind: "list"}},
		}}},
	} {
		got := judge(t, boundCheck("x", row.binding, `true`),
			&bound{values: map[string]eval.BindingValue{"x": row.value}})
		if got.Reason != check.ReasonInvalid {
			t.Errorf("%s: %+v", name, got)
		}
	}
}

func TestABindingIsReadOncePerEvaluation(t *testing.T) {
	data := boundCheck("owners", related(), `owners.size() > 0 && p != ""`)
	data.Each = &check.Each{In: `owners.map(o, o.name)`, As: "p", Key: "p"}
	data.Evidence = map[string]string{"n": "owners.size()"}
	reader := &bound{values: map[string]eval.BindingValue{"owners": {
		Related: []check.RelatedNode{node("a"), node("b")},
	}}}
	program, _ := compileOne(t, data).Program(eval.Env{})
	evaluator := eval.NewEvaluator(keepAll{})
	evaluator.Reset(eval.Subject{Bindings: reader})
	out, _, err := evaluator.Evaluate(context.Background(), program, eval.Request{Now: at()}, nil)
	if err != nil || len(out) != 2 || len(reader.asked) != 1 {
		t.Fatalf("%d results, %d reads, %v", len(out), len(reader.asked), err)
	}
	got := reader.asked[0]
	if got.Check != data.ID || got.Name != "owners" || got.Now != at() || got.Binding.Related == nil {
		t.Fatalf("asked %+v", got)
	}
}

func TestAWindowOfAParamIsReadForItsValue(t *testing.T) {
	events := check.Binding{Events: &check.Events{Window: "params.window"}}
	data := boundCheck("x", events, `x.size() == 0`)
	data.Params = map[string]check.Param{"window": {
		Schema: action.SchemaProperty{Type: action.SchemaString}, Default: json.RawMessage(`"15m"`),
	}}
	compiled := compileOne(t, data)
	program, _ := compiled.Program(eval.Env{})
	for override, want := range map[string]struct {
		window time.Duration
		reason check.Reason
	}{
		`"30m"`: {30 * time.Minute, ""}, `"2h"`: {0, check.ReasonOverBudget}, `"soon"`: {0, check.ReasonInvalid},
		`"-1m"`: {0, check.ReasonInvalid},
	} {
		params, err := compiled.BindParams(map[string]json.RawMessage{"window": json.RawMessage(override)})
		if err != nil {
			t.Fatal(err)
		}
		reader := &bound{}
		evaluator := eval.NewEvaluator(keepAll{})
		evaluator.Reset(eval.Subject{Bindings: reader})
		out, _, err := evaluator.Evaluate(context.Background(), program, eval.Request{Params: params}, nil)
		if err != nil || out[0].Result.Reason != want.reason {
			t.Errorf("%s: %+v, %v", override, out, err)
		}
		if want.reason == "" && (len(reader.asked) != 1 || reader.asked[0].Window != want.window) {
			t.Errorf("%s: asked %+v", override, reader.asked)
		}
	}
}

func TestASensitiveSubjectHasNoHistoryOfItsOwn(t *testing.T) {
	data := boundCheck("x", check.Binding{History: &check.History{
		Of: "self", Field: "data.password", Window: "1h", Kind: check.HistoryCount,
	}}, `x > 0`)
	program, _ := compileOne(t, data).Program(eval.Env{})
	reader := &bound{values: map[string]eval.BindingValue{"x": {Count: 1}}}
	evaluator := eval.NewEvaluator(keepAll{})
	evaluator.Reset(eval.Subject{Sensitive: true, Bindings: reader})
	out, _, err := evaluator.Evaluate(context.Background(), program, eval.Request{}, nil)
	if err != nil || out[0].Result.Reason != check.ReasonForbidden || len(reader.asked) != 0 {
		t.Fatalf("%+v, %d reads, %v", out, len(reader.asked), err)
	}
}

func fix(params map[string]string) []check.Fix {
	return []check.Fix{{
		ID: "scale", Title: "Scale", Action: &check.ActionRef{Plugin: owner, ID: "scale"}, Target: "owners",
		Params: params,
	}}
}

func TestTheExpressionsOfAFixAreCompiled(t *testing.T) {
	data := boundCheck("owners", related(), `owners.size() > 0`)
	data.Evidence = map[string]string{"count": "owners.size()"}
	data.Fixes = fix(map[string]string{"a": `owners[0].name`, "b": `evidence.count + 1`, "c": `self.facts.status`})
	compiled := compileOne(t, data)
	if facts := compiled.Facts(); len(facts) != 1 || facts[0] != (eval.Fact{Name: "status"}) {
		t.Fatalf("facts = %+v", facts)
	}
}

// A pack that compiled before expressions could name a binding still compiles: a binding that no expression
// names constrains no name of the check.
func TestAPackThatNamedNoBindingStillCompiles(t *testing.T) {
	data := widgetCheck()
	data.When = `self.facts.tags.exists(x, x == "a") && self.facts.tags.all(string, true)`
	data.Bind = map[string]check.Binding{
		"x": metric(), "string": related(), "int": metric(), "type": metric(), "duration": metric(),
		"size": metric(), "timestamp": related(), "list": metric(), "map": metric(), "has": metric(),
	}
	values := make(map[string]eval.BindingValue, len(data.Bind))
	for name, declared := range data.Bind {
		if declared.Metric != nil {
			values[name] = eval.BindingValue{Metric: &check.MetricValue{Value: 1, At: at()}}
		}
	}
	lib, issues := eval.Compile(owner, pack(data))
	compiled, ok := lib.Check(data.ID)
	// A binding named as a type is the author's to rename.
	if !ok || slices.ContainsFunc(issues, func(i check.Issue) bool { return !i.AuthorOnly }) {
		t.Fatal(issues)
	}
	program, _ := compiled.Program(eval.Env{})
	evaluator := eval.NewEvaluator(keepAll{})
	evaluator.Reset(eval.Subject{
		Facts:    factMap{"tags": resourcev2.StringsFact([]string{"a"})},
		Bindings: &bound{values: values},
	})
	out, _, err := evaluator.Evaluate(context.Background(), program, eval.Request{}, nil)
	if err != nil || out[0].Result.Outcome != check.OutcomeFire {
		t.Fatalf("%+v, %v", out, err)
	}
}
