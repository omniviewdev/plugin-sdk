package eval_test

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/omniviewdev/plugin-sdk/pkg/check"
	"github.com/omniviewdev/plugin-sdk/pkg/check/eval"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

// cause is a check that explains widget.effect along its binding owners.
func cause(when string) check.Check {
	data := boundCheck("owners", related(), when)
	data.ID, data.Class = owner+"/widget.cause", "widget.cause"
	data.Explains = []check.Explain{{Class: "widget.effect", Via: "owners", Reason: "it owns them"}}
	return data
}

// explaining compiles a cause beside a check of the class that it explains.
func explaining(t testing.TB, data check.Check) *eval.Library {
	t.Helper()
	effect := when("true")
	effect.ID, effect.Class = owner+"/widget.effect", "widget.effect"
	lib, issues := eval.Compile(owner, pack(data, effect))
	if len(issues) != 0 {
		t.Fatal(issues)
	}
	return lib
}

// judged evaluates a cause on a subject.
func judged(t testing.TB, data check.Check, subject eval.Subject) check.Result {
	t.Helper()
	compiled, _ := explaining(t, data).Check(data.ID)
	program, issues := compiled.Program(eval.Env{})
	if len(issues) != 0 {
		t.Fatal(issues)
	}
	evaluator := eval.NewEvaluator(keepAll{})
	evaluator.Reset(subject)
	out, _, err := evaluator.Evaluate(context.Background(), program, eval.Request{}, nil)
	if err != nil || len(out) != 1 {
		t.Fatalf("evaluate = %v, %v", out, err)
	}
	return out[0].Result
}

// A relationship that only says what a finding causes is no part of the verdict: a graph that cannot answer
// does not make the cause unknown.
func TestTheBindingOfExplainsIsNotReadForAVerdict(t *testing.T) {
	for name, reader := range map[string]*bound{
		"unavailable": {values: map[string]eval.BindingValue{"owners": {Reason: check.ReasonUnavailable}}},
		"error":       {err: errors.New("the graph is gone")},
	} {
		t.Run(name, func(t *testing.T) {
			got := judged(t, cause("true"), eval.Subject{Bindings: reader})
			if got.Outcome != check.OutcomeFire || len(reader.asked) != 0 {
				t.Fatalf("%+v, %d reads", got, len(reader.asked))
			}
			// The same binding named by the predicate decides the verdict.
			got = judged(t, cause("size(owners) == 0"), eval.Subject{Bindings: reader})
			if got.Outcome != check.OutcomeUnknown || got.Reason != check.ReasonUnavailable {
				t.Fatalf("named: %+v", got)
			}
		})
	}
}

// A binding that a fix reads or runs on is read with the verdict: without it the fix cannot be bound.
func TestWhatOnlyExplainsNamesIsReadForLinks(t *testing.T) {
	fixed := cause("true")
	fixed.Fixes = fix(map[string]string{"n": "owners.size()"})
	fixed.Fixes[0].Target = ""
	aimed := cause("true")
	aimed.Fixes = fix(nil)
	undone := cause("true")
	undone.Fixes = fix(nil)
	undone.Fixes[0].Target = ""
	undone.Fixes[0].Rollback = &check.Rollback{Action: &check.ActionRef{Plugin: owner, ID: "scale"}, Target: "owners"}
	for name, data := range map[string]check.Check{
		"explains alone": cause("true"), "and the predicate": cause("size(owners) == 0"), "and a fix": fixed,
		"and the target of a fix": aimed, "and the target of a rollback": undone,
	} {
		compiled, _ := explaining(t, data).Check(data.ID)
		reads := compiled.Reads(eval.Params{})
		if len(reads) != 1 || reads[0].LinkOnly != (name == "explains alone") {
			t.Errorf("%s: %+v", name, reads)
		}
	}
}

