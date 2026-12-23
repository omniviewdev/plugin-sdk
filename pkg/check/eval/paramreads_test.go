package eval_test

import (
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/check"
	"github.com/omniviewdev/plugin-sdk/pkg/check/eval"
)

// readsOf is what the params of one fix of a check that reads the body are said to read.
func readsOf(
	t *testing.T, params, rollback map[string]string, change ...func(*check.Check),
) (eval.ParamReads, []check.Issue) {
	t.Helper()
	data := widgetCheck()
	data.Needs = []check.Need{check.NeedBody}
	data.Evidence = map[string]string{
		"spec": "self.body.spec", "mode": "self.body.spec.mode", "size": "size(self.body.data)",
	}
	data.Fixes = []check.Fix{scale("scale", params, rollback)}
	for _, c := range change {
		c(&data)
	}
	lib, issues := eval.Compile(owner, pack(data))
	require.Len(t, lib.Checks(), 1, "%v", issues)
	program, issues := lib.Checks()[0].Program(eval.Env{})
	require.NotNil(t, program, "%v", issues)
	require.Empty(t, program.DisabledFixes(), "%v", issues)
	reads := program.FixReads("scale")
	return reads, issues
}

func TestWhatTheParamsOfAFixRead(t *testing.T) {
	long := strings.Repeat(".a", 17)
	// More paths than are told, between the params and those of the rollback.
	many, back := map[string]string{}, map[string]string{}
	for i := range 17 {
		many["p"+strconv.Itoa(i)] = "self.body.spec.f" + strconv.Itoa(i)
		back["p"+strconv.Itoa(i)] = "self.body.spec.g" + strconv.Itoa(i)
	}
	cases := map[string]struct {
		source string
		reads  eval.ParamReads
	}{
		"nothing of the object": {`"on"`, eval.ParamReads{Known: true}},
		"a field":               {"self.body.spec.password", known("spec.password")},
		"a key that is written": {
			`self.body.metadata.labels["a.b/c"]`,
			eval.ParamReads{Known: true, Body: [][]string{{"metadata", "labels", "a.b/c"}}},
		},
		"an index that is a number": {"self.body.spec.items[0].name", known("spec.items.*.name")},
		"a presence test":           {"has(self.body.spec.token)", known("spec.token")},
		"a fact":                    {"self.facts.status", eval.ParamReads{Known: true, Facts: []string{"status"}}},
		"through evidence":          {"evidence.mode", known("spec.mode")},
		"past evidence":             {"evidence.spec.password", known("spec.password")},
		"a fact that is tested":     {`"status" in self.facts`, eval.ParamReads{Known: true, Facts: []string{"status"}}},
		"a whole subtree":           {"string(self.body.spec)", known("spec")},
		"either of two": {
			`(self.facts.status == "x" ? self.body.a : self.body.b).token`,
			eval.ParamReads{Known: true, Body: [][]string{{"a", "token"}, {"b", "token"}}, Facts: []string{"status"}},
		},
		"each of a list": {"self.body.spec.items.map(i, i.env)", known("spec.items.*.env")},
		"elements that are kept": {
			`self.body.spec.items.filter(i, i.name == "a")`, known("spec.items.*", "spec.items.*.name"),
		},
		// A computed key into the body reads any member of what it indexes, and what the key is made of.
		"a key that is computed": {"self.body.data[evidence.mode]", known("data.*", "spec.mode")},
		"a computed index of what holds no body field": {
			`{"low": 1}[self.facts.status]`, eval.ParamReads{Known: true, Facts: []string{"status"}},
		},
		"a computed index of a list that was built": {`[self.body.a][size(self.body.b) - 1]`, known("a", "b")},
		"too deep": {"self.body" + long, eval.ParamReads{}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			reads, issues := readsOf(t, map[string]string{"value": tc.source}, nil)

			require.Equal(t, tc.reads, reads)
			// The author is told of a fix that no host will offer.
			told := false
			for _, issue := range issues {
				told = told || issue.Field == "fixes[0]" && issue.AuthorOnly
			}
			require.Equal(t, !tc.reads.Known, told, "%v", issues)
		})
	}

	t.Run("too many", func(t *testing.T) {
		reads, _ := readsOf(t, many, back)
		require.Equal(t, eval.ParamReads{}, reads)
	})
}

