package eval_test

import (
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/check"
	"github.com/omniviewdev/plugin-sdk/pkg/check/eval"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

// randomLeaves are the strings of the body that the generated expressions read, each by its path.
func randomLeaves() map[string][]string {
	return map[string][]string{
		"a/x": {"a", "x"}, "a/y": {"a", "y"}, "b/x": {"b", "x"}, "b/y": {"b", "y"},
		"l/0/x": {"l", "0", "x"}, "l/0/y": {"l", "0", "y"}, "l/1/x": {"l", "1", "x"}, "l/1/y": {"l", "1", "y"},
		"k": {"k"}, "name": {"name"},
	}
}

// randomBody holds a value at every leaf; changed names the one that holds another.
func randomBody(changed string) resourcev2.Value {
	leaf := func(path, value string) resourcev2.Value {
		if path == changed {
			value = "changed"
		}
		return resourcev2.Value{Kind: "string", String: value}
	}
	object := func(path string) resourcev2.Value {
		return resourcev2.Value{Kind: "map", Map: map[string]resourcev2.Value{
			"x": leaf(path+"/x", path+"x"), "y": leaf(path+"/y", path+"y"),
		}}
	}
	return resourcev2.Value{Kind: "map", Map: map[string]resourcev2.Value{
		"a": object("a"), "b": object("b"),
		"l":    {Kind: "list", List: []resourcev2.Value{object("l/0"), object("l/1")}},
		"k":    leaf("k", "ax"),
		"name": leaf("name", "a"),
	}}
}

// expressions generates the params of fixes: every way of reaching a leaf that the walk follows.
type expressions struct{ random *rand.Rand }

func (e expressions) object(depth int) string {
	if depth == 0 {
		return []string{"self.body.a", ".self.body.b", "self.body.l[0]", "self.body.l[1]"}[e.random.IntN(4)]
	}
	switch e.random.IntN(5) {
	case 0:
		return "(" + e.text(depth-1) + ` == "ax" ? ` + e.object(depth-1) + " : " + e.object(depth-1) + ")"
	case 1:
		return "[" + e.object(depth-1) + ", " + e.object(depth-1) + "][size(" + e.text(depth-1) + ") % 2]"
	case 2:
		return `self.body.l.filter(v, v.x != "none")[0]`
	case 3:
		// A computed key into the body.
		return "self.body[self.body.name]"
	}
	return e.object(depth - 1)
}

func (e expressions) text(depth int) string {
	field := []string{".x", ".y"}[e.random.IntN(2)]
	if depth == 0 {
		return []string{e.object(0) + field, "evidence.k", ".evidence.ax", "self.body.k"}[e.random.IntN(4)]
	}
	switch e.random.IntN(5) {
	case 0:
		return "(" + e.text(depth-1) + " + " + e.text(depth-1) + ")"
	case 1:
		return "self.body.l.map(v, v" + field + " + " + e.text(depth-1) + ")[0]"
	case 2:
		return "(" + e.text(depth-1) + ` != "" ? ` + e.text(depth-1) + " : " + e.text(depth-1) + ")"
	case 3:
		return e.object(depth-1) + field
	}
	return e.text(depth - 1)
}

// covers says a path that was told names the leaf or what holds it.
func covers(paths [][]string, leaf []string) bool {
	return slices.ContainsFunc(paths, func(path []string) bool {
		return len(path) <= len(leaf) && slices.EqualFunc(path, leaf[:len(path)], func(told, segment string) bool {
			return told == eval.EveryElement || told == segment
		})
	})
}

// What is not told as read does not change what a param is bound to.
func TestALeafThatIsNotToldChangesNoParam(t *testing.T) {
	generate := expressions{random: rand.New(rand.NewPCG(1, 2))}
	bound := func(program *eval.Program, changed string) eval.FixCall {
		evaluator := eval.NewEvaluator(keepAll{})
		evaluator.Reset(bodySubject(randomBody(changed)))
		offer, err := evaluator.Offer(t.Context(), program, eval.Request{}, nil)
		require.NoError(t, err)
		require.Len(t, offer.Calls, 1)
		return offer.Calls[0]
	}
	untold := 0
	for range 150 {
		source := generate.text(3)
		data := widgetCheck()
		data.Needs = []check.Need{check.NeedBody}
		data.When = "true"
		data.Evidence = map[string]string{"k": "self.body.k", "ax": "self.body.a.x"}
		data.Message = "A widget"
		data.Fixes = []check.Fix{scale("scale", map[string]string{"value": source}, nil)}
		lib, issues := eval.Compile(owner, pack(data))
		require.Len(t, lib.Checks(), 1, "%s: %v", source, issues)
		program, issues := lib.Checks()[0].Program(eval.Env{})
		require.NotNil(t, program, "%s: %v", source, issues)
		if len(program.DisabledFixes()) > 0 {
			// Too long or too deep for the profile: nothing of it runs.
			continue
		}
		was := bound(program, "")
		if !was.Reads.Known {
			continue
		}
		require.Empty(t, was.Reason, source)
		for name, leaf := range randomLeaves() {
			if covers(was.Reads.Body, leaf) {
				continue
			}
			untold++
			now := bound(program, name)
			require.Equal(t, string(was.Params), string(now.Params), "%s is not told of %s: %v", name, source, was.Reads.Body)
		}
	}
	require.Greater(t, untold, 100, "the expressions leave leaves untold, or nothing is shown")
}
