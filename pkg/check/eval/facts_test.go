package eval_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/omniviewdev/plugin-sdk/pkg/check"
	"github.com/omniviewdev/plugin-sdk/pkg/check/eval"
	"github.com/omniviewdev/plugin-sdk/pkg/contract"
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

func factsOf(t testing.TB, typ resourcev2.ResourceType) *eval.Facts {
	t.Helper()
	facts, err := eval.NewFacts(typ)
	if err != nil {
		t.Fatal(err)
	}
	return facts
}

// forType compiles a check that compiles with no type for one that declares facts.
func forType(t *testing.T, data check.Check, typ resourcev2.ResourceType) (*eval.Program, []check.Issue) {
	t.Helper()
	return compileOne(t, data).Program(eval.Env{Facts: factsOf(t, typ)})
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
	unknown, _ := eval.NewFacts(resourcev2.ResourceType{})
	for _, env := range []eval.Env{{}, {Facts: unknown}} {
		if _, issues := compileOne(t, data).Program(env); len(issues) != 0 {
			t.Errorf("%v", issues)
		}
	}
}

// advised asks that a check is kept for a type with one piece of advice on its predicate.
func advised(t *testing.T, expression string, typ resourcev2.ResourceType) {
	t.Helper()
	program, issues := forType(t, when(expression), typ)
	if program == nil || len(issues) != 1 || !issues[0].AuthorOnly || issues[0].Field != "when" ||
		!strings.HasPrefix(issues[0].Message, "the check uses the fact ") {
		t.Errorf("%s: %v, %v", expression, program != nil, issues)
	}
}

// A walk of an expression cannot prove every guard of it, so a fact used as another kind is advice to the
// author, and the check judges as it did.
func TestAFactUsedAsAnotherKindKeepsItsVerdict(t *testing.T) {
	for _, expression := range []string{
		`type(self.facts.restarts) == string ? self.facts.restarts.startsWith("3") : self.facts.restarts > 0.0`,
		`self.facts.restarts != "3"`,
	} {
		advised(t, expression, declared())
		program, _ := forType(t, when(expression), declared())
		if program == nil {
			continue
		}
		evaluator := eval.NewEvaluator(nil)
		evaluator.Reset(eval.Subject{Facts: factMap{"restarts": resourcev2.NumberFact(3)}})
		out, _, err := evaluator.Evaluate(context.Background(), program, eval.Request{}, nil)
		if err != nil || out[0].Result.Outcome != check.OutcomeFire {
			t.Errorf("%s: %+v, %v", expression, out, err)
		}
	}
}

