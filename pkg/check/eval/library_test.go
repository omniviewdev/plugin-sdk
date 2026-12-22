package eval_test

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"cel.dev/cel-go/cel"

	"github.com/omniviewdev/plugin-sdk/pkg/action"
	"github.com/omniviewdev/plugin-sdk/pkg/celprofile"
	"github.com/omniviewdev/plugin-sdk/pkg/check"
	"github.com/omniviewdev/plugin-sdk/pkg/check/eval"
)

// compileOne compiles one check and fails the test if it has a problem.
func compileOne(t testing.TB, data check.Check) *eval.Check {
	t.Helper()
	lib, issues := eval.Compile(owner, pack(data))
	if len(issues) != 0 {
		t.Fatalf("issues: %v", issues)
	}
	compiled, ok := lib.Check(data.ID)
	if !ok {
		t.Fatalf("%s is not in the library", data.ID)
	}
	return compiled
}

func integerParam() check.Param {
	return check.Param{
		Schema:  action.SchemaProperty{Type: action.SchemaInteger, Minimum: action.Number("1")},
		Default: json.RawMessage("3"),
	}
}

func TestCompileRefusesExpressions(t *testing.T) {
	const secret = "s3cr3t"
	tests := []struct {
		name   string
		change func(*check.Check)
		field  string
		text   string
	}{
		{"each list is not a list", func(c *check.Check) {
			c.Each = &check.Each{In: "1 + 1", As: "i", Key: "string(i)"}
			c.When = "i > 0"
		}, "each.in", "must give a list, and gives int"},
		{"each key is not text", func(c *check.Check) {
			c.Each = &check.Each{In: "self.facts.items", As: "i", Key: "1"}
			c.When = `i == "x"`
		}, "each.key", "must give text"},
		{
			"evidence expression",
			func(c *check.Check) { c.Evidence = map[string]string{secret: "self.facts.status +"} },
			"evidence.*",
			"syntax error",
		},
		{
			"message path that does not resolve",
			func(c *check.Check) { c.Message = "{self." + secret + "}" },
			"message",
			"undefined field",
		},
		{
			"empty predicate",
			func(c *check.Check) { c.When = "" },
			"when",
			"the expression is empty",
		},
		{
			"predicate syntax",
			func(c *check.Check) { c.When = "self.facts.status " + secret },
			"when",
			"syntax error at line 1, column 19",
		},
		{
			"predicate that is not Boolean",
			func(c *check.Check) { c.When = "1 + 1" },
			"when",
			"must give true or false, and gives int",
		},
		{
			"predicate with an undeclared variable",
			func(c *check.Check) { c.When = secret + " == 1" },
			"when",
			"undeclared reference",
		},
		{
			"predicate of the wrong operands",
			func(c *check.Check) { c.When = `"` + secret + `" > 1` },
			"when",
			"no matching overload",
		},
		{
			"predicate that reads the clock without one",
			func(c *check.Check) { c.When = "now > timestamp(1)" },
			"when",
			"undeclared reference",
		},
		{
			"predicate that reads an undeclared param",
			func(c *check.Check) { c.When = "params." + secret + " > 1" },
			"when",
			"undefined field",
		},
		{
			"computed fact name",
			func(c *check.Check) { c.When = `self.facts[self.facts.status] == "x"` },
			"when",
			"not a literal",
		},
		{
			"computed fact name in a presence test",
			func(c *check.Check) { c.When = `self.facts.status in self.facts` },
			"when",
			"not a literal",
		},
		{
			"every fact",
			func(c *check.Check) { c.When = `size(self.facts) > 0` },
			"when",
			"may only be read by name",
		},
		{
			"facts as a comprehension range",
			func(c *check.Check) { c.When = `self.facts.exists(k, k == "status")` },
			"when",
			"may only be read by name",
		},
		{
			"body without a need",
			func(c *check.Check) { c.When = `self.body.spec.replicas == 0` },
			"when",
			`must list "body" in needs`,
		},
		{
			"macro variable that shadows self",
			func(c *check.Check) { c.When = `[1].exists(self, self == 1)` },
			"when",
			"shadows a reserved name",
		},
		{
			"regex that is not a literal",
			func(c *check.Check) { c.When = `self.facts.status.matches(self.facts.status)` },
			"when",
			"literal regex pattern",
		},
		{
			"invalid regex",
			func(c *check.Check) { c.When = `self.facts.status.matches("(` + secret + `")` },
			"when",
			"regex",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			data := widgetCheck()
			test.change(&data)
			lib, issues := eval.Compile(owner, pack(data))
			if len(lib.Checks()) != 0 {
				t.Fatalf("a refused check is in the library")
			}
			for _, issue := range issues {
				if strings.Contains(issue.Error(), secret) {
					t.Fatalf("the issue quotes the pack: %v", issue)
				}
			}
			for _, issue := range issues {
				if issue.Field == test.field && issue.Check == data.ID &&
					strings.Contains(issue.Message, test.text) &&
					!issue.AuthorOnly {
					return
				}
			}
			t.Fatalf("issues = %v, want one for %q with %q", issues, test.field, test.text)
		})
	}
}