// Another binding that is of a related one needs it: without it the check cannot tell.
func TestABindingThatAnotherIsOfIsNotOnlyForLinks(t *testing.T) {
	for name, other := range map[string]check.Binding{
		"history":  {History: &check.History{Of: "owners", Field: "spec.x", Window: "1h", Kind: check.HistoryCount}},
		"findings": {Findings: &check.FindingsBinding{Of: "owners", Classes: []string{"widget.effect"}}},
	} {
		data := cause("other == 0")
		if name == "findings" {
			data = cause("size(other) == 0")
		}
		data.Bind["other"] = other
		reader := &bound{values: map[string]eval.BindingValue{"owners": {Reason: check.ReasonUnavailable}}}
		got := judged(t, data, eval.Subject{Bindings: reader})
		if got.Outcome != check.OutcomeUnknown || got.Reason != check.ReasonUnavailable {
			t.Errorf("%s: %+v", name, got)
		}
	}
}

// A placeholder of a reason reads what one of a message may read: never self or its facts whole.
func TestAReasonReadsNoMoreThanAMessage(t *testing.T) {
	for _, reason := range []string{"{self}", "{self.facts}", "{self.body}"} {
		data := cause("true")
		data.Explains[0].Reason = "it is " + reason
		effect := when("true")
		effect.ID, effect.Class = owner+"/widget.effect", "widget.effect"
		lib, issues := eval.Compile(owner, pack(data, effect))
		compiled, ok := lib.Check(data.ID)
		if !ok || len(issues) == 0 || !issues[0].AuthorOnly {
			t.Fatalf("%s: %v, %+v", reason, ok, issues)
		}
		program, _ := compiled.Program(eval.Env{})
		evaluator := eval.NewEvaluator(keepAll{})
		evaluator.Reset(eval.Subject{Facts: factMap{"secret": resourcev2.StringFact("s3cr3t")}})
		out, _, err := evaluator.Evaluate(context.Background(), program, eval.Request{}, nil)
		if err != nil || !slices.Equal(out[0].Result.Reasons, []string{"it is ?"}) {
			t.Errorf("%s: %+q, %v", reason, out[0].Result.Reasons, err)
		}
	}
}

// The facts that only a reason reads are facts of the check, none required, and one that the type does not
// declare is said.
func TestTheFactsOfAReasonAreFactsOfTheCheck(t *testing.T) {
	data := cause("true")
	// Two paths that read one fact are advised of once.
	data.Explains[0].Reason = "{self.facts.zone.a} and {self.facts.zone.b}"
	compiled, _ := explaining(t, data).Check(data.ID)
	if facts := compiled.Facts(); !slices.Equal(facts, []eval.Fact{{Name: "zone", Required: false}}) {
		t.Fatalf("%+v", facts)
	}
	fields := []resourcev2.FactField{{Name: "name", Kind: resourcev2.FactKindString}}
	typ := resourcev2.ResourceType{Type: "widget", Facts: fields}
	program, issues := compiled.Program(eval.Env{Facts: factsOf(t, typ)})
	if program == nil || len(issues) != 1 || !issues[0].AuthorOnly || issues[0].Field != "explains[0].reason" {
		t.Fatalf("%+v", issues)
	}
}

// A check that fires says why each link of cause holds, with the placeholders filled and cleaned as the
// message is.
func TestAFiringCauseGivesItsReasonsFilled(t *testing.T) {
	data := cause(`self.facts.status == "failed"`)
	data.Message = "it failed"
	data.Evidence = map[string]string{"role": "self.facts.role"}
	data.Explains = []check.Explain{
		{Class: "widget.effect", Via: "owners", Reason: "{self.facts.name} holds it as {evidence.role}"},
		{Class: "widget.effect", Via: "owners", Reason: "it runs here"},
		{Class: "widget.effect", Via: "owners", Reason: "{self.facts.long}"},
	}
	facts := factMap{
		"status": resourcev2.StringFact("failed"), "role": resourcev2.StringFact("host"),
		// Only a reason reads these two.
		"name": resourcev2.StringFact("a\nb\u202ec"), "long": resourcev2.StringFact(strings.Repeat("é", 400)),
	}
	got := judged(t, data, eval.Subject{Facts: facts})
	long := strings.Repeat("é", 254) + "\u2026"
	want := []string{`a\u000ab\u202ec holds it as host`, "it runs here", long}
	if got.Outcome != check.OutcomeFire || !slices.Equal(got.Reasons, want) {
		t.Fatalf("%+q", got.Reasons)
	}
	if silent := judged(t, data, eval.Subject{Facts: facts, Sensitive: true}); silent.Outcome != check.OutcomeFire ||
		silent.Reasons != nil {
		t.Errorf("sensitive: %+q", silent.Reasons)
	}
	clearing := factMap{"status": resourcev2.StringFact("ready"), "role": resourcev2.StringFact("host")}
	if cleared := judged(t, data, eval.Subject{Facts: clearing}); cleared.Reasons != nil {
		t.Errorf("clear: %+q", cleared.Reasons)
	}
	// A reason whose fact is absent says that it is not there, and the finding stands.
	delete(facts, "name")
	if absent := judged(t, data, eval.Subject{Facts: facts}); absent.Outcome != check.OutcomeFire ||
		absent.Reasons[0] != "? holds it as host" {
		t.Errorf("absent: %+v", absent)
	}
}

