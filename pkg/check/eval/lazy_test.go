package eval_test

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"

	"github.com/omniviewdev/plugin-sdk/pkg/check"
	"github.com/omniviewdev/plugin-sdk/pkg/check/eval"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/severity"
)

func warnings() check.Binding { return check.Binding{Events: &check.Events{Window: "1h"}} }

func refused() *bound {
	return &bound{values: map[string]eval.BindingValue{"ev": {Reason: check.ReasonForbidden}}}
}

func said(reasons ...string) *bound {
	events := []check.EventValue{}
	for _, reason := range reasons {
		events = append(events, check.EventValue{
			At: at(), Reason: reason, Severity: severity.Warning, Message: "m", Count: 1,
		})
	}
	return &bound{values: map[string]eval.BindingValue{"ev": {Events: events}}}
}

// judgeWidget judges a widget whose phase is phase, and says how many bindings were read.
func judgeWidget(t *testing.T, data check.Check, reader *bound, phase string) ([]eval.Evaluation, int) {
	t.Helper()
	program, issues := compileOne(t, data).Program(eval.Env{})
	if len(issues) != 0 {
		t.Fatal(issues)
	}
	evaluator := eval.NewEvaluator(keepAll{})
	evaluator.Reset(eval.Subject{Bindings: reader, Facts: factMap{"phase": resourcev2.StringFact(phase)}})
	out, _, err := evaluator.Evaluate(context.Background(), program, eval.Request{Now: at()}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return out, len(reader.asked)
}

// A condition that is false whatever the bindings hold is a clear: nothing is read, so nothing that cannot be read
// makes it unknown.
func TestAConditionThatIsFalseWithoutItsBindingsReadsNothing(t *testing.T) {
	for _, when := range []string{
		`self.facts.phase == "Failed" && ev.exists(e, e.reason == "Refused")`,
		`ev.exists(e, e.reason == "Refused") && self.facts.phase == "Failed"`,
		`self.facts.phase == "Failed" && !ev.exists(e, e.reason == "Made")`,
		`self.facts.phase == "Failed" && size(ev.filter(e, e.count > 1)) == 0`,
		`has(self.facts.phase) && self.facts.phase == "Failed" && ev.all(e, has(e.reason))`,
		`self.facts.phase == "Failed" && ev.exists(e, e.at > now - duration("5m"))`,
	} {
		data := boundCheck("ev", warnings(), when)
		data.Clock = "1m"
		out, asked := judgeWidget(t, data, refused(), "Running")
		if asked != 0 || len(out) != 1 || out[0].Result.Outcome != check.OutcomeClear {
			t.Errorf("%s: %d reads, %+v", when, asked, out)
		}
	}
}

// Where the bindings can change the answer they are read, once, and one that cannot be read is never a clear.
func TestAConditionThatNeedsItsBindingsReadsThem(t *testing.T) {
	data := boundCheck("ev", warnings(), `self.facts.phase == "Failed" && ev.exists(e, e.reason == "Refused")`)
	for name, row := range map[string]struct {
		reader  *bound
		outcome check.Outcome
		reason  check.Reason
	}{
		"there":     {said("Refused"), check.OutcomeFire, ""},
		"not there": {said("Made"), check.OutcomeClear, ""},
		"forbidden": {refused(), check.OutcomeUnknown, check.ReasonForbidden},
		"an error":  {&bound{err: errors.New("no")}, check.OutcomeUnknown, check.ReasonUnavailable},
	} {
		out, asked := judgeWidget(t, data, row.reader, "Failed")
		if asked != 1 || len(out) != 1 || out[0].Result.Outcome != row.outcome || out[0].Result.Reason != row.reason {
			t.Errorf("%s: %d reads, %+v", name, asked, out)
		}
	}
}

// A condition that is true without its bindings still reads them: the words and the evidence say what they hold.
func TestAConditionThatIsTrueWithoutItsBindingsReadsThemForItsWords(t *testing.T) {
	data := boundCheck("ev", warnings(), `self.facts.phase == "Failed" || ev.exists(e, e.reason == "Refused")`)
	data.Evidence = map[string]string{"n": "size(ev)"}

	out, asked := judgeWidget(t, data, said("A", "B"), "Failed")
	if asked != 1 || out[0].Result.Outcome != check.OutcomeFire || len(out[0].Result.Evidence) != 1 ||
		string(out[0].Result.Evidence[0].Value) != "2" {
		t.Fatalf("%d reads, %+v", asked, out)
	}
	out, _ = judgeWidget(t, data, refused(), "Failed")
	if out[0].Result.Outcome != check.OutcomeUnknown || out[0].Result.Reason != check.ReasonForbidden {
		t.Fatalf("%+v", out)
	}
}

// An error of the condition stays an error: it is no clear, with the bindings read as before. What is false beside
// it whatever it says still decides, as CEL has it.
func TestAnErrorOfTheConditionStaysOne(t *testing.T) {
	for name, row := range map[string]struct {
		when    string
		outcome check.Outcome
		asked   int
	}{
		"beside a binding that says no":  {`int(self.facts.phase) > 0 || ev.size() > 0`, check.OutcomeUnknown, 1},
		"beside a binding that says yes": {`int(self.facts.phase) > 0 && ev.size() == 0`, check.OutcomeUnknown, 1},
		"inside the binding's test":      {`ev.exists(e, int(e.message) > 0)`, check.OutcomeUnknown, 1},
		"beside what is false": {
			`int(self.facts.phase) > 0 && self.facts.phase == "Failed" && ev.size() > 0`, check.OutcomeClear, 0,
		},
	} {
		reader := said("A")
		if strings.HasPrefix(name, "beside a binding") {
			reader = said()
		}
		out, asked := judgeWidget(t, boundCheck("ev", warnings(), row.when), reader, "Running")
		if asked != row.asked || out[0].Result.Outcome != row.outcome {
			t.Errorf("%s: %d reads, %+v", name, asked, out)
		}
	}
}

// A check with parts reads for the first element that needs it, and not at all where no element does. One binding that
// cannot be read leaves no element judged.
func TestAListReadsItsBindingsForTheElementThatNeedsThem(t *testing.T) {
	data := boundCheck("ev", warnings(), `p == self.facts.phase && ev.size() > 0`)
	data.Each = &check.Each{In: `["a", "b", "c"]`, As: "p", Key: "p"}
	data.Message = "x"

	out, asked := judgeWidget(t, data, refused(), "none")
	if asked != 0 || len(out) != 3 || out[1].Result.Outcome != check.OutcomeClear {
		t.Fatalf("%d reads, %+v", asked, out)
	}
	out, asked = judgeWidget(t, data, said("A"), "b")
	if asked != 1 || len(out) != 3 || out[0].Result.Outcome != check.OutcomeClear ||
		out[1].Result.Outcome != check.OutcomeFire {
		t.Fatalf("%d reads, %+v", asked, out)
	}
	out, _ = judgeWidget(t, data, refused(), "b")
	if len(out) != 1 || out[0].Part != nil || out[0].Result.Reason != check.ReasonForbidden {
		t.Fatalf("%+v", out)
	}

	data.Each = &check.Each{In: `ev.map(e, e.reason)`, As: "p", Key: "p"}
	data.When = `p == "B"`
	out, asked = judgeWidget(t, data, said("A", "B"), "none")
	if asked != 1 || len(out) != 2 || out[1].Result.Outcome != check.OutcomeFire {
		t.Fatalf("a list of the binding: %d reads, %+v", asked, out)
	}
}

// A history and what it is of wait alike.
func TestAHistoryIsReadOnlyWhenTheConditionNeedsIt(t *testing.T) {
	data := boundCheck("seen", check.Binding{History: &check.History{
		Of: "self", Field: "spec.replicas", Window: "24h", Kind: check.HistoryCount,
	}}, `self.facts.phase == "Failed" && seen > 3`)
	reader := &bound{values: map[string]eval.BindingValue{"seen": {Count: 4}}}

	if out, asked := judgeWidget(t, data, reader, "Running"); asked != 0 || out[0].Result.Outcome != check.OutcomeClear {
		t.Fatalf("%d reads, %+v", asked, out)
	}
	if out, asked := judgeWidget(t, data, reader, "Failed"); asked != 1 || out[0].Result.Outcome != check.OutcomeFire {
		t.Fatalf("%d reads, %+v", asked, out)
	}
}

// Nothing a condition can do with a binding answers false while the binding is unknown and true once it is read: such
// a condition would be taken for clear and never read.
func TestNoUseOfABindingAnswersFalseBeforeItIsRead(t *testing.T) {
	for _, when := range []string{
		`has(ev[0].reason)`,
		`ev.size() > 0 && has(ev[0].count)`,
		`ev != []`,
		`ev == [] ? false : true`,
		`"A" in ev.map(e, e.reason)`,
		`ev.filter(e, e.reason == "A").size() == 1`,
		`ev.exists_one(e, e.reason == "A")`,
		`type(ev) == list`,
		`[ev].size() == 1 && [ev][0].size() == 1`,
		`{"k": ev}["k"].size() > 0`,
		`[1].exists(x, size(ev) >= x)`,
		`[1].all(x, size(ev) == x)`,
		`string(size(ev)) == "1"`,
		`!(size(ev) == 0)`,
		`(size(ev) > 0 ? "yes" : "no") == "yes"`,
		`self.facts.phase == "Running" && ev.all(e, e.count > 0)`,
		`dyn(ev)[0].message.startsWith("m")`,
	} {
		out, asked := judgeWidget(t, boundCheck("ev", warnings(), when), said("A"), "Running")
		if asked != 1 || out[0].Result.Outcome != check.OutcomeFire {
			t.Errorf("%s: %d reads, %+v", when, asked, out)
		}
	}
}

// A cause waits alike: the relationship that its predicate counts is read only when the rest leaves it open.
func TestACauseReadsItsStepOnlyWhenThePredicateNeedsIt(t *testing.T) {
	data := cause(`self.facts.status == "failed" && size(owners) == 0`)
	for status, reads := range map[string]int{"ready": 0, "failed": 1} {
		reader := &bound{values: map[string]eval.BindingValue{"owners": {Reason: check.ReasonUnavailable}}}
		got := judged(t, data, eval.Subject{Bindings: reader, Facts: factMap{"status": resourcev2.StringFact(status)}})
		if len(reader.asked) != reads || (got.Outcome == check.OutcomeClear) != (reads == 0) {
			t.Errorf("%s: %d reads, %+v", status, len(reader.asked), got)
		}
	}
}

// A list whose elements each run a heavy test beside the binding costs no more than it did when the binding was
// read first: after a tenth of the budget the bindings are read and the list is judged again.
func TestALongListReadsItsBindingsBeforeItRunsOutOfBudget(t *testing.T) {
	names := make([]string, 60)
	for i := range names {
		names[i] = strconv.Quote("n" + strconv.Itoa(i))
	}
	list := "[" + strings.Join(names, ",") + "]"
	data := boundCheck("ev", warnings(), `ev.exists(e, e.reason == p) && `+
		`[0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11].all(a, [0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11].all(b, p != string(a + b))) && p == "never"`)
	data.Each = &check.Each{In: list, As: "p", Key: "p"}

	out, asked := judgeWidget(t, data, said(), "Running")
	var cost uint64
	for _, one := range out {
		cost += one.Result.Cost
	}
	if asked != 1 || len(out) != 60 || out[59].Result.Outcome != check.OutcomeClear || cost > 20_000 {
		t.Fatalf("%d reads, %d results, cost %d, first %+v", asked, len(out), cost, out[0].Result)
	}
	out, _ = judgeWidget(t, data, refused(), "Running")
	if len(out) != 1 || out[0].Part != nil || out[0].Result.Reason != check.ReasonForbidden {
		t.Fatalf("%+v", out)
	}
}