func TestCompileKeepsTheGoodChecks(t *testing.T) {
	good, bad := widgetCheck(), widgetCheck()
	bad.ID = owner + "/widget.bad"
	bad.When = "self.facts.status =="

	// A pack of another schema is skipped whole, so its check does not hold the id of the good one.
	skipped := check.Pack{Schema: "omniview.checks/v0", Checks: []check.Check{good}}
	lib, issues := eval.Compile(owner, skipped, pack(bad, good))
	if len(issues) != 2 || issues[0].Field != "packs[0].schema" || issues[1].Check != bad.ID {
		t.Fatalf("issues = %v", issues)
	}
	if checks := lib.Checks(); len(checks) != 1 || checks[0].Data().ID != good.ID {
		t.Fatalf("checks = %d, want only %s", len(checks), good.ID)
	}
}

func TestACheckThatCELRefusesDoesNotHoldItsID(t *testing.T) {
	broken, fixed := widgetCheck(), widgetCheck()
	broken.When = "1"
	lib, issues := eval.Compile(owner, pack(broken, fixed))
	if len(issues) != 1 || issues[0].Field != "when" || len(lib.Checks()) != 1 {
		t.Fatalf("issues = %v, checks = %d", issues, len(lib.Checks()))
	}
}

func TestARuleForAnAuthorDoesNotRefuse(t *testing.T) {
	data := widgetCheck()
	data.Title = strings.Repeat("t", check.MaxTitleBytes+1)
	data.Message = strings.Repeat("é", check.MaxMessageBytes)
	lib, issues := eval.Compile(owner, pack(data))
	if len(issues) != 2 || !issues[0].AuthorOnly || !issues[1].AuthorOnly || len(lib.Checks()) != 1 {
		t.Fatalf("issues = %+v, checks = %d", issues, len(lib.Checks()))
	}
}

