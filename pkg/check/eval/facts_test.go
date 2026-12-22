package eval_test

import (
	"context"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/omniviewdev/plugin-sdk/pkg/check"
	"github.com/omniviewdev/plugin-sdk/pkg/check/eval"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

func typed(facts ...resourcev2.FactField) resourcev2.ResourceType {
	return resourcev2.ResourceType{
		Type:               "widget",
		IdentityDimensions: []resourcev2.Dimension{{Name: "namespace"}},
		QueryDimensions:    []resourcev2.Dimension{{Name: "namespace"}, {Name: "region"}},
		Facts:              facts,
	}
}

func declared() resourcev2.ResourceType {
	return typed(
		resourcev2.FactField{Name: "status", Kind: resourcev2.FactKindString},
		resourcev2.FactField{Name: "restarts", Kind: resourcev2.FactKindNumber},
		resourcev2.FactField{Name: "ready", Kind: resourcev2.FactKindBool},
		resourcev2.FactField{Name: "zones", Kind: resourcev2.FactKindStrings},
		resourcev2.FactField{Name: "limits", Kind: resourcev2.FactKindStringMap},
	)
}

// forType compiles a check that compiles with no type for one that declares facts.
func forType(t *testing.T, data check.Check, typ resourcev2.ResourceType) (*eval.Program, []check.Issue) {
	t.Helper()
	return compileOne(t, data).Program(eval.Env{Facts: eval.NewFacts(typ)})
}

func when(expression string) check.Check {
	data := widgetCheck()
	data.When = expression
	return data
}

func TestAFactThatTheTypeDoesNotDeclareIsAnIssue(t *testing.T) {
	for field, change := range map[string]func(*check.Check){
		"when":       func(c *check.Check) { c.When = `self.facts.statusRole == "failed"` },
		"each.in":    func(c *check.Check) { c.Each = &check.Each{In: `self.facts.statusRole`, As: "p"} },
		"evidence.*": func(c *check.Check) { c.Evidence = map[string]string{"a": `self.facts["statusRole"]`} },
		"message":    func(c *check.Check) { c.Message = "it is {self.facts.statusRole}" },
	} {
		data := when("true")
		change(&data)
		program, issues := forType(t, data, declared())
		want := "the check reads the fact statusRole, which the type does not declare"
		if program != nil || len(issues) != 1 || issues[0].Field != field || issues[0].Message != want ||
			issues[0].Check != data.ID || issues[0].AuthorOnly {
			t.Errorf("%s: %+v", field, issues)
		}
	}
	for _, expression := range []string{`has(self.facts.statusRole)`, `"statusRole" in self.facts`} {
		if _, issues := forType(t, when(expression), declared()); len(issues) != 1 {
			t.Errorf("%s: %v", expression, issues)
		}
	}
	// A name that is no name of a fact is the pack's text, and is not written.
	_, issues := forType(t, when(`self.facts["s3cr3t value"] == "x"`), declared())
	if len(issues) != 1 || strings.Contains(issues[0].Message, "s3cr3t") {
		t.Errorf("%v", issues)
	}
}

// Without the declarations of a type, its facts are dynamic.
func TestATypeThatIsNotKnownKeepsDynamicFacts(t *testing.T) {
	data := when(`self.facts.statusRole == "failed" && self.facts.restarts > 1`)
	for _, env := range []eval.Env{{}, {Facts: eval.NewFacts(resourcev2.ResourceType{})}} {
		if _, issues := compileOne(t, data).Program(env); len(issues) != 0 {
			t.Errorf("%v", issues)
		}
	}
}

func TestAFactHasTheTypeOfItsKind(t *testing.T) {
	for _, expression := range []string{
		`self.facts.restarts == "3"`, `self.facts.restarts.startsWith("3")`, `self.facts.status > 1`,
		`self.facts.ready == "true"`, `self.facts.zones == "a"`, `self.facts.limits["a"] == 1`,
		`self.facts.name == 1`, `self.facts.region == true`, `self.facts.labels == "a"`,
	} {
		_, issues := forType(t, when(expression), declared())
		if len(issues) != 1 || !strings.HasPrefix(issues[0].Message, "found no matching overload") {
			t.Errorf("%s: %v", expression, issues)
		}
	}
}

// What compiled for dynamic facts and can be true compiles for typed ones, and gives the same verdict.
func TestTypedFactsJudgeAsDynamicOnesDid(t *testing.T) {
	subject := eval.Subject{Facts: factMap{
		"name": resourcev2.StringFact("w"), "namespace": resourcev2.StringFact("default"),
		"status": resourcev2.StringFact("failed"), "restarts": resourcev2.NumberFact(3),
		"ready": resourcev2.BoolFact(false), "zones": resourcev2.StringsFact([]string{"a"}),
		"limits": resourcev2.StringMapFact(map[string]string{"cpu": "1"}),
		"labels": resourcev2.StringMapFact(map[string]string{"app": "w"}),
	}}
	for _, expression := range []string{
		`self.facts.name == "w" && self.facts.namespace == "default"`,
		`self.facts.restarts == 3`, `3 == self.facts.restarts`, `self.facts.restarts != 4`,
		`self.facts.restarts == 3u`, `4u != self.facts.restarts`,
		`self.facts.restarts > 2`, `self.facts.restarts in [1, 3]`, `self.facts.restarts in [3u]`,
		`self.facts["restarts"] == 3`, `"restarts" in self.facts`, `has(self.facts.status)`,
		`self.facts["status"].startsWith("fail")`, `!self.facts.ready`, `"a" in self.facts.zones`,
		`self.facts.limits["cpu"] == "1"`, `self.facts.labels.app == "w"`,
	} {
		data := when(expression)
		for name, env := range map[string]eval.Env{"dynamic": {}, "typed": {Facts: eval.NewFacts(declared())}} {
			program, issues := compileOne(t, data).Program(env)
			if len(issues) != 0 {
				t.Errorf("%s: %s: %v", name, expression, issues)
				continue
			}
			evaluator := eval.NewEvaluator(keepAll{})
			evaluator.Reset(subject)
			out, _, err := evaluator.Evaluate(context.Background(), program, eval.Request{}, nil)
			if err != nil || out[0].Result.Outcome != check.OutcomeFire {
				t.Errorf("%s: %s: %+v, %v", name, expression, out, err)
			}
		}
	}
}

// A declared fact that a subject lacks is missing, as it was.
func TestADeclaredFactThatIsAbsentIsMissing(t *testing.T) {
	for expression, want := range map[string]check.Outcome{
		`self.facts.status == "failed"`:                           check.OutcomeUnknown,
		`has(self.facts.status) && self.facts.status == "failed"`: check.OutcomeClear,
	} {
		program, issues := forType(t, when(expression), declared())
		if len(issues) != 0 {
			t.Fatal(issues)
		}
		evaluator := eval.NewEvaluator(nil)
		evaluator.Reset(eval.Subject{Facts: factMap{}})
		out, _, err := evaluator.Evaluate(context.Background(), program, eval.Request{}, nil)
		if err != nil || out[0].Result.Outcome != want ||
			(want == check.OutcomeUnknown && out[0].Result.Reason != check.ReasonMissing) {
			t.Errorf("%s: %+v, %v", expression, out, err)
		}
	}
}

func TestAFixThatReadsAnUndeclaredFactIsDisabled(t *testing.T) {
	data := when("true")
	data.Fixes = fix(map[string]string{"a": `self.facts.statusRole`})
	data.Fixes[0].Target = "self"
	program, issues := forType(t, data, declared())
	if len(issues) != 0 || !slices.Equal(program.DisabledFixes(), []string{"scale"}) {
		t.Fatalf("%v, %v", issues, program)
	}
}

// A fix that compares a number fact with a whole number stays offered, whatever the predicate does with it, and
// one that reads it as text does not.
func TestAFixIsHeldToTheTypesOfTheFacts(t *testing.T) {
	data := when(`self.facts.restarts > 2`)
	data.Fixes = fix(map[string]string{"a": `self.facts.restarts == 3`})
	data.Fixes[0].Target = "self"
	data.Fixes = append(data.Fixes, data.Fixes[0])
	data.Fixes[1].ID, data.Fixes[1].Params = "text", map[string]string{"a": `self.facts.restarts == "3"`}
	program, issues := forType(t, data, declared())
	if len(issues) != 0 || !slices.Equal(program.DisabledFixes(), []string{"text"}) {
		t.Fatalf("%v, disabled %v", issues, program.DisabledFixes())
	}
}

func TestProgramsAreCachedByWhatTheTypeDeclares(t *testing.T) {
	compiled := compileOne(t, when(`self.facts.status == "failed"`))
	program := func(typ resourcev2.ResourceType) *eval.Program {
		p, _ := compiled.Program(eval.Env{Facts: eval.NewFacts(typ)})
		return p
	}
	one := declared()
	reordered := declared()
	slices.Reverse(reordered.Facts)
	slices.Reverse(reordered.QueryDimensions)
	reordered.Type = "other"
	if program(one) != program(reordered) {
		t.Error("the same declarations compile twice")
	}
	more := declared()
	more.Facts = append(more.Facts, resourcev2.FactField{Name: "extra", Kind: resourcev2.FactKindBool})
	kind := declared()
	kind.Facts[1].Kind = resourcev2.FactKindString
	if program(one) == program(more) || program(one) == program(kind) {
		t.Error("two declarations share a program")
	}
	// A retired type's programs are forgotten.
	before := program(one)
	compiled.Release(eval.NewFacts(one).ContentKey())
	if program(one) == before {
		t.Error("the program is still held")
	}
	// A check that reads no fact has one program whatever a type declares.
	constant := compileOne(t, when("true"))
	a, _ := constant.Program(eval.Env{Facts: eval.NewFacts(one)})
	b, _ := constant.Program(eval.Env{})
	if a != b {
		t.Error("a check that reads no fact compiles per type")
	}
}

// Declarations past the bounds of the protocol are not read: the facts stay dynamic.
func TestDeclarationsPastTheirBoundsAreNotRead(t *testing.T) {
	many := declared()
	many.Facts = make([]resourcev2.FactField, resourcev2.MaxFactFields+1)
	wide := declared()
	wide.QueryDimensions = make([]resourcev2.Dimension, 65)
	long := declared()
	long.Facts[0].Name = strings.Repeat("a", resourcev2.MaxFactTextBytes+1)
	for name, typ := range map[string]resourcev2.ResourceType{"facts": many, "dimensions": wide, "a name": long} {
		if eval.NewFacts(typ) != nil {
			t.Error(name)
		}
	}
}

func TestUsesAreWhatThePacksAsk(t *testing.T) {
	first := boundCheck("owners", related(), `self.facts.status == "failed" && now > timestamp("2000-01-01T00:00:00Z")`)
	first.Bind["cpu"] = metric()
	first.Needs, first.Clock = []check.Need{check.NeedBody}, "1m"
	first.Evidence = map[string]string{"n": `self.facts.restarts`, "b": `self.body`}
	first.Each = &check.Each{In: `["a"]`, As: "p", Key: "p"}
	first.Class, first.SameAs = "a.cause", []string{"other.thing"}
	first.Explains = []check.Explain{{Class: "a.b", Via: "owners", Reason: "it owns them"}}
	first.Fixes = fix(map[string]string{"a": `self.facts.zones`})
	first.Fixes[0].Rollback = &check.Rollback{
		Action: &check.ActionRef{Plugin: "omniview", ID: "omniview/resource.delete.v1"}, Params: nil,
	}
	second := when(`self.facts.status == "failed"`)
	second.ID, second.Class = owner+"/widget.effect", "a.b"
	second.Fixes = fix(nil)
	second.Fixes[0].Target = "self"
	lib, issues := eval.Compile(owner, pack(first, second))
	if len(issues) != 0 {
		t.Fatal(issues)
	}
	got, err := json.MarshalIndent(eval.Uses(lib), "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile("testdata/uses.json")
	if err != nil || string(got)+"\n" != string(want) {
		t.Fatalf("%v\n%s", err, got)
	}
	empty, _ := eval.Compile(owner)
	if uses := eval.Uses(empty); len(uses) != 0 {
		t.Errorf("%v", uses)
	}
}