func TestNoWayOfWritingARootHidesItsReads(t *testing.T) {
	cases := map[string]struct {
		source string
		reads  eval.ParamReads
	}{
		"self with a leading dot":     {".self.body.data.token", known("data.token")},
		"evidence with a leading dot": {".evidence.mode", known("spec.mode")},
		"an empty key":                {`[self.body, self.body[""]][0]`, eval.ParamReads{}},
		"a key with a NUL":            {`self.body["a\x00b"]`, eval.ParamReads{}},
		// Each branch of the ternaries holds the three values of the loop variable and one of its own.
		"a variable that two branches add to": {
			`(self.facts.status == "a" ? self.body.a : (self.facts.status == "b" ? self.body.b : self.body.c))` +
				`.map(x, (self.facts.status == "c" ? (self.facts.status == "d" ? x : self.body.p) : ` +
				`(self.facts.status == "e" ? x : self.body.r)).q)`,
			eval.ParamReads{Known: true, Body: [][]string{
				{"a", "*", "q"}, {"b", "*", "q"}, {"c", "*", "q"}, {"p", "q"}, {"r", "q"},
			}, Facts: []string{"status"}},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			reads, _ := readsOf(t, map[string]string{"value": tc.source}, nil)

			require.Equal(t, tc.reads, reads)
		})
	}

	t.Run("the element with a leading dot", func(t *testing.T) {
		reads, _ := readsOf(t, map[string]string{"name": ".c.name"}, nil, containers)

		require.Equal(t, known("spec.containers.*.name"), reads)
	})
}

// containers makes a check judge each container of its subject.
func containers(data *check.Check) {
	data.Each = &check.Each{In: "self.body.spec.containers", As: "c", Key: "c.name"}
	data.When = "true"
	data.Evidence = nil
	data.Message = "A container"
}

// Each value is kept once: loops over loops over copies of a value are no more work than the expression is long.
func TestTheWalkOfAPackIsBounded(t *testing.T) {
	// Eight loops, each over twenty copies of the variable of the one around it.
	source := "x8"
	for i := 8; i > 0; i-- {
		outer := "self.body.items"
		if i > 1 {
			outer = "x" + strconv.Itoa(i-1)
		}
		copies := outer
		for range 20 {
			copies = "(true ? " + outer + " : " + copies + ")"
		}
		source = copies + ".map(x" + strconv.Itoa(i) + ", " + source + ")"
	}

	reads, _ := readsOf(t, map[string]string{"value": source}, nil)

	require.True(t, reads.Known)

	// More values than are told are not known, however they come about.
	next := 0
	var branches func(depth int) string
	branches = func(depth int) string {
		if depth == 0 {
			next++
			return "self.body.f" + strconv.Itoa(next)
		}
		return "(true ? " + branches(depth-1) + " : " + branches(depth-1) + ")"
	}
	reads, _ = readsOf(t, map[string]string{"value": branches(6) + ".q"}, nil)

	require.Equal(t, eval.ParamReads{}, reads)
}

// known is the reads of paths of the body, each written with dots.
func known(paths ...string) eval.ParamReads {
	reads := eval.ParamReads{Known: true}
	for _, path := range paths {
		reads.Body = append(reads.Body, strings.Split(path, "."))
	}
	return reads
}

// A fix with no params reads nothing, which is known.
func TestAFixWithNoParamsReadsNothing(t *testing.T) {
	reads, issues := readsOf(t, nil, nil)

	require.Equal(t, eval.ParamReads{Known: true}, reads)
	for _, issue := range issues {
		require.NotEqual(t, "fixes[0]", issue.Field, issue.Message)
	}
}

func TestTheReadsOfAFixHoldThoseOfItsRollbackAndItsElement(t *testing.T) {
	params, back := map[string]string{"name": "c.name"}, map[string]string{"was": "self.body.spec.mode"}
	reads, _ := readsOf(t, params, back, func(data *check.Check) {
		data.Each = &check.Each{In: "self.body.spec.containers", As: "c", Key: "c.name"}
		data.When = "true"
		data.Evidence = nil
		data.Message = "A container"
	})

	require.Equal(t, known("spec.containers.*.name", "spec.mode"), reads)
}

func TestAnOfferCarriesWhatItsFixesRead(t *testing.T) {
	data := eachCheck()
	data.Fixes = []check.Fix{scale("scale", map[string]string{"state": "self.facts.status"}, nil)}

	offer := offered(t, data, offerSubject("failed"), eval.Request{}, "bad2")

	require.Len(t, offer.Calls, 1)
	require.Equal(t, eval.ParamReads{Known: true, Facts: []string{"status"}}, offer.Calls[0].Reads)
}