func TestCompiledCheck(t *testing.T) {
	data := widgetCheck()
	data.Version = "2.1.0"
	data.Clock = "1m"
	data.Needs = []check.Need{check.NeedBody}
	data.Params = map[string]check.Param{
		"limit": integerParam(),
		"ratio": {Schema: action.SchemaProperty{Type: action.SchemaNumber}, Default: json.RawMessage("2")},
	}
	data.When = `self.facts.status in ["error", "attention"] && has(self.facts.kind) && self.facts.kind != "" && ` +
		`self.facts["name"] == "a" && self.facts.score > params.limit && now > timestamp(0) && self.body.x == 1`
	data.Evidence = map[string]string{"owner": "self.facts.owner"}
	data.Message = "{self.facts.zone} {{x}} {evidence.owner}"
	compiled := compileOne(t, data)

	if compiled.Owner() != owner || compiled.Major() != 2 || compiled.ClockStep() != time.Minute ||
		!compiled.NeedsBody() {
		t.Fatalf(
			"owner %q, major %d, step %s",
			compiled.Owner(),
			compiled.Major(),
			compiled.ClockStep(),
		)
	}
	want := []eval.Fact{
		{
			Name:     "kind",
			Required: false,
		},
		{Name: "name", Required: true},
		{Name: "owner", Required: false},
		{
			Name:     "score",
			Required: true,
		},
		{Name: "status", Required: true},
		{Name: "zone", Required: false},
	}
	if !reflect.DeepEqual(compiled.Facts(), want) {
		t.Fatalf("facts = %+v", compiled.Facts())
	}
	anchors := []eval.Anchor{
		{
			Fact:   "status",
			Values: []string{"error", "attention"},
		},
		{Fact: "kind"},
		{Fact: "name", Values: []string{"a"}},
	}
	if !reflect.DeepEqual(compiled.Anchors(), anchors) {
		t.Fatalf("anchors = %+v", compiled.Anchors())
	}
	// A param has the type of its schema in an expression, so one that is used as another type is refused.
	data.When = `params.limit.startsWith("a")`
	if _, issues := eval.Compile(owner, pack(data)); len(issues) != 1 || issues[0].Field != "when" {
		t.Fatalf("a param used as another type: %v", issues)
	}
}

func TestACompiledCheckDoesNotShareWithItsPack(t *testing.T) {
	data := widgetCheck()
	data.Needs = []check.Need{check.NeedBody}
	data.Evidence = map[string]string{"status": "self.facts.status"}
	data.Bind = map[string]check.Binding{"drift": {Detector: &check.Detector{Name: "drift"}}}
	data.SameAs = []string{"a.b"}
	data.Class = "c.d"
	compiled := compileOne(t, data)

	data.Needs[0] = "related"
	data.Evidence["status"] = "1 +"
	data.Bind["drift"].Detector.Name = "other"
	data.SameAs[0] = "e"
	got := compiled.Data()
	if got.Needs[0] != check.NeedBody || got.Evidence["status"] != "self.facts.status" ||
		got.Bind["drift"].Detector.Name != "drift" || got.SameAs[0] != "a.b" {
		t.Fatalf("a compiled check shares the caller's data: %+v", got)
	}
}

func TestTargetMatching(t *testing.T) {
	tests := []struct {
		target   string
		provider string
		typ      string
		want     bool
	}{
		{"ec2/instance", "aws", "ec2/instance", true},
		{"ec2/instance", "aws", "ec2/volume", false},
		{"ec2/instance", "gcp", "ec2/instance", false},
		{"ec2/instance", owner, "ec2/instance", false},
		{"ec2/*", "aws", "ec2/volume", true},
		{"ec2/*", "aws", "ec2", false},
		{"ec2/*", "aws", "ec2x/volume", false},
		{"*", "aws", "anything/at/all", true},
		{"*", "gcp", "anything", false},
	}
	for _, test := range tests {
		data := widgetCheck()
		// The provider of the target is not the owner of the check.
		data.Target = check.Target{Provider: "aws", Type: test.target}
		if got := compileOne(t, data).Matches(test.provider, test.typ); got != test.want {
			t.Errorf(
				"target %s on %s %s = %v, want %v",
				test.target,
				test.provider,
				test.typ,
				got,
				test.want,
			)
		}
	}
}

// body declares the body of a type as a map whose values have one type.
func body(key string, value *cel.Type) eval.Env {
	return eval.Env{Body: &eval.Body{
		Options:    []cel.EnvOption{cel.Variable("resource", cel.MapType(cel.StringType, value))},
		ContentKey: key,
	}}
}

