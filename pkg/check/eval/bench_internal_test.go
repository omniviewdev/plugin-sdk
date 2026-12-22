package eval

import (
	"context"
	"fmt"
	"testing"

	"cel.dev/cel-go/cel"

	"github.com/omniviewdev/plugin-sdk/pkg/celprofile"
	"github.com/omniviewdev/plugin-sdk/pkg/check"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

func benchFacts() Subject {
	return widget(facts{
		"name":       text("widget-1234"),
		"score":      resourcev2.NumberFact(42),
		"maybe":      resourcev2.NumberFact(7),
		"tags":       resourcev2.StringsFact([]string{"t1", "t2", "t3"}),
		"status":     text("Running"),
		"statusRole": text("healthy"),
	})
}

// measure runs fn until the benchmark ends, and fails it on an error.
func measure(b *testing.B, fn func() error) {
	b.Helper()
	b.ReportAllocs()
	for b.Loop() {
		if err := fn(); err != nil {
			b.Fatal(err)
		}
	}
}

// evalFixture is a check, its program and a subject it has been prepared for.
type evalFixture struct {
	compiled *Check
	program  *Program
	subject  Subject
	bound    *binding
	req      request
	buffer   []Evaluation
}

func newEvalFixture(b *testing.B, data check.Check, subject Subject) *evalFixture {
	b.Helper()
	c := load(b, data)
	p, errs := c.Program(Env{})
	if len(errs) != 0 {
		b.Fatal(errs)
	}
	bound := newBinding(passthrough{})
	bound.reset(subject)
	if fail := bound.prepare(context.Background(), p); fail.failed() {
		b.Fatal(fail)
	}
	bound.act = activation{
		self:    bound.self,
		params:  c.params.defaults,
		now:     nil,
		element: nil,
		as:      "",
	}
	return &evalFixture{
		compiled: c, program: p, subject: subject, bound: bound,
		req:    request{params: c.params.defaults, now: epoch(), fired: nil},
		buffer: make([]Evaluation, 0, 4),
	}
}

// evaluate runs the whole evaluation of the fixture's check once.
func (f *evalFixture) evaluate() error {
	_, _, err := f.bound.evaluate(context.Background(), f.program, f.req, f.buffer[:0])
	return err
}

// BenchmarkEvaluate is the cost of one evaluation of the CEL program alone under the options of the profile,
// with a context, and under the options that the profile adds one by one.
func BenchmarkEvaluate(b *testing.B) {
	data := widgetCheck()
	data.When = `self.facts.score > 40 && self.facts.name.startsWith("widget-")`
	f := newEvalFixture(b, data, benchFacts())
	b.Run("profile-options", func(b *testing.B) {
		measure(b, func() error { _, _, err := f.program.when.Eval(&f.bound.act); return err })
	})
	b.Run("profile-options-with-context", func(b *testing.B) {
		ctx := context.Background()
		measure(
			b,
			func() error { _, _, err := f.program.when.ContextEval(ctx, &f.bound.act); return err },
		)
	})
	tracked := []cel.ProgramOption{
		cel.EvalOptions(cel.OptOptimize, cel.OptTrackCost),
		cel.CostLimit(celprofile.MaxCost),
	}
	for _, variant := range []struct {
		name    string
		options []cel.ProgramOption
	}{
		{"cost-tracking-without-memory-limit", tracked},
		{"no-cost-tracking", []cel.ProgramOption{cel.EvalOptions(cel.OptOptimize)}},
	} {
		b.Run(variant.name, func(b *testing.B) {
			env, _, err := f.compiled.environment(Env{}, nil)
			if err != nil {
				b.Fatal(err)
			}
			checked, issues := env.Compile(data.When)
			if issues.Err() != nil {
				b.Fatal(issues.Err())
			}
			prog, err := env.Program(checked, variant.options...)
			if err != nil {
				b.Fatal(err)
			}
			measure(b, func() error { _, _, evalErr := prog.Eval(&f.bound.act); return evalErr })
		})
	}
}

// BenchmarkEvaluateSubject is the cost of one evaluation of a check on a subject, with the facts, the
// activation and the result around the program.
func BenchmarkEvaluateSubject(b *testing.B) {
	data := widgetCheck()
	data.When = `self.facts.score > 40 && self.facts.name.startsWith("widget-")`
	f := newEvalFixture(b, data, benchFacts())
	b.Run("facts-warm", func(b *testing.B) { measure(b, f.evaluate) })
	b.Run("reset-first", func(b *testing.B) {
		measure(b, func() error {
			f.bound.reset(f.subject)
			return f.evaluate()
		})
	})
	b.Run("fire-with-evidence-and-message", func(b *testing.B) {
		fire := widgetCheck()
		fire.When = "true"
		fire.Evidence = map[string]string{"score": "self.facts.score", "name": "self.facts.name"}
		fire.Message = "{evidence.name} scored {evidence.score}"
		measure(b, newEvalFixture(b, fire, benchFacts()).evaluate)
	})
	b.Run("each-8-elements", func(b *testing.B) {
		each := eachCheck()
		each.When = `p.contains("bad")`
		measure(
			b,
			newEvalFixture(b, each, pods("a", "bad-b", "c", "d", "bad-e", "f", "g", "h")).evaluate,
		)
	})
}

// BenchmarkCostUnit is the time of one CEL cost unit at both ends of the scale: a predicate of a few units, and
// one that spends nearly the whole limit.
func BenchmarkCostUnit(b *testing.B) {
	light := widgetCheck()
	light.When = `self.facts.score > 40 && self.facts.name.startsWith("widget-")`
	heavy := widgetCheck()
	heavy.When = `self.facts.names.all(a, self.facts.names.all(b, self.facts.names.all(c, a + b + c != "")))`
	names := func(n int) Subject {
		list := make([]string, n)
		for i := range list {
			list[i] = "n"
		}
		return widget(facts{"names": resourcev2.StringsFact(list)})
	}
	// The longest list that the heavy predicate judges within the cost limit.
	longest := 1
	for n := 1; n <= resourcev2.MaxFactListItems; n++ {
		if evaluate(b, load(b, heavy), names(n)).Outcome == check.OutcomeUnknown {
			break
		}
		longest = n
	}
	for _, scale := range []struct {
		name    string
		fixture *evalFixture
	}{
		{"light", newEvalFixture(b, light, benchFacts())},
		{"heavy", newEvalFixture(b, heavy, names(longest))},
	} {
		b.Run(scale.name, func(b *testing.B) {
			f := scale.fixture
			_, units, err := f.bound.evaluate(context.Background(), f.program, f.req, f.buffer[:0])
			if err != nil || units == 0 {
				b.Fatalf("units = %d, err = %v", units, err)
			}
			measure(b, f.evaluate)
			b.ReportMetric(float64(units), "units/eval")
			b.ReportMetric(
				float64(b.Elapsed().Nanoseconds())/float64(b.N)/float64(units),
				"ns/unit",
			)
		})
	}
}

// benchShape is the nth predicate of a generated pack: five shapes, each with a constant of its own.
func benchShape(n int) string {
	switch n % 5 {
	case 0:
		return fmt.Sprintf("self.facts.score > %d", n%100)
	case 1:
		return fmt.Sprintf(`self.facts.name.startsWith("pfx-%d")`, n)
	case 2:
		return fmt.Sprintf("has(self.facts.maybe) && self.facts.maybe < %d", n%50)
	case 3:
		return fmt.Sprintf(`self.facts.score %% 7 == %d && self.facts.tags.exists(t, t.contains("t%d"))`, n%7, n%9)
	default:
		return `self.facts.statusRole in ["error", "attention"]`
	}
}

// BenchmarkEvaluatePack evaluates 20 checks on one subject: the cost of one object of a full pass.
func BenchmarkEvaluatePack(b *testing.B) {
	const checks = 20
	data := check.Pack{Schema: check.PackSchema, Checks: make([]check.Check, checks)}
	for i := range data.Checks {
		data.Checks[i] = widgetCheck()
		data.Checks[i].ID = fmt.Sprintf("%s/widget.%04d", testPlugin, i)
		data.Checks[i].When = benchShape(i)
	}
	lib, issues := Compile(testPlugin, data)
	if len(issues) != 0 {
		b.Fatal(issues)
	}
	var programs []*Program
	for _, c := range lib.Checks() {
		p, errs := c.Program(Env{})
		if len(errs) != 0 {
			b.Fatal(errs)
		}
		programs = append(programs, p)
	}
	subject := benchFacts()
	bound := newBinding(passthrough{})
	buffer := make([]Evaluation, 0, 4)
	req := request{params: nil, now: epoch(), fired: nil}
	var units uint64
	measure(b, func() error {
		bound.reset(subject)
		for _, p := range programs {
			_, spent, err := bound.evaluate(context.Background(), p, req, buffer[:0])
			if err != nil {
				return err
			}
			units += spent
		}
		return nil
	})
	b.ReportMetric(float64(units)/float64(b.N*checks), "units/eval")
}