// What a reason costs is no part of the cost of the verdict, so no sentence makes an element unknown.
func TestTheReasonsOfExplainsCostAVerdictNothing(t *testing.T) {
	data := cause("true")
	data.Each = &check.Each{In: `["a", "b"]`, As: "p", Key: "p"}
	plain := data
	plain.Explains = nil
	data.Explains = []check.Explain{{Class: "widget.effect", Via: "owners", Reason: "{p} of {self.facts.name}"}}
	subject := eval.Subject{Facts: factMap{"name": resourcev2.StringFact("w")}}
	evaluate := func(data check.Check) ([]eval.Evaluation, uint64) {
		compiled, _ := explaining(t, data).Check(data.ID)
		program, issues := compiled.Program(eval.Env{})
		if len(issues) != 0 {
			t.Fatal(issues)
		}
		evaluator := eval.NewEvaluator(keepAll{})
		evaluator.Reset(subject)
		out, spent, err := evaluator.Evaluate(context.Background(), program, eval.Request{}, nil)
		if err != nil || len(out) != 2 {
			t.Fatalf("%v, %v", out, err)
		}
		return out, spent
	}
	with, total := evaluate(data)
	without, verdict := evaluate(plain)
	// The work of the sentences is told, so that whoever bounds the work of an object stops here too.
	if total <= verdict {
		t.Errorf("spent %d with explains and %d without", total, verdict)
	}
	for i := range with {
		if with[i].Result.Cost != without[i].Result.Cost {
			t.Errorf("cost %d, without explains %d", with[i].Result.Cost, without[i].Result.Cost)
		}
	}
	if with[1].Result.Reasons[0] != "b of w" {
		t.Errorf("%+q", with[1].Result.Reasons)
	}
}

// A reason that does not compile refuses nothing and is said to the author.
func TestAReasonThatDoesNotCompileIsAdvice(t *testing.T) {
	data := cause("true")
	data.Explains[0].Reason = "{self.body.name}"
	effect := when("true")
	effect.ID, effect.Class = owner+"/widget.effect", "widget.effect"
	lib, issues := eval.Compile(owner, pack(data, effect))
	compiled, ok := lib.Check(data.ID)
	if !ok || len(issues) != 1 || !issues[0].AuthorOnly || issues[0].Field != "explains[0].reason" {
		t.Fatalf("%v, %+v", ok, issues)
	}
	program, _ := compiled.Program(eval.Env{})
	evaluator := eval.NewEvaluator(keepAll{})
	out, _, err := evaluator.Evaluate(context.Background(), program, eval.Request{}, nil)
	if err != nil || out[0].Result.Outcome != check.OutcomeFire || !slices.Equal(out[0].Result.Reasons, []string{"?"}) {
		t.Fatalf("%+v, %v", out, err)
	}
}

// held is a host that holds its checks itself.
type held map[string]*eval.Check

func (h held) Check(id string) (*eval.Check, bool) {
	c, ok := h[id]
	return c, ok
}