func TestProgramsAreCachedByContentKey(t *testing.T) {
	data := widgetCheck()
	data.Needs = []check.Need{check.NeedBody}
	data.When = `self.body.phase == "Running"`
	compiled := compileOne(t, data)
	one, two := body("one", cel.StringType), body("two", cel.StringType)

	first, issues := compiled.Program(one)
	if len(issues) != 0 {
		t.Fatal(issues)
	}
	// Equal content that is held elsewhere is the same program.
	again, _ := compiled.Program(body("one", cel.StringType))
	other, _ := compiled.Program(two)
	dyn, _ := compiled.Program(eval.Env{})
	if first != again || first == other || first == dyn || other == dyn {
		t.Fatalf("programs: %p %p %p %p", first, again, other, dyn)
	}
	compiled.Release("one")
	if rebuilt, _ := compiled.Program(one); rebuilt == first {
		t.Fatal("a released program must be compiled again")
	}

	// The body is typed by its declarations: a check that does not compile for them is not compiled again.
	numbers := body("numbers", cel.IntType)
	_, firstIssues := compiled.Program(numbers)
	_, secondIssues := compiled.Program(numbers)
	if len(firstIssues) != 1 || firstIssues[0].Field != "when" || firstIssues[0].Check != data.ID ||
		&firstIssues[0] != &secondIssues[0] {
		t.Fatalf("issues: %v", firstIssues)
	}

	// A check that does not read the body has one program for every Env.
	plain := compileOne(t, widgetCheck())
	a, _ := plain.Program(one)
	b, _ := plain.Program(numbers)
	n, _ := plain.Program(eval.Env{})
	if a != b || a != n {
		t.Fatalf("a check without a body has one program: %p %p %p", a, b, n)
	}
}

// benchPredicate is the nth predicate of a generated pack: five shapes, each with a constant of its own so that no two
// checks are alike.
func benchPredicate(n int) string {
	switch n % 5 {
	case 0:
		return fmt.Sprintf("self.facts.score > %d", n%100)
	case 1:
		return fmt.Sprintf(`self.facts.name.startsWith("pfx-%d")`, n)
	case 2:
		return fmt.Sprintf("has(self.facts.maybe) && self.facts.maybe < %d", n%50)
	case 3:
		return fmt.Sprintf(
			`self.facts.score %% 7 == %d && self.facts.tags.exists(t, t.contains("t%d"))`,
			n%7,
			n%9,
		)
	default:
		return `self.facts.statusRole in ["error", "attention"]`
	}
}

// BenchmarkCompilePack compiles 1,000 checks: validation, parsing, the gates, the read sets, type checking and
// programs. The raw-cel leg compiles the same 1,000 expressions with cel-go alone, as the floor that the CEL
// share of the work is. A pack holds at most check.MaxChecksPerPack checks, so there are several packs.
func BenchmarkCompilePack(b *testing.B) {
	const count = 1000
	var packs []check.Pack
	var predicates []string
	for i := range count {
		if i%check.MaxChecksPerPack == 0 {
			packs = append(packs, pack())
		}
		data := widgetCheck()
		data.ID = fmt.Sprintf("%s/widget.%04d", owner, i)
		data.When = benchPredicate(i)
		predicates = append(predicates, data.When)
		packs[len(packs)-1].Checks = append(packs[len(packs)-1].Checks, data)
	}
	b.Run("load", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			lib, issues := eval.Compile(owner, packs...)
			if len(issues) != 0 || len(lib.Checks()) != count {
				b.Fatal(issues)
			}
		}
	})
	b.Run("raw-cel", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if err := compileRaw(predicates); err != nil {
				b.Fatal(err)
			}
		}
	})
}

// compileRaw compiles predicates with cel-go alone, under the parser and the program options of the profile.
func compileRaw(predicates []string) error {
	parser, err := celprofile.Parser()
	if err != nil {
		return err
	}
	options, err := celprofile.ProgramOptions()
	if err != nil {
		return err
	}
	self := cel.Variable("self", cel.MapType(cel.StringType, cel.MapType(cel.StringType, cel.DynType)))
	for _, predicate := range predicates {
		env, extendErr := parser.Extend(self)
		if extendErr != nil {
			return extendErr
		}
		checked, found := env.Compile(predicate)
		if found.Err() != nil {
			return found.Err()
		}
		if _, err = env.Program(checked, options...); err != nil {
			return err
		}
	}
	return nil
}