func TestAFactHasTheTypeOfItsKind(t *testing.T) {
	for _, expression := range []string{
		`self.facts.restarts == "3"`, `self.facts.restarts.startsWith("3")`, `self.facts.status > 1`,
		`self.facts.ready == "true"`, `self.facts.zones == "a"`, `self.facts.limits["a"] == 1`,
		`self.facts.name == 1`, `self.facts.region == true`, `self.facts.labels == "a"`,
	} {
		advised(t, expression, declared())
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
		for name, env := range map[string]eval.Env{"dynamic": {}, "typed": {Facts: factsOf(t, declared())}} {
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
	if len(issues) != 1 || !issues[0].AuthorOnly || issues[0].Field != "fixes[0].params.*" ||
		!strings.Contains(issues[0].Message, "statusRole") ||
		!slices.Equal(program.DisabledFixes(), []string{"scale"}) {
		t.Fatalf("%v, %v", issues, program)
	}
}

// A fix that compares a number fact with a whole number draws no advice, and one that compares it with text is
// advised on and stays offered.
func TestAFixIsHeldToTheTypesOfTheFacts(t *testing.T) {
	data := when(`self.facts.restarts > 2`)
	data.Fixes = fix(map[string]string{"a": `self.facts.restarts == 3`})
	data.Fixes[0].Target = "self"
	data.Fixes = append(data.Fixes, data.Fixes[0])
	data.Fixes[1].ID, data.Fixes[1].Params = "text", map[string]string{"a": `self.facts.restarts == "3"`}
	program, issues := forType(t, data, declared())
	if len(issues) != 1 || !issues[0].AuthorOnly || issues[0].Field != "fixes[1].params.*" ||
		len(program.DisabledFixes()) != 0 {
		t.Fatalf("%v, disabled %v", issues, program.DisabledFixes())
	}
}

func TestProgramsAreCachedByWhatTheTypeDeclares(t *testing.T) {
	compiled := compileOne(t, when(`self.facts.status == "failed"`))
	program := func(typ resourcev2.ResourceType) *eval.Program {
		p, _ := compiled.Program(eval.Env{Facts: factsOf(t, typ)})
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
	compiled.Release(factsOf(t, one).ContentKey())
	if program(one) == before {
		t.Error("the program is still held")
	}
	// A check that reads no fact has one program whatever a type declares.
	constant := compileOne(t, when("true"))
	a, _ := constant.Program(eval.Env{Facts: factsOf(t, one)})
	b, _ := constant.Program(eval.Env{})
	if a != b {
		t.Error("a check that reads no fact compiles per type")
	}
}

// Declarations that the protocol admits are read, and ones past its bounds are said to be unsupported.
func TestDeclarationsAreHeldToTheBoundsOfTheProtocol(t *testing.T) {
	wide := declared()
	wide.QueryDimensions = make([]resourcev2.Dimension, 65)
	for i := range wide.QueryDimensions {
		wide.QueryDimensions[i].Name = "d" + strconv.Itoa(i)
	}
	long := declared()
	long.IdentityDimensions = []resourcev2.Dimension{{Name: strings.Repeat("a", 257)}}
	for name, typ := range map[string]resourcev2.ResourceType{"dimensions": wide, "a long dimension": long} {
		if facts, err := eval.NewFacts(typ); facts == nil || err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	many := declared()
	many.Facts = make([]resourcev2.FactField, resourcev2.MaxFactFields+1)
	named := declared()
	named.Facts[0].Name = strings.Repeat("a", resourcev2.MaxFactNameBytes+1)
	crowded := declared()
	crowded.QueryDimensions = make([]resourcev2.Dimension, resourcev2.MaxValueNodes+1)
	heavy := declared()
	heavy.IdentityDimensions = []resourcev2.Dimension{{Name: strings.Repeat("a", resourcev2.MaxMessageBytes+1)}}
	for name, typ := range map[string]resourcev2.ResourceType{
		"facts": many, "a fact name": named, "dimensions": crowded, "bytes": heavy,
	} {
		if facts, err := eval.NewFacts(typ); facts != nil || !errors.Is(err, eval.ErrUnsupportedDescriptor) {
			t.Error(name)
		}
	}
	if facts, err := eval.NewFacts(resourcev2.ResourceType{}); facts != nil || !errors.Is(err, eval.ErrNoDescriptor) {
		t.Errorf("no descriptor: %v, %v", facts, err)
	}
}

func TestDeclarationsThatDifferHaveDifferentKeys(t *testing.T) {
	two := resourcev2.ResourceType{Type: "t", QueryDimensions: []resourcev2.Dimension{{Name: "a"}, {Name: "b"}}}
	one := resourcev2.ResourceType{Type: "t", QueryDimensions: []resourcev2.Dimension{{Name: "a\x00string\x00b"}}}
	if factsOf(t, two).ContentKey() == factsOf(t, one).ContentKey() {
		t.Error("one key for two declarations")
	}
}

func TestAProgramIsForgottenByItsBodyKeyAndByItsFactsKey(t *testing.T) {
	data := when(`self.facts.status == "failed" && self.body.a == 1`)
	data.Needs = []check.Need{check.NeedBody}
	compiled := compileOne(t, data)
	env := eval.Env{Facts: factsOf(t, declared()), Body: &eval.Body{ContentKey: "body"}}
	for _, key := range []string{"body", env.Facts.ContentKey()} {
		before, _ := compiled.Program(env)
		compiled.Release("")
		if again, _ := compiled.Program(env); again != before {
			t.Error("the empty key forgot it")
		}
		compiled.Release(key)
		if again, _ := compiled.Program(env); again == before {
			t.Errorf("%.6s: still held", key)
		}
	}
}

// Numbers are written whole and not: neither refuses a check, in one expression or across them.
func TestANumberFactMixesWithEveryNumber(t *testing.T) {
	data := when(`self.facts.restarts == 3 && self.facts.restarts + 1.0 > 2.0`)
	data.Evidence = map[string]string{"a": `self.facts.restarts + 0.5`, "b": `self.facts.restarts in [3u]`}
	if _, issues := forType(t, data, declared()); len(issues) != 0 {
		t.Error(issues)
	}
	data = when(`self.facts.restarts == 3`)
	data.Evidence = map[string]string{"a": `self.facts.restarts + 1.0`}
	if _, issues := forType(t, data, declared()); len(issues) != 0 {
		t.Error(issues)
	}
}

func TestAFactReadInBracketsHasTheTypeOfItsKind(t *testing.T) {
	typ := typed(
		resourcev2.FactField{Name: "status", Kind: resourcev2.FactKindString},
		resourcev2.FactField{Name: "a.b", Kind: resourcev2.FactKindNumber},
		resourcev2.FactField{Name: "zones", Kind: resourcev2.FactKindStrings},
	)
	for _, expression := range []string{
		`self.facts["status"] == 1`, `self.facts["a.b"] == "3"`, `"1" == self.facts["a.b"]`,
		`self.facts["status"] > 2.0`, `self.facts["a.b"].startsWith("1")`, `self.facts["zones"][0] == 1`,
		`1 in self.facts["zones"]`, `self.facts["a.b"] in ["1"]`, `self.facts["status"] - 1 > 0`,
	} {
		advised(t, expression, typ)
	}
	// What is not a sure mistake is not reported.
	for _, expression := range []string{
		`self.facts["a.b"] == 3`, `self.facts["a.b"] != null`, `self.facts["status"] in ["a", 1]`,
		`(self.facts["a.b"] > 1.0 ? self.facts["status"] : 0) == 0`, `string(self.facts["a.b"]) == "3"`,
		`size(self.facts["zones"]) > 0 && [self.facts["a.b"], "a"].size() == 2`,
	} {
		if _, issues := forType(t, when(expression), typ); len(issues) != 0 {
			t.Errorf("%s: %v", expression, issues)
		}
	}
}

func items(uses []check.Use, surface string) []string {
	for _, use := range uses {
		if use.Surface == surface {
			return use.Items
		}
	}
	return nil
}

// An item of a surface is a key of the format of a plugin's facts: what cannot be one is left out and said to
// the author.
func TestAUseThatCannotBeListedIsLeftOut(t *testing.T) {
	long := strings.Repeat("a", 508)
	names := []string{"", "a b", "a\nb", "a\u202eb", long, strings.Repeat("a", 507)}
	var reads []string
	for _, name := range names {
		reads = append(reads, strconv.Quote(name)+" in self.facts")
	}
	data := when(strings.Join(reads, " || "))
	lib, issues := eval.Compile(owner, pack(data))
	if len(issues) != 0 {
		t.Fatal(issues)
	}
	uses, left := eval.Uses(lib)
	if got := items(uses, check.SurfaceCheckFacts); len(got) != 1 || len(got[0]) != 512 {
		t.Errorf("%d items", len(got))
	}
	if len(left) != 5 || !left[0].AuthorOnly || left[0].Check != data.ID || strings.Contains(left[0].Message, "a b") {
		t.Errorf("%+v", left)
	}
}

func TestUsesAreNoMoreThanAPluginMayList(t *testing.T) {
	var checks []check.Check
	for c := range 17 {
		var reads []string
		// The names of the first check sort after all the others.
		prefix := string(rune('z' - c))
		for i := range 1000 {
			reads = append(reads, "has(self.facts."+prefix+strconv.Itoa(i)+")")
		}
		data := when(strings.Join(reads[:500], " || "))
		data.ID = owner + "/widget.c" + strconv.Itoa(100+c)
		data.Evidence = map[string]string{"a": strings.Join(reads[500:], " || ")}
		checks = append(checks, data)
	}
	lib, issues := eval.Compile(owner, pack(checks...))
	if len(issues) != 0 {
		t.Fatal(issues[0])
	}
	uses, left := eval.Uses(lib)
	total := 0
	for _, use := range uses {
		total += len(use.Items)
	}
	if total != contract.MaxFactItems || len(left) != 1 || !left[0].AuthorOnly {
		t.Errorf("%d items, %v", total, left)
	}
	// Those that are listed are the first that were found, in the order of the checks.
	facts := items(uses, check.SurfaceCheckFacts)
	if !slices.Contains(facts, "fact:z0") || !slices.Contains(facts, "fact:z999") {
		t.Error("the facts of the first check are left out")
	}
	again, _ := eval.Uses(lib)
	if !slices.Equal(items(again, check.SurfaceCheckFacts), facts) {
		t.Error("another run lists other facts")
	}
}

// An issue names a check as the other issues do, never by an id that is not one.
func TestAUseThatCannotBeListedNamesNoInvalidID(t *testing.T) {
	data := when(`"a b" in self.facts`)
	data.ID = owner + "/bad id"
	lib, _ := eval.Compile(owner, pack(data))
	if len(lib.Checks()) != 1 {
		t.Fatal("the check is not in the library")
	}
	_, left := eval.Uses(lib)
	if len(left) != 1 || strings.Contains(left[0].Check, "bad id") {
		t.Errorf("%q", left)
	}
}

// The id of an action of a plugin is its own, whatever it begins with.
func TestTheActionsOfAPluginAreNamedByTheirIds(t *testing.T) {
	data := when("true")
	data.Fixes = fix(nil)
	data.Fixes[0].Target = "self"
	data.Fixes = append(data.Fixes, data.Fixes[0])
	data.Fixes[1].ID = "other"
	data.Fixes[1].Action = &check.ActionRef{Plugin: owner, ID: owner + "/scale"}
	lib, issues := eval.Compile(owner, pack(data))
	if len(issues) != 0 {
		t.Fatal(issues)
	}
	uses, _ := eval.Uses(lib)
	want := []string{"action:demo/demo/scale", "action:demo/scale"}
	if got := items(uses, check.SurfaceAction); !slices.Equal(got, want) {
		t.Errorf("%v", got)
	}
}

// A sentence of explains is shown with a finding, so a fact that only it reads is used and is read with the
// subject, and needed to judge nothing.
func TestAFactThatOnlyExplainsReadsIsUsed(t *testing.T) {
	data := boundCheck("owners", related(), "true")
	data.Class = "a.cause"
	data.Explains = []check.Explain{{Class: "a.b", Via: "owners", Reason: "it is in {self.facts.region}"}}
	effect := when("true")
	effect.ID, effect.Class = owner+"/widget.effect", "a.b"
	lib, issues := eval.Compile(owner, pack(data, effect))
	if len(issues) != 0 {
		t.Fatal(issues)
	}
	compiled, _ := lib.Check(data.ID)
	uses, _ := eval.Uses(lib)
	if got := items(uses, check.SurfaceCheckFacts); !slices.Equal(got, []string{"fact:region"}) ||
		!slices.Equal(compiled.Facts(), []eval.Fact{{Name: "region", Required: false}}) {
		t.Errorf("%v, %v", got, compiled.Facts())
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
	uses, left := eval.Uses(lib)
	if len(left) != 0 {
		t.Fatal(left)
	}
	got, err := json.MarshalIndent(uses, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile("testdata/uses.json")
	if err != nil || string(got)+"\n" != string(want) {
		t.Fatalf("%v\n%s", err, got)
	}
	empty, _ := eval.Compile(owner)
	if none, _ := eval.Uses(empty); len(none) != 0 {
		t.Errorf("%v", none)
	}
}