func TestLinksAreDeclaredByWhoeverHoldsTheChecks(t *testing.T) {
	lib := explaining(t, cause("true"))
	checks := held{}
	for _, c := range lib.Checks() {
		checks[c.Data().ID] = c
	}
	links, err := eval.DeclaredLinks(checks, crowd(2))
	if err != nil || len(links) != 3 {
		t.Fatalf("%+v, %v", links, err)
	}
}

// crowd is one cause of effects symptoms, and a second cause of the first of them.
func crowd(effects int) []eval.LinkedFinding {
	reached := make([]string, effects)
	findings := make([]eval.LinkedFinding, 0, effects+2)
	for i := range effects {
		reached[i] = "s" + strconv.Itoa(i)
		findings = append(findings, eval.LinkedFinding{
			Check: owner + "/widget.effect", Subject: reached[i], Fingerprint: "e" + strconv.Itoa(i),
		})
	}
	return append(findings,
		eval.LinkedFinding{
			Check: owner + "/widget.cause", Subject: "a", Fingerprint: "a",
			Related: map[string][]string{"owners": reached},
		},
		eval.LinkedFinding{
			Check: owner + "/widget.cause", Subject: "b", Fingerprint: "b",
			Related: map[string][]string{"owners": {"s0"}},
		})
}

func TestACauseHasAsManySymptomsAsThereAre(t *testing.T) {
	lib := explaining(t, cause("true"))
	for _, effects := range []int{250, 251, 700} {
		links, err := eval.DeclaredLinks(lib, crowd(effects))
		if err != nil {
			t.Fatalf("%d: %v", effects, err)
		}
		from := map[string]int{}
		for _, link := range links {
			from[link.From]++
		}
		if from["a"] != effects || from["b"] != 1 {
			t.Errorf("%d symptoms: %d links of the crowded cause, %d of the other", effects, from["a"], from["b"])
		}
	}
}

// What a cause reached is bounded by the work of one call, whether or not there are findings on it.
func TestAReachBeyondTheWorkIsRefused(t *testing.T) {
	reached := make([]string, 1<<22+1)
	links, err := eval.DeclaredLinks(linkLibrary(t), []eval.LinkedFinding{{
		Check: owner + "/widget.cause", Subject: "c", Fingerprint: "c",
		Related: map[string][]string{"owners": reached},
	}})
	if links != nil || !errors.Is(err, eval.ErrTooManyLinks) {
		t.Fatalf("%d links, %v", len(links), err)
	}
}

func BenchmarkDeclaredLinks(b *testing.B) {
	lib := explaining(b, cause("true"))
	// 20 causes of 100 symptoms each.
	var findings []eval.LinkedFinding
	for c := range 20 {
		reached := make([]string, 100)
		for i := range reached {
			reached[i] = strconv.Itoa(c) + "/" + strconv.Itoa(i)
			findings = append(findings, eval.LinkedFinding{
				Check: owner + "/widget.effect", Subject: reached[i], Fingerprint: "e" + reached[i],
			})
		}
		findings = append(findings, eval.LinkedFinding{
			Check: owner + "/widget.cause", Subject: "c" + strconv.Itoa(c), Fingerprint: "c" + strconv.Itoa(c),
			Related: map[string][]string{"owners": reached},
		})
	}
	b.ReportAllocs()
	for b.Loop() {
		if links, err := eval.DeclaredLinks(lib, findings); err != nil || len(links) != 2000 {
			b.Fatal(len(links), err)
		}
	}
}

func BenchmarkEvaluateWithoutExplains(b *testing.B) {
	data := when("true")
	data.Message = "it is so"
	program, issues := compileOne(b, data).Program(eval.Env{})
	if len(issues) != 0 {
		b.Fatal(issues)
	}
	evaluator := eval.NewEvaluator(keepAll{})
	evaluator.Reset(eval.Subject{})
	out := make([]eval.Evaluation, 0, 1)
	b.ReportAllocs()
	for b.Loop() {
		var err error
		if out, _, err = evaluator.Evaluate(context.Background(), program, eval.Request{}, out[:0]); err != nil {
			b.Fatal(err)
		}
	}
}
